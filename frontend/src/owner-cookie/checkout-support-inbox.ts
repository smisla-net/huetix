import { hasOwnerNoStore } from "../owner-no-store.ts";
import type { StatusScope } from "./checkout-support-status.ts";

export type InboxLifecycle = Readonly<{ closed: boolean; revision: number; last_seq: number; waiting: boolean }>;
export type Conversation = Readonly<{ trade_id: string; ticket_id: string; opened_at: string; expires_at: string; lifecycle?: InboxLifecycle }>;
type Page = Readonly<{ items: readonly Conversation[]; before?: string }>;
type Message = Readonly<{ seq: number; author: "buyer" | "support"; text: string; at: string }>;
export type Transcript = readonly Message[];
export type Inbox = ReturnType<typeof checkoutSupportInbox>;
export type PendingReply = ReturnType<Inbox["prepare"]>;

export class SupportError extends Error {
  constructor(kind: "refused" | "unavailable" | "invalid" | "full" | "conflict" | "uncertain") {
    super(kind);
  }
}

function requireWire(condition: unknown): asserts condition {
  if (!condition) throw new SupportError("unavailable");
}

function fields(value: unknown, keys: string): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value) && Object.keys(value).join(",") === keys;
}

export function validReply(body: string) {
  return typeof body === "string" && body.length <= 2000 && new TextEncoder().encode(body).length <= 2000 &&
    !/[\p{Cc}\p{Cs}\u202a-\u202e\u2066-\u2069]/u.test(body.replaceAll("\n", "")) && /\P{White_Space}/u.test(body);
}

// PostgreSQL UTC timestamps have microsecond resolution. Keep those last
// digits when checking the server's sort boundary, including ties.
function micros(raw: unknown) {
  requireWire(typeof raw === "string" && /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,6})?Z$/.test(raw));
  const seconds = raw.slice(0, 19);
  const ms = Date.parse(seconds + "Z");
  requireWire(Number.isFinite(ms) && new Date(ms).toISOString().slice(0, 19) === seconds);
  const value = ms * 1000 + Number(raw.slice(20, -1).padEnd(6, "0"));
  requireWire(Number.isSafeInteger(value) && String(value).length === 16);
  return value;
}

function decodePage(data: unknown, before?: string, lifecycle = false): Page {
  if (lifecycle) {
    requireWire((fields(data, "items,read_receipts") || fields(data, "items,before,read_receipts")) && data.read_receipts === "unsupported");
  } else {
    requireWire(fields(data, "items") || fields(data, "items,before"));
  }
  requireWire(Array.isArray(data.items) && data.items.length <= 24);
  let last = before;
  const tickets = new Set<string>();
  const items = data.items.map((item: unknown) => {
    requireWire(fields(item, "trade_id,ticket_id,opened_at,expires_at" + (lifecycle ? ",lifecycle" : "")));
    const { trade_id, ticket_id, opened_at, expires_at } = item;
    requireWire(typeof trade_id === "string" && /^[A-Za-z0-9]{18}$/.test(trade_id) &&
      typeof ticket_id === "string" && /^[A-Za-z0-9_-]{21}[AQgw]$/.test(ticket_id) &&
      ticket_id !== "A".repeat(22) && !tickets.has(ticket_id) &&
      typeof opened_at === "string" && typeof expires_at === "string");
    const expiry = micros(expires_at);
    const key = [expiry, trade_id, ticket_id].join(".");
    requireWire(expiry - micros(opened_at) === 7 * 86400 * 1e6 && (!last || key < last));
    last = key;
    tickets.add(ticket_id);
    if (!lifecycle) return Object.freeze({ trade_id, ticket_id, opened_at, expires_at });
    const value = item.lifecycle;
    requireWire(fields(value, "closed,revision,last_seq,waiting"));
    const { closed, revision, last_seq, waiting } = value;
    requireWire(typeof closed === "boolean" && typeof waiting === "boolean" &&
      typeof revision === "number" && Number.isInteger(revision) && revision >= 0 && revision <= 2147483646 &&
      typeof last_seq === "number" && Number.isInteger(last_seq) && last_seq >= 0 && last_seq <= 64 &&
      closed === (revision % 2 === 1) && (!closed || !waiting && last_seq < 64) &&
      (last_seq !== 0 || revision === 0 && !waiting));
    const status = Object.freeze({ closed, revision, last_seq, waiting });
    return Object.freeze({ trade_id, ticket_id, opened_at, expires_at, lifecycle: status });
  });
  requireWire(data.before === undefined || (items.length === 24 && data.before === last));
  return Object.freeze({ items: Object.freeze(items), ...(data.before ? { before: last } : {}) });
}

