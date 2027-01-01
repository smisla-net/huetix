import { ethereumNative, ethereumOrderContract, ethereumUSDC, ethereumUSDT, isEthereumMethod } from "./owner-cookie/ethereum-project.ts";
import { bitcoinOrderContract, bitcoinOrderMethod } from "./owner-cookie/bitcoin-receiver.ts";
import { exactPaymentIntent } from "./owner-cookie/payment-wire.ts";
import { isTRONMethod, tronOrderContract, tronTRX, tronUSDT } from "./owner-cookie/tron-project.ts";
import { isTONOrderMethod, nativeBNBOrderMethod, nativeTONOrderContract, nativeTONOrderMethod, normalizeOrderIntent,
  OrderFailure, usdcBSCOrderMethod, usdtTONOrderMethod, type OrderDetail } from "./gateway/orders.ts";
import { litecoinOrderContract, litecoinOrderMethod } from "./gateway/utxo-method.ts";

export const defaultInvoiceMethod = "usdt.bep20";
export const invoiceMethods = {
  [defaultInvoiceMethod]: "USDT · BSC",
  [usdcBSCOrderMethod]: "USDC · BSC",
  [nativeBNBOrderMethod]: "BNB · BSC",
  [usdtTONOrderMethod]: "USDT · TON",
  [nativeTONOrderMethod]: "GRAM · TON",
  [tronUSDT]: "USDT · TRON",
  [tronTRX]: "TRX · TRON",
  [ethereumUSDT]: "USDT · Ethereum",
  [ethereumUSDC]: "USDC · Ethereum",
  [ethereumNative]: "ETH · Ethereum",
  [bitcoinOrderMethod]: "BTC · Bitcoin",
  [litecoinOrderMethod]: "LTC · Litecoin",
} as const;
export type InvoiceMethod = keyof typeof invoiceMethods;

export type CreateInvoiceResult =
  | Readonly<{ kind: "invalid" | "conflict" | "unconfirmed" | "not-ready" | "capacity" }>
  | Readonly<{ kind: "saved"; detail: OrderDetail }>;

export function isInvoiceMethod(method: unknown): method is InvoiceMethod {
  return typeof method === "string" && Object.hasOwn(invoiceMethods, method);
}

export function invoiceIntent(reference: string, value: string) {
  if (!/^(0|[1-9][0-9]{0,28})(?:[.,][0-9]{1,2})?$/.test(value)) return;
  const [whole, decimals = ""] = value.replace(",", ".").split(".");
  return exactPaymentIntent(reference, whole + "." + decimals.padEnd(2, "0"));
}

export function invoiceCreateFields(method: Exclude<InvoiceMethod, typeof defaultInvoiceMethod> | undefined) {
  if (method === undefined) return {};
  const contract = isEthereumMethod(method) ? ethereumOrderContract : isTRONMethod(method) ? tronOrderContract :
    isTONOrderMethod(method) ? nativeTONOrderContract :
    method === bitcoinOrderMethod ? bitcoinOrderContract : method === litecoinOrderMethod ? litecoinOrderContract : undefined;
  return { trade_type: method, ...(contract ? { payment_contract: contract } : {}) };
}

function savedMethod(detail: OrderDetail) {
  return detail.method ?? detail.bnb?.method ?? detail.usdc?.method ?? detail.ton?.method ??
    detail.tron?.method ?? detail.ethereum?.method ?? defaultInvoiceMethod;
}

export function savedInvoice(detail: OrderDetail, projectID: string, checkoutOrigin: string,
  reference: string, amount: string, tradeID: string, method: InvoiceMethod, expectedHref?: string) {
  const href = checkoutOrigin + "/pay/checkout/" + tradeID;
  return detail.projectID === projectID && detail.tradeID === tradeID && detail.externalOrderID === reference &&
    normalizeOrderIntent({ externalOrderID: reference, amount: detail.money })?.amount === amount &&
    savedMethod(detail) === method && (!expectedHref || expectedHref === href) &&
    (detail.checkoutURL === null || detail.checkoutURL === href);
}

export function sameInvoiceTerms(before: OrderDetail, after: OrderDetail) {
  return savedMethod(before) === savedMethod(after) && before.bnb?.amountRaw === after.bnb?.amountRaw &&
    before.usdc?.amountRaw === after.usdc?.amountRaw && before.ton?.addressRaw === after.ton?.addressRaw &&
    before.ton?.amountRaw === after.ton?.amountRaw && before.ton?.memo === after.ton?.memo &&
    before.tron?.addressRaw === after.tron?.addressRaw && before.tron?.amountRaw === after.tron?.amountRaw &&
    before.ethereum?.addressRaw === after.ethereum?.addressRaw && before.ethereum?.amountRaw === after.ethereum?.amountRaw;
}

export function paymentFailure(error: unknown): CreateInvoiceResult {
  if (error instanceof OrderFailure) {
    const kind = error.kind;
    if (kind === "invalid" || kind === "conflict" || kind === "not-ready" || kind === "capacity") return { kind };
  }
  return { kind: "unconfirmed" };
}
