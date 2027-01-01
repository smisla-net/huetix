import { hasOwnerNoStore } from "../owner-no-store.ts";
import { ethereumNative, ethereumUSDC, isEthereumMethod, type EthereumMethod } from "../owner-cookie/ethereum-project.ts";
import { bitcoinOrderMethod } from "../owner-cookie/bitcoin-receiver.ts";
import { utxoOwnerTerms, canOpenUTXOCheckout, sameUTXOInvoice,
  type BitcoinInvoiceTerms, type LitecoinInvoiceTerms, type UTXOInvoiceTerms } from "./bitcoin-wire.ts";
import { isUTXOMethod, type UTXOMethod } from "./utxo-method.ts";
import { ethereumOwnerProjection, ethereumTransactionHash, type EthereumInvoiceTerms } from "./ethereum-wire.ts";
import { isTRONMethod, type TRONMethod } from "../owner-cookie/tron-project.ts";
import { tronOwnerProjection, type TRONInvoiceTerms } from "./tron-wire.ts";
import { ownerPaymentCheckoutOrigin } from "../api/modules/project/owner-payment-contract.ts";
import { canonicalTONOwner } from "../owner-cookie/project-api.ts";

export const usdcBSCOrderMethod = "usdc.bep20";
export const nativeBNBOrderMethod = "bsc.bnb";
export const nativeBNBHistoryMethod = nativeBNBOrderMethod;
const usdcCallbackContract = "epusdt-bsc-usdc-v1";
const usdcBSCContract = "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d";

type USDCInvoiceTerms = Readonly<{ method: typeof usdcBSCOrderMethod; address: string; amount: string; amountRaw: string }>;
const usdcRecoveryStates = ["verifying", "source_unavailable", "history_unavailable", "range_unverified",
  "review_checkpoint", "unconfirmed", "catching_up", "primary_checked", "reserve_checked"] as const;
type USDCRecovery = typeof usdcRecoveryStates[number];
export type USDCReadiness = Readonly<{
  recovery?: USDCRecovery;
  enabled: boolean; address: string; enrolled: boolean; held: boolean; receivingReady: boolean; issuanceEnabled: boolean;
}>;
export type USDCControlsLease = Readonly<{
  current(): boolean;
  confirm(signal: AbortSignal): Promise<boolean>;
  request(enabled: boolean | undefined, signal: AbortSignal): Promise<Response>;
}>;
export type USDCReadinessReason = "address" | "disabled" | "held" | "verifying" | "paused" | "ready";
export class USDCSettingsFailure extends Error {
  readonly kind: "unavailable" | "uncertain" | "receiver" | "address" | "stale";
  constructor(kind: USDCSettingsFailure["kind"]) {
    super(kind);
    this.name = "USDCSettingsFailure";
    this.kind = kind;
  }
}

function validCanonicalBSCRecipient(address: unknown): address is string {
  return typeof address === "string" && address.length === 42 && /^0x[0-9a-f]{40}$/.test(address) &&
    !/^0x0{40}$/.test(address) && address !== usdcBSCContract && address !== "0x55d398326f99059ff775485246999027b3197955";
}

export type BNBReadiness = Readonly<{
  address: string; enabled: boolean; receivingReady: boolean; issuanceEnabled: boolean; callbackCompatible: boolean;
}>;
export type BNBReadinessLease = Readonly<{
  current(): boolean;
  confirm(signal: AbortSignal): Promise<boolean>;
  request(signal: AbortSignal): Promise<Response>;
}>;

function validNativeBNBRecipient(address: unknown): address is string {
  return validCanonicalBSCRecipient(address) && !/^0x0{36}/.test(address) &&
    address !== "0xbb4cdb9cbd36b01bd1cbaebf2de08d9173bc095c" &&
    address !== "0xfffffffffffffffffffffffffffffffffffffffe" &&
    address !== "0x0000f90827f1c53a10cb7a02335b175320002935";
}

export function canIssueNativeBNB(s: BNBReadiness | null | undefined): boolean {
  return !!s && s.enabled && s.receivingReady && s.issuanceEnabled && s.callbackCompatible;
}

export async function readNativeBNBReadiness(lease: BNBReadinessLease, signal: AbortSignal): Promise<BNBReadiness | null> {
  const live = () => lease.current() && !signal.aborted;
  if (!live()) throw new OrderFailure("stale");
  try {
    const response = await lease.request(signal);
    if (response.status === 404 || !live()) {
      void response.body?.cancel().catch(() => undefined);
      if (live() && await lease.confirm(signal) && live()) return null;
      throw new OrderFailure("stale");
    }
    const body = await readWire(response, signal, wireLimit);
    if (!live() || !await lease.confirm(signal) || !live()) throw new OrderFailure("stale");
    const data = envelope(body, response.status);
    if (response.status !== 200 ||
        !exact(data, ["trade_type", "network", "address", "enabled", "receiving_ready", "issuance_enabled", "callback_compatible"]) ||
        data.trade_type !== nativeBNBOrderMethod || data.network !== "bsc" || !validNativeBNBRecipient(data.address) ||
        typeof data.enabled !== "boolean" || typeof data.receiving_ready !== "boolean" ||
        typeof data.issuance_enabled !== "boolean" || typeof data.callback_compatible !== "boolean") {
      throw new OrderFailure("unavailable");
    }
    return Object.freeze({ address: data.address, enabled: data.enabled, receivingReady: data.receiving_ready,
      issuanceEnabled: data.issuance_enabled, callbackCompatible: data.callback_compatible });
  } catch (error) {
    if (!live()) throw new OrderFailure("stale");
    if (error instanceof OrderFailure) throw error;
    throw new OrderFailure("unavailable");
  }
}

export function usdcReadinessReason(s: USDCReadiness): USDCReadinessReason {
  if (!s.address) return "address";
  if (!s.enabled) return "disabled";
  if (s.held) return "held";
  if (!s.enrolled || !s.receivingReady) return "verifying";
  if (!s.issuanceEnabled) return "paused";
  return "ready";
}

export function canIssueUSDC(s: USDCReadiness | null | undefined): boolean {
  return !!s && usdcReadinessReason(s) === "ready";
}

export function usdcSettingsBody(enabled: boolean): string {
  return JSON.stringify({ enabled, ...(enabled ? { callback_contract: usdcCallbackContract } : {}) });
}

function decodeUSDCReadiness(data: unknown): USDCReadiness | undefined {
  const keys = ["enabled", "address", "enrolled", "held", "receiving_ready", "issuance_enabled"];
  const extended = exact(data, [...keys, "recovery"]);
  if ((!exact(data, keys) && !extended) ||
      (data.address !== "" && !validCanonicalBSCRecipient(data.address)) ||
      typeof data.enabled !== "boolean" || typeof data.enrolled !== "boolean" || typeof data.held !== "boolean" ||
      typeof data.receiving_ready !== "boolean" || typeof data.issuance_enabled !== "boolean" ||
      (data.receiving_ready && (!data.address || !data.enrolled || data.held))) return;
  const recovery = extended ? usdcRecoveryStates.find(value => value === data.recovery) : undefined;
  if (extended && (!recovery || data.receiving_ready || data.issuance_enabled ||
      (recovery !== "verifying" && (data.held || !data.enrolled || !data.address)))) return;
  return Object.freeze({
    ...(recovery ? { recovery } : {}),
    enabled: data.enabled, address: data.address, enrolled: data.enrolled, held: data.held,
    receivingReady: data.receiving_ready, issuanceEnabled: data.issuance_enabled
  });
}

