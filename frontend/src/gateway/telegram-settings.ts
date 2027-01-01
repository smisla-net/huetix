import { hasOwnerNoStore } from "../owner-no-store.ts";
import { readGatewayWire } from "./orders.ts";

export type TelegramBotMode = "global" | "project";
export type TelegramLocale = "en" | "ru" | "zh-CN";
export type TelegramDestination = {
  id: string; chat_id: string; topic_id: string; locale: TelegramLocale;
  invoice_created: boolean; payment_confirmed: boolean; support_message?: boolean;
};
export type TelegramOperatorRead =
  | Readonly<{ settings: TelegramSettingsView; readiness: "ready"; verificationAvailable: boolean; supportAvailable?: true }>
  | Readonly<{ settings: null; readiness: "disabled" | "unavailable"; verificationAvailable: false }>;
export type TelegramSettingsView = Readonly<{
  revision: number; bot_mode: TelegramBotMode; bot_configured: boolean;
  destinations: ReadonlyArray<Readonly<TelegramDestination & { active: boolean }>>;
}>;
export type TelegramSettingsLease = Readonly<{
  current(): boolean;
  confirm(signal: AbortSignal): Promise<boolean>;
  request(body: string | undefined, signal: AbortSignal): Promise<Response>;
  verification?(action: "test" | "confirm", body: string, signal: AbortSignal): Promise<Response>;
}>;

export const maxTelegramRoutes = 16;
const destinationFields = ["id", "chat_id", "topic_id", "locale", "invoice_created", "payment_confirmed"] as const;
const exact = (value: unknown, keys: readonly string[]): value is Record<string, unknown> =>
  value !== null && typeof value === "object" && !Array.isArray(value) &&
  Object.keys(value).length === keys.length && keys.every(k => Object.hasOwn(value, k));
const botMode = (v: unknown): v is TelegramBotMode => v === "global" || v === "project";
const revision = (v: unknown): v is number => typeof v === "number" && Number.isSafeInteger(v) && v >= 0;
const locale = (v: unknown): v is TelegramLocale => v === "en" || v === "ru" || v === "zh-CN";
const boundedDecimal = (v: unknown, re: RegExp, max: bigint) => {
  if (typeof v !== "string" || re.exec(v)?.[0] !== v) return false;
  const n = BigInt(v);
  return n >= -max && n <= max;
};
// Match the stock Go credential grammar; keep the exact write-only value.
export const telegramProjectBotTokenPattern = "[1-9][0-9]{0,15}:[A-Za-z0-9_\\-]{20,128}";
export const maxTelegramProjectBotTokenLength = 16 + 1 + 128;
const tokenPattern = new RegExp("^(?:" + telegramProjectBotTokenPattern + ")$", "u");
export function validTelegramProjectBotToken(value: string): boolean {
  if (!value || tokenPattern.exec(value)?.[0] !== value) return false;
  return BigInt(value.slice(0, value.indexOf(":"))) < (1n << 52n);
}
export function needsTelegramProjectBotToken(
  mode: TelegramBotMode, current?: Pick<TelegramSettingsView, "bot_mode" | "bot_configured">,
): boolean {
  return mode === "project" && !(current?.bot_mode === "project" && current.bot_configured);
}

function decodeDestination(value: unknown, reading: boolean): TelegramDestination | undefined {
  const fields = reading ? [...destinationFields, "active"] : destinationFields;
  if (!exact(value, fields) && !exact(value, [...fields, "support_message"])) return;
  const { id, chat_id, topic_id, locale: lang, invoice_created, payment_confirmed, support_message } = value;
  if (typeof id !== "string" || /^[a-z][a-z0-9_-]{0,47}$/.exec(id)?.[0] !== id ||
      typeof chat_id !== "string" || !boundedDecimal(chat_id, /^-?[1-9][0-9]{0,15}$/, (1n << 52n) - 1n) ||
      typeof topic_id !== "string" || (topic_id !== "" && !boundedDecimal(topic_id, /^[1-9][0-9]{0,9}$/, 2147483647n)) ||
      !locale(lang) || typeof invoice_created !== "boolean" || typeof payment_confirmed !== "boolean" ||
      (Object.hasOwn(value, "support_message") && typeof support_message !== "boolean") ||
      (reading && typeof value.active !== "boolean")) return;
  return { id, chat_id, topic_id, locale: lang, invoice_created, payment_confirmed,
    ...(support_message === true ? { support_message: true } : {}) };
}

function decodeRoutes(value: unknown, reading: boolean): TelegramDestination[] | undefined {
  if (!Array.isArray(value) || value.length > maxTelegramRoutes) return;
  const ids = new Set<string>(), targets = new Set<string>(), routes: TelegramDestination[] = [];
  for (const candidate of value) {
    const dest = decodeDestination(candidate, reading);
    if (!dest || ids.has(dest.id) || targets.has(dest.chat_id + "/" + dest.topic_id)) return;
    ids.add(dest.id);
    targets.add(dest.chat_id + "/" + dest.topic_id);
    routes.push(dest);
  }
  return routes;
}

