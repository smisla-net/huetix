import { hasOwnerNoStore } from "../owner-no-store.ts";
import { readGatewayWire } from "./orders.ts";

const dayMS = 86_400_000;
const limit = 192 * 1024;
const maxRows = 310;
const basis = "invoice_created_at_utc";
const coverage = "simple_m0_locally_recorded_verified_booked_facts";
const breakdown = "day_method_v1";
const projectHeader = "x-huetix-report-project";
const projectIDPattern = /^prj_[0-9a-f]{32}$/;
export const analyticsCSVName = "huetix-project-checkout-analytics-v1.csv";
const csvFields = "row_kind,from_utc,to_utc,as_of_utc,cohort_basis,coverage,utc_day,method,eligible_invoices,booked_invoices,callback_ack_recorded_invoices,callback_ack_not_recorded_invoices,checkout_ready_state,checkout_ready_invoice_count,original_currency_state,original_currency";
export const methodLabels = {
  "usdt.bep20": "USDT · BSC", "usdc.bep20": "USDC · BSC", "bsc.bnb": "BNB · BSC",
  "ton.gram": "GRAM · TON", "usdt.ton": "USDT · TON",
  "usdt.trc20": "USDT · TRON", "tron.trx": "TRX · TRON",
  "usdt.erc20": "USDT · Ethereum", "usdc.erc20": "USDC · Ethereum", "ethereum.eth": "ETH · Ethereum"
} as const;

export type CheckoutAnalyticsMethod = keyof typeof methodLabels;
export type AnalyticsRange = Readonly<{ from: string; to: string }>;
type Counts = Readonly<{ issued: number; booked: number; ack: number; noAck: number }>;
type Ready = Readonly<{ state: "not_instrumented" | "unknown"; count: null } |
  { state: "observed_lower_bound"; count: number }>;
type Row = Counts & Readonly<{ day: string; method: CheckoutAnalyticsMethod }>;
export type Analytics = Readonly<{ asOf: string; count: Counts; ready: Ready; rows: readonly Row[] }>;
type CheckoutAnalyticsMethodView = Readonly<{
  method: CheckoutAnalyticsMethod | "";
  asOf: string;
  count: Counts;
  ready: Ready | Readonly<{ state: "not_measured_for_breakdown"; count: null }>;
  rows: readonly Row[];
}>;
const acceptedSnapshots = new WeakMap<Analytics, Readonly<{ projectID: string; range: AnalyticsRange }>>();
const guestSnapshots = new WeakSet<Analytics>();
const guestProfile = () => typeof document !== "undefined" &&
  document.querySelector('meta[name="huetix-demo"]')?.getAttribute("content") === "guest";

// Display guest cohorts through the same method filters. They never enter
// acceptedSnapshots, which carries the proven project and export scope.
export function guestCheckoutAnalytics(snapshot: Analytics): Analytics {
  if (!guestProfile()) throw refusal();
  guestSnapshots.add(snapshot);
  return snapshot;
}
const unmeasuredMethod = Object.freeze({ state: "not_measured_for_breakdown", count: null } as const);

export type CheckoutAnalyticsLease = Readonly<{
  projectID: string;
  current(): boolean;
  confirm(signal: AbortSignal): Promise<boolean>;
  read(range: AnalyticsRange, signal: AbortSignal): Promise<Analytics>;
  csv(range: AnalyticsRange, signal: AbortSignal): Promise<string>;
}>;

const refusal = () => new Error("checkout_analytics_unavailable");
const fields = ["eligible_invoices", "booked_invoices", "callback_ack_recorded_invoices",
  "callback_ack_not_recorded_invoices"] as const;

function exact(value: unknown, names: readonly string[]): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value) &&
    Object.keys(value).length === names.length && names.every(k => Object.hasOwn(value, k));
}

function utcDay(value: unknown): value is string {
  if (typeof value !== "string" || !/^[0-9]{4}-[0-9]{2}-[0-9]{2}$/.test(value) || value.startsWith("0000")) return false;
  const date = new Date(value + "T00:00:00Z");
  return Number.isFinite(date.valueOf()) && date.toISOString().slice(0, 10) === value;
}

