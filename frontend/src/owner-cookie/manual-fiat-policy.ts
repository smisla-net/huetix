export type ManualFiatCode = string;
type MinorUnits = 0 | 1 | 2 | 3;
export type ManualFiatCatalogue = Readonly<{
  codes: readonly ManualFiatCode[];
  scales: Readonly<Record<ManualFiatCode, MinorUnits>>;
}>;
const issuedCatalogues = new WeakSet<ManualFiatCatalogue>();
// This only allows requesting issuance. It is never a readiness verdict.
const mounted = new WeakSet<ManualFiatCatalogue>();
const admittedRules = new WeakMap<ManualFiatRow, { projectID: string; catalogue: ManualFiatCatalogue }>();

// Rule activity controls issuance, not retrieval of immutable saved terms.
export function canRecoverManualFiatInvoice(projectID: string, catalogue: ManualFiatCatalogue, row: ManualFiatRow): boolean {
  const seen = admittedRules.get(row);
  return !!seen && seen.projectID === projectID && seen.catalogue === catalogue && mounted.has(catalogue);
}

export function canRequestManualFiat(projectID: string, catalogue: ManualFiatCatalogue, row: ManualFiatRow): boolean {
  return row.state === "active" && canRecoverManualFiatInvoice(projectID, catalogue, row);
}
// Catalogue facts belong to the checked object, not to caller-provided flags.
export function manualFiatInvoiceRoute(catalogue: ManualFiatCatalogue): "mounted" | "not_mounted" | undefined {
  if (!issuedCatalogues.has(catalogue)) return;
  return mounted.has(catalogue) ? "mounted" : "not_mounted";
}
export type ManualFiatNextStep = "route_closed" | "review_or_publish_rule" | "wait_for_rule" | "request_server_check";

// Only a row admitted by the selected project's ordinary owner read can
// guide an action. No state here attests issuance; the server decides later.
export function manualFiatNextStep(projectID: string, catalogue: ManualFiatCatalogue,
                                   row: ManualFiatRow): ManualFiatNextStep | undefined {
  const seen = admittedRules.get(row);
  if (!seen || seen.projectID !== projectID || seen.catalogue !== catalogue || !issuedCatalogues.has(catalogue)) return;
  if (!mounted.has(catalogue)) return "route_closed";
  if (row.state === "active") return "request_server_check";
  if (row.state === "scheduled") return "wait_for_rule";
  return "review_or_publish_rule";
}
const codePattern = /^[A-Z]{3}$/u;

// The picker uses the installed build's actual denomination table. Neither
// validation nor the selector uses a parallel list of codes and scales.
export function readManualFiatCatalogue(value: unknown): ManualFiatCatalogue | undefined {
  if (!exact(value, ["schema", "trade_type", "denominations", "owner_invoice_creation"]) ||
      value.schema !== "huetix-manual-fiat-discovery-v1" || value.trade_type !== "usdt.bep20" ||
      !exact(value.owner_invoice_creation, ["route", "readiness"]) ||
      (value.owner_invoice_creation.route !== "not_mounted" && value.owner_invoice_creation.route !== "mounted") ||
      value.owner_invoice_creation.readiness !== "not_assessed" ||
      !Array.isArray(value.denominations) || value.denominations.length === 0 || value.denominations.length > 64) return;
  const scales: Record<ManualFiatCode, MinorUnits> = Object.create(null);
  for (const raw of value.denominations as unknown[]) {
    if (!exact(raw, ["fiat", "minor_units"]) || typeof raw.fiat !== "string" ||
        codePattern.exec(raw.fiat)?.[0] !== raw.fiat || Object.hasOwn(scales, raw.fiat) ||
        (raw.minor_units !== 0 && raw.minor_units !== 1 && raw.minor_units !== 2 && raw.minor_units !== 3)) return;
    scales[raw.fiat] = raw.minor_units;
  }
  const catalogue = Object.freeze({ codes: Object.freeze(Object.keys(scales).sort()), scales: Object.freeze(scales) });
  if (value.owner_invoice_creation.route === "mounted") mounted.add(catalogue);
  issuedCatalogues.add(catalogue);
  return catalogue;
}

export function manualFiatSelection(catalogue: ManualFiatCatalogue, selection: readonly unknown[]):
readonly ManualFiatCode[] | undefined {
  if (!issuedCatalogues.has(catalogue) || !Array.isArray(selection) ||
      selection.length !== 1) return;
  const out: ManualFiatCode[] = [];
  for (const code of selection) {
    if (typeof code !== "string" || !Object.hasOwn(catalogue.scales, code) || out.includes(code)) return;
    out.push(code);
  }
  return Object.freeze(out);
}

type ManualFiatState = "active" | "inactive" | "expired" | "scheduled";
type ManualFiatTerms = Readonly<{
  rate: string;
  minRate: string;
  maxRate: string;
  maxMatchingAdjustmentUSDT: string;
  recordedAt: string;
  startsAt: string;
  expiresAt: string;
  min: string;
  max: string;
}>;
export type ManualFiatRow =
  | Readonly<{ code: ManualFiatCode; state: "missing" }>
  | Readonly<{ code: ManualFiatCode; state: ManualFiatState; terms: ManualFiatTerms }>;

