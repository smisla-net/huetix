import { price, USDT56 } from "../checkout/invoice.ts";
import { ownerPaymentCheckoutOrigin } from "../api/modules/project/owner-payment-contract.ts";

// Currency scales mirror backend/gateway/fiatamount/manual_v2.go, not ISO data
// from the browser: these scales describe immutable saved quote identities.
const scales = Object.freeze({
  USD: 2, EUR: 2, CHF: 2, GBP: 2, JPY: 0, CNY: 2, RUB: 2, UAH: 2, BYN: 2, KZT: 2,
  PLN: 2, CZK: 2, NOK: 2, SEK: 2, DKK: 2, AUD: 2, CAD: 2, NZD: 2, SGD: 2, HKD: 2,
  INR: 2, TRY: 2, AED: 2, SAR: 2, KWD: 3, BHD: 3, OMR: 3, KRW: 0, VND: 0, CLP: 0
} as const);

type OriginalCurrency = keyof typeof scales;
type PaymentState = "waiting" | "paid" | "expired" | "cancelled";
type DeliveryState = "not_started" | "pending" | "retry" | "acknowledged" | "unavailable";
export type OriginalCurrencyOrder = Readonly<{
  tradeID: string; externalID: string;
  fiat: OriginalCurrency; money: string; payable: string;
  payment: PaymentState; delivery: DeliveryState;
  createdAt: string; expiresAt: string;
}>;
export type OriginalCurrencyPage = Readonly<{ rows: readonly OriginalCurrencyOrder[]; next: string | null }>;
export const originalCurrencyPageSize = 20;
export const originalCurrencyMaxWire = 32768;

const canonicalProject = /^prj_[0-9a-f]{32}$/u;
const canonicalTrade = /^[A-Za-z0-9]{18}$/u;
const canonicalUTC = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/u;
const boundarySpace = /^[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]|[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]$/u;
const maxAtomic = (1n << 256n) - 1n;
const encodedText = new TextEncoder();

const trade = (v: unknown): v is string => typeof v === "string" &&
  canonicalTrade.exec(v)?.[0] === v;
const captureID = (v: string) => typeof v === "string" && canonicalProject.exec(v)?.[0] === v;
const fiatCode = (v: unknown): v is OriginalCurrency => typeof v === "string" && Object.hasOwn(scales, v);
export function originalCurrencyScale(value: unknown): (typeof scales)[OriginalCurrency] | undefined {
  return fiatCode(value) ? scales[value] : undefined;
}
function positive(v: unknown, digits: number): v is string {
  return typeof v === "string" && v.length <= digits && /^[1-9][0-9]*$/u.exec(v)?.[0] === v;
}
function toMajor(v: string, places: number) {
  if (!places) return v;
  const fixed = v.padStart(places + 1, "0");
  return fixed.slice(0, -places) + "." + fixed.slice(-places);
}
function utc(v: unknown): v is string {
  if (typeof v !== "string" || canonicalUTC.exec(v)?.[0] !== v || v.startsWith("0000-") || v === "0001-01-01T00:00:00Z") return false;
  const ms = Date.parse(v);
  return Number.isFinite(ms) && new Date(ms).toISOString().slice(0, 19) === v.slice(0, 19);
}
function opaque(v: unknown): v is string {
  return typeof v === "string" && v.length > 0 && v.length <= 128 && encodedText.encode(v).length <= 128 &&
    !boundarySpace.test(v) && !/[\p{Cc}\p{Cs}]/u.test(v);
}
function exact(v: unknown, keys: readonly string[]): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v) && Object.keys(v).length === keys.length &&
    keys.every(k => Object.hasOwn(v, k));
}
function paymentState(v: unknown): v is PaymentState {
  return v === "waiting" || v === "paid" || v === "expired" || v === "cancelled";
}
function deliveryState(v: unknown, payment: PaymentState): v is DeliveryState {
  if (payment !== "paid") return v === "not_started";
  return v === "pending" || v === "retry" || v === "acknowledged" || v === "unavailable";
}

const rowKeys = ["fiat", "fiat_scale", "fiat_minor", "money", "actual_amount", "actual_amount_raw",
  "trade_id", "external_order_id", "trade_type", "status", "delivery_state", "created_at", "expires_at"] as const;

function row(raw: unknown): OriginalCurrencyOrder | undefined {
  if (!exact(raw, rowKeys) || !trade(raw.trade_id) || !opaque(raw.external_order_id) || raw.trade_type !== "usdt.bep20" ||
      !paymentState(raw.status) || !deliveryState(raw.delivery_state, raw.status) ||
      !utc(raw.created_at) || !utc(raw.expires_at) || Date.parse(raw.expires_at) - Date.parse(raw.created_at) !== 20 * 60_000 ||
      !fiatCode(raw.fiat) || raw.fiat_scale !== scales[raw.fiat] || !positive(raw.fiat_minor, 29 + scales[raw.fiat]) ||
      raw.money !== toMajor(raw.fiat_minor, scales[raw.fiat]) || !positive(raw.actual_amount_raw, 78) ||
      typeof raw.actual_amount !== "string" || /^(?:0|[1-9][0-9]*)\.[0-9]{2}$/u.exec(raw.actual_amount)?.[0] !== raw.actual_amount ||
      raw.actual_amount.length > 66 || BigInt(raw.actual_amount_raw) > maxAtomic ||
      BigInt(raw.actual_amount.replace(".", "")) * 10n ** 16n !== BigInt(raw.actual_amount_raw)) return;
  return Object.freeze({ tradeID: raw.trade_id, externalID: raw.external_order_id, fiat: raw.fiat,
    money: raw.money, payable: raw.actual_amount, payment: raw.status, delivery: raw.delivery_state,
    createdAt: raw.created_at, expiresAt: raw.expires_at });
}

