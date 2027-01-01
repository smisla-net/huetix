import { hasOwnerNoStore } from "../owner-no-store.ts";
import { readGatewayWire } from "./orders.ts";

export const assets = ["USDT", "USDC", "BNB", "GRAM", "TRX", "ETH"] as const;
export const reportedAssets = [...assets, "BTC", "LTC"] as const;
export type Asset = typeof reportedAssets[number];
export type Selection = { week: string; asset: Asset; country?: string };
export type Cell = { country: string; asset: Asset; ready: number; booked: number; snapshot: string; cutoff: string };
export type Publication = { asset: Asset; state: "available" | "unknown" | "off" | "not_published"; cells: Cell[];
  snapshot?: string; cutoff?: string };
const sources = new WeakMap<Publication, { project: string; path: string }>();
export type CountryLease = {
  current(): boolean;
  confirm(signal: AbortSignal): Promise<boolean>;
  read(q: Selection, signal: AbortSignal): Promise<Publication>;
};
export class CountryUnavailable extends Error {
  retryAt = 0;
  absent = false;
}

function check(ok: unknown): asserts ok {
  if (!ok) throw new CountryUnavailable();
}

function fields(value: unknown, names: string): asserts value is Record<string, unknown> {
  const keys = names.split(" ");
  check(value && typeof value === "object" && !Array.isArray(value) &&
    Object.keys(value).length === keys.length && keys.every(k => Object.hasOwn(value, k)));
}

const day = 86400000;
export function lastWeek(now = Date.now()) {
  const today = new Date(now);
  return new Date(now - (14 + (today.getUTCDay() + 6) % 7) * day).toISOString().slice(0, 10);
}

export function validWeek(week: string) {
  const date = new Date(week + "T00:00:00Z");
  return /^\d{4}-\d{2}-\d{2}$/.test(week) && week >= "2020-01-06" && week <= lastWeek() &&
    date.getUTCDay() === 1 && date.toISOString().slice(0, 10) === week;
}

const countryCode = /^(?:[A-Z]{2}|unknown)$/;
export function countryPath({ week, asset, country }: Selection) {
  check(validWeek(week) && reportedAssets.includes(asset));
  const params = new URLSearchParams({ week, asset });
  if (country !== undefined) {
    check(typeof country === "string" && countryCode.test(country));
    params.set("country", country);
  }
  return "/checkout-analytics/country?" + params.toString();
}

function timestamp(t: unknown): asserts t is string {
  check(typeof t === "string" && /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(t) &&
    Number.isFinite(Date.parse(t)) && new Date(t).toISOString().slice(0, 19) === t.slice(0, 19));
}

