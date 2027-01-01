import { checkoutSupportInbox, type Inbox } from "./checkout-support-inbox.ts";
import { ProjectAPIError, projectSetupLease, type ProjectSetupLease, type GatewayProject } from "./project-api.ts";
import type { OwnerPaymentLease } from "./payment-flow.ts";
import { checkoutSupportStatusReader, type CheckoutSupportStatusReader } from "./checkout-support-status.ts";
import { exactPaymentIntent, OwnerPaymentFailure, postOwnerPayment } from "./payment-wire.ts";
import { OwnerFailure, type OwnerSession, type OwnerProblem, type OwnerSessionTransport, type OwnerProject } from "./transport.ts";

export type DirectoryView =
  | { kind: "loading" | "unavailable" }
  | { kind: "ready"; items: readonly OwnerProject[]; selected: string | null };

export type OwnerView =
  | { kind: "checking" | "blocked" | "outside" }
  | { kind: "authenticated"; directory: DirectoryView; canCreatePayment?: true; canSetupProjects?: true }
  | { kind: "anonymous"; problem?: "invalid" | "expired" };


export type OwnerOrderEvidence = Readonly<{
  projectID: string;
  reference: string;
  tradeID: string;
  payment: "waiting" | "paid" | "expired" | "cancelled";
  delivery: "not_started" | "pending" | "retry" | "acknowledged" | "stopped" | "unavailable";
}>;

type OwnerProjectSetupLease = ProjectSetupLease & Readonly<{
  checkoutSupportStatus?: CheckoutSupportStatusReader;
  checkoutSupportInbox?: Inbox;
}>;

type OwnerOrderEvidenceLease = Readonly<{
  current: () => boolean;
  read(reference: string, signal: AbortSignal, fetcher?: typeof fetch): Promise<OwnerOrderEvidence | null>;
}>;

function evidenceRecord(v: unknown, fields: readonly string[]): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v) &&
    Object.keys(v).length === fields.length && fields.every(k => Object.hasOwn(v, k));
}

function readExactScopedJSON(wire: string, limit: number): unknown {
  if (!wire || wire.length > limit) throw new Error("owner_project_read_unavailable");
  const v: unknown = JSON.parse(wire);
  // Match the server's compact Go JSON, including its fixed escaping. This
  // rejects duplicate fields, JSON aliases, extra URLs, or arbitrary text.
  const canonical = JSON.stringify(v).replace(/[<>&\u2028\u2029]/g,
    ch => "\\u" + ch.charCodeAt(0).toString(16).padStart(4, "0"));
  if (wire !== canonical + "\n" && wire !== canonical) throw new Error("owner_project_read_unavailable");
  return v;
}

function readEvidenceWire(wire: string, status: number, project: string, reference: string): OwnerOrderEvidence | null {
  const v = readExactScopedJSON(wire, 4096);
  if (status === 404 && evidenceRecord(v, ["code", "error"]) && v.code === 404 &&
      evidenceRecord(v.error, ["code"]) && v.error.code === "order_evidence_not_found") return null;
  if (status !== 200 || !evidenceRecord(v, ["code", "data"]) || v.code !== 200 ||
      !evidenceRecord(v.data, ["project_id", "external_order_id", "trade_id", "payment_state", "delivery_state"]) ||
      v.data.project_id !== project || v.data.external_order_id !== reference ||
      typeof v.data.trade_id !== "string" || !/^[A-Za-z0-9]{18}$/.test(v.data.trade_id)) throw new Error("order_evidence_unavailable");
  const payment = v.data.payment_state;
  const delivery = v.data.delivery_state;
  const got = { projectID: project, reference, tradeID: v.data.trade_id };
  if ((payment === "waiting" || payment === "expired" || payment === "cancelled") && delivery === "not_started") {
    return Object.freeze({ ...got, payment, delivery });
  }
  if (payment === "paid" && (delivery === "pending" || delivery === "retry" || delivery === "acknowledged" ||
      delivery === "stopped" || delivery === "unavailable")) return Object.freeze({ ...got, payment, delivery });
  throw new Error("order_evidence_unavailable");
}