export function createUSDCControls(lease: USDCControlsLease) {
  async function request<T>(enabled: boolean | undefined, signal: AbortSignal, decode: (data: unknown) => T | undefined): Promise<T | null> {
    const live = () => lease.current() && !signal.aborted;
    if (!live()) throw new USDCSettingsFailure("stale");
    const writing = enabled !== undefined;
    try {
      const response = await lease.request(enabled, signal);
      if (!live() || (response.status === 404 && !writing)) {
        void response.body?.cancel().catch(() => undefined);
        if (live() && await lease.confirm(signal) && live()) return null;
        throw new USDCSettingsFailure("stale");
      }
      const value = await readWire(response, signal, wireLimit);
      if (!live() || !await lease.confirm(signal) || !live()) throw new USDCSettingsFailure("stale");
      const code = errorCode(value, response.status);
      if (response.status === 403 && code === "auth.session_expired") throw new USDCSettingsFailure("stale");
      if (response.status === 409 && code === "usdc_receiver_not_qualified") throw new USDCSettingsFailure("receiver");
      if (response.status === 409 && code === "usdc_project_not_configured") throw new USDCSettingsFailure("address");
      const data = response.status === 200 && decode(envelope(value, 200));
      if (data) return data;
      throw new USDCSettingsFailure(writing && code !== "payment_not_ready" ? "uncertain" : "unavailable");
    } catch (error) {
      if (!live()) throw new USDCSettingsFailure("stale");
      if (error instanceof USDCSettingsFailure) throw error;
      throw new USDCSettingsFailure(writing ? "uncertain" : "unavailable");
    }
  }
  return Object.freeze({
    read: (signal: AbortSignal) => request(undefined, signal, decodeUSDCReadiness),
    async save(enabled: boolean, signal: AbortSignal) {
      const saved = await request(enabled, signal, data =>
        exact(data, ["enabled", "version"]) && data.enabled === enabled &&
        typeof data.version === "number" && Number.isSafeInteger(data.version) && data.version >= 0
          ? { enabled: data.enabled } : undefined);
      if (!saved) throw new USDCSettingsFailure("uncertain");
      // Read-only reconciliation under the original lease; never repeat a
      // write automatically if its response or commit remains uncertain.
      let observed: USDCReadiness | null;
      try { observed = await request(undefined, signal, decodeUSDCReadiness); }
      catch (error) {
        if (error instanceof USDCSettingsFailure && error.kind === "stale") throw error;
        throw new USDCSettingsFailure("uncertain");
      }
      if (!observed || observed.enabled !== enabled) throw new USDCSettingsFailure("uncertain");
      return observed;
    }
  });
}

export const nativeTONOrderMethod = "ton.gram";
export const usdtTONOrderMethod = "usdt.ton";
export const nativeTONOrderContract = "ton-memo-v1";
const tonUSDTMaster = "EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs";

type TONOrderMethod = typeof nativeTONOrderMethod | typeof usdtTONOrderMethod;
type TonInvoiceTerms = Readonly<{ method: TONOrderMethod; address: string; addressRaw: string; amount: string; amountRaw: string; memo: string }>;
export type OrderIntent = Readonly<{ externalOrderID: string; amount: string; method?: EthereumMethod | TRONMethod | TONOrderMethod | typeof usdcBSCOrderMethod | typeof nativeBNBOrderMethod | UTXOMethod }>;
export type OrderRequest =
  | Readonly<{ kind: "create"; intent: OrderIntent }>
  | Readonly<{ kind: "evidence"; externalOrderID: string }>
  | Readonly<{ kind: "list"; limit?: number; cursor?: string }>
  | Readonly<{ kind: "detail"; tradeID: string }>
  | Readonly<{ kind: "diagnostics"; tradeID: string }>;

export type OrderLease = Readonly<{
  projectID: string;
  checkoutOrigin: string;
  current(): boolean;
  confirm(signal: AbortSignal): Promise<boolean>;
  // The authenticated session transport owns cookie/CSRF, same-origin URL
  // validation, closed endpoint selection and the request deadline.
  request(op: OrderRequest, signal: AbortSignal): Promise<Response>;
}>;

export type OrderPaymentState = "waiting" | "paid" | "expired" | "cancelled";
export type OrderDeliveryState = "not_started" | "pending" | "retry" | "acknowledged" | "stopped" | "unavailable";
export type OrderEvidence = Readonly<{
  projectID: string;
  externalOrderID: string;
  tradeID: string;
  payment: OrderPaymentState;
  delivery: OrderDeliveryState;
  /** Present only for an explicitly typed external-reference lookup. */
  method?: OrderIntent["method"];
  bitcoin?: BitcoinInvoiceTerms;
  litecoin?: LitecoinInvoiceTerms;
}>;

export function orderEvidenceMatchesIntent(evidence: OrderEvidence,
  expected: Readonly<Pick<OrderIntent, "externalOrderID" | "method"> & { projectID: string }>): boolean {
  return evidence.projectID === expected.projectID && evidence.externalOrderID === expected.externalOrderID &&
    evidence.method === expected.method;
}

export type OrderHistoryQuery = Readonly<{ limit?: number; cursor?: string }>;
export type OrderHistoryRow = OrderEvidence & Readonly<{
  /** Saved USD and exact payment amount text. Neither is rounded. */
  money: string;
  amount: string;
  address: string;
  createdAt: string;
  tron?: TRONInvoiceTerms;
  ethereum?: EthereumInvoiceTerms;
  ton?: TonInvoiceTerms;
  usdc?: USDCInvoiceTerms;
  bnb?: Readonly<{ method: typeof nativeBNBHistoryMethod; amountRaw: string }>;
  checkoutURL: string | null;
}>;
export type OrderDetail = OrderHistoryRow & Readonly<{
  expiresAt: string;
  txHash: string | null;
}>;
type EthereumWebhookFailure = "http_rejected" | "transport_error" | "destination_denied";
// A newer verified booking invalidates the old payment link, but the owner
// still reloads Details to display authoritative payment and webhook state.
export class EthereumBookingChanged extends Error {
  constructor() {
    super("Reload the saved order");
    this.name = "EthereumBookingChanged";
  }
}

export type EthereumWebhookEvidence = Readonly<{
  state: "queued" | "pending" | "sending" | "retry" | "acknowledged" | "network_confirmed" | "not_recorded";
  includedAt?: string;
  lastFailure?: EthereumWebhookFailure;
  scheduledRetryAt?: string;
  acknowledgedAt?: string;
}>;

export type OrderHistoryPage = Readonly<{
  orders: readonly OrderHistoryRow[];
  nextCursor: string | null;
}>;
export type OrderReceipt = Readonly<{
  projectID: string;
  externalOrderID: string;
  /** Exact canonical USD requested by the owner, not the assigned USDT. */
  amount: string;
  tradeID: string;
  checkoutURL: string;
  tron?: TRONInvoiceTerms;
  ethereum?: EthereumInvoiceTerms;
  bitcoin?: BitcoinInvoiceTerms;
  litecoin?: LitecoinInvoiceTerms;
  ton?: TonInvoiceTerms;
  usdc?: USDCInvoiceTerms;
  /** True for first issue (201), false for an idempotent replay (200). */
  created: boolean;
}>;

export type OrderFailureKind = "invalid" | "conflict" | "capacity" | "not-ready" | "unconfirmed" | "unavailable" | "stale";

function validOwnerRequestID(value: unknown): value is string {
  // Fetch coalesces repeated field lines with a comma. Accept only one
  // canonical server ID; never retain the joined header or raw body.
  return typeof value === "string" && value.length === 32 && /^[0-9a-f]{32}$/.test(value);
}

export class OrderFailure extends Error {
  readonly kind: OrderFailureKind;
  declare readonly requestID?: string;

  constructor(kind: OrderFailureKind, requestID?: string) {
    super(kind);
    this.name = "OrderFailure";
    this.kind = kind;
    if (kind !== "stale" && validOwnerRequestID(requestID)) {
      Object.defineProperty(this, "requestID", { value: requestID });
    }
  }
}

// Only a recognized temporary history failure permits a continuation.
export class OrderHistoryUnavailable extends OrderFailure {
  constructor(requestID?: string) { super("unavailable", requestID); }
}

// Only an exact stock detail-read 503 can be handed off from the Orders
// screen. Other failures retain their existing message and metadata behavior.
export class OrderDetailUnavailable extends OrderFailure {
  constructor(requestID: string) { super("unavailable", requestID); }
}

