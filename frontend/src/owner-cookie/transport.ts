import { parseGatewayProject } from "./project-api.ts";
import { admitPaymentCapability, type OwnerPaymentCapability } from "./payment-wire.ts";

export const profile = "ordinary-owner-https-cookie-v1";

type LocationBits = Pick<Location, "protocol" | "pathname" | "search" | "hash">;

// This asset is never a fallback for the existing private app.
export function admittedOwnerRoute(where: LocationBits): boolean {
  return where.protocol === "https:" && where.pathname === "/login" && !where.search &&
    (where.hash === "" || where.hash === "#/projects");
}

export type OwnerProjectSetupCapability = Readonly<{ ownerOrigin: string }>;
export type OwnerSession = Readonly<{
  csrf: string;
  expiresAt: number;
  paymentCapability?: OwnerPaymentCapability;
  projectSetupCapability?: OwnerProjectSetupCapability;
}>;
export type OwnerProject = Readonly<{ id: string; name: string; state?: "active" | "archived" }>;
export type OwnerProblem = "unavailable" | "invalid" | "expired";
export class OwnerFailure extends Error {
  readonly kind: OwnerProblem;
  constructor(kind: OwnerProblem) { super(kind); this.kind = kind; }
}
export interface OwnerSessionTransport {
  info(signal: AbortSignal): Promise<OwnerSession | null>;
  login(username: string, password: string, signal: AbortSignal): Promise<OwnerSession>;
  logout(session: OwnerSession, signal: AbortSignal): Promise<void>;
  projects(session: OwnerSession, signal: AbortSignal): Promise<readonly OwnerProject[]>;
}
type Exchange = "info" | "login" | "logout" | "projects";
const paths = {
  info: "/api/auth/info",
  login: "/api/auth/login",
  logout: "/api/auth/logout",
  projects: "/api/admin/projects"
} as const;
const unreadable = () => new OwnerFailure("unavailable");
const noSession = Symbol("authoritative expired response");
const requestTimeoutMs = 10_000;

function record(v: unknown, keys: readonly string[]): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v) &&
    Object.keys(v).length === keys.length && keys.every(key => Object.hasOwn(v, key));
}
function expiresAt(v: unknown): number | undefined {
  if (typeof v !== "string" || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/.test(v)) return;
  const t = Date.parse(v);
  if (!Number.isFinite(t) || new Date(t).toISOString().slice(0, 19) !== v.slice(0, 19)) return;
  return t;
}

function authenticated(v: unknown, now: number, ownerOrigin?: string): OwnerSession {
  const base = ["state", "csrf_token", "expires_at"];
  if (!(record(v, base) || record(v, [...base, "payment_capability"])) || v.state !== "authenticated" ||
      typeof v.csrf_token !== "string" || !/^[a-f0-9]{64}$/.test(v.csrf_token)) throw unreadable();
  const expiry = expiresAt(v.expires_at);
  if (typeof expiry !== "number") throw unreadable();
  if (expiry <= now) throw new OwnerFailure("expired");
  const baseSession = { csrf: v.csrf_token, expiresAt: expiry };
  if (!Object.hasOwn(v, "payment_capability")) return Object.freeze(baseSession);
  const paymentCapability = ownerOrigin && admitPaymentCapability(v.payment_capability, ownerOrigin);
  if (!paymentCapability) throw unreadable();
  return Object.freeze({ ...baseSession, paymentCapability });
}

function setupDirectory(value: unknown): readonly OwnerProject[] {
  if (!record(value, ["items"]) || !Array.isArray(value.items) || value.items.length > 1000) throw unreadable();
  const result = value.items.map(parseGatewayProject);
  if (new Set(result.map(item => item.id)).size !== result.length) throw unreadable();
  return Object.freeze(result);
}

function directory(v: unknown): readonly OwnerProject[] {
  if (!record(v, ["items"]) || !Array.isArray(v.items) || v.items.length > 2) throw unreadable();
  let previous = "";
  const projects = v.items.map((item: unknown): OwnerProject => {
    if (!record(item, ["project_id", "name", "state"]) || item.state !== "active" ||
        typeof item.project_id !== "string" || !/^prj_[0-9a-f]{32}$/.test(item.project_id) ||
        item.project_id <= previous || typeof item.name !== "string" || !item.name.trim() ||
        [...item.name].length > 128 || /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}\p{Cs}]/u.test(item.name)) throw unreadable();
    previous = item.project_id;
    return Object.freeze({ id: item.project_id, name: item.name });
  });
  return Object.freeze(projects);
}