export type OwnerWallet = Readonly<{ address: string; label: string; network: "bsc"; state: "active" | "retired" }>;
export type OwnerWalletPage = Readonly<{ items: readonly OwnerWallet[]; nextCursor?: string }>;

const validWalletCursor = (after: string) => /^0x[0-9a-f]{40}$/.test(after) && after !== "0x" + "0".repeat(40);
function readWalletPage(wire: string, status: number, project: string, after: string): OwnerWalletPage {
  const v = readExactScopedJSON(wire, 16384);
  const unavailable = () => new Error("wallet_inventory_unavailable");
  if (status !== 200 || !evidenceRecord(v, ["code", "data"]) || v.code !== 200) throw unavailable();
  const data = v.data;
  if (!(evidenceRecord(data, ["project_id", "items"]) || evidenceRecord(data, ["project_id", "items", "next_cursor"])) ||
      data.project_id !== project || !Array.isArray(data.items) || data.items.length > 50) throw unavailable();
  let previous = after;
  const rows = data.items.map((item): OwnerWallet => {
    if (!evidenceRecord(item, ["address", "label", "network", "state"]) ||
        typeof item.address !== "string" || !/^0x[0-9a-fA-F]{40}$/.test(item.address) ||
        !validWalletCursor(item.address.toLowerCase()) || item.address.toLowerCase() <= previous ||
        typeof item.label !== "string" || !item.label || item.label.trim() !== item.label ||
        new TextEncoder().encode(item.label).length > 32 || /[\p{Cc}\p{Cf}\p{Cs}\p{Zl}\p{Zp}]/u.test(item.label) ||
        item.network !== "bsc" || (item.state !== "active" && item.state !== "retired")) throw unavailable();
    previous = item.address.toLowerCase();
    return Object.freeze({ address: item.address, label: item.label, network: "bsc", state: item.state });
  });
  const next = data.next_cursor;
  if (Object.hasOwn(data, "next_cursor") && (rows.length !== 50 || typeof next !== "string" ||
      !validWalletCursor(next) || next !== previous)) throw unavailable();
  return Object.freeze(typeof next === "string" ? { items: Object.freeze(rows), nextCursor: next } :
    { items: Object.freeze(rows) });
}

type Pending = { kind: "info" | "login" | "logout"; controller: AbortController };

/** Render state deliberately never contains a session credential or a CSRF token. */
export class OwnerCookieSession {
  #active?: OwnerSession;
  #pending?: Pending;
  #read?: AbortController;
  #expiry?: ReturnType<typeof setTimeout>;
  #view: OwnerView = { kind: "checking" };

  private readonly transport: OwnerSessionTransport;
  private readonly changed: (view: OwnerView) => void;
  private readonly admitted: () => boolean;
  private readonly clock: () => number;

  constructor(
    transport: OwnerSessionTransport,
    changed: (view: OwnerView) => void,
    admitted: () => boolean,
    clock: () => number = Date.now
  ) {
    this.transport = transport;
    this.changed = changed;
    this.admitted = admitted;
    this.clock = clock;
  }

  private show(view: OwnerView): void {
    this.#view = view;
    this.changed(view);
  }