// Same edge whitespace as strings.TrimSpace; order IDs otherwise retain the
// spelling passed to the provider, including '&' and '='.
const edgeSpace = /^[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]|[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]$/u;
const usd = /^(0|[1-9][0-9]{0,28})(?:\.([0-9]{1,2}))?$/;
const encoder = new TextEncoder();

function validStoredReference(value: unknown): value is string {
  return typeof value === "string" && value.length > 0 && value.length <= 128 &&
    encoder.encode(value).length <= 128 && !edgeSpace.test(value) && !/[\p{Cc}\p{Cs}]/u.test(value);
}

function validReference(value: unknown): value is string {
  // The create handler also excludes RuneError after JSON string decoding.
  return validStoredReference(value) && !value.includes("\uFFFD");
}

export function isTONOrderMethod(value: unknown): value is TONOrderMethod {
  return value === nativeTONOrderMethod || value === usdtTONOrderMethod;
}

function isCompactOwnerEvidenceMethod(value: unknown): value is TONOrderMethod | typeof usdcBSCOrderMethod | typeof nativeBNBOrderMethod {
  return isTONOrderMethod(value) || value === usdcBSCOrderMethod || value === nativeBNBOrderMethod;
}

export function normalizeOrderIntent(input: OrderIntent): OrderIntent | undefined {
  if (!validReference(input?.externalOrderID) || typeof input.amount !== "string" || input.amount.length > 32 ||
      (input.method !== undefined && !isTRONMethod(input.method) && !isTONOrderMethod(input.method) &&
        !isEthereumMethod(input.method) && input.method !== usdcBSCOrderMethod &&
        input.method !== nativeBNBOrderMethod && !isUTXOMethod(input.method))) return;
  const match = usd.exec(input.amount);
  if (!match || match[0] !== input.amount) return;
  const amount = match[1] + "." + (match[2] ?? "").padEnd(2, "0");
  if (amount !== "0.00") return Object.freeze({ externalOrderID: input.externalOrderID, amount,
    ...(input.method ? { method: input.method } : {}) });
}

function exact(value: unknown, keys: readonly string[]): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value) &&
    Object.keys(value).length === keys.length && keys.every(key => Object.hasOwn(value, key));
}

function validTradeID(value: unknown): value is string {
  return typeof value === "string" && value.length === 18 && /^[A-Za-z0-9]+$/.test(value);
}

function envelope(value: unknown, status: number): unknown {
  if (exact(value, ["code", "data"]) && value.code === status) return value.data;
}

function errorCode(value: unknown, status: number): unknown {
  if (exact(value, ["code", "error"]) && value.code === status && exact(value.error, ["code"])) return value.error.code;
}

function classify(kind: OrderRequest["kind"], status: number, value: unknown): OrderFailureKind {
  const code = errorCode(value, status);
  if (status === 400 && (code === "invalid_request" || (kind === "create" && code === "memo_contract_required"))) return "invalid";
  if (status === 403 && code === "auth.session_expired") return "stale";
  if (kind === "create") {
    if (status === 409 && (code === "payment_conflict" || code === "intent_conflict")) return "conflict";
    if (status === 409 && code === "amount_capacity_exhausted") return "capacity";
    if (status === 503 && code === "payment_not_ready") return "not-ready";
    // Missing/malformed response, timeout, and payment_unconfirmed may
    // follow commit. Never automatically repeat the order.
    return "unconfirmed";
  }
  return "unavailable";
}

const maxHistoryPage = 100, defaultHistoryPage = 25;
const historyFields = ["project_id", "external_order_id", "trade_id", "money", "amount", "address",
  "payment_state", "delivery_state", "created_at", "checkout_url"] as const;
const detailFields = [...historyFields, "expires_at", "tx_hash"];
const tonHistoryFields = ["trade_type", "network", "crypto", "decimals", "address_raw", "amount_raw", "memo", "payment_contract"] as const;
const tonReceiptFields = ["trade_id", "checkout_url", "external_order_id", "trade_type", "mode", "network", "network_global_id",
  "chain_id", "token_contract", "fiat", "crypto", "money", "rate", "rate_unit", "address", "address_raw", "amount", "amount_raw",
  "decimals", "amount_policy", "matching_policy", "payment_contract", "memo", "memo_required", "payment_uri",
  "created_at", "expired_at", "status", "payment_url", "reselect"] as const;
const chain56AssetFields = ["trade_type", "network", "crypto", "chain_id", "token_contract", "decimals", "amount_raw"] as const;
const usdcReceiptFields = ["trade_id", "checkout_url", "external_order_id", "mode", "fiat", "money", "rate", "rate_unit", "address",
  "amount", "amount_policy", "created_at", "expired_at", "status", "payment_url", "reselect", ...chain56AssetFields] as const;
