import { hasOwnerNoStore } from "../owner-no-store.ts";
import { originalCurrencyScale } from "../owner-cookie/original-currency-history.ts";
import { checkoutAnalyticsRange, type AnalyticsRange } from "./checkout-analytics-report.ts";
import { readGatewayWire } from "./orders.ts";

type Column = Readonly<{ count: number; amount: string }>;
type StatusCounts = Readonly<Record<typeof statusKeys[number], number>>;
type Row = Readonly<{ currency: string; invoiced: Column; booked: Column; statuses: StatusCounts }>;
export type OriginalCurrencyReport = Readonly<{ asOf: string; rows: readonly Row[] }>;
type WindowTooLarge = Readonly<{ kind: "window-too-large" }>;
export type OriginalCurrencyReportRead = Readonly<{ kind: "ready"; report: OriginalCurrencyReport }> | WindowTooLarge;
export type OriginalCurrencyCSVRead = Readonly<{ kind: "ready"; csv: string }> | WindowTooLarge;
export type OriginalCurrencyReportLease = Readonly<{
  projectID: string;
  current(): boolean;
  confirm(signal: AbortSignal): Promise<boolean>;
  read(range: AnalyticsRange, signal: AbortSignal): Promise<OriginalCurrencyReportRead>;
  csv(range: AnalyticsRange, signal: AbortSignal): Promise<OriginalCurrencyCSVRead>;
}>;

const view = "original_currency_v3";
export const originalCurrencyCSVName = "huetix-project-original-currency-v3.csv";
const csvHeader = "view,from_utc,to_utc,as_of_utc,coverage,currency,scale,invoice_time_basis,booking_time_basis,status_time_basis,invoiced_count,invoiced_minor,invoiced_amount,booked_count,booked_minor,booked_amount,waiting,expired,cancelled,booked_verified,paid_without_verified_effect";
const maxEntries = 2048;
const statusKeys = ["waiting", "expired", "cancelled", "booked_verified", "paid_without_verified_effect"] as const;
const refusal = () => new Error("original_currency_report_unavailable");
const midnight = (day: string) => day + "T00:00:00Z";
function exact(value: unknown, keys: readonly string[]): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value) &&
    Object.keys(value).length === keys.length && keys.every(key => Object.hasOwn(value, key));
}
function count(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0 && value <= maxEntries;
}

export function originalCurrencyReportSuffix(range: AnalyticsRange): string {
  const valid = checkoutAnalyticsRange(range.from, range.to);
  if (!valid) throw refusal();
  return "/report/original-currency?" + new URLSearchParams({
    from: midnight(valid.from), to: midnight(valid.to), view
  });
}

function formatMinor(minor: string, scale: number) {
  if (!scale) return minor;
  const padded = minor.padStart(scale + 1, "0");
  return padded.slice(0, -scale) + "." + padded.slice(-scale);
}

function parseColumn(raw: unknown, scale: number): Column {
  if (!exact(raw, ["count", "minor", "amount"]) || !count(raw.count) ||
      typeof raw.minor !== "string" || /^(?:0|[1-9][0-9]{0,35})$/u.exec(raw.minor)?.[0] !== raw.minor ||
      (raw.count === 0) !== (raw.minor === "0") || raw.amount !== formatMinor(raw.minor, scale)) throw refusal();
  return Object.freeze({ count: raw.count, amount: raw.amount as string });
}

function exactTime(raw: unknown): raw is string {
  if (typeof raw !== "string" || raw.startsWith("0000") ||
      /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{0,8}[1-9])?Z$/u.exec(raw)?.[0] !== raw) return false;
  const whole = raw.slice(0, 19), date = new Date(whole + "Z");
  return Number.isFinite(date.valueOf()) && date.toISOString().slice(0, 19) === whole;
}