  private showDirectory(directory: DirectoryView): void {
    this.show({
      kind: "authenticated", directory,
      ...(this.#active?.paymentCapability ? { canCreatePayment: true } as const : {}),
      ...(this.#active?.projectSetupCapability ? { canSetupProjects: true } as const : {})
    });
  }

  private clear(): void {
    this.#read?.abort();
    this.#read = undefined;
    this.#pending?.controller.abort();
    this.#pending = undefined;
    this.#active = undefined;
    clearTimeout(this.#expiry);
  }

  pause(outside = false): void {
    this.clear();
    this.show({ kind: outside ? "outside" : "checking" });
  }

  private finish(op: Pending): boolean {
    if (this.#pending !== op || op.controller.signal.aborted) return false;
    if (!this.admitted()) {
      this.pause(true);
      return false;
    }
    this.#pending = undefined;
    return true;
  }

  private accept(op: Pending, state: OwnerSession | null): void {
    if (!this.finish(op)) return;
    if (state === null) { this.show({ kind: "anonymous" }); return; }
    if (this.clock() >= state.expiresAt) { this.show({ kind: "anonymous", problem: "expired" }); return; }
    this.#active = state;
    this.showDirectory({ kind: "loading" });
    const check = () => {
      if (this.#active !== state) return;
      const remaining = state.expiresAt - this.clock();
      if (remaining <= 0) {
        this.clear();
        this.show({ kind: "anonymous", problem: "expired" });
      } else {
        this.#expiry = setTimeout(check, Math.min(remaining, 2_147_483_647));
      }
    };
    check();
    void this.readProjects(state);
  }

  private async readProjects(session: OwnerSession): Promise<void> {
    if (!this.admitted() || this.#active !== session || this.#read) return;
    const read = new AbortController();
    this.#read = read;
    this.showDirectory({ kind: "loading" });
    const owns = () => this.#read === read && !read.signal.aborted && this.#active === session && this.admitted();
    try {
      const items = await this.transport.projects(session, read.signal);
      if (!owns()) return;
      if (this.clock() >= session.expiresAt) throw new OwnerFailure("expired");
      this.showDirectory({ kind: "ready", items, selected: null });
    } catch (error) {
      if (!owns()) return;
      if (error instanceof OwnerFailure && error.kind === "expired") {
        this.clear();
        // No transparent re-probe after a stale cookie/proof pair.
        this.show({ kind: "blocked" });
      } else this.showDirectory({ kind: "unavailable" });
    } finally {
      if (this.#read === read) this.#read = undefined;
    }
  }

  retryProjects(): void {
    if (this.#active && this.#view.kind === "authenticated" && this.#view.directory.kind === "unavailable") {
      void this.readProjects(this.#active);
    }
  }

  selectProject(id: string): void {
    if (!this.admitted() || !this.#active || this.#view.kind !== "authenticated" ||
        this.#view.directory.kind !== "ready" || !this.#view.directory.items.some(item => item.id === id)) return;
    if (this.clock() >= this.#active.expiresAt) {
      this.clear();
      this.show({ kind: "anonymous", problem: "expired" });
      return;
    }
    if (this.#view.directory.selected !== id) this.showDirectory({ ...this.#view.directory, selected: id });
  }

  /** Setup may be offered with no payment capability; its original CSRF stays here. */
  projectSetupLease(fetcher: typeof fetch = fetch): OwnerProjectSetupLease | undefined {
    const auth = this.#active, view = this.#view;
    const capability = auth?.projectSetupCapability;
    if (!auth || !capability || !this.admitted() || this.#pending || this.clock() >= auth.expiresAt ||
        view.kind !== "authenticated" || view.directory.kind !== "ready") return;
    const directory = view.directory;
    const selected = directory.items.find(item => item.id === directory.selected && item.state === "active");
    const current = () => this.admitted() && this.#active === auth && !this.#pending && this.clock() < auth.expiresAt &&
      this.#view.kind === "authenticated" && this.#view.directory === directory;
    const confirm = async (signal: AbortSignal) => {
      if (!current() || signal.aborted) return false;
      const observed = await this.transport.info(signal);
      return current() && !signal.aborted && observed?.csrf === auth.csrf &&
        observed.expiresAt === auth.expiresAt && observed.projectSetupCapability?.ownerOrigin === capability.ownerOrigin;
    };
    const scope = { current, confirm, origin: capability.ownerOrigin, csrf: auth.csrf };
    const operations = projectSetupLease({ ...scope, projectID: selected?.id ?? null }, fetcher);
    const supportReader = selected ? checkoutSupportStatusReader({ ...scope, projectID: selected.id }, fetcher) : undefined;
    let confirmed: { item: GatewayProject; items: readonly OwnerProject[] } | undefined;
    let creating = false;
    return Object.freeze({
      ...operations,
      ...(selected && supportReader ? {
        checkoutSupportStatus: supportReader, checkoutSupportInbox: checkoutSupportInbox({ ...scope, projectID: selected.id }, fetcher),
      } : {}),
      create: async (name: string, signal: AbortSignal) => {
        if (creating || confirmed) throw new ProjectAPIError("uncertain");
        creating = true;
        let item: GatewayProject;
        try {
          item = await operations.create(name, signal);
        } catch (error) {
          if (error instanceof ProjectAPIError && (error.kind === "invalid" || error.kind === "conflict")) creating = false;
          throw error;
        }
        // A 201 is a receipt. Only the original authenticated scoped directory
        // may make the new selection visible. A read error never retries POST.
        let items: readonly OwnerProject[];
        try {
          if (!current() || signal.aborted) throw new ProjectAPIError("uncertain");
          items = await this.transport.projects(auth, signal);
        } catch {
          throw new ProjectAPIError("uncertain");
        }
        if (!current() || signal.aborted ||
            !items.some(row => row.id === item.id && row.name === item.name && row.state === "active")) {
          throw new ProjectAPIError("uncertain");
        }
        confirmed = { item, items };
        return item;
      },
      selectCreated: (item: GatewayProject) => {
        if (!current() || !confirmed || confirmed.item !== item) return;
        const items = confirmed.items;
        confirmed = undefined;
        this.showDirectory({ kind: "ready", items, selected: item.id });
      }
    });
  }

  paymentLease(): OwnerPaymentLease | undefined {
    const auth = this.#active;
    const capability = auth?.paymentCapability;
    const view = this.#view;
    if (!auth || !capability || !this.admitted() || this.#pending || this.clock() >= auth.expiresAt ||
        view.kind !== "authenticated" || view.directory.kind !== "ready") return;
    const directory = view.directory;
    const project = directory.selected;
    if (!project || !directory.items.some(item => item.id === project)) return;
    const origin = capability.checkoutOrigin;
    const current = () => this.admitted() && this.#active === auth && this.clock() < auth.expiresAt &&
      this.#view.kind === "authenticated" && this.#view.directory === directory;
    const thisTransport = this.transport;
    return Object.freeze({
      current,
      async confirm(signal: AbortSignal) {
        if (!current() || signal.aborted) return false;
        const same = await thisTransport.info(signal);
        return current() && !signal.aborted && same?.csrf === auth.csrf && same.expiresAt === auth.expiresAt &&
          same.paymentCapability?.ownerOrigin === capability.ownerOrigin &&
          same.paymentCapability.checkoutOrigin === origin;
      },
      send(intent: Parameters<typeof postOwnerPayment>[2], signal: AbortSignal) {
        if (!current() || signal.aborted) throw new OwnerPaymentFailure("unconfirmed");
        return postOwnerPayment(project, auth, intent, origin, signal);
      }
    });
  }



  // Use the original verified login/project lease for each bodyless GET.
  // No transparent session probe or token substitution between read phases.
  private scopedProjectGET() {
    const auth = this.#active;
    const view = this.#view;
    const paymentLease = this.paymentLease();
    const ownerOrigin = auth?.paymentCapability?.ownerOrigin;
    if (!auth || !ownerOrigin || !paymentLease?.current() || view.kind !== "authenticated" ||
        view.directory.kind !== "ready" || !view.directory.selected) return;
    const project = view.directory.selected;
    return Object.freeze({
      project,
      current: paymentLease.current,
      async fetch(suffix: "/order-evidence" | "/wallets", query: string, signal: AbortSignal,
                  fetcher: typeof fetch, timeout: number) {
        const unavailable = () => new Error("owner_project_read_unavailable");
        if (!paymentLease.current() || signal.aborted) throw unavailable();
        const controller = new AbortController();
        const stop = () => controller.abort();
        signal.addEventListener("abort", stop, { once: true });
        const timer = setTimeout(stop, timeout);
        try {
          const path = "/api/admin/projects/" + project + suffix + (query ? "?" + query : "");
          const response = await fetcher(path, {
            method: "GET", mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
            headers: { "Accept": "application/json", "X-Huetix-CSRF": auth.csrf }, signal: controller.signal
          });
          if (response.redirected || response.type !== "basic" || response.url !== ownerOrigin + path ||
              response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase() !== "application/json") throw unavailable();
          const wire = await response.text();
          if (controller.signal.aborted || !paymentLease.current()) throw unavailable();
          return { wire, status: response.status };
        } finally {
          clearTimeout(timer);
          signal.removeEventListener("abort", stop);
        }
      }
    });
  }

  orderEvidenceLease(): OwnerOrderEvidenceLease | undefined {
    const original = this.scopedProjectGET();
    if (!original) return;
    return Object.freeze({
      current: original.current,
      async read(reference: string, signal: AbortSignal, fetcher: typeof fetch = fetch) {
        if (!exactPaymentIntent(reference, "0.01")) throw new Error("order_evidence_unavailable");
        const q = new URLSearchParams({ external_order_id: reference });
        const r = await original.fetch("/order-evidence", q.toString(), signal, fetcher, 24_000);
        if (signal.aborted || !original.current()) throw new Error("order_evidence_unavailable");
        return readEvidenceWire(r.wire, r.status, original.project, reference);
      }
    });
  }

  walletInventoryLease() {
    const original = this.scopedProjectGET();
    if (!original) return;
    return Object.freeze({
      current: original.current,
      async read(after: string, signal: AbortSignal, fetcher: typeof fetch = fetch): Promise<OwnerWalletPage> {
        if (after && !validWalletCursor(after)) throw new Error("wallet_inventory_unavailable");
        const r = await original.fetch("/wallets", after ? "after=" + after : "", signal, fetcher, 12_000);
        if (signal.aborted || !original.current()) throw new Error("wallet_inventory_unavailable");
        return readWalletPage(r.wire, r.status, original.project, after);
      }
    });
  }

  private fail(op: Pending, error: unknown): void {
    if (!this.finish(op)) return;
    const problem: OwnerProblem = error instanceof OwnerFailure ? error.kind : "unavailable";
    if (op.kind === "login" && problem === "invalid") this.show({ kind: "anonymous", problem });
    else if (op.kind !== "logout" && problem === "expired") this.show({ kind: "anonymous", problem });
    // An ambiguous logout is NOT reported as a successful sign-out.
    else this.show({ kind: "blocked" });
  }

  private begin(kind: Pending["kind"]): Pending {
    this.clear();
    const op = { kind, controller: new AbortController() };
    this.#pending = op;
    this.show({ kind: "checking" });
    return op;
  }

  async probe(): Promise<void> {
    if (!this.admitted()) { this.pause(true); return; }
    if (this.#pending) return;
    const op = this.begin("info");
    try { this.accept(op, await this.transport.info(op.controller.signal)); }
    catch (error) { this.fail(op, error); }
  }

  async login(username: string, password: string): Promise<void> {
    if (!this.admitted() || this.#pending || this.#view.kind !== "anonymous" || !username || !password) return;
    const op = this.begin("login");
    try { this.accept(op, await this.transport.login(username, password, op.controller.signal)); }
    catch (error) { this.fail(op, error); }
  }

  async logout(): Promise<void> {
    const ownerOfIntent = this.#active;
    if (!this.admitted() || this.#pending || this.#view.kind !== "authenticated" || !ownerOfIntent) return;
    // Capture the owner at click, clear render state, and never refresh/retry the
    // CSRF token for this intent even if another tab now has another session.
    const op = this.begin("logout");
    try {
      await this.transport.logout(ownerOfIntent, op.controller.signal);
      this.accept(op, null);
    } catch (error) { this.fail(op, error); }
  }
}