type Cursor = Readonly<{ createdAt: string; tradeID: string }>;
function cursor(project: string, value: string): Cursor | undefined {
  if (!captureID(project) || typeof value !== "string" || value.length > 120 || /^[A-Za-z0-9_-]+$/u.exec(value)?.[0] !== value) return;
  try {
    const raw = atob(value.replace(/-/gu, "+").replace(/_/gu, "/"));
    if (btoa(raw).replace(/\+/gu, "-").replace(/\//gu, "_").replace(/=+$/u, "") !== value) return;
    const parts = raw.split("|");
    if (parts.length !== 3 || parts[0] !== project || !utc(parts[1]) || !trade(parts[2])) return;
    return { createdAt: parts[1], tradeID: parts[2] };
  } catch { return; }
}
function older(current: Cursor, before: Cursor) {
  return current.createdAt < before.createdAt || (current.createdAt === before.createdAt && current.tradeID < before.tradeID);
}

export function originalCurrencyQuery(project: string, after: string | undefined): string | undefined {
  if (!captureID(project) || (after !== undefined && !cursor(project, after))) return;
  return "?limit=" + originalCurrencyPageSize + (after === undefined ? "" : "&cursor=" + after);
}
export function originalCurrencyTrade(value: string): string | undefined {
  return trade(value) ? value : undefined;
}
export function decodeOriginalCurrencyPage(value: unknown, project: string, after?: string): OriginalCurrencyPage | undefined {
  if (!originalCurrencyQuery(project, after) || !exact(value, ["orders", "next_cursor"]) ||
      !Array.isArray(value.orders) || value.orders.length > originalCurrencyPageSize) return;
  let prior = after === undefined ? undefined : cursor(project, after);
  const rows: OriginalCurrencyOrder[] = [], seen = new Set<string>();
  for (const entry of value.orders) {
    const item = row(entry);
    if (!item || seen.has(item.tradeID) || (prior && !older(item, prior))) return;
    rows.push(item);
    seen.add(item.tradeID);
    prior = item;
  }
  const next = value.next_cursor;
  if (next !== null) {
    if (typeof next !== "string" || rows.length !== originalCurrencyPageSize) return;
    const key = cursor(project, next);
    if (!key || !prior || key.tradeID !== prior.tradeID || key.createdAt !== prior.createdAt) return;
  }
  return Object.freeze({ rows: Object.freeze(rows), next });
}
export function decodeOriginalCurrencyOrder(value: unknown, expectedTrade: string): OriginalCurrencyOrder | undefined {
  const item = row(value);
  return item?.tradeID === expectedTrade ? item : undefined;
}

const checkoutKeys = ["schema", "trade_id", "status", "trade_type", "chain_id", "token_contract",
  "asset", "asset_decimals", "fiat", "money", "minor", "scale", "rate", "rate_unit", "recipient",
  "actual_amount", "actual_amount_raw", "created_at_utc", "expired_at_utc", "external_order_id",
  "payment_url", "callback_profile"] as const;

export function shareableOriginalOrder(item: OriginalCurrencyOrder) {
  return item.payment === "waiting" || (item.payment === "paid" &&
    (item.delivery === "acknowledged" || item.delivery === "pending" || item.delivery === "retry"));
}

// The history and saved checkout are independent owner reads. The second
// response must supply the exact buyer URL and agree with every saved term.
export function originalCheckout(value: unknown, item: OriginalCurrencyOrder, origin: string) {
  if (!shareableOriginalOrder(item) || !ownerPaymentCheckoutOrigin(origin) ||
      !exact(value, ["code", "data"]) || value.code !== 200 || !exact(value.data, checkoutKeys)) return;
  const d = value.data;
  if (d.schema === "huetix-fixed-checkout-v2"
    ? item.fiat !== "RUB" || d.callback_profile !== "huetix-paid-v2"
    : d.schema !== "huetix-bsc-usdt-checkout-v3" || d.callback_profile !== "huetix-paid-v3") return;
  if (d.trade_id !== item.tradeID || d.external_order_id !== item.externalID || d.status !== item.payment ||
      d.payment_url !== origin + "/pay/checkout/" + item.tradeID ||
      d.created_at_utc !== item.createdAt || d.expired_at_utc !== item.expiresAt ||
      d.trade_type !== "usdt.bep20" || d.chain_id !== 56 || d.asset !== "USDT" || d.asset_decimals !== 18 ||
      d.token_contract !== USDT56 || typeof d.recipient !== "string" ||
      /^0x[0-9a-f]{40}$/u.exec(d.recipient)?.[0] !== d.recipient || d.recipient === USDT56 || /^0x0+$/.test(d.recipient) ||
      d.fiat !== item.fiat || d.scale !== scales[item.fiat] || d.money !== item.money ||
      d.minor !== item.money.replace(".", "").replace(/^0+/, "") ||
      d.actual_amount !== item.payable || d.actual_amount_raw !== (BigInt(item.payable.replace(".", "")) * 10n ** 16n).toString() ||
      !price(d.rate) || d.rate.replace(".", "").length > 64 || d.rate_unit !== item.fiat + "/USDT") return;
  return Object.freeze({ href: d.payment_url, recipient: d.recipient, rate: d.rate, schema: d.schema });
}