export function ownerTransport(
  fetcher: typeof fetch = fetch, clock: () => number = Date.now, ownerOrigin?: string,
  detectGateway = false
): OwnerSessionTransport {
  async function exchange(kind: Exchange, signal: AbortSignal, body?: string, csrf?: string,
                          max = 8192): Promise<unknown> {
    const headers: Record<string, string> = { Accept: "application/json" };
    if (body !== undefined) headers["Content-Type"] = "application/json";
    if (csrf !== undefined) headers["X-Huetix-CSRF"] = csrf;
    // Endpoint/headers are closed, with no dynamic URL, storage, bearer or interceptor.
    if (signal.aborted) throw unreadable();
    const bounded = new AbortController();
    const abort = () => bounded.abort();
    signal.addEventListener("abort", abort, { once: true });
    const timeout = setTimeout(abort, requestTimeoutMs);
    try {
      const response = await fetcher(paths[kind], {
        method: kind === "info" || kind === "projects" ? "GET" : "POST",
        mode: "same-origin",
        credentials: "same-origin",
        redirect: "error",
        cache: "no-store",
        headers,
        signal: bounded.signal,
        ...(body === undefined ? {} : { body })
      });
      if (bounded.signal.aborted || response.redirected ||
          response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase() !== "application/json") throw unreadable();
      const text = await response.text();
      if (!text || text.length > max || bounded.signal.aborted) throw unreadable();
      const wire: unknown = JSON.parse(text);
      if (response.status === 403 && record(wire, ["code", "error"]) && wire.code === 403 && record(wire.error, ["code"])) {
        if (kind === "info" && wire.error.code === "auth.session_expired") return noSession;
        if (kind === "login" && wire.error.code === "auth.invalid_credentials") throw new OwnerFailure("invalid");
        if (kind === "projects" && wire.error.code === "auth.session_expired") throw new OwnerFailure("expired");
      }
      if (response.status !== 200 || !record(wire, ["code", "data"]) || wire.code !== 200) throw unreadable();
      if ((kind === "info" || kind === "login") &&
          typeof wire.data === "object" && wire.data !== null && Object.hasOwn(wire.data, "payment_capability") &&
          (!ownerOrigin || response.type !== "basic" || response.url !== ownerOrigin + paths[kind])) throw unreadable();
      return wire.data;
    } catch (error) {
      if (error instanceof OwnerFailure) throw error;
      // Do not attach arbitrary provider errors, HTML, credentials or tokens to UI state.
      throw unreadable();
    } finally {
      clearTimeout(timeout);
      signal.removeEventListener("abort", abort);
    }
  }
  async function gatewayRuntime(ownerOrigin: string, signal: AbortSignal): Promise<boolean> {
    const controller = new AbortController();
    const stop = () => controller.abort();
    signal.addEventListener("abort", stop, { once: true });
    const timer = setTimeout(stop, requestTimeoutMs);
    try {
      const path = "/runtime";
      const reply = await fetcher(path, {
        method: "GET", mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
        headers: { Accept: "application/json" }, signal: controller.signal
      });
      if (controller.signal.aborted || reply.status !== 200 || reply.redirected || reply.type !== "basic" ||
          reply.url !== ownerOrigin + path ||
          reply.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase() !== "application/json") return false;
      const wire = await reply.text();
      const runtime: unknown = wire.length <= 4096 ? JSON.parse(wire) : undefined;
      return !controller.signal.aborted && record(runtime, ["runtime_mode", "build_sha", "source", "payment_ready"]) &&
        runtime.runtime_mode === "gateway" && typeof runtime.build_sha === "string" &&
        typeof runtime.payment_ready === "boolean" && runtime.source !== null &&
        typeof runtime.source === "object" && !Array.isArray(runtime.source);
    } finally {
      clearTimeout(timer);
      signal.removeEventListener("abort", stop);
    }
  }

  async function qualifySetup(session: OwnerSession, signal: AbortSignal, fromInfo: boolean): Promise<OwnerSession> {
    if (!detectGateway || !ownerOrigin || signal.aborted || !/^https:\/\//.test(ownerOrigin)) return session;
    try {
      if (!await gatewayRuntime(ownerOrigin, signal)) return session;
      // Login alone is not the setup admission. Confirm the exact original
      // cookie+CSRF after checking the runtime. Each GET has its own deadline.
      if (!fromInfo) {
        const value = await exchange("info", signal);
        if (value === noSession) return session;
        const confirmed = authenticated(value, clock(), ownerOrigin);
        if (confirmed.csrf !== session.csrf || confirmed.expiresAt !== session.expiresAt) return session;
      }
      if (signal.aborted || clock() >= session.expiresAt) return session;
      return Object.freeze({ ...session, projectSetupCapability: Object.freeze({ ownerOrigin }) });
    } catch {
      // Legacy or absent diagnostics do not make a working login unavailable.
      return session;
    }
  }

  return {
    async info(signal) {
      const value = await exchange("info", signal);
      return value === noSession ? null : qualifySetup(authenticated(value, clock(), ownerOrigin), signal, true);
    },
    async login(username, password, signal) {
      const value = await exchange("login", signal, JSON.stringify({ username, password }));
      return qualifySetup(authenticated(value, clock(), ownerOrigin), signal, false);
    },
    async projects(session, signal) {
      if (clock() >= session.expiresAt || !/^[a-f0-9]{64}$/.test(session.csrf)) throw new OwnerFailure("expired");
      const value = await exchange("projects", signal, undefined, session.csrf, session.projectSetupCapability ? 1_048_576 : 8192);
      return session.projectSetupCapability ? setupDirectory(value) : directory(value);
    },
    async logout(session, signal) {
      if (clock() >= session.expiresAt || !/^[a-f0-9]{64}$/.test(session.csrf)) throw new OwnerFailure("expired");
      const data = await exchange("logout", signal, undefined, session.csrf);
      if (!record(data, ["state"]) || data.state !== "anonymous") throw unreadable();
    }
  };
}