async function jsonBody(response: Response, signal: AbortSignal, limit = 320 * 1024) {
  requireWire(response.body && response.headers.get("content-type") === "application/json");
  const reader = response.body.getReader();
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
  let length = 0, text = "";
  try {
    while (true) {
      signal.throwIfAborted();
      const part = await reader.read();
      if (part.done) break;
      length += part.value.length;
      requireWire(length <= limit); // 24 × 2000 bytes with JSON HTML escapes
      text += decoder.decode(part.value, { stream: true });
    }
    text += decoder.decode();
    const value: unknown = JSON.parse(text);
    const compact = JSON.stringify(value).replace(/[<>&\u2028\u2029]/g,
      c => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0"));
    requireWire(text === compact + "\n");
    return value;
  } finally {
    void reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
}

export function checkoutSupportInbox(scope: StatusScope, fetcher: typeof fetch) {
  const pages = new WeakMap<Page, boolean>(), tickets = new WeakSet<Conversation>(), opened = new WeakSet<Conversation>();
  const transcripts = new WeakMap<Transcript, Conversation>();
  const closeAttempts = new WeakSet<Transcript>();
  const prefix = "X-Huetix-Checkout-Support-";
  const ensure = (ok: boolean) => { if (!ok) throw new SupportError("refused"); };

  async function request(path: string, headers: Record<string, string>, signal: AbortSignal, body?: string, selected: () => boolean = () => true) {
    const stop = new AbortController();
    const abort = () => stop.abort();
    const timeout = setTimeout(abort, 12000);
    const live = () => !signal.aborted && !stop.signal.aborted && scope.current() && selected();
    signal.addEventListener("abort", abort, { once: true });
    const confirm = async () => {
      try { return await scope.confirm(stop.signal); }
      catch { return false; }
    };
    let dispatched = false;
    try {
      ensure(live() && /^prj_[a-f0-9]{32}$/.test(scope.projectID) && /^[a-f0-9]{64}$/.test(scope.csrf));
      ensure(await confirm() && live());
      const url = "/api/admin/projects/" + scope.projectID + "/checkout-support/" + path;
      // Only the read-only, optional owner projection is a GET. Never send
      // a visibility set, guest proof, pagination, or a body to this route.
      const receipt = path.endsWith("/read");
      ensure(!receipt || body === undefined);
      dispatched = true;
      const response = await fetcher(url, {
        method: receipt ? "GET" : "POST", mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
        signal: stop.signal, headers: { Accept: "application/json", "X-Huetix-CSRF": scope.csrf, ...headers,
          ...(body ? { "Content-Type": "application/json" } : {}) }, body,
      });
      ensure(live() && response.type === "basic" && !response.redirected && response.url === scope.origin + url &&
        hasOwnerNoStore(response.headers.get("cache-control")));
      if (response.status === 403 || response.status === 404) throw new SupportError("refused");
      const readJSON = body ? [400, 409, 429].includes(response.status) : response.status === 200;
      const data = readJSON ? await jsonBody(response, stop.signal, receipt ? 4096 : path.endsWith("/lifecycle-v1") ? 512 : undefined) : undefined;
      if (data === undefined) void response.body?.cancel().catch(() => undefined);
      ensure(live() && await confirm() && live());
      if (body) {
        if (response.status === 204) return;
        if (fields(data, "code")) {
          if (response.status === 429 && data.code === "support_capacity") throw new SupportError("full");
          if (response.status === 409 && data.code === "support_message_conflict") throw new SupportError("conflict");
          if (response.status === 400 && data.code === "invalid_support_message") throw new SupportError("invalid");
        }
        throw new SupportError("uncertain");
      }
      requireWire(response.status === 200);
      return data;
    } catch (e) {
      if (e instanceof SupportError && !(body && dispatched && e.message === "unavailable")) throw e;
      throw new SupportError(!scope.current() || signal.aborted ? "refused" : body && dispatched ? "uncertain" : "unavailable");
    } finally {
      clearTimeout(timeout);
      signal.removeEventListener("abort", abort);
    }
  }

  return Object.freeze({
    projectID: scope.projectID,
    current: scope.current,
    async list(signal: AbortSignal, previous?: Page, lifecycle = false) {
      ensure(!previous || (pages.get(previous) === lifecycle && !!previous.before));
      const before = previous?.before;
      const headers: Record<string, string> = before ? { [prefix + "Before"]: before } : {};
      if (lifecycle) headers[prefix + "Inbox-Projection"] = "lifecycle-v3";
      const page = decodePage(await request("inbox", headers, signal), before, lifecycle);
      pages.set(page, lifecycle);
      for (const item of page.items) tickets.add(item);
      return page;
    },
    async read(ticket: Conversation, signal: AbortSignal): Promise<Transcript> {
      ensure(tickets.has(ticket));
      const all: Message[] = [];
      while (all.length < 64) {
        const data = await request(ticket.trade_id + "/transcript", {
          [prefix + "Ticket"]: ticket.ticket_id, [prefix + "After"]: String(all.length),
        }, signal);
        requireWire(fields(data, "messages") && Array.isArray(data.messages) && data.messages.length <= 24);
        for (const item of data.messages as unknown[]) {
          requireWire(fields(item, "seq,author,text,at"));
          const { seq, author, text, at } = item;
          requireWire(seq === all.length + 1 && seq <= 64 && (author === "buyer" || author === "support") &&
            typeof text === "string" && validReply(text) && typeof at === "string" &&
            micros(at) >= micros(ticket.opened_at) && micros(at) < micros(ticket.expires_at));
          all.push(Object.freeze({ seq, author, text, at }));
        }
        if (data.messages.length < 24) break;
      }
      opened.add(ticket);
      const rows = Object.freeze(all);
      transcripts.set(rows, ticket);
      return rows;
    },
    async readReceipts(ticket: Conversation, rows: Transcript, signal: AbortSignal) {
      ensure(tickets.has(ticket) && transcripts.get(rows) === ticket);
      const data = await request(ticket.trade_id + "/read", { [prefix + "Ticket"]: ticket.ticket_id }, signal);
      requireWire(fields(data, "receipts") && Array.isArray(data.receipts) && data.receipts.length <= rows.length);
      const values = new Map<Message, string>();
      let last = 0;
      for (const item of data.receipts as unknown[]) {
        requireWire(fields(item, "seq,read_at"));
        const { seq, read_at } = item;
        // A newer message can arrive after the transcript. Refresh explicitly
        // rather than attaching its receipt to an older page or another ticket.
        requireWire(typeof seq === "number" && Number.isInteger(seq) && seq > last && seq <= rows.length &&
          typeof read_at === "string" && micros(read_at) >= micros(rows[seq - 1].at) &&
          micros(read_at) < micros(ticket.expires_at));
        values.set(rows[seq - 1], read_at);
        last = seq;
      }
      return (row: Message) => scope.current() && !signal.aborted ? values.get(row) : undefined;
    },
    async inspectLifecycle(ticket: Conversation, rows: Transcript, selected: () => boolean, signal: AbortSignal) {
      const current = () => scope.current() && selected() && transcripts.get(rows) === ticket;
      ensure(current() && !signal.aborted);
      const data = await request(ticket.trade_id + "/lifecycle-v1", {
        [prefix + "Ticket"]: ticket.ticket_id, [prefix + "Action"]: "inspect",
      }, signal, undefined, current);
      requireWire(fields(data, "closed,revision,last_seq,waiting"));
      const { closed, revision, last_seq, waiting } = data;
      requireWire(typeof closed === "boolean" && typeof waiting === "boolean" &&
        typeof revision === "number" && Number.isSafeInteger(revision) && revision >= 0 && revision <= 2147483646 &&
        last_seq === rows.length && closed === (revision % 2 === 1) &&
        (rows.length !== 0 || revision === 0 && !waiting) &&
        (!closed || !waiting && rows.length < 64));
      ensure(current() && !signal.aborted);
      const live = () => current() && !signal.aborted;
      // Only the exact observed open state can prepare one close. Even a
      // timeout or malformed acknowledgement consumes the local attempt.
      // Recovery is a fresh transcript + inspect, not resend.
      const canClose = () => live() && !closed && last_seq > 0 && last_seq < 64 &&
        revision < 2147483646 && !closeAttempts.has(rows);
      return Object.freeze({
        current: live, closed, canClose, status: Object.freeze({ closed, revision, last_seq, waiting }),
        async close(caller: AbortSignal) {
          ensure(canClose() && !caller.aborted);
          closeAttempts.add(rows);
          try {
            const reply = await request(ticket.trade_id + "/lifecycle-v1", {
              [prefix + "Ticket"]: ticket.ticket_id, [prefix + "Action"]: "close",
              [prefix + "Revision"]: String(revision), [prefix + "Last-Seq"]: String(last_seq),
            }, caller, undefined, live);
            requireWire(fields(reply, "closed,revision,last_seq,waiting") &&
              reply.closed === true && reply.revision === revision + 1 &&
              reply.last_seq === last_seq && reply.waiting === false);
            ensure(live() && !caller.aborted);
            return Object.freeze({
              current: () => live() && !caller.aborted,
              status: Object.freeze({ closed: true, revision: revision + 1, last_seq, waiting: false }),
            });
          } catch {
            throw new SupportError("uncertain");
          }
        },
      });
    },
    prepare(ticket: Conversation, text: string) {
      ensure(scope.current() && opened.has(ticket));
      if (!validReply(text)) throw new SupportError("invalid");
      const bytes = crypto.getRandomValues(new Uint8Array(16));
      const request_key = btoa(String.fromCharCode(...bytes)).replaceAll("+", "-").replaceAll("/", "_").slice(0, 22);
      const body = JSON.stringify({ request_key, text });
      // Explicit retries reuse this exact ticket, key and body. No persistent drafts.
      return (signal: AbortSignal) => request(ticket.trade_id + "/reply", { [prefix + "Ticket"]: ticket.ticket_id }, signal, body);
    },
  });
}
