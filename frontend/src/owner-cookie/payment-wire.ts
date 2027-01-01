import { ownerPaymentCheckoutOrigin } from "../api/modules/project/owner-payment-contract.ts";
import type { OwnerSession } from "./transport.ts";

export type OwnerPaymentCapability = Readonly<{ kind: "ordinary-pg-owner-payment-v1"; ownerOrigin: string; checkoutOrigin: string }>;
export type OwnerPaymentIntent = Readonly<{ reference: string; amount: string }>;
export type OwnerCheckout = Readonly<{ tradeID: string; href: string }>;
type Failure = "invalid" | "conflict" | "unconfirmed";
export class OwnerPaymentFailure extends Error {
  readonly kind: Failure;
  constructor(kind: Failure) { super(kind); this.kind = kind; }
}

function exact(v: unknown, keys: readonly string[]): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v) &&
    Object.keys(v).length === keys.length && keys.every(k => Object.hasOwn(v, k));
}

// Decode only the dedicated authenticated server wire. This function has
// no fallback to a prop, header, DOM feature, build flag or storage.
export function admitPaymentCapability(value: unknown, expectedOwnerOrigin: string): OwnerPaymentCapability | undefined {
  if (!exact(value, ["kind", "owner_origin", "checkout_origin"]) || value.kind !== "ordinary-pg-owner-payment-v1" ||
      value.owner_origin !== expectedOwnerOrigin) return;
  const ownerOrigin = ownerPaymentCheckoutOrigin(expectedOwnerOrigin);
  const checkoutOrigin = ownerPaymentCheckoutOrigin(value.checkout_origin);
  if (!ownerOrigin || !checkoutOrigin) return;
  const owner = new URL(ownerOrigin);
  if (owner.port || owner.hostname === new URL(checkoutOrigin).hostname) return;
  return Object.freeze({ kind: "ordinary-pg-owner-payment-v1", ownerOrigin, checkoutOrigin });
}

const edgeSpace = /^[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]|[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]$/u;
export function exactPaymentIntent(reference: string, amount: string): OwnerPaymentIntent | undefined {
  if (!reference || reference.length > 128 || edgeSpace.test(reference) || /[&=\uFFFD\p{Cc}\p{Cs}]/u.test(reference) ||
      new TextEncoder().encode(reference).length > 128 || amount.length > 32 ||
      !/^(0|[1-9][0-9]{0,28})\.[0-9]{2}$/.test(amount) || amount === "0.00") return;
  return Object.freeze({ reference, amount });
}

export async function postOwnerPayment(
  projectID: string, session: OwnerSession, intent: OwnerPaymentIntent, checkoutOrigin: string, signal: AbortSignal,
  fetcher: typeof fetch = fetch, clock: () => number = Date.now
): Promise<OwnerCheckout> {
  const fail = () => new OwnerPaymentFailure("unconfirmed");
  if (signal.aborted || !/^prj_[0-9a-f]{32}$/.test(projectID) || !/^[a-f0-9]{64}$/.test(session.csrf) ||
      clock() >= session.expiresAt || ownerPaymentCheckoutOrigin(checkoutOrigin) !== checkoutOrigin ||
      !exactPaymentIntent(intent.reference, intent.amount)) throw fail();
  const controller = new AbortController();
  const stop = () => controller.abort();
  signal.addEventListener("abort", stop, { once: true });
  // Transport budget: server is independently capped at 18 seconds.
  // A timeout or cancel is NOT evidence that a payment was not created.
  const timer = setTimeout(stop, 20_000);
  try {
    const response = await fetcher("/api/admin/projects/" + projectID + "/payments", {
      method: "POST", mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
      headers: {
        "Accept": "application/json", "Content-Type": "application/json", "X-Huetix-CSRF": session.csrf
      },
      body: JSON.stringify({ external_order_id: intent.reference, amount: intent.amount }),
      signal: controller.signal
    });
    if (controller.signal.aborted || response.redirected ||
        response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase() !== "application/json") throw fail();
    const wire = await response.text();
    if (!wire || wire.length > 4096 || controller.signal.aborted) throw fail();
    const v: unknown = JSON.parse(wire);
    // The fixed Go response is compact JSON with optional final LF. Reject
    // duplicate/alternate spellings as well as unexpected keys.
    if (JSON.stringify(v) !== wire.trimEnd()) throw fail();
    if (exact(v, ["code", "error"]) && v.code === response.status && exact(v.error, ["code"])) {
      if (response.status === 400 && v.error.code === "invalid_request") throw new OwnerPaymentFailure("invalid");
      if (response.status === 409 && v.error.code === "payment_conflict") throw new OwnerPaymentFailure("conflict");
      throw fail(); // 403/404/503 can be delivered after dispatch.
    }
    if ((response.status !== 200 && response.status !== 201) || !exact(v, ["code", "data"]) ||
        v.code !== response.status || !exact(v.data, ["trade_id", "checkout_url"]) ||
        typeof v.data.trade_id !== "string" || !/^[A-Za-z0-9]{18}$/.test(v.data.trade_id)) throw fail();
    const href = checkoutOrigin + "/pay/checkout/" + v.data.trade_id;
    if (v.data.checkout_url !== href || clock() >= session.expiresAt) throw fail();
    return Object.freeze({ tradeID: v.data.trade_id, href });
  } catch (error) {
    if (error instanceof OwnerPaymentFailure) throw error;
    throw fail();
  } finally {
    clearTimeout(timer);
    signal.removeEventListener("abort", stop);
  }
}
