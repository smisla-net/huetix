import { bitcoinOrderMethod } from "../owner-cookie/bitcoin-receiver.ts";
import { isUTXONetwork, litecoinOrderMethod, utxoNetwork, utxoScript } from "./utxo-method.ts";

const keys = [
  "trade_id", "external_order_id", "trade_type", "payment_contract", "network", "crypto", "decimals", "fiat",
  "money", "rate", "amount", "amount_raw", "address", "address_raw", "payment_url", "checkout_url", "project_id",
  "payment_state", "delivery_state", "created_at", "confirmations", "required_confirmations", "issue",
] as const;
const detailKeys = [...keys, "expires_at", "tx_hash"] as const;
const issues = ["", "reorg", "source_unavailable", "ambiguous", "late", "orphaned"] as const;
const decimals = /^(0|[1-9][0-9]*)(?:\.([0-9]+))?$/;

function exactDecimal(value: unknown, maxFraction: number): value is string {
  if (typeof value !== "string" || value.length > 64 || !/[1-9]/u.test(value)) return false;
  const match = decimals.exec(value);
  return match?.[0] === value && (match[2]?.length ?? 0) <= maxFraction;
}

function atomicAmount(amount: string): bigint {
  const [whole, fraction = ""] = amount.split(".");
  return BigInt(whole + fraction.padEnd(8, "0"));
}

function count(value: unknown, min: number): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= min;
}

export function utxoOwnerTerms(value: unknown, detail: boolean) {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return;
  const data = value as Record<string, unknown>;
  const expected = detail ? detailKeys : keys;
  if (Object.keys(data).length !== expected.length || !expected.every(key => Object.hasOwn(data, key))) return;
  const { network, trade_type, payment_contract, crypto, decimals, fiat, money, rate, amount, amount_raw,
    address, address_raw, confirmations, required_confirmations, issue, payment_state } = data;
  if (!isUTXONetwork(network)) return;
  const profile = utxoNetwork(network);
  if (trade_type !== profile.method || payment_contract !== profile.contract || crypto !== profile.asset || decimals !== 8 || fiat !== "USD" ||
      !exactDecimal(money, 2) || !exactDecimal(rate, 63) || !exactDecimal(amount, 8) || typeof address !== "string" ||
      !count(confirmations, 0) || !count(required_confirmations, 1) ||
      (payment_state !== "waiting" && payment_state !== "paid" && payment_state !== "expired") ||
      data.checkout_url !== data.payment_url || typeof data.checkout_url !== "string") return;
  const issueCode = issues.find(allowed => allowed === issue);
  const script = utxoScript(address, network);
  const raw = atomicAmount(amount);
  if (issueCode === undefined || !script || script !== address_raw ||
      raw > profile.maxAtoms || raw.toString() !== amount_raw ||
      (payment_state === "paid" && issueCode === "" && confirmations < required_confirmations)) return;
  const terms = { address, addressRaw: script, amount, amountRaw: amount_raw, money, rate, issue: issueCode,
    confirmations, requiredConfirmations: required_confirmations, payment: payment_state } as const;
  if (network === "bitcoin:main" || network === "bitcoin:regtest") {
    return Object.freeze({ method: bitcoinOrderMethod, network, ...terms });
  }
  return Object.freeze({ method: litecoinOrderMethod, network, ...terms });
}

export type UTXOInvoiceTerms = NonNullable<ReturnType<typeof utxoOwnerTerms>>;
export type BitcoinInvoiceTerms = Extract<UTXOInvoiceTerms, { method: typeof bitcoinOrderMethod }>;
export type LitecoinInvoiceTerms = Extract<UTXOInvoiceTerms, { method: typeof litecoinOrderMethod }>;

export function bitcoinOwnerTerms(value: unknown, detail: boolean): BitcoinInvoiceTerms | undefined {
  const terms = utxoOwnerTerms(value, detail);
  return terms?.method === bitcoinOrderMethod ? terms : undefined;
}

export function canOpenUTXOCheckout(terms: UTXOInvoiceTerms): boolean {
  return terms.payment === "waiting" && terms.issue === "" && terms.confirmations === 0;
}

export function sameUTXOInvoice(left: UTXOInvoiceTerms, right: UTXOInvoiceTerms): boolean {
  return left.network === right.network && left.address === right.address && left.amountRaw === right.amountRaw &&
    left.money === right.money && left.rate === right.rate && left.requiredConfirmations === right.requiredConfirmations;
}