function decodeReport(raw: unknown, range: AnalyticsRange): OriginalCurrencyReport {
  if (!exact(raw, ["code", "data"]) || raw.code !== 200 ||
      !exact(raw.data, ["view", "from", "to", "as_of", "coverage", "invoice_time_basis", "booking_time_basis",
        "status_time_basis", "currency_totals"])) throw refusal();
  const d = raw.data;
  if (d.view !== view || d.from !== midnight(range.from) || d.to !== midnight(range.to) || !exactTime(d.as_of) ||
      d.coverage !== "saved_usd_and_manual_original_currency" || d.invoice_time_basis !== "created_at" ||
      d.booking_time_basis !== "verified_block_inclusion" || d.status_time_basis !== "current_at_snapshot" ||
      !Array.isArray(d.currency_totals) || d.currency_totals.length > 30) throw refusal();
  let prior = "", remaining = maxEntries;
  const rows = d.currency_totals.map((value: unknown): Row => {
    if (!exact(value, ["currency", "scale", "invoiced_original", "booked_original", "issued_order_statuses"]) ||
        typeof value.currency !== "string" || value.currency <= prior) throw refusal();
    const scale = originalCurrencyScale(value.currency);
    if (scale === undefined || value.scale !== scale || !exact(value.issued_order_statuses, statusKeys)) throw refusal();
    const invoiced = parseColumn(value.invoiced_original, scale), booked = parseColumn(value.booked_original, scale);
    const status = value.issued_order_statuses;
    const statuses = {} as Record<typeof statusKeys[number], number>;
    let statusCount = 0;
    for (const key of statusKeys) {
      const k = status[key];
      if (!count(k)) throw refusal();
      statuses[key] = k;
      statusCount += k;
    }
    const entries = invoiced.count + booked.count;
    if (statusCount !== invoiced.count || entries < 1 || entries > remaining) throw refusal();
    remaining -= entries;
    prior = value.currency;
    return Object.freeze({ currency: value.currency, invoiced, booked, statuses: Object.freeze(statuses) });
  });
  return Object.freeze({ asOf: d.as_of, rows: Object.freeze(rows) });
}

// Only the issued cohort has statuses. A booking from an earlier invoice
// can contribute to the amount table without adding a status row.
const snapshots = new WeakMap<OriginalCurrencyReport, Readonly<{ project: string; range: AnalyticsRange }>>();
export function issuedRows(report: OriginalCurrencyReport, reviewOnly: boolean) {
  return report.rows.filter(row => row.invoiced.count > 0 && (!reviewOnly || row.statuses.paid_without_verified_effect > 0));
}

export function issuedStatusCSV(report: OriginalCurrencyReport, project: string, reviewOnly: boolean) {
  const source = snapshots.get(report);
  if (!source || source.project !== project) throw refusal();
  const rows = issuedRows(report, reviewOnly);
  if (!rows.length) throw refusal();
  const { from, to } = source.range;
  const selection = reviewOnly ? "currencies_with_unverified_paid" : "all_issued_currencies";
  const header = ["view", "from_utc", "to_utc", "as_of_utc", "invoice_time_basis", "status_time_basis",
    "selection", "currency", "invoiced_count", ...statusKeys];
  const lines = rows.map(row => ["issued_status_v1", midnight(from), midnight(to), report.asOf, "created_at",
    "current_at_snapshot", selection, row.currency, row.invoiced.count, ...statusKeys.map(k => row.statuses[k])].join(","));
  return { fileName: "huetix-issued-status-" + (reviewOnly ? "review-" : "") + from + "-" + to + ".csv",
    body: [header.join(","), ...lines, ""].join("\r\n") };
}

function windowTooLarge(body: unknown): WindowTooLarge {
  if (!exact(body, ["code", "error"]) || body.code !== 422 || !exact(body.error, ["code"]) ||
      body.error.code !== "report.original_currency_window_too_large") throw refusal();
  return Object.freeze({ kind: "window-too-large" });
}

// The caller uses projectScope() and verifies the exact origin, selected-project
// URL and the original owner session again before returning any displayed rows.
export async function readOriginalCurrencyReport(reply: Response, range: AnalyticsRange,
  signal: AbortSignal, project: string): Promise<OriginalCurrencyReportRead> {
  const period = checkoutAnalyticsRange(range.from, range.to);
  const type = reply.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase();
  const vary = reply.headers.get("vary")?.split(",").map(value => value.trim().toLowerCase());
  if ((reply.status !== 200 && reply.status !== 422) || reply.type !== "basic" || reply.redirected ||
      type !== "application/json" || !hasOwnerNoStore(reply.headers.get("cache-control")) || !vary?.includes("accept") ||
      !period || typeof project !== "string" || /^prj_[0-9a-f]{32}$/u.exec(project)?.[0] !== project || signal.aborted) {
    void reply.body?.cancel().catch(() => undefined);
    throw refusal();
  }
  const body = await readGatewayWire(reply, signal, reply.status === 200 ? 32 * 1024 : 1024);
  if (reply.status === 422) return windowTooLarge(body);
  const report = decodeReport(body, period);
  snapshots.set(report, { project, range: period });
  return Object.freeze({ kind: "ready", report });
}