function decodeSettings(data: unknown): TelegramSettingsView | undefined {
  if (!exact(data, ["revision", "bot_mode", "bot_configured", "destinations"]) ||
      !revision(data.revision) || !botMode(data.bot_mode) || typeof data.bot_configured !== "boolean") return;
  const destinations = decodeRoutes(data.destinations, true);
  if (!destinations || !Array.isArray(data.destinations)) return;
  const wire = data.destinations;
  return Object.freeze({ revision: data.revision, bot_mode: data.bot_mode, bot_configured: data.bot_configured,
    destinations: Object.freeze(destinations.map((d, i) => Object.freeze({ ...d, active: wire[i].active as boolean }))) });
}

export class TelegramSettingsFailure extends Error {
  readonly kind: "stale" | "conflict" | "invalid" | "unavailable" | "uncertain" | "throttled" | "unverified";
  constructor(kind: TelegramSettingsFailure["kind"]) { super(`telegram_settings_${kind}`); this.kind = kind; }
}

export function editableTelegramRoute(route: TelegramSettingsView["destinations"][number]): TelegramDestination {
  const { active: _, ...dest } = route;
  return dest;
}

export type TelegramUpdate = { expected_revision: number; bot_mode: TelegramBotMode; destinations: TelegramDestination[] };
function encodeUpdate(input: TelegramUpdate, enteredToken: string): string {
  const destinations = decodeRoutes(input.destinations, false);
  if (!revision(input.expected_revision) || input.expected_revision === Number.MAX_SAFE_INTEGER ||
      !botMode(input.bot_mode) || !destinations || (enteredToken !== "" &&
      (input.bot_mode !== "project" || !validTelegramProjectBotToken(enteredToken)))) {
    throw new TelegramSettingsFailure("invalid");
  }
  return JSON.stringify({ expected_revision: input.expected_revision, bot_mode: input.bot_mode, destinations,
    ...(enteredToken === "" ? {} : { bot_token: enteredToken }) });
}
export function sameTelegramRoute(a: TelegramDestination, b: TelegramDestination): boolean {
  return destinationFields.every(k => a[k] === b[k]) && (a.support_message ?? false) === (b.support_message ?? false);
}

export type TelegramTestAccepted = Readonly<{
  state: "accepted";
  confirm(code: string, signal: AbortSignal): Promise<TelegramSettingsView>;
}>;
export type TelegramTestOutcome = TelegramTestAccepted | Readonly<{ state: "unknown" | "rejected" }>;
const absent = Symbol("telegram_settings_absent");
const proofPattern = /^[0-9a-f]{32}$/;
const validProof = (v: unknown): v is string => typeof v === "string" && proofPattern.exec(v)?.[0] === v;