export function checkoutAnalyticsRange(from: unknown, to: unknown): AnalyticsRange | undefined {
  if (!utcDay(from) || !utcDay(to)) return;
  const duration = Date.parse(to) - Date.parse(from);
  if (duration < dayMS || duration > 31 * dayMS) return;
  return Object.freeze({ from, to });
}

const midnight = (day: string) => day + "T00:00:00Z";
export function checkoutAnalyticsSuffix(range: AnalyticsRange): string {
  const valid = checkoutAnalyticsRange(range.from, range.to);
  if (!valid) throw refusal();
  return "/checkout-analytics?" + new URLSearchParams({
    from: midnight(valid.from), to: midnight(valid.to), breakdown
  }).toString();
}

function timestamp(value: unknown): value is string {
  if (typeof value !== "string" ||
      !/^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{0,8}[1-9])?Z$/.test(value) ||
      !utcDay(value.slice(0, 10))) return false;
  const second = value.slice(0, 19);
  const date = new Date(second + "Z");
  return Number.isFinite(date.valueOf()) && date.toISOString().slice(0, 19) === second;
}

function safeCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function counts(v: Record<string, unknown>): Counts {
  const [issued, booked, ack, noAck] = fields.map(key => v[key]);
  if (!safeCount(issued) || !safeCount(booked) || !safeCount(ack) || !safeCount(noAck) ||
      booked > issued || ack > booked || noAck !== booked - ack) throw refusal();
  return Object.freeze({ issued, booked, ack, noAck });
}

function decode(value: unknown, range: AnalyticsRange): Analytics {
  if (!exact(value, ["code", "data"]) || value.code !== 200 ||
      !exact(value.data, ["from", "to", "as_of", "cohort_basis", "coverage", ...fields, "checkout_ready", "breakdown"])) throw refusal();
  const d = value.data;
  if (d.from !== midnight(range.from) || d.to !== midnight(range.to) || !timestamp(d.as_of) ||
      d.cohort_basis !== basis || d.coverage !== coverage || !exact(d.checkout_ready, ["state", "count"]) ||
      !exact(d.breakdown, ["kind", "rows"]) || d.breakdown.kind !== breakdown ||
      !Array.isArray(d.breakdown.rows) || d.breakdown.rows.length > maxRows) throw refusal();
  const count = counts(d);
  const { state, count: readyCount } = d.checkout_ready;
  let ready: Ready;
  if ((state === "not_instrumented" || state === "unknown") && readyCount === null)
    ready = { state, count: null };
  else if (state === "observed_lower_bound" && safeCount(readyCount) && readyCount > 0 && readyCount <= count.issued)
    ready = { state, count: readyCount };
  else throw refusal();
  let issued = count.issued, booked = count.booked, ack = count.ack, previous = "";
  const rows = (d.breakdown.rows as unknown[]).map((row): Row => {
    if (!exact(row, ["utc_day", "method", ...fields]) || !utcDay(row.utc_day) ||
        row.utc_day < range.from || row.utc_day >= range.to || typeof row.method !== "string" ||
        !Object.hasOwn(methodLabels, row.method)) throw refusal();
    const key = row.utc_day + "/" + row.method;
    const n = counts(row);
    if (key <= previous || n.issued === 0 || n.issued > issued || n.booked > booked || n.ack > ack)
      throw refusal();
    issued -= n.issued; booked -= n.booked; ack -= n.ack; previous = key;
    return Object.freeze({ day: row.utc_day, method: row.method as CheckoutAnalyticsMethod, ...n });
  });
  if (issued !== 0 || booked !== 0 || ack !== 0) throw refusal();
  return Object.freeze({ asOf: d.as_of, count, ready: Object.freeze(ready), rows: Object.freeze(rows) });
}

function responseGuard(reply: Response, media: "application/json" | "text/csv", expectedProjectID: string) {
  const type = reply.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase();
  const vary = reply.headers.get("vary")?.split(",").map(v => v.trim().toLowerCase());
  if (reply.status !== 200 || reply.type !== "basic" || reply.redirected || type !== media ||
      !hasOwnerNoStore(reply.headers.get("cache-control")) || !vary?.includes("accept") ||
      projectIDPattern.exec(expectedProjectID)?.[0] !== expectedProjectID ||
      reply.headers.get(projectHeader) !== expectedProjectID ||
      (media === "text/csv" && reply.headers.get("content-disposition") !== 'attachment; filename="' + analyticsCSVName + '"')) {
    void reply.body?.cancel().catch(() => undefined);
    throw refusal();
  }
}