function exact(value: unknown, keys: readonly string[]): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value) &&
    Object.keys(value).length === keys.length && keys.every(key => Object.hasOwn(value, key));
}

const minor = (v: unknown): v is string =>
  typeof v === "string" && /^[1-9][0-9]{0,63}$/u.exec(v)?.[0] === v;
const rate = (v: unknown): v is string =>
  typeof v === "string" && v.length - (v.includes(".") ? 1 : 0) <= 64 && /[1-9]/u.test(v) &&
  /^(?:[1-9][0-9]*|0)(?:\.[0-9]+)?$/u.exec(v)?.[0] === v;
// Compare already-validated bounded positive decimal strings without a
// Number conversion, preserving equality across different saved scales.
function rateLTE(a: string, b: string): boolean {
  const [aw, af = ""] = a.split(".");
  const [bw, bf = ""] = b.split(".");
  if (aw.length !== bw.length) return aw.length < bw.length;
  if (aw !== bw) return aw < bw;
  const places = Math.max(af.length, bf.length);
  return af.padEnd(places, "0") <= bf.padEnd(places, "0");
}
export function sameManualRate(a: string, b: string): boolean {
  return rate(a) && rate(b) && rateLTE(a, b) && rateLTE(b, a);
}
const utc = (v: unknown): v is string => {
  if (typeof v !== "string" ||
      /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.[0-9]{0,8}[1-9])?Z$/u.exec(v)?.[0] !== v ||
      v.startsWith("0000-") || v.startsWith("0001-01-01T00:00:00Z")) return false;
  const ms = Date.parse(v);
  return Number.isFinite(ms) && new Date(ms).toISOString().slice(0, 19) === v.slice(0, 19);
};
const isState = (s: unknown): s is ManualFiatState =>
  s === "active" || s === "inactive" || s === "expired" || s === "scheduled";

function major(value: string, places: number): string {
  if (places === 0) return value;
  const digits = value.padStart(places + 1, "0");
  return digits.slice(0, -places) + "." + digits.slice(-places);
}

export function manualFiatRows(value: unknown, projectID: string, wanted: readonly ManualFiatCode[],
                              catalogue: ManualFiatCatalogue): readonly ManualFiatRow[] | undefined {
  if (!manualFiatSelection(catalogue, wanted)) return;
  // The exact one-code resource has no project echo. The caller verifies
  // the scoped URL and its owner session before and after the response.
  const policies: readonly unknown[] = [value];
  const out: ManualFiatRow[] = [];
  for (const [i, code] of wanted.entries()) {
    const row: unknown = policies[i];
    const places = catalogue.scales[code];
    if (places === undefined) return;
    if (!exact(row, ["fiat", "minor_units", "state", "terms"]) || row.fiat !== code || row.minor_units !== places) return;
    if (row.state === "missing" && row.terms === null) {
      out.push(Object.freeze({ code, state: "missing" }));
      continue;
    }
    const t = row.terms;
    if (!isState(row.state) || !exact(t, ["fiat_per_usdt", "recorded_at", "starts_at", "expires_at",
      "min_fiat_minor", "max_fiat_minor", "min_fiat_per_usdt", "max_fiat_per_usdt", "max_adjustment_cents"]) ||
      !rate(t.fiat_per_usdt) || !utc(t.recorded_at) || !utc(t.starts_at) || !utc(t.expires_at) ||
      !minor(t.min_fiat_minor) || !minor(t.max_fiat_minor) || t.min_fiat_minor.length > 29 + places ||
      t.max_fiat_minor.length > 29 + places || BigInt(t.min_fiat_minor) > BigInt(t.max_fiat_minor) ||
      !rate(t.min_fiat_per_usdt) || !rate(t.max_fiat_per_usdt) ||
      !rateLTE(t.min_fiat_per_usdt, t.fiat_per_usdt) || !rateLTE(t.fiat_per_usdt, t.max_fiat_per_usdt) ||
      (t.max_adjustment_cents !== 0 && t.max_adjustment_cents !== 1 && t.max_adjustment_cents !== 2 &&
       t.max_adjustment_cents !== 3 && t.max_adjustment_cents !== 4)) return;
    out.push(Object.freeze({ code, state: row.state, terms: Object.freeze({
      rate: t.fiat_per_usdt, minRate: t.min_fiat_per_usdt, maxRate: t.max_fiat_per_usdt,
      // Matching steps are hundredths of USDT, independent of fiat precision.
      maxMatchingAdjustmentUSDT: major(String(t.max_adjustment_cents), 2),
      recordedAt: t.recorded_at, startsAt: t.starts_at, expiresAt: t.expires_at,
      min: major(t.min_fiat_minor, places), max: major(t.max_fiat_minor, places)
    }) }));
  }
  for (const row of out) admittedRules.set(row, { projectID, catalogue });
  return Object.freeze(out);
}