// Same project- and origin-scoped request as JSON, but a new server snapshot.
// Validate the V3 CSV in its own right; the old screen snapshot is not authority.
export async function readOriginalCurrencyCSV(reply: Response, range: AnalyticsRange,
  signal: AbortSignal): Promise<OriginalCurrencyCSVRead> {
  const type = reply.headers.get("content-type");
  const disposition = reply.headers.get("content-disposition");
  const vary = reply.headers.get("vary")?.split(",").map(value => value.trim().toLowerCase());
  // The server applies the shared limit before content negotiation. Even
  // when asked for CSV, only its exact non-attachment JSON error is actionable.
  const limited = reply.status === 422 && type?.split(";")[0]?.trim().toLowerCase() === "application/json" &&
    disposition === null;
  const attachment = reply.status === 200 && type === "text/csv; charset=utf-8" &&
    disposition === 'attachment; filename="' + originalCurrencyCSVName + '"';
  if ((!limited && !attachment) || reply.type !== "basic" || reply.redirected || signal.aborted ||
      !hasOwnerNoStore(reply.headers.get("cache-control")) || !vary?.includes("accept") ||
      !checkoutAnalyticsRange(range.from, range.to)) {
    void reply.body?.cancel().catch(() => undefined);
    throw refusal();
  }
  if (limited) return windowTooLarge(await readGatewayWire(reply, signal, 1024));
  const reader = reply.body?.getReader();
  if (!reader) throw refusal();
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
  let stopped = false, bytes = 0, csv = "";
  const stop = () => { stopped = true; void reader.cancel().catch(() => undefined); };
  signal.addEventListener("abort", stop, { once: true });
  const timer = setTimeout(stop, 5_000);
  try {
    if (signal.aborted) stop();
    for (;;) {
      if (stopped) throw refusal();
      const chunk = await reader.read();
      if (stopped) throw refusal();
      if (chunk.done) break;
      bytes += chunk.value.byteLength;
      if (bytes > 32 * 1024) throw refusal();
      csv += decoder.decode(chunk.value, { stream: true });
    }
    csv += decoder.decode();
    const [header, ...lines] = csv.split("\r\n");
    if (header !== csvHeader || lines.pop() !== "" || lines.length > 30) throw refusal();
    // Header-only is the explicit empty result. In that case all scope and
    // period evidence is in the already checked authentic request, not a row.
    if (!lines.length) return Object.freeze({ kind: "ready", csv });
    let snapshot: readonly string[] | undefined;
    const asCount = (value: string): number => {
      if (/^(?:0|[1-9][0-9]{0,3})$/u.exec(value)?.[0] !== value) throw refusal();
      return Number(value);
    };
    const rows = lines.map(line => {
      const cells = line.split(",");
      if (cells.length !== 21 || cells.some(cell => /^[A-Za-z0-9][A-Za-z0-9:._-]*$/u.exec(cell)?.[0] !== cell))
        throw refusal();
      const basis = [...cells.slice(0, 5), ...cells.slice(7, 10)];
      if (snapshot && basis.some((value, i) => value !== snapshot?.[i])) throw refusal();
      snapshot = basis;
      return {
        currency: cells[5], scale: asCount(cells[6]),
        invoiced_original: { count: asCount(cells[10]), minor: cells[11], amount: cells[12] },
        booked_original: { count: asCount(cells[13]), minor: cells[14], amount: cells[15] },
        issued_order_statuses: Object.fromEntries(statusKeys.map((key, i) => [key, asCount(cells[16 + i])]))
      };
    });
    if (!snapshot) throw refusal();
    const [format, from, to, as_of, coverage, invoice_time_basis, booking_time_basis, status_time_basis] = snapshot;
    decodeReport({ code: 200, data: { view: format, from, to, as_of, coverage, invoice_time_basis,
      booking_time_basis, status_time_basis, currency_totals: rows } }, range);
    return Object.freeze({ kind: "ready", csv });
  } finally {
    clearTimeout(timer);
    signal.removeEventListener("abort", stop);
    void reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
}