export async function readCheckoutAnalytics(reply: Response, range: AnalyticsRange, expectedProjectID: string, signal: AbortSignal): Promise<Analytics> {
  responseGuard(reply, "application/json", expectedProjectID);
  const exactRange = checkoutAnalyticsRange(range.from, range.to);
  if (!exactRange) { void reply.body?.cancel().catch(() => undefined); throw refusal(); }
  const snapshot = decode(await readGatewayWire(reply, signal, limit), exactRange);
  acceptedSnapshots.set(snapshot, Object.freeze({ projectID: expectedProjectID, range: exactRange }));
  return snapshot;
}

// Browser-only projection of a bound JSON response; no inferred checkout
// displays, even when the all-method source has an observed lower bound.
export function checkoutAnalyticsMethodView(snapshot: Analytics, method: CheckoutAnalyticsMethod | ""):
CheckoutAnalyticsMethodView | undefined {
  if (!(acceptedSnapshots.has(snapshot) || guestProfile() && guestSnapshots.has(snapshot)) ||
      (method !== "" && (typeof method !== "string" || !Object.hasOwn(methodLabels, method)))) return;
  if (method === "") return Object.freeze({ method, ...snapshot });
  const rows = snapshot.rows.filter(row => row.method === method);
  // Subset of already checked nonnegative bounded counts. No rounding,
  // missing rows, inferred conversion measures, or independent queries.
  const total = { issued: 0, booked: 0, ack: 0, noAck: 0 };
  for (const row of rows) {
    total.issued += row.issued; total.booked += row.booked;
    total.ack += row.ack; total.noAck += row.noAck;
  }
  return Object.freeze({ method, asOf: snapshot.asOf, count: Object.freeze(total),
    ready: unmeasuredMethod, rows: Object.freeze(rows) });
}

// Detail controls operate on whole day/method groups. They never change
// the invoice cohort, its display evidence, or the standard v1 CSV.
export function checkoutAnalyticsRows(view: CheckoutAnalyticsMethodView, day: string, missingOnly: boolean) {
  return view.rows.filter(row => (!day || row.day === day) && (!missingOnly || row.noAck > 0));
}

export function checkoutAnalyticsRowsCSV(snapshot: Analytics, method: CheckoutAnalyticsMethod | "",
                                         expectedProjectID: string, day: string, missingOnly: boolean) {
  const scope = acceptedSnapshots.get(snapshot), view = checkoutAnalyticsMethodView(snapshot, method);
  if (!scope || scope.projectID !== expectedProjectID || !view) throw refusal();
  const rows = checkoutAnalyticsRows(view, day, missingOnly);
  if (!rows.length) throw refusal();
  // Only validated, frozen scalars from the authorized snapshot enter the
  // extract. This is intentionally distinct from a complete cohort export.
  const header = ["as_of_utc", "utc_day", "method", ...fields].join(",");
  const lines = rows.map(row => [view.asOf, row.day, row.method, row.issued, row.booked, row.ack, row.noAck].join(","));
  return { fileName: "huetix-checkout-rows-" + scope.range.from + "-" + scope.range.to + ".csv",
    body: [header, ...lines, ""].join("\r\n") };
}

export function checkoutAnalyticsSnapshotCSV(snapshot: Analytics, method: CheckoutAnalyticsMethod | "",
                                             expectedProjectID: string): Readonly<{ fileName: string; body: string }> {
  const scope = acceptedSnapshots.get(snapshot), view = checkoutAnalyticsMethodView(snapshot, method);
  if (!scope || scope.projectID !== expectedProjectID || !view) throw refusal();
  const range = scope.range;
  const shared = [midnight(range.from), midnight(range.to), view.asOf, basis, coverage] as const;
  const scalars = (n: Counts) => [n.issued, n.booked, n.ack, n.noAck] as const;
  const total = [view.method ? "method_total" : "total", ...shared, "", view.method, ...scalars(view.count),
    view.ready.state, view.ready.count ?? "", "not_in_cohort_view", ""].join(",");
  const rows = view.rows.map(row => ["day_method", ...shared, row.day, row.method, ...scalars(row),
    "not_measured_for_breakdown", "", "not_in_cohort_view", ""].join(","));
  // All cells are strict owned snapshot scalars or fixed labels. No raw user
  // strings, address fields, or unsafe spreadsheet-formula prefixes.
  return Object.freeze({
    fileName: view.method ?
      "huetix-project-checkout-analytics-method-v1-" + view.method + "-" + range.from + "-" + range.to + ".csv" :
      analyticsCSVName,
    body: [csvFields, total, ...rows, ""].join("\r\n")
  });
}

