// Browser-side checks for the provisional owner route; the server remains
// the authority for write permission, idempotence and committed checkout.
export interface OwnerPaymentIntent {
  readonly externalOrderID: string;
  readonly amount: string;
}

export interface OwnerPaymentCheckout {
  readonly tradeID: string;
  readonly checkoutURL: string;
}

export function ownerPaymentCheckoutOrigin(raw: unknown): string | undefined {
  if (typeof raw !== "string" || raw.length > 267 || /[^a-z0-9.:-]/.test(raw.slice(8)) ||
      !raw.startsWith("https://")) return;
  try {
    const url = new URL(raw);
    const host = url.hostname;
    const labels = host.split(".");
    if (url.origin !== raw || host.length > 253 || labels.length < 2 ||
        labels.some(part => !/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(part)) ||
        labels.every(part => /^(?:[0-9]+|0x[0-9a-f]+)$/.test(part)) ||
        ["localhost", "local", "internal", "home.arpa"].some(suffix => host === suffix || host.endsWith("." + suffix))) return;
    return raw;
  } catch { return; }
}

export function ownerPaymentIntent(externalOrderID: string, amount: string): OwnerPaymentIntent | undefined {
  // The stock protected Append rejects ampersand and equals as well as controls.
  if (!externalOrderID || externalOrderID.trim() !== externalOrderID || /[&=\p{Cc}\p{Cs}]/u.test(externalOrderID) ||
      new TextEncoder().encode(externalOrderID).length > 128 ||
      amount.length > 32 || /[^0-9.]/.test(amount) || !/^(0|[1-9][0-9]*)(\.[0-9]{1,2})?$/.test(amount)) return;
  const [whole, fraction = ""] = amount.split(".");
  const canonical = whole + "." + fraction.padEnd(2, "0");
  if (canonical !== "0.00" && canonical.length <= 32) return Object.freeze({ externalOrderID, amount: canonical });
}

function dataRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

export function ownerPaymentCheckout(response: unknown, approvedOrigin: string): OwnerPaymentCheckout | undefined {
  if (!ownerPaymentCheckoutOrigin(approvedOrigin) || !dataRecord(response)) return;
  const code = Object.getOwnPropertyDescriptor(response, "code")?.value;
  const body: unknown = Object.getOwnPropertyDescriptor(response, "data")?.value;
  if ((code !== 200 && code !== 201) || !dataRecord(body) || Object.keys(body).length !== 2) return;
  const tradeID: unknown = Object.getOwnPropertyDescriptor(body, "trade_id")?.value;
  if (typeof tradeID !== "string" || tradeID.length !== 18 || /[^a-zA-Z0-9]/.test(tradeID)) return;
  const checkoutURL = approvedOrigin + "/pay/checkout/" + tradeID;
  if (Object.getOwnPropertyDescriptor(body, "checkout_url")?.value === checkoutURL) return Object.freeze({ tradeID, checkoutURL });
}
