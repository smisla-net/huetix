import { readGatewayWire } from "./orders.ts";

export type TelegramDeliveryEvent = "invoice.created" | "payment.confirmed";
export const isTelegramDeliveryEvent = (value: unknown): value is TelegramDeliveryEvent =>
  value === "invoice.created" || value === "payment.confirmed";

export const telegramDeliveryStates = [
  "intent_only", "pending", "leased", "sending", "retry", "unknown", "provider_acknowledged", "failed", "revoked",
] as const;
type CountKey = typeof telegramDeliveryStates[number] | "captured" | "expired_leases";
export type TelegramDeliveryCounts = Readonly<Record<CountKey, number>>;

export type TelegramOrderDeliveryLease = Readonly<{
  current(): boolean;
  confirm(signal: AbortSignal): Promise<boolean>;
  request(event: TelegramDeliveryEvent, signal: AbortSignal): Promise<Response>;
}>;

const countKeys = ["captured", ...telegramDeliveryStates, "expired_leases"] as const;
const exact = (value: unknown, keys: readonly string[]): value is Record<string, unknown> =>
  value !== null && typeof value === "object" && !Array.isArray(value) &&
  Object.keys(value).length === keys.length && keys.every(key => Object.hasOwn(value, key));
const unavailable = () => new Error("telegram_delivery_read_unavailable");

function decode(value: unknown, event: TelegramDeliveryEvent): TelegramDeliveryCounts {
  if (!exact(value, ["code", "data"]) || value.code !== 200 ||
      !exact(value.data, ["event", ...countKeys]) || value.data.event !== event) throw unavailable();
  const counts = {} as Record<CountKey, number>;
  for (const key of countKeys) {
    const n = value.data[key];
    if (typeof n !== "number" || !Number.isInteger(n) || n < 0 || n > 16) throw unavailable();
    counts[key] = n;
  }
  if (telegramDeliveryStates.reduce((total, key) => total + counts[key], 0) !== counts.captured ||
      counts.expired_leases > counts.leased + counts.sending) throw unavailable();
  return Object.freeze(counts);
}

// Historical, project-scoped evidence only. Do not infer anything from an
// unavailable route, or retain errors or unexpected fields from the server.
export async function readTelegramOrderDelivery(
  lease: TelegramOrderDeliveryLease, event: TelegramDeliveryEvent, signal: AbortSignal,
): Promise<TelegramDeliveryCounts | null> {
  const live = () => !signal.aborted && lease.current();
  if (!live() || !isTelegramDeliveryEvent(event)) throw unavailable();
  const response = await lease.request(event, signal);
  if (!live() || response.type !== "basic" || response.redirected ||
      (response.status !== 200 && response.status !== 404)) {
    void response.body?.cancel().catch(() => undefined);
    throw unavailable();
  }
  let result: TelegramDeliveryCounts | null = null;
  if (response.status === 200) result = decode(await readGatewayWire(response, signal, 2048), event);
  else void response.body?.cancel().catch(() => undefined);
  if (!live() || !await lease.confirm(signal) || !live()) throw unavailable();
  return result;
}