export function createTelegramSettings(lease: TelegramSettingsLease) {
  async function exchange(body: string | undefined, signal: AbortSignal, action?: "test" | "confirm",
                          observeRead?: (response: Response) => void): Promise<unknown> {
    const writing = body !== undefined, live = () => lease.current() && !signal.aborted;
    if (!live()) throw new TelegramSettingsFailure("stale");
    try {
      if (action && (!lease.verification || body === undefined)) throw new TelegramSettingsFailure("unavailable");
      const response = action ? await lease.verification!(action, body!, signal) : await lease.request(body, signal);
      if (!live() || ((!writing || action) && response.status === 404)) {
        void response.body?.cancel().catch(() => undefined);
        if (live() && await lease.confirm(signal) && live()) {
          if (action) throw new TelegramSettingsFailure("unavailable");
          observeRead?.(response);
          return absent;
        }
        throw new TelegramSettingsFailure("stale");
      }
      const value = await readGatewayWire(response, signal, 8192);
      if (!live() || !await lease.confirm(signal) || !live()) throw new TelegramSettingsFailure("stale");
      if (response.status === 200 && exact(value, ["code", "data"]) && value.code === 200) {
        if (!writing && !action) observeRead?.(response);
        return value.data;
      }
      if (exact(value, ["code", "error"]) && value.code === response.status && exact(value.error, ["code"])) {
        const code = value.error.code;
        if (response.status === 409 && code === "telegram_revision_conflict") throw new TelegramSettingsFailure("conflict");
        if (action && response.status === 409 && code === "telegram_test_unverified") throw new TelegramSettingsFailure("unverified");
        if (action && response.status === 429 && code === "telegram_test_throttled") throw new TelegramSettingsFailure("throttled");
        if (response.status === 400 && code === "invalid_request") throw new TelegramSettingsFailure("invalid");
        if (response.status === 403 && code === "auth.session_expired") throw new TelegramSettingsFailure("stale");
      }
      throw new TelegramSettingsFailure(writing ? "uncertain" : "unavailable");
    } catch (e) {
      if (!live()) throw new TelegramSettingsFailure("stale");
      if (e instanceof TelegramSettingsFailure) throw e;
      throw new TelegramSettingsFailure(writing ? "uncertain" : "unavailable");
    }
  }
  async function request(body: string | undefined, signal: AbortSignal): Promise<TelegramSettingsView | null> {
    const data = await exchange(body, signal);
    if (data === absent && body === undefined) return null;
    const observed = decodeSettings(data);
    if (!observed) throw new TelegramSettingsFailure(body === undefined ? "unavailable" : "uncertain");
    return observed;
  }
  return Object.freeze({
    read: (signal: AbortSignal) => request(undefined, signal),
    async readForOperator(signal: AbortSignal): Promise<TelegramOperatorRead> {
      let verificationAvailable = false, supportAvailable = false, disabled = false;
      const value = await exchange(undefined, signal, undefined, response => {
        if (response.type !== "basic" || response.redirected) return;
        if (response.status === 404) {
          disabled = hasOwnerNoStore(response.headers.get("Cache-Control")) &&
            response.headers.get("X-Huetix-Telegram-Settings-State") === "disabled";
        } else if (response.status === 200) {
          supportAvailable = response.headers.get("X-Huetix-Telegram-Support") === "available";
          verificationAvailable = typeof lease.verification === "function" &&
            response.headers.get("X-Huetix-Telegram-Verification") === "available";
        }
      });
      if (!lease.current() || signal.aborted) throw new TelegramSettingsFailure("stale");
      if (value === absent) return Object.freeze({ settings: null,
        readiness: disabled ? "disabled" : "unavailable", verificationAvailable: false } as const);
      const settings = decodeSettings(value);
      if (!settings) throw new TelegramSettingsFailure("unavailable");
      return Object.freeze({ settings, readiness: "ready", verificationAvailable,
        ...(supportAvailable ? { supportAvailable: true as const } : {}) });
    },
    async test(settings: TelegramSettingsView, destinationID: string, signal: AbortSignal): Promise<TelegramTestOutcome> {
      const expected = decodeSettings(settings);
      if (!expected?.bot_configured || expected.revision === 0 || expected.revision === Number.MAX_SAFE_INTEGER ||
          !expected.destinations.some(d => d.id === destinationID && !d.active)) throw new TelegramSettingsFailure("invalid");
      const expectedRevision = expected.revision;
      const data = await exchange(JSON.stringify({ expected_revision: expectedRevision, destination_id: destinationID }), signal, "test");
      if (!exact(data, ["challenge_id", "state"]) || !validProof(data.challenge_id))
        throw new TelegramSettingsFailure("uncertain");
      if (data.state === "unknown" || data.state === "rejected") return Object.freeze({ state: data.state });
      if (data.state !== "accepted") throw new TelegramSettingsFailure("uncertain");

      // Keep the identifier and selected destination in this bound closure.
      // One attempted confirmation consumes it, even if the response is lost.
      const challengeID = data.challenge_id;
      let consumed = false;
      return Object.freeze({ state: "accepted" as const, async confirm(code: string, nextSignal: AbortSignal) {
        if (consumed) throw new TelegramSettingsFailure("unverified");
        consumed = true;
        if (!validProof(code)) throw new TelegramSettingsFailure("invalid");
        const wire = JSON.stringify({ expected_revision: expectedRevision, destination_id: destinationID,
          challenge_id: challengeID, code });
        code = "";
        const observed = decodeSettings(await exchange(wire, nextSignal, "confirm"));
        if (!observed || observed.revision !== expectedRevision + 1 ||
            observed.bot_mode !== expected.bot_mode || observed.bot_configured !== expected.bot_configured ||
            observed.destinations.length !== expected.destinations.length ||
            !expected.destinations.every(before => observed.destinations.some(after =>
              sameTelegramRoute(before, after) && after.active === (before.id === destinationID || before.active)))) {
          throw new TelegramSettingsFailure("uncertain");
        }
        return observed;
      } });
    },
    async save(input: TelegramUpdate, enteredToken: string, signal: AbortSignal) {
      // Copy immutable expected values before awaiting the wire; do not retain
      // the token in observable state or use an ambiguous write response to retry.
      const expected = { ...input, destinations: input.destinations.map(d => ({ ...d })) };
      const tokenChanged = enteredToken !== "";
      const wire = encodeUpdate(expected, enteredToken);
      enteredToken = "";
      const observed = await request(wire, signal);
      if (!observed || observed.revision !== expected.expected_revision + 1 || observed.bot_mode !== expected.bot_mode ||
          (tokenChanged && !observed.bot_configured) || observed.destinations.length !== expected.destinations.length ||
          !expected.destinations.every(d => observed.destinations.some(o => sameTelegramRoute(o, d)))) {
        throw new TelegramSettingsFailure("uncertain");
      }
      return observed;
    }
  });
}