const timestamp = /^([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\.([0-9]{0,8}[1-9]))?Z$/;
const decimal = /^(?:0|[1-9][0-9]*)(?:\.([0-9]+))?$/;

function validTimestamp(value: unknown): value is string {
  if (typeof value !== "string") return false;
  const m = timestamp.exec(value);
  if (!m || m[0] !== value || m[1].startsWith("0000-")) return false;
  const seconds = Date.parse(m[1] + "Z");
  return Number.isFinite(seconds) && new Date(seconds).toISOString().slice(0, 19) === m[1];
}

// Compare UTC chronology without dropping fractional precision in the display
// or relying on locale/collation for Go's optional fractional part.
function timestampKey(value: string): string {
  return value.slice(0, 19) + value.slice(19, -1).slice(1).padEnd(9, "0");
}

export function canReadBSCWebhookEvidence(detail: OrderDetail | undefined): boolean {
  // The ordinary untagged history projection is BSC USDT. Other rail terms
  // remain on their existing views, and no unbooked order reads this panel.
  return !!detail && detail.payment === "paid" && detail.delivery === "retry" &&
    !detail.bnb && !detail.usdc && !detail.ton && !detail.tron && !detail.ethereum && !detail.bitcoin && !detail.litecoin;
}

function invoiceWebhookEvidence(data: unknown, detail: OrderDetail,
  method: EthereumMethod | "usdt.bep20"): EthereumWebhookEvidence | undefined {
  if (!exact(data, ["trade_id", "method", "payment_state", "issued_at", "expires_at", "booking_state",
    "inclusion", "callback"]) || data.trade_id !== detail.tradeID || data.method !== method ||
      data.issued_at !== detail.createdAt || data.expires_at !== detail.expiresAt ||
      data.payment_state !== detail.payment) return;
  // An unbooked invoice has no webhook. Only delegated ETH can carry a
  // finalized retained-value proof ahead of booking, including after expiry.
  if (detail.payment !== "paid") {
    if (detail.payment === "cancelled" || data.booking_state !== "not_recorded" ||
        data.callback !== null || !exact(data.inclusion, ["state"])) return;
    const state = data.inclusion.state;
    if (state === "not_recorded" || (state === "network_confirmed" && data.method === "ethereum.eth"))
      return Object.freeze({ state });
    return;
  }
  if (data.booking_state !== "recorded" || !exact(data.inclusion, ["state", "included_at"]) ||
      data.inclusion.state !== "recorded" || !validTimestamp(data.inclusion.included_at) ||
      data.inclusion.included_at.length !== 20 || timestampKey(data.inclusion.included_at) < timestampKey(detail.createdAt) ||
      timestampKey(data.inclusion.included_at) >= timestampKey(detail.expiresAt)) return;
  const includedAt = data.inclusion.included_at;
  const c = data.callback;
  if (!c || typeof c !== "object" || Array.isArray(c)) return;
  const w = c as Record<string, unknown>;
  const bsc = method === "usdt.bep20";
  // Stock BSC diagnostics carries an internal effect ID, unlike Ethereum.
  // Validate it as wire identity but never return it as view data.
  if (bsc && (typeof w.event_id !== "string" || !/^[0-9a-f]{64}$/.test(w.event_id) || w.event_id.length !== 64)) return;
  const identity = bsc ? ["state", "event_id"] as const : ["state"] as const;
  if (exact(c, identity) && c.state === "queued") return Object.freeze({ state: "queued", includedAt });
  const state = w.state, claims = w.claim_count, last = w.last_recorded_failure;
  const lastFailure = last === "http_rejected" || last === "transport_error" || last === "destination_denied" ? last : undefined;
  if (typeof claims !== "number" || !Number.isSafeInteger(claims) || claims < 0) return;
  const measured = [...identity, "claim_count"] as const;
  if (state === "pending" && claims === 0 && exact(w, measured)) return Object.freeze({ state, includedAt });
  if (claims === 0) return;
  if (state === "sending" && exact(w, lastFailure ? [...measured, "last_recorded_failure"] : measured)) {
    return Object.freeze({ state, includedAt, ...(lastFailure ? { lastFailure } : {}) });
  }
  if (state === "retry" && lastFailure && exact(w, [...measured, "last_recorded_failure", "scheduled_retry_at"]) &&
      validTimestamp(w.scheduled_retry_at)) return Object.freeze({ state, includedAt, lastFailure, scheduledRetryAt: w.scheduled_retry_at });
  if (state === "acknowledged" && exact(w, [...measured, "acknowledged_at"]) && validTimestamp(w.acknowledged_at)) {
    return Object.freeze({ state, includedAt, acknowledgedAt: w.acknowledged_at });
  }
}

function validStoredMoney(value: unknown, decimals?: number): value is string {
  if (typeof value !== "string" || value.length > 80 || !/[1-9]/.test(value)) return false;
  const m = decimal.exec(value);
  return !!m && m[0] === value && (decimals === undefined || !/[1-9]/.test((m[1] ?? "").slice(decimals)));
}

function paymentAndDelivery(payment: unknown, delivery: unknown) {
  if ((payment === "waiting" || payment === "expired" || payment === "cancelled") && delivery === "not_started") {
    return { payment, delivery } as const;
  }
  if (payment === "paid" && (delivery === "pending" || delivery === "retry" || delivery === "acknowledged" ||
      delivery === "stopped" || delivery === "unavailable")) return { payment, delivery } as const;
}

function validDetailEffect(row: OrderHistoryRow, hash: unknown): hash is string | null {
  // Only Paid emits a lowercase hash from a matching
  // native effect. Neither stored terms nor callback ACK stands in for it.
  if (row.bnb) {
    if (row.payment !== "paid") return hash === null;
    return typeof hash === "string" && hash.length === 66 &&
      /^0x[0-9a-f]{64}$/.test(hash) && !/^0x0{64}$/.test(hash);
  }
  if (row.ethereum) return row.payment === "paid" ? ethereumTransactionHash(hash) : hash === null;
  if (row.tron || row.bitcoin || row.litecoin) return row.payment === "paid" ? typeof hash === "string" && /^[0-9a-f]{64}$/.exec(hash)?.[0] === hash && !/^0{64}$/.test(hash) : hash===null;
  if (hash === null) return true;
  if (row.payment !== "paid" || typeof hash !== "string") return false;
  return row.ton ? /^[0-9a-f]{64}$/.exec(hash)?.[0] === hash && !/^0{64}$/.test(hash) :
    hash.length === 66 && /^0x[0-9a-fA-F]+$/.test(hash) && !/^0x0{64}$/.test(hash);
}

function historyRow(data: Record<string, unknown>, projectID: string, origin: string, tron?: TRONInvoiceTerms,
                    ethereum?: EthereumInvoiceTerms, utxo?: UTXOInvoiceTerms): OrderHistoryRow | undefined {
  const checkoutURL = data.checkout_url;
  const ton = tonTerms(data), usdc = usdcTerms(data);
  const bnb = bnbHistoryTerms(data);
  const bsc = data.trade_type === undefined && validStoredMoney(data.amount, 18) &&
     typeof data.address === "string" && data.address.length === 42 && /^0x[0-9a-fA-F]+$/.test(data.address) &&
     !/^0x0{40}$/.test(data.address);
  if (data.project_id !== projectID || !validStoredReference(data.external_order_id) || !validTradeID(data.trade_id) ||
      !validStoredMoney(data.money) || (!ethereum && !tron && !ton && !usdc && !bnb && !bsc && !utxo) || typeof data.amount !== "string" ||
      typeof data.address !== "string" || !validTimestamp(data.created_at) ||
      (checkoutURL !== null && (typeof checkoutURL !== "string" ||
        checkoutURL !== origin + "/pay/checkout/" + data.trade_id))) return;
  const state = paymentAndDelivery(data.payment_state, data.delivery_state);
  if (state) {
    return Object.freeze({ ...state, projectID, externalOrderID: data.external_order_id, tradeID: data.trade_id,
      money: data.money, amount: data.amount, address: data.address, createdAt: data.created_at,
      checkoutURL: utxo && !canOpenUTXOCheckout(utxo) ? null : checkoutURL,
      ...(utxo?.method === bitcoinOrderMethod ? { bitcoin: utxo, method: utxo.method } :
        utxo ? { litecoin: utxo, method: utxo.method } : {}),
      ...(ethereum ? { ethereum } : {}), ...(tron ? { tron } : {}), ...(ton ? { ton } : {}), ...(usdc ? { usdc } : {}), ...(bnb ? { bnb } : {}) });
  }
}

function utxoRow(data: unknown, projectID: string, origin: string, detail = false) {
  const terms = utxoOwnerTerms(data, detail);
  if (terms) return historyRow(data as Record<string, unknown>, projectID, origin, undefined, undefined, terms);
}

export function orderUTXO(order?: Readonly<{ bitcoin?: BitcoinInvoiceTerms; litecoin?: LitecoinInvoiceTerms }>): UTXOInvoiceTerms | undefined {
  return order?.bitcoin ?? order?.litecoin;
}

export function matchesUTXOSnapshot(before: OrderEvidence, after: OrderDetail): boolean {
  const a = orderUTXO(before), b = orderUTXO(after);
  return !!a && !!b && sameUTXOInvoice(a, b) &&
    before.projectID === after.projectID && before.tradeID === after.tradeID &&
    before.externalOrderID === after.externalOrderID &&
    (before.payment === after.payment || before.payment === "waiting" ||
      (before.payment === "expired" && after.payment === "paid"));
}

// Shared saved terms for the order history and owner detail.
// They never grant an issuance or checkout capability.
function bnbHistoryTerms(data: Record<string, unknown>): OrderHistoryRow["bnb"] {
  if (data.trade_type !== nativeBNBHistoryMethod || data.network !== "bsc" || data.crypto !== "BNB" ||
      data.chain_id !== 56 || data.token_contract !== null || data.decimals !== 18 ||
      !validCanonicalBSCRecipient(data.address) || !validStoredMoney(data.amount, 18) ||
      typeof data.money !== "string" || usd.exec(data.money)?.[0] !== data.money ||
      typeof data.amount_raw !== "string" || /^[1-9][0-9]{0,77}$/.exec(data.amount_raw)?.[0] !== data.amount_raw) return;
  const wei = BigInt(data.amount_raw);
  if (wei >= 1n << 256n || wei % 10_000_000_000n !== 0n) return;
  const [whole, fraction = ""] = data.amount.split(".");
  if (fraction.length > 18 || BigInt(whole + fraction.padEnd(18, "0")) !== wei) return;
  return Object.freeze({ method: nativeBNBHistoryMethod, amountRaw: data.amount_raw });
}

function tonTerms(data: Record<string, unknown>): TonInvoiceTerms | undefined {
  const method = data.trade_type;
  if (!isTONOrderMethod(method)) return;
  const decimals = method === usdtTONOrderMethod ? 6 : 9;
  const crypto = method === usdtTONOrderMethod ? "USDT" : "GRAM";
  if (data.network !== "ton-mainnet" || data.crypto !== crypto ||
      data.decimals !== decimals || data.payment_contract !== nativeTONOrderContract ||
      typeof data.address !== "string" || data.address.length !== 48 || !/^UQ[A-Za-z0-9_-]{46}$/.test(data.address) ||
      typeof data.address_raw !== "string" || typeof data.memo !== "string" ||
      !/^[1-9][0-9]{7}$/.test(data.memo) || !validStoredMoney(data.amount, decimals) ||
      typeof data.amount_raw !== "string" || /^[1-9][0-9]{0,36}$/.exec(data.amount_raw)?.[0] !== data.amount_raw ||
      BigInt(data.amount_raw) >= 1n << 120n) return;
  try { if (canonicalTONOwner(data.address) !== data.address_raw) return; }
  catch { return; }
  const [whole, fraction = ""] = data.amount.split(".");
  if (BigInt(whole + fraction.slice(0, decimals).padEnd(decimals, "0")).toString() !== data.amount_raw) return;
  return Object.freeze({ method, address: data.address, addressRaw: data.address_raw, amount: data.amount, amountRaw: data.amount_raw, memo: data.memo });
}

function tonReceipt(data: unknown, intent: OrderIntent, origin: string) {
  const usdt = intent.method === usdtTONOrderMethod;
  if (!exact(data, tonReceiptFields) || !validTradeID(data.trade_id) ||
      data.checkout_url !== origin + "/pay/checkout/" + data.trade_id || data.payment_url !== data.checkout_url ||
      data.trade_type !== intent.method || data.external_order_id !== intent.externalOrderID || typeof data.money !== "string" ||
      normalizeOrderIntent({ externalOrderID: intent.externalOrderID, amount: data.money })?.amount !== intent.amount ||
      data.mode !== "fixed" || data.fiat !== "USD" || !validStoredMoney(data.rate) || data.rate_unit !== (usdt ? "USD/USDT" : "USD/GRAM") ||
      data.chain_id !== null || data.token_contract !== (usdt ? tonUSDTMaster : null) || data.network_global_id !== -239 ||
      data.amount_policy !== "ton-invoice-exact-v1" || data.matching_policy !== "ton-invoice-memo-v1" ||
      data.memo_required !== true || data.reselect !== false || typeof data.created_at !== "number" ||
      !Number.isSafeInteger(data.created_at) || data.created_at <= 0 || typeof data.expired_at !== "number" ||
      !Number.isSafeInteger(data.expired_at) || data.expired_at <= data.created_at ||
      (data.status !== 1 && data.status !== 2 && data.status !== 3 && data.status !== 4)) return;
  const ton = tonTerms(data);
  const asset = usdt ? "jetton=" + tonUSDTMaster + "&" : "";
  if (ton && data.payment_uri === "ton://transfer/" + ton.address + "?" + asset + "amount=" + ton.amountRaw + "&text=" + ton.memo)
    return { tradeID: data.trade_id, checkoutURL: data.checkout_url, ton };
}

function usdcTerms(data: Record<string, unknown>): USDCInvoiceTerms | undefined {
  if (data.trade_type !== usdcBSCOrderMethod || data.network !== "bsc" || data.crypto !== "USDC" ||
      data.chain_id !== 56 || data.token_contract !== usdcBSCContract || data.decimals !== 18 ||
      !validCanonicalBSCRecipient(data.address) || !validStoredMoney(data.amount, 18) ||
      typeof data.amount_raw !== "string" || /^[1-9][0-9]{0,77}$/.exec(data.amount_raw)?.[0] !== data.amount_raw ||
      BigInt(data.amount_raw) >= 1n << 256n) return;
  const [whole, fraction = ""] = data.amount.split(".");
  if (fraction.length > 18 || BigInt(whole + fraction.padEnd(18, "0")).toString() !== data.amount_raw) return;
  return Object.freeze({ method: usdcBSCOrderMethod, address: data.address, amount: data.amount, amountRaw: data.amount_raw });
}

function usdcReceipt(data: unknown, intent: OrderIntent, origin: string) {
  if (!exact(data, usdcReceiptFields) || !validTradeID(data.trade_id) ||
      data.checkout_url !== origin + "/pay/checkout/" + data.trade_id || data.payment_url !== data.checkout_url ||
      data.external_order_id !== intent.externalOrderID || typeof data.money !== "string" ||
      normalizeOrderIntent({ externalOrderID: intent.externalOrderID, amount: data.money })?.amount !== intent.amount ||
      data.mode !== "fixed" || data.fiat !== "USD" || !validStoredMoney(data.rate) || data.rate_unit !== "USD/USDC" ||
      data.amount_policy !== "m0-usdc-cent-allocation-v1" || data.reselect !== false || typeof data.created_at !== "number" ||
      !Number.isSafeInteger(data.created_at) || data.created_at <= 0 || typeof data.expired_at !== "number" ||
      !Number.isSafeInteger(data.expired_at) || data.expired_at <= data.created_at ||
      (data.status !== 1 && data.status !== 2 && data.status !== 3 && data.status !== 4)) return;
  const usdc = usdcTerms(data);
  if (usdc) return { tradeID: data.trade_id, checkoutURL: data.checkout_url, usdc };
}

function encodeHistoryCursor(projectID: string, createdAt: string, tradeID: string): string {
  return btoa([projectID, createdAt, tradeID].join("|")).replace(/=+$/, "").replace(/\+/g, "-").replace(/\//g, "_");
}

function readHistoryCursor(projectID: string, value: unknown): { createdAt: string; tradeID: string } | undefined {
  if (typeof value !== "string" || value.length > 128 || !/^[A-Za-z0-9_-]+$/.test(value)) return;
  try {
    const [project, createdAt, tradeID, extra] = atob(value.replace(/-/g, "+").replace(/_/g, "/")).split("|");
    if (extra === undefined && project === projectID && validTimestamp(createdAt) && validTradeID(tradeID) &&
        encodeHistoryCursor(project, createdAt, tradeID) === value) return { createdAt, tradeID };
  } catch { /* Not a canonical server cursor. */ }
}

export function validOrderCursor(projectID: string, value: unknown): value is string {
  return readHistoryCursor(projectID, value) !== undefined;
}

export { readWire as readGatewayWire };

const wireLimit = 4096;
// At most 100 rows; the compact Go encoder may escape every byte in a
// 128-byte external reference, in addition to the URL and saved text amounts.
const historyWireLimit = 192 * 1024;
async function readWire(response: Response, signal: AbortSignal, byteLimit: number): Promise<unknown> {
  const stopError = () => new Error("invalid_order_response");
  if (response.type !== "basic" || response.redirected ||
      response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase() !== "application/json") {
    void response.body?.cancel().catch(() => undefined);
    throw stopError();
  }
  const reader = response.body?.getReader();
  if (!reader) throw stopError();
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
  let stopped = false, wire = "", size = 0;
  const stop = () => {
    stopped = true;
    void reader.cancel().catch(() => undefined);
  };
  signal.addEventListener("abort", stop, { once: true });
  // The session transport bounds fetch-to-headers; bound body drain as well.
  const timer = setTimeout(stop, 5_000);
  try {
    if (signal.aborted) stop();
    for (;;) {
      if (stopped) throw stopError();
      const part = await reader.read();
      if (stopped) throw stopError();
      if (part.done) break;
      size += part.value.byteLength;
      if (size > byteLimit) throw stopError();
      wire += decoder.decode(part.value, { stream: true });
    }
    wire += decoder.decode();
    const value: unknown = JSON.parse(wire);
    const canonical = JSON.stringify(value).replace(/[<>&\u2028\u2029]/g,
      char => "\\u" + char.charCodeAt(0).toString(16).padStart(4, "0"));
    // Match the compact Go JSON provider, with at most one trailing LF.
    if (wire !== canonical && wire !== canonical + "\n") throw stopError();
    return value;
  } finally {
    clearTimeout(timer);
    signal.removeEventListener("abort", stop);
    void reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
}

// One mounted saved lookup selection. A new verified Find for the same
// project/order is still the same selection, even with a fresh client.
export function createSavedEthereumSelectionGuard() {
  type Key = Pick<OrderEvidence, "projectID" | "tradeID">;
  type Payment = Key & Pick<OrderEvidence, "payment">;
  let selection: (Key & { fromLookup: boolean; nonWaiting: boolean; networkConfirmed: boolean; bookingChanged: boolean }) | undefined;
  const matches = (key: Key) => selection?.projectID === key.projectID && selection.tradeID === key.tradeID ? selection : undefined;
  return Object.freeze({
    select(key: Key, fromLookup: boolean) {
      const seen = matches(key);
      if (seen) seen.fromLookup ||= fromLookup;
      else selection = { projectID: key.projectID, tradeID: key.tradeID, fromLookup,
        nonWaiting: false, networkConfirmed: false, bookingChanged: false };
    },
    clear() { selection = undefined; },
    observeFind(order: Payment) {
      const seen = matches(order);
      if (!seen) return;
      // A matching Find can settle what a mounted or pending detail is showing.
      seen.fromLookup = true;
      if (order.payment !== "waiting") seen.nonWaiting = true;
    },
    observePayment(order: Payment) {
      const seen = matches(order);
      if (!seen) return true;
      if (order.payment === "waiting") return !seen.fromLookup || !seen.nonWaiting;
      seen.nonWaiting = true;
      return true;
    },
    confirmNetwork(key: Key) {
      const seen = matches(key);
      if (seen) seen.networkConfirmed = true;
    },
    networkConfirmed(key: Key) {
      const seen = matches(key);
      return !!seen?.fromLookup && seen.networkConfirmed;
    },
    observeBookingChange(detail: Pick<OrderDetail, "projectID" | "tradeID" | "ethereum">,
      issued?: OrderReceipt) {
      const seen = matches(detail), method = detail.ethereum?.method;
      if (!seen || (method !== ethereumNative && method !== ethereumUSDC)) return;
      seen.bookingChanged = true;
      // A separate Create result may still be visible for this exact order.
      // Never withhold another invoice based on the current form reference.
      if (issued?.projectID === detail.projectID && issued.tradeID === detail.tradeID &&
          issued.ethereum?.method === method) return issued;
    },
    blocksCheckout(key: Key) {
      const seen = matches(key);
      return !!seen && (seen.bookingChanged || (seen.fromLookup && (seen.nonWaiting || seen.networkConfirmed)));
    }
  });
}

export function createOwnerOrders(lease: OrderLease) {
  const projectID = lease.projectID, origin = lease.checkoutOrigin;
  const receipts = new WeakSet<OrderReceipt>();
  const detailReceipts = new WeakSet<OrderDetail>();
  const bnbHistoryDetails = new WeakSet<OrderDetail>();
  const waitingSnapshots = new WeakMap<OrderDetail, string>();
  const paidReceiptSnapshots = new WeakMap<OrderDetail, { href: string; evidence: string }>();
  const utxoEvidence = new WeakMap<OrderEvidence, string>();
  const bookingChanged = new WeakSet<OrderDetail>();
  type SavedEthereumRead = { terms: EthereumInvoiceTerms; createdAt: string; nonWaiting: boolean; networkConfirmed: boolean };
  const savedEthereum = new WeakMap<OrderEvidence, SavedEthereumRead>();
  const savedEthereumDetails = new WeakMap<OrderDetail, SavedEthereumRead>();
  const current = () => projectID.length === 36 && /^prj_[a-f0-9]+$/.test(projectID) && lease.current();

  async function request(op: OrderRequest, signal: AbortSignal) {
    let requestID: string | undefined;
    if (!current() || signal.aborted) throw new OrderFailure("stale");
    try {
      const response = await lease.request(op, signal);
      if (!current() || signal.aborted) {
        void response.body?.cancel().catch(() => undefined);
        throw new OrderFailure("stale");
      }
      if (response.type === "basic" && !response.redirected) {
        const header = response.headers.get("X-Request-ID");
        if (validOwnerRequestID(header)) requestID = header;
      }
      const value = await readWire(response, signal, op.kind === "list" ? historyWireLimit : wireLimit);
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      const detailSupportID = op.kind === "detail" && response.status === 503 && requestID &&
        hasOwnerNoStore(response.headers.get("Cache-Control")) &&
        response.headers.get("X-Content-Type-Options") === "nosniff" &&
        errorCode(value, 503) === "order_history_unavailable" ? requestID : undefined;
      return { status: response.status, value, requestID, detailSupportID };
    } catch (error) {
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      if (error instanceof OrderFailure && (error.kind === "stale" || error.kind === "not-ready")) {
        throw new OrderFailure(error.kind);
      }
      throw new OrderFailure(op.kind === "create" ? "unconfirmed" : "unavailable", requestID);
    }
  }

  async function readWebhookEvidence(detail: OrderDetail, method: EthereumMethod | "usdt.bep20", signal: AbortSignal) {
    const { status, value } = await request({ kind: "diagnostics", tradeID: detail.tradeID }, signal);
    if (!current() || signal.aborted) throw new OrderFailure("stale");
    // No detail (also on older API builds) never proves a delivery failure.
    if (status === 404 && errorCode(value, status) === "order_diagnostics_not_available") return null;
    const data = status === 200 ? envelope(value, status) : undefined;
    const view = invoiceWebhookEvidence(data, detail, method);
    if (view) {
      if (bookingChanged.has(detail)) throw new EthereumBookingChanged();
      return view;
    }
    // Validate the entire paid reply against the already admitted receipt.
    // Never publish it over old Details or treat an unknown reply as evidence.
    if (detail.payment === "waiting" && (method === ethereumNative || method === ethereumUSDC) &&
        invoiceWebhookEvidence(data, { ...detail, payment: "paid" }, method)) {
      bookingChanged.add(detail);
      throw new EthereumBookingChanged();
    }
    throw new OrderFailure("unavailable");
  }

  async function checkout(original: boolean, href: string | null, signal: AbortSignal) {
    if (!original || href === null || !current() || signal.aborted) return;
    try {
      if (await lease.confirm(signal) && current() && !signal.aborted) return href;
    } catch { /* A stale or unverifiable lease must not open a checkout. */ }
  }

  const client = {
    current,
    async create(input: OrderIntent, signal: AbortSignal): Promise<OrderReceipt> {
      const intent = normalizeOrderIntent(input);
      if (!intent) throw new OrderFailure("invalid");
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      if (ownerPaymentCheckoutOrigin(origin) !== origin) throw new OrderFailure("unavailable");
      const { status, value, requestID } = await request({ kind: "create", intent }, signal);
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      const data = envelope(value, status);
      if (status !== 200 && status !== 201) throw new OrderFailure(classify("create", status, value), requestID);
      const tron = isTRONMethod(intent.method) ? await tronOwnerProjection(data,"create",projectID,origin) : undefined;
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      const dw = data as Record<string,unknown> | undefined;
      const ethereum = isEthereumMethod(intent.method) ? ethereumOwnerProjection(data, "create", projectID, origin) : undefined;
      const utxo = isUTXOMethod(intent.method) ? utxoRow(data, projectID, origin) : undefined;
      const accepted = isUTXOMethod(intent.method) ?
        (utxo && utxo.method === intent.method && utxo.externalOrderID === intent.externalOrderID &&
          normalizeOrderIntent({ externalOrderID: utxo.externalOrderID, amount: utxo.money })?.amount === intent.amount
          ? { tradeID: utxo.tradeID, checkoutURL: origin + "/pay/checkout/" + utxo.tradeID,
              ...(utxo.bitcoin ? { bitcoin: utxo.bitcoin } : { litecoin: utxo.litecoin }) }
          : undefined) :
        isEthereumMethod(intent.method) ?
        (ethereum && ethereum.method === intent.method && ethereum.reference === intent.externalOrderID &&
          normalizeOrderIntent({externalOrderID: ethereum.reference, amount: ethereum.money})?.amount === intent.amount
          ? { tradeID: ethereum.tradeID, checkoutURL: ethereum.checkoutURL, ethereum } : undefined) :
        isTRONMethod(intent.method) ?
        (tron && tron.method===intent.method && dw && dw.external_order_id===intent.externalOrderID &&
          typeof dw.money==="string" && normalizeOrderIntent({externalOrderID:intent.externalOrderID,amount:dw.money})?.amount===intent.amount ?
          { tradeID:dw.trade_id as string,checkoutURL:dw.checkout_url as string,tron } : undefined) :
        intent.method === usdcBSCOrderMethod ? usdcReceipt(data, intent, origin) :
        isTONOrderMethod(intent.method) ? tonReceipt(data, intent, origin) :
        exact(data, ["trade_id", "checkout_url"]) && validTradeID(data.trade_id) &&
          data.checkout_url === origin + "/pay/checkout/" + data.trade_id
          ? { tradeID: data.trade_id, checkoutURL: data.checkout_url } : undefined;
      if (!accepted) throw new OrderFailure("unconfirmed", requestID);
      const receipt = Object.freeze({ ...intent, ...accepted, projectID, created: status === 201 });
      receipts.add(receipt);
      return receipt;
    },
    async evidence(externalOrderID: string, signal: AbortSignal): Promise<OrderEvidence | null> {
      if (!validStoredReference(externalOrderID)) throw new OrderFailure("invalid");
      const { status, value, requestID } = await request({ kind: "evidence", externalOrderID }, signal);
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      if (status === 404 && errorCode(value, status) === "order_evidence_not_found") return null;
      const data = envelope(value, status);
      const t=await tronOwnerProjection(data,"history",projectID,origin);
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      const e = ethereumOwnerProjection(data, "history", projectID, origin);
      const utxo = utxoRow(data, projectID, origin);
      if (t || e || utxo) {
        const row = utxo ?? historyRow(data as Record<string,unknown>,projectID,origin,t,e);
        if (status!==200 || !row || row.externalOrderID!==externalOrderID) throw new OrderFailure("unavailable", requestID);
        const evidence = Object.freeze({ projectID, externalOrderID, tradeID: row.tradeID,
          method: orderUTXO(row)?.method ?? row.ethereum?.method ?? row.tron?.method, payment: row.payment, delivery: row.delivery,
          ...(row.bitcoin ? { bitcoin: row.bitcoin } : row.litecoin ? { litecoin: row.litecoin } : {}) });
        if (orderUTXO(row)) utxoEvidence.set(evidence, row.createdAt);
        if (e && (e.method === ethereumNative || e.method === ethereumUSDC))
          savedEthereum.set(evidence, { terms: e, createdAt: row.createdAt, nonWaiting: row.payment !== "waiting", networkConfirmed: false });
        return evidence;
      }
      const old = ["project_id", "external_order_id", "trade_id", "payment_state", "delivery_state"] as const;
      if (status !== 200 || !(exact(data, old) ||
          (exact(data, [...old, "trade_type"]) && isCompactOwnerEvidenceMethod(data.trade_type))) ||
          data.project_id !== projectID || data.external_order_id !== externalOrderID || !validTradeID(data.trade_id)) {
        throw new OrderFailure(classify("evidence", status, value), requestID);
      }
      const state = paymentAndDelivery(data.payment_state, data.delivery_state);
      if (!state) throw new OrderFailure("unavailable", requestID);
      return Object.freeze({ ...state, projectID, externalOrderID, tradeID: data.trade_id,
        ...(isCompactOwnerEvidenceMethod(data.trade_type) ? { method: data.trade_type } : {}) });
    },
    async list(query: OrderHistoryQuery, signal: AbortSignal): Promise<OrderHistoryPage> {
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      if (ownerPaymentCheckoutOrigin(origin) !== origin) throw new OrderFailure("unavailable");
      const { limit, cursor } = query;
      const effectiveLimit = limit === undefined ? defaultHistoryPage : limit;
      const before = cursor === undefined ? undefined : readHistoryCursor(projectID, cursor);
      if (!Number.isSafeInteger(effectiveLimit) || effectiveLimit < 1 || effectiveLimit > maxHistoryPage ||
          (cursor !== undefined && !before)) throw new OrderFailure("invalid");
      const { status, value, requestID } = await request({ kind: "list",
        ...(limit === undefined ? {} : { limit }), ...(cursor === undefined ? {} : { cursor }) }, signal);
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      const data = envelope(value, status);
      if (status === 503 && errorCode(value, status) === "order_history_unavailable")
        throw new OrderHistoryUnavailable(requestID);
      if (status !== 200 || !exact(data, ["orders", "next_cursor"]) || !Array.isArray(data.orders) ||
          data.orders.length > effectiveLimit) throw new OrderFailure(classify("list", status, value), requestID);
      const ids = new Set<string>(), references = new Set<string>(), orders: OrderHistoryRow[] = [];
      let previous = before?.createdAt;
      for (const item of data.orders) {
        const t=await tronOwnerProjection(item,"history",projectID,origin);
        if (!current() || signal.aborted) throw new OrderFailure("stale");
        const e = ethereumOwnerProjection(item, "history", projectID, origin);
        const row = utxoRow(item, projectID, origin) ??
          (t || e ? historyRow(item as Record<string,unknown>,projectID,origin,t,e) :
            exact(item, historyFields) || exact(item, [...historyFields, ...tonHistoryFields]) || exact(item, [...historyFields, ...chain56AssetFields])
              ? historyRow(item, projectID, origin) : undefined);
        if (!row || ids.has(row.tradeID) || references.has(row.externalOrderID) || row.tradeID === before?.tradeID ||
            (previous && timestampKey(row.createdAt) > timestampKey(previous))) throw new OrderFailure("unavailable", requestID);
        ids.add(row.tradeID);
        references.add(row.externalOrderID);
        orders.push(row);
        previous = row.createdAt;
      }
      const last = orders.at(-1);
      const nextCursor = data.next_cursor;
      if (nextCursor !== null && (typeof nextCursor !== "string" || !last || orders.length !== effectiveLimit ||
          nextCursor !== encodeHistoryCursor(projectID, last.createdAt, last.tradeID))) throw new OrderFailure("unavailable", requestID);
      return Object.freeze({ orders: Object.freeze(orders), nextCursor });
    },
    async detail(tradeID: string, signal: AbortSignal): Promise<OrderDetail | null> {
      if (!validTradeID(tradeID)) throw new OrderFailure("invalid");
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      if (ownerPaymentCheckoutOrigin(origin) !== origin) throw new OrderFailure("unavailable");
      const { status, value, requestID, detailSupportID } = await request({ kind: "detail", tradeID }, signal);
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      if (detailSupportID) throw new OrderDetailUnavailable(detailSupportID);
      if (status === 404 && errorCode(value, status) === "order_not_found") return null;
      const data = envelope(value, status);
      const tron=await tronOwnerProjection(data,"detail",projectID,origin);
      const ethereum = ethereumOwnerProjection(data, "detail", projectID, origin);
      const bitcoin = utxoRow(data, projectID, origin, true);
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      if (status !== 200 || (!bitcoin && !ethereum && !tron && !exact(data, detailFields) && !exact(data, [...detailFields, ...tonHistoryFields]) && !exact(data, [...detailFields, ...chain56AssetFields])))
        throw new OrderFailure(classify("detail", status, value), requestID);
      const details=data as Record<string,unknown>;
      const row = bitcoin ?? historyRow(details, projectID, origin, tron, ethereum);
      const txHash = details.tx_hash;
      if (!row || row.tradeID !== tradeID || !validTimestamp(details.expires_at) ||
          timestampKey(details.expires_at) <= timestampKey(row.createdAt))
        throw new OrderFailure("unavailable", requestID);
      if (!validDetailEffect(row, txHash)) throw new OrderFailure("unavailable", requestID);
      const detail = Object.freeze({ ...row, expiresAt: details.expires_at, txHash });
      if (!detail.bnb) detailReceipts.add(detail);
      else if (detail.payment === "waiting" && detail.checkoutURL && validNativeBNBRecipient(detail.address))
        bnbHistoryDetails.add(detail);
      const href = details.checkout_url;
      const utxo = orderUTXO(detail);
      if (detail.payment === "waiting" && detail.checkoutURL && !detail.bnb && !utxo) {
        waitingSnapshots.set(detail, JSON.stringify(Object.keys(details).sort().map(key => [key, details[key]])));
      }
      if (detail.payment === "paid" && txHash !== null && href === origin + "/pay/checkout/" + tradeID &&
          (!utxo || (utxo.issue === "" && utxo.confirmations >= utxo.requiredConfirmations))) {
        // Keep the exact validated wire terms and payment effect, including the
        // canonical URL hidden from the UTXO payment action. A delivery update
        // or another confirmation does not change a booked receipt.
        const fields = Object.keys(details).filter(key => key !== "delivery_state" && key !== "confirmations");
        const evidence = JSON.stringify(fields.sort().map(key => [key, details[key]]));
        paidReceiptSnapshots.set(detail, { href, evidence });
      }
      return detail;
    },
    async savedUTXODetail(evidence: OrderEvidence, signal: AbortSignal): Promise<OrderDetail | null> {
      const createdAt = utxoEvidence.get(evidence);
      if (!createdAt) throw new OrderFailure("invalid");
      const detail = await client.detail(evidence.tradeID, signal);
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      if (detail && (!matchesUTXOSnapshot(evidence, detail) || detail.createdAt !== createdAt))
        throw new OrderFailure("unavailable");
      return detail;
    },
    async savedEthereumDetail(evidence: OrderEvidence, signal: AbortSignal): Promise<OrderDetail | null> {
      const saved = savedEthereum.get(evidence);
      if (!saved) throw new OrderFailure("invalid");
      const detail = await client.detail(evidence.tradeID, signal);
      if (!current() || signal.aborted) throw new OrderFailure("stale");
      if (!detail) return null;
      const terms = detail.ethereum;
      if (!terms || detail.externalOrderID !== evidence.externalOrderID || detail.createdAt !== saved.createdAt ||
          terms.method !== saved.terms.method || terms.address !== saved.terms.address ||
          terms.money !== saved.terms.money || terms.amountRaw !== saved.terms.amountRaw)
        throw new OrderFailure("unavailable");
      // Later finalized settlement can change Expired to Paid, but an older
      // Waiting response cannot restore a payment action after a non-Waiting read.
      if (detail.payment === "waiting" && saved.nonWaiting) throw new OrderFailure("unavailable");
      if (detail.payment !== "waiting") saved.nonWaiting = true;
      savedEthereumDetails.set(detail, saved);
      return detail;
    },
    savedEthereumNetworkConfirmed(detail: OrderDetail): boolean {
      return savedEthereumDetails.get(detail)?.networkConfirmed === true;
    },
    async ethereumWebhookEvidence(detail: OrderDetail, signal: AbortSignal): Promise<EthereumWebhookEvidence | null> {
      // Use the exact scoped order detail returned by this same client. The
      // saved order read is authority for scope, not for current retry status.
      if (!detailReceipts.has(detail) || detail.payment === "cancelled" || !detail.ethereum) throw new OrderFailure("invalid");
      const view = await readWebhookEvidence(detail, detail.ethereum.method, signal);
      const saved = savedEthereumDetails.get(detail);
      if (saved && view?.state === "network_confirmed") saved.networkConfirmed = true;
      return view;
    },
    async bscWebhookEvidence(detail: OrderDetail, signal: AbortSignal): Promise<EthereumWebhookEvidence | null> {
      if (!detailReceipts.has(detail) || !canReadBSCWebhookEvidence(detail)) throw new OrderFailure("invalid");
      return readWebhookEvidence(detail, "usdt.bep20", signal);
    },
    async checkoutHref(receipt: OrderReceipt, signal: AbortSignal): Promise<string | undefined> {
      const terms = orderUTXO(receipt);
      if (terms) {
        if (!receipts.has(receipt) || !canOpenUTXOCheckout(terms) || !current() || signal.aborted) return;
        const fresh = await client.detail(receipt.tradeID, signal);
        const freshTerms = orderUTXO(fresh ?? undefined);
        if (!fresh || !freshTerms || fresh.externalOrderID !== receipt.externalOrderID ||
            !sameUTXOInvoice(terms, freshTerms)) return;
        return checkout(true, fresh.checkoutURL, signal);
      }
      return checkout(receipts.has(receipt), receipt.checkoutURL, signal);
    },
    hasPaidReceipt(detail: OrderDetail): boolean {
      return current() && paidReceiptSnapshots.has(detail);
    },
    async receiptHrefFromDetail(detail: OrderDetail, signal: AbortSignal): Promise<string | undefined> {
      const saved = paidReceiptSnapshots.get(detail);
      if (!saved || !current() || signal.aborted) return;
      const fresh = await client.detail(detail.tradeID, signal);
      const confirmed = fresh && paidReceiptSnapshots.get(fresh);
      if (confirmed?.evidence !== saved.evidence || confirmed.href !== saved.href) return;
      return checkout(true, confirmed.href, signal);
    },
    bnbHistoryCheckout(detail: OrderDetail) {
      if (!bnbHistoryDetails.has(detail) || !detail.bnb || !current()) return;
      const saved = detail.bnb;
      let withdrawn = false;
      return async (signal: AbortSignal): Promise<string | undefined> => {
        if (withdrawn || !current() || signal.aborted) return;
        const fresh = await client.detail(detail.tradeID, signal);
        if (withdrawn || !current() || signal.aborted) return;
        if (!fresh || !bnbHistoryDetails.has(fresh) || fresh.bnb?.method !== saved.method ||
            fresh.bnb.amountRaw !== saved.amountRaw || fresh.projectID !== detail.projectID ||
            fresh.tradeID !== detail.tradeID || fresh.externalOrderID !== detail.externalOrderID ||
            fresh.money !== detail.money || fresh.amount !== detail.amount || fresh.address !== detail.address ||
            fresh.createdAt !== detail.createdAt || fresh.expiresAt !== detail.expiresAt ||
            !fresh.checkoutURL || fresh.checkoutURL !== detail.checkoutURL) {
          withdrawn = true;
          return;
        }
        return fresh.checkoutURL;
      };
    },
    async checkoutHrefFromDetail(detail: OrderDetail, signal: AbortSignal): Promise<string | undefined> {
      const terms = orderUTXO(detail);
      if (terms) {
        if (!detailReceipts.has(detail) || !canOpenUTXOCheckout(terms) || !current() || signal.aborted) return;
        const fresh = await client.detail(detail.tradeID, signal);
        if (!fresh || !matchesUTXOSnapshot(detail, fresh) || fresh.createdAt !== detail.createdAt) return;
        return checkout(true, fresh.checkoutURL, signal);
      }
      const saved = savedEthereumDetails.get(detail);
      const allowed = () => !bookingChanged.has(detail) && !saved?.nonWaiting && !saved?.networkConfirmed;
      // The session can survive loss of access to an individual project.
      // Recheck the scoped order and all saved terms before sharing its URL.
      const snapshot = waitingSnapshots.get(detail);
      if (!snapshot || !current() || signal.aborted || !allowed()) return;
      const fresh = await client.detail(detail.tradeID, signal);
      if (fresh && fresh.payment !== "waiting") bookingChanged.add(detail);
      if (!fresh || !allowed() || waitingSnapshots.get(fresh) !== snapshot) return;
      const href = await checkout(true, fresh.checkoutURL, signal);
      return allowed() ? href : undefined;
    }
  };
  return Object.freeze(client);
}
