import { ethereumAddressHex, ethereumOrderContract, ethereumRail, isEthereumMethod } from "../owner-cookie/ethereum-project.ts";

const fields = [
  "trade_id", "trade_type", "network", "chain_id", "token_contract", "decimals", "crypto", "fiat",
  "money", "rate", "rate_unit", "quote_source", "quote_observed_at", "base_amount", "adjustment_amount",
  "amount", "amount_raw", "address", "address_raw", "amount_policy", "payment_contract", "memo_required",
  "memo", "status", "mode", "reselect", "created_at", "expired_at", "created_at_utc", "expired_at_utc",
  "external_order_id", "payment_url", "checkout_url"
];
const statuses = ["waiting", "paid", "expired", "cancelled"] as const;
const explorer = "https://etherscan.io/tx/";
export function ethereumTransactionHash(value: unknown): value is string {
  return typeof value === "string" && value.length === 66 && /^0x[0-9a-f]{64}$/.test(value) && !/^0x0{64}$/.test(value);
}
function decimal(value: unknown, scale: number): bigint | undefined {
  if (typeof value !== "string" || value.length > 80 ||
      /^(?:0|[1-9][0-9]*)(?:\.[0-9]+)?$/.exec(value)?.[0] !== value) return;
  const [whole, fractional = ""] = value.split(".");
  if (fractional.length <= scale) return BigInt(whole + fractional.padEnd(scale, "0"));
}
function timestamp(value: unknown, fractional: boolean): number | undefined {
  if (typeof value !== "string" || value.startsWith("0000-")) return;
  const m = /^([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\.([0-9]{0,8}[1-9]))?Z$/.exec(value);
  if (m?.[0] !== value || (!fractional && m[2])) return;
  const ms = Date.parse(m[1] + "Z");
  if (Number.isFinite(ms) && new Date(ms).toISOString().slice(0, 19) === m[1]) return ms / 1000;
}

export function ethereumOwnerProjection(value: unknown, view: "create" | "history" | "detail", projectID: string, origin: string) {
  if (typeof value !== "object" || !value || Array.isArray(value)) return;
  const d = value as Record<string, unknown>;
  if (!isEthereumMethod(d.trade_type) || typeof d.status !== "number" || ![1, 2, 3, 4].includes(d.status)) return;
  const rail = ethereumRail[d.trade_type];
  const paid = d.status === 2;
  const keys = [...fields, ...(paid ? ["tx_hash", "trade_url"] : []),
    ...(view === "create" ? [] : ["project_id", "payment_state", "delivery_state"]),
    ...(view === "detail" ? paid ? ["expires_at"] : ["expires_at", "tx_hash"] : [])];
  if (Object.keys(d).length !== keys.length || !keys.every(k => Object.hasOwn(d, k))) return;
  if (d.network !== "ethereum-mainnet" || d.chain_id !== 1 || d.token_contract !== rail.contract ||
      d.decimals !== rail.decimals || d.crypto !== rail.asset || d.fiat !== "USD" || d.rate_unit !== "USD/" + rail.asset ||
      d.quote_source !== rail.quote || d.amount_policy !== rail.policy ||
      d.payment_contract !== ethereumOrderContract || d.mode !== "fixed" || d.reselect !== false || d.memo_required !== false ||
      d.memo !== null || typeof d.trade_id !== "string" || d.trade_id.length !== 18 || !/^[A-Za-z0-9]{18}$/.test(d.trade_id) ||
      typeof d.external_order_id !== "string" || !(d.external_order_id.length && d.external_order_id.length <= 128) ||
      typeof d.checkout_url !== "string" || d.checkout_url !== origin + "/pay/checkout/" + d.trade_id ||
      d.payment_url !== d.checkout_url || (paid && (!ethereumTransactionHash(d.tx_hash) || d.trade_url !== explorer + d.tx_hash)) ||
      typeof d.address !== "string" || typeof d.address_raw !== "string" || ethereumAddressHex(d.address) !== d.address_raw ||
      typeof d.amount !== "string" || typeof d.money !== "string" || typeof d.amount_raw !== "string") return;
  const amount = decimal(d.amount, rail.decimals), base = decimal(d.base_amount, rail.decimals);
  const adjustment = decimal(d.adjustment_amount, rail.decimals);
  const usdCents = decimal(d.money, 2), rate = decimal(d.rate, 32);
  const step = 10n ** BigInt(rail.decimals - rail.stepDecimals);
  if (!amount || !base || adjustment === undefined || adjustment > 100n * step || adjustment % step !== 0n ||
      amount !== base + adjustment || amount >= 1n << 256n || d.amount_raw !== amount.toString() || !usdCents || !rate) return;
  // Rational half-up of (USD / USD-per-asset) in invoice steps:
  // 10^stepDecimals / 100 turns fiat cents into the unit being allocated.
  const steps = (2n * usdCents * 10n ** BigInt(32 + rail.stepDecimals - 2) + rate) / (2n * rate);
  if (base !== step * (steps > 0n ? steps : 1n)) return;
  const creation = timestamp(d.created_at_utc, false), expiry = timestamp(d.expired_at_utc, false);
  if (!creation || creation < 0 || expiry !== creation + 1_200 || d.expired_at !== expiry ||
      timestamp(d.quote_observed_at, true) === undefined) return;
  if (view === "create") {
    if (d.created_at !== creation) return;
  } else if (d.project_id !== projectID || d.payment_state !== statuses[d.status - 1] || d.created_at !== d.created_at_utc ||
      (view === "detail" && (d.expires_at !== d.expired_at_utc || (!paid && d.tx_hash !== null)))) return;
  return Object.freeze({ method: d.trade_type, address: d.address, addressRaw: d.address_raw, amount: d.amount, amountRaw: d.amount_raw,
    tradeID: d.trade_id, checkoutURL: d.checkout_url, reference: d.external_order_id, money: d.money });
}
export type EthereumInvoiceTerms = NonNullable<ReturnType<typeof ethereumOwnerProjection>>;