export async function readCountry(reply: Response, q: Selection, project: string, signal: AbortSignal): Promise<Publication> {
  countryPath(q);
  if (reply.status !== 200) {
    void reply.body?.cancel().catch(() => undefined);
    const error = new CountryUnavailable();
    error.absent = reply.status === 404;
    const retry = reply.headers.get("retry-after");
    if (retry) {
      const at = /^\d+$/.test(retry) ? Date.now() + Number(retry) * 1000 : Date.parse(retry);
      if (Number.isFinite(at)) error.retryAt = at;
    }
    throw error;
  }
  if (!/^prj_[a-f0-9]{32}$/.test(project) || reply.headers.get("x-huetix-report-project") !== project ||
      !hasOwnerNoStore(reply.headers.get("cache-control"))) {
    void reply.body?.cancel().catch(() => undefined);
    throw new CountryUnavailable();
  }
  const envelope = await readGatewayWire(reply, signal, 48 * 1024);
  fields(envelope, "code data");
  check(envelope.code === 200);
  const d = envelope.data;
  fields(d, "week asset country_filter state cohort_basis snapshot_at evidence_cutoff cells settings");
  check(d.week === q.week && d.asset === q.asset && d.country_filter === (q.country ?? null) &&
    d.cohort_basis === "invoice_created_at_utc");
  const s = d.settings;
  fields(s, "ip_country_capture raw_ip_persistence first_party_pseudonym browser_fingerprint writable");
  check(s.ip_country_capture === (d.state === "off" ? "off" : "unknown") && s.writable === false &&
    s.raw_ip_persistence === "not_supported" && s.first_party_pseudonym === "off" && s.browser_fingerprint === "not_supported");
  function accepted(result: Publication) {
    for (const cell of result.cells) Object.freeze(cell);
    Object.freeze(result.cells);
    sources.set(result, { project, path: countryPath(q) });
    return Object.freeze(result);
  }
  const asset = q.asset, state = d.state, snapshot = d.snapshot_at, cutoff = d.evidence_cutoff;
  if (state !== "available") {
    check((state === "unknown" || state === "off" || state === "not_published") &&
      d.cells === null && snapshot === null && cutoff === null);
    return accepted({ asset, state, cells: [] });
  }
  timestamp(snapshot);
  check(cutoff === new Date(Date.parse(q.week) + 14 * day).toISOString().replace(".000Z", "Z") &&
    Date.parse(snapshot) >= Date.parse(cutoff));
  check(Array.isArray(d.cells) && d.cells.length <= 250);
  let previous = "";
  const cells = d.cells.map((cell: unknown) => {
    fields(cell, "country checkout_ready_invoices booked_invoices");
    const { country, checkout_ready_invoices: ready, booked_invoices: booked } = cell;
    check(typeof country === "string" && countryCode.test(country) && previous < country &&
      (!q.country || country === q.country) && typeof ready === "number" && typeof booked === "number" &&
      Number.isSafeInteger(ready) && Number.isSafeInteger(booked) && booked >= 10 && ready - booked >= 10);
    previous = country;
    return { country, asset, ready, booked, snapshot, cutoff };
  });
  return accepted({ asset, state, cells, snapshot, cutoff });
}

// Never combine projects, weeks or partial results from a failed sequence.
export async function compareCountry(lease: Pick<CountryLease, "current" | "read">, week: string, asset: Asset, country: string | undefined,
  signal: AbortSignal, catalogue: readonly Asset[] = assets): Promise<Publication[]> {
  const results: Publication[] = [];
  for (const code of country === undefined ? [asset] : catalogue) {
    check(!signal.aborted && lease.current());
    const result = await lease.read({ week, asset: code, country }, signal);
    check(!signal.aborted && lease.current());
    results.push(result);
    if (result.state === "off") return [result];
  }
  return results;
}

export function ranked(rows: Publication[], share: boolean) {
  return rows.flatMap(r => r.cells).sort((a, b) => {
    const delta = share ? BigInt(b.booked) * BigInt(a.ready) - BigInt(a.booked) * BigInt(b.ready)
      : BigInt(b.booked) - BigInt(a.booked);
    return delta < 0n ? -1 : delta > 0n ? 1 : (a.asset + a.country).localeCompare(b.asset + b.country);
  });
}

// Re-read the same published slices with current permission before download.
// A change in any asset, even one without visible rows, requires a fresh view.
export async function verifiedCountryCSV(lease: CountryLease, selection: Selection, shown: Publication[],
    share: boolean, signal: AbortSignal, catalogue: readonly Asset[] = assets) {
  const { week, asset, country } = selection;
  const current = await compareCountry(lease, week, asset, country, signal, catalogue);
  check(lease.current() && !signal.aborted && current.length === shown.length);
  const scope = sources.get(shown[0]);
  check(scope);
  current.forEach((report, i) => {
    const original = sources.get(shown[i]), update = sources.get(report);
    check(original && update && original.project === scope.project && update.project === scope.project &&
      original.path === update.path && update.path === countryPath({ week, country, asset: report.asset }) &&
      JSON.stringify(report) === JSON.stringify(shown[i]));
  });
  const rows = ranked(current, share);
  check(rows.length > 0);
  const header = "invoice_week_utc,asset,country,checkout_ready_invoices,booked_invoices,snapshot_at_utc,evidence_cutoff_utc";
  const lines = rows.map(row => [week, row.asset, row.country, row.ready, row.booked, row.snapshot, row.cutoff].join(","));
  check(await lease.confirm(signal) && lease.current() && !signal.aborted);
  return { name: "huetix-country-" + week + "-" + (country ?? asset) + ".csv", csv: [header, ...lines, ""].join("\r\n") };
}
