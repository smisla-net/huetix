import { SupportError, type Conversation, type Inbox, type Transcript } from "./owner-cookie/checkout-support-inbox.ts";

type SupportReadSource = Pick<Inbox, "projectID" | "current" | "list" | "read" | "readReceipts" | "inspectLifecycle">;
type Page = Awaited<ReturnType<Inbox["list"]>>;

/** Owner-only carrier. The source must come from the current
 * OwnerCookieSession.projectSetupLease().checkoutSupportInbox. The stock
 * lease owns route, CSRF, transport, scope checks and wire decoding. */
export function createOwnerSupportRead(
  projectID: string, source: SupportReadSource, pane: () => boolean = source.current, clock: () => number = Date.now, lifecycleV3 = false,
) {
  if (!/^prj_[a-f0-9]{32}$/.test(projectID) || source.projectID !== projectID || !source.current()) return;
  const life = new AbortController();
  const pages = new WeakMap<Page, boolean>(), tickets = new WeakSet<Conversation>();
  let thread: AbortController | undefined;
  const current = () => !life.signal.aborted && pane() && source.projectID === projectID && source.current();
  const refused = () => new SupportError("refused");
  function clear() {
    thread?.abort();
    thread = undefined;
  }
  return Object.freeze({
    projectID, current, clear,
    dispose() {
      life.abort();
      clear();
    },
    async list(signal: AbortSignal, previous?: Page, projectInbox = false): Promise<Page> {
      const scoped = AbortSignal.any([life.signal, signal]);
      const projection = projectInbox && lifecycleV3;
      if (!current() || scoped.aborted || (previous && pages.get(previous) !== projection)) throw refused();
      const page = projection ? await source.list(scoped, previous, true) : await source.list(scoped, previous);
      if (!current() || scoped.aborted) throw refused();
      pages.set(page, projection);
      for (const ticket of page.items) tickets.add(ticket);
      return page;
    },
    select(ticket: Conversation) {
      if (!current() || !tickets.has(ticket)) return;
      clear();
      const selected = new AbortController();
      thread = selected;
      const expiry = Date.parse(ticket.expires_at);
      const live = () => {
        if (!(clock() < expiry)) selected.abort(); // A local clock may only withdraw access.
        return thread === selected && !selected.signal.aborted && current();
      };
      let lastRows: Transcript | undefined;
      let projection: AbortController | undefined;
      const acknowledged = new Map<number, string>();
      let reading = false;
      return Object.freeze({
        ticket, current: live,
        async transcript(signal: AbortSignal) {
          const scoped = AbortSignal.any([life.signal, selected.signal, signal]);
          if (!live() || scoped.aborted) throw refused();
          if (reading) throw new SupportError("unavailable");
          projection?.abort();
          lastRows = undefined;
          reading = true;
          try {
            const rows = await source.read(ticket, scoped);
            if (!live() || scoped.aborted) throw refused();
            lastRows = rows;
            return rows;
          } finally {
            reading = false;
          }
        },
        // V3-only fresh observation of exactly the visible transcript;
        // transport exposes one scoped close intent from that snapshot.
        // Changing project, selection or transcript withdraws it.
        async inspectLifecycle(rows: Transcript, signal: AbortSignal) {
          if (!lifecycleV3 || !live() || signal.aborted || rows !== lastRows) throw refused();
          const scoped = AbortSignal.any([life.signal, selected.signal, signal]);
          const valid = () => !scoped.aborted && live() && rows === lastRows;
          const observed = await source.inspectLifecycle(ticket, rows, valid, scoped);
          if (!valid() || !observed.current()) throw refused();
          return Object.freeze({
            current: observed.current, closed: observed.closed, status: observed.status,
            canClose: () => valid() && observed.canClose(),
            close(caller: AbortSignal) {
              if (!valid() || caller.aborted) throw refused();
              return observed.close(AbortSignal.any([scoped, caller]));
            },
          });
        },
        // No receipt query on open, pagination or reply. A failed optional
        // read is not an empty set and must not remove ordinary text support.
        async receipts(rows: Transcript, signal: AbortSignal) {
          if (!live() || signal.aborted || !lastRows || rows !== lastRows) throw refused();
          projection?.abort();
          projection = new AbortController();
          const scoped = AbortSignal.any([life.signal, selected.signal, projection.signal, signal]);
          const valid = () => !scoped.aborted && live() && rows === lastRows;
          const readAt = await source.readReceipts(ticket, rows, scoped);
          if (!valid()) throw refused();
          for (const [seq, stamp] of acknowledged) {
            if (seq > rows.length || readAt(rows[seq - 1]) !== stamp) throw new SupportError("unavailable");
          }
          for (const row of rows) {
            const stamp = readAt(row);
            if (stamp) acknowledged.set(row.seq, stamp);
          }
          const outgoing = new Set(rows.filter(row => row.author === "support"));
          return Object.freeze({
            current: valid,
            // A single tick means accepted by the support server, not "unread".
            // Never project own messages from another transcript or selection.
            delivery(row: Transcript[number]) {
              if (!valid() || !outgoing.has(row)) return;
              return readAt(row) ? "read" as const : "sent" as const;
            },
          });
        },
      });
    },
  });
}

type Reader = NonNullable<ReturnType<typeof createOwnerSupportRead>>;
type Thread = NonNullable<ReturnType<Reader["select"]>>;
export type SupportReceipts = Awaited<ReturnType<Thread["receipts"]>>;