export async function readCheckoutAnalyticsCSV(reply: Response, range: AnalyticsRange, expectedProjectID: string, signal: AbortSignal): Promise<string> {
  responseGuard(reply, "text/csv", expectedProjectID);
  const reader = reply.body?.getReader();
  if (!reader) throw refusal();
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
  let stopped = false, bytes = 0, csv = "";
  const stop = () => { stopped = true; void reader.cancel().catch(() => undefined); };
  signal.addEventListener("abort", stop, { once: true });
  const timer = setTimeout(stop, 5000);
  try {
    if (signal.aborted) stop();
    while (!stopped) {
      const chunk = await reader.read();
      if (stopped) throw refusal();
      if (chunk.done) break;
      bytes += chunk.value.byteLength;
      if (bytes > 128 * 1024) throw refusal();
      csv += decoder.decode(chunk.value, { stream: true });
    }
    if (stopped) throw refusal();
    csv += decoder.decode();
    const [header, ...rest] = csv.split("\r\n");
    if (header !== csvFields || rest.pop() !== "" || rest.length < 1 || rest.length > maxRows + 1)
      throw refusal();
    // This specific export is ASCII scalars, not a generic CSV parser. Reject any
    // unexpected characters (including formulas), fields, scope, or partial rows.
    const joined = rest.map(line => {
      const cells = line.split(",");
      if (cells.length !== 16 || cells.some(cell => cell !== "" && !/^[A-Za-z0-9][A-Za-z0-9_.:-]*$/.test(cell)))
        throw refusal();
      return cells;
    });
    const [total, ...days] = joined;
    if (!total || total[0] !== "total" || total[6] || total[7] || days.some(d => d[0] !== "day_method" ||
        d[3] !== total[3] || d[12] !== "not_measured_for_breakdown" || d[13] !== "")) throw refusal();
    if (joined.some(d => d[1] !== midnight(range.from) || d[2] !== midnight(range.to) ||
        d[4] !== basis || d[5] !== coverage || d[14] !== "not_in_cohort_view" || d[15] !== "")) throw refusal();
    const countFields = (d: string[]) => Object.fromEntries(fields.map((key, n) => {
      const value = d[n + 8] ?? "";
      if (!/^(0|[1-9][0-9]*)$/.test(value)) throw refusal();
      return [key, Number(value)];
    }));
    const readyCount = total[13];
    if (readyCount !== "" && !/^[1-9][0-9]*$/.test(readyCount)) throw refusal();
    // Apply the same bounds and consistency checks as the screen data; the CSV
    // is returned unmodified and safety does not depend on the prior JSON snapshot.
    decode({ code: 200, data: { from: total[1], to: total[2], as_of: total[3], cohort_basis: total[4],
      coverage: total[5], ...countFields(total), checkout_ready: { state: total[12],
        count: readyCount === "" ? null : Number(readyCount) }, breakdown: { kind: breakdown,
        rows: days.map(d => ({ utc_day: d[6], method: d[7], ...countFields(d) })) } } }, range);
    return csv;
  } finally {
    clearTimeout(timer);
    signal.removeEventListener("abort", stop);
    void reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
}

// Keep both periods on whole UTC days. The upper boundary is exclusive.
export function precedingRange(range: AnalyticsRange): AnalyticsRange | undefined {
  if (!checkoutAnalyticsRange(range.from, range.to)) return;
  const start = Date.parse(range.from);
  const previous = new Date(start - (Date.parse(range.to) - start));
  return checkoutAnalyticsRange(previous.toISOString().slice(0, 10), range.from);
}

// Round once to hundredths, including differences between unrounded ratios.
// Zero opportunities are distinct from a measured zero percent.
function hundredths(n: bigint, d: bigint): number | null {
  if (!d) return null;
  const rounded = ((n < 0n ? -n : n) * 10000n + d / 2n) / d;
  return Number(n < 0n ? -rounded : rounded);
}

function rates(oldN: number, oldD: number, newN: number, newD: number) {
  const a = BigInt(oldN), b = BigInt(oldD), c = BigInt(newN), d = BigInt(newD);
  return {
    previous: hundredths(a, b), current: hundredths(c, d),
    change: hundredths(c * b - a * d, b * d),
  };
}

function compareCounts(method: CheckoutAnalyticsMethod | "", previous: Counts, current: Counts) {
  return {
    method, previous, current,
    booking: rates(previous.booked, previous.issued, current.booked, current.issued),
    delivery: rates(previous.ack, previous.booked, current.ack, current.booked),
  };
}

export function compareAnalytics(previous: Analytics, current: Analytics,
                                 projectID: string, method: CheckoutAnalyticsMethod | "") {
  const prior = acceptedSnapshots.get(previous), now = acceptedSnapshots.get(current);
  if (!prior || !now || prior.projectID !== projectID || now.projectID !== projectID ||
      prior.range.to !== now.range.from || prior.range.from !== precedingRange(now.range)?.from ||
      previous.asOf.slice(0, 10) < prior.range.to || current.asOf.slice(0, 10) < now.range.to) throw refusal();
  const compare = (key: CheckoutAnalyticsMethod | "") => {
    const a = checkoutAnalyticsMethodView(previous, key), b = checkoutAnalyticsMethodView(current, key);
    if (!a || !b) throw refusal();
    return compareCounts(key, a.count, b.count);
  };
  const summary = compare(method);
  const rows = method ? [summary] : (Object.keys(methodLabels) as CheckoutAnalyticsMethod[])
    .map(compare).filter(row => row.previous.issued || row.current.issued);
  return {
    previous: { ...prior.range, asOf: previous.asOf },
    current: { ...now.range, asOf: current.asOf }, summary, rows,
  };
}
export type AnalyticsComparison = ReturnType<typeof compareAnalytics>;

export function comparisonCSV(previous: Analytics, current: Analytics,
                              projectID: string, method: CheckoutAnalyticsMethod | "") {
  const data = compareAnalytics(previous, current, projectID, method);
  const metadata = ["from_utc", "to_exclusive_utc", "as_of_utc", ...fields, "booked_pct", "ack_pct"];
  const header = ["row_kind", "method", "cohort_basis", "coverage",
    ...metadata.map(name => "previous_" + name), ...metadata.map(name => "current_" + name),
    "booked_change_pp", "ack_change_pp"];
  const decimal = (n: number | null) => n === null ? "" : (n / 100).toFixed(2);
  const lines = (method ? data.rows : [data.summary, ...data.rows]).map(row => {
    const period = (key: "previous" | "current") => {
      const n = row[key], range = data[key];
      return [midnight(range.from), midnight(range.to), range.asOf, n.issued, n.booked, n.ack, n.noAck,
        decimal(row.booking[key]), decimal(row.delivery[key])];
    };
    return [row.method ? "method" : "total", row.method, basis, coverage,
      ...period("previous"), ...period("current"), decimal(row.booking.change), decimal(row.delivery.change)].join(",");
  });
  return { fileName: "huetix-comparison-" + (method || "all") + "-" + data.previous.from + "-" + data.current.to + ".csv",
    body: [header.join(","), ...lines, ""].join("\r\n") };
}

// The API generates a new timestamp for each read. Compare all other fields
// byte-for-byte with the admitted project snapshot, including every day row.
export function reconcileServerCSV(snapshot: Analytics, project: string, csv: string) {
  const at = csv.split("\r\n", 2)[1]?.split(",")[3];
  if (!timestamp(at)) throw refusal();
  const expected = checkoutAnalyticsSnapshotCSV(snapshot, "", project).body;
  return { at, matches: csv === expected.replaceAll("," + snapshot.asOf + ",", "," + at + ",") };
}
