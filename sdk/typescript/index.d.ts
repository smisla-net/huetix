export type OrderStatus = 1 | 2 | 3 | 4;

export interface ClientOptions {
  /** Total request budget, from 1 to 120000 ms; default 30000 ms. */
  readonly timeoutMs?: number;
}

export interface CreateOrderInput {
  /** Keep this exact permanent store order ID across retries. */
  readonly externalOrderId: string;
  /** Exact positive USD decimal text; never pass a JS number. */
  readonly money: string;
  readonly tradeType?: string;
  readonly paymentContract?: string;
}

export interface Order {
  readonly externalOrderId: string;
  readonly tradeId: string;
  readonly tradeType: string;
  readonly money: string;
  readonly amount: string;
  readonly rate: string;
  readonly rateUnit: string;
  readonly fiat: 'USD';
  readonly crypto: string;
  readonly address: string;
  readonly expiredAt: number;
  readonly status: OrderStatus;
  /** Exact buyer URL on the configured checkout origin. */
  readonly paymentUrl: string;
  /** True: first issue, false: idempotent POST, null: GET. */
  readonly created: boolean | null;
  readonly chainId: number | null;
  readonly tokenContract: string | null;
  readonly network: string | null;
  readonly decimals: number | null;
  readonly amountRaw: string | null;
  readonly paymentContract: string | null;
  readonly memoRequired: boolean | null;
  readonly memo: string | null;
  /** Informational wallet data. Use paymentUrl for browser navigation. */
  readonly paymentUri: string | null;
}

export interface UTXOOrderInput {
  readonly externalOrderId: string;
  readonly money: string;
  readonly projectId: string;
  readonly network: 'bitcoin:main' | 'litecoin:main';
  readonly address: string;
  /** Canonical signed-64-bit positive integer as a decimal string. */
  readonly callbackVersion: string;
}

export interface UTXOOrder {
  readonly saved: Order;
  readonly projectId: string;
  readonly callbackVersion: string;
  readonly lastEligibleHeight: number;
  readonly checkedHeight: number;
  readonly requiredConfirmations: number;
  readonly confirmations: number;
  readonly issue: string;
  /** Candidate for a fresh order. First store the exact order and callback binding. */
  freshCheckout(): string | null;
}

export interface HuetixErrorOptions {
  readonly outcomeUnknown?: boolean;
  readonly requestId?: string | null;
}

export class HuetixError extends Error {
  readonly code: string;
  readonly httpStatus: number | null;
  readonly outcomeUnknown: boolean;
  readonly requestId: string | null;
  constructor(code: string, httpStatus?: number | null, options?: HuetixErrorOptions);
}
export class HuetixAPIError extends HuetixError {}
export class HuetixProtocolError extends HuetixError {}
export class HuetixTransportError extends HuetixError {}

export class HuetixClient {
  /** Trusted server config only. Never expose a project token to a buyer's browser. */
  constructor(checkoutOrigin: string, token: string, options?: ClientOptions);
  /** Confirm this bearer can read the exact configured project. This is not an issuance check. */
  confirmProject(expectedProjectId: string): Promise<void>;
  createOrder(input: CreateOrderInput): Promise<Order>;
  createUTXOOrder(input: UTXOOrderInput): Promise<UTXOOrder>;
  getOrder(externalOrderId: string): Promise<Order>;
}

/** Exact fixed MANUAL fiat codes supported by checkout-v3. Paid asset remains BSC USDT. */
export type ManualFiatCurrency =
  | 'USD' | 'EUR' | 'CHF' | 'GBP' | 'CNY' | 'RUB' | 'UAH' | 'BYN' | 'KZT' | 'PLN'
  | 'CZK' | 'NOK' | 'SEK' | 'DKK' | 'AUD' | 'CAD' | 'NZD' | 'SGD' | 'HKD' | 'INR'
  | 'TRY' | 'AED' | 'SAR' | 'JPY' | 'CLP' | 'VND' | 'KRW' | 'KWD' | 'BHD' | 'OMR';
export type ManualFiatStatus = 'waiting' | 'paid' | 'expired' | 'cancelled';

export const MANUAL_PAID_V3_PROFILE: 'huetix-paid-v3';

export interface ManualFiatCreateOrderInput {
  /** Preserve this exact order ID, currency and decimal text for an uncertain replay. */
  readonly externalOrderId: string;
  readonly fiat: ManualFiatCurrency;
  readonly money: string;
}

export interface ManualFiatMoney {
  readonly currency: ManualFiatCurrency;
  /** Canonical exact representation at the selected fiat scale. */
  readonly decimal: string;
  readonly minorUnits: string;
  readonly scale: 0 | 2 | 3;
}

export interface ManualFiatAsset {
  readonly asset: 'USDT';
  readonly decimal: string;
  readonly raw: string;
  readonly decimals: 18;
}

export interface ManualFiatOrder {
  readonly externalOrderId: string;
  readonly tradeId: string;
  readonly tradeType: 'usdt.bep20';
  readonly chainId: 56;
  readonly tokenContract: '0x55d398326f99059ff775485246999027b3197955';
  readonly recipient: string;
  readonly original: ManualFiatMoney;
  readonly amount: ManualFiatAsset;
  readonly rate: string;
  readonly rateUnit: `${ManualFiatCurrency}/USDT`;
  readonly status: ManualFiatStatus;
  readonly paymentUrl: string;
  readonly createdAtUtc: string;
  readonly expiredAtUtc: string;
  readonly callbackProfile: typeof MANUAL_PAID_V3_PROFILE;
  readonly created: boolean | null;
}

export const LEGACY_RUB_PAID_V2_PROFILE: 'huetix-paid-v2';
export interface LegacyRubOrder extends Omit<ManualFiatOrder, 'callbackProfile' | 'rateUnit' | 'original'> {
  readonly callbackProfile: typeof LEGACY_RUB_PAID_V2_PROFILE;
  readonly rateUnit: 'RUB/USDT';
  readonly original: Omit<ManualFiatMoney, 'currency' | 'scale'> & { readonly currency: 'RUB'; readonly scale: 2 };
}

export class ManualFiatClient {
  /** Trusted server config only; uses v2 explicitly and never falls back. */
  constructor(checkoutOrigin: string, token: string, options?: ClientOptions);
  confirmProject(expectedProjectId: string): Promise<void>;
  createOrder(input: ManualFiatCreateOrderInput): Promise<ManualFiatOrder>;
  getOrder(externalOrderId: string): Promise<ManualFiatOrder>;
  /** Requires the installation's explicitly selected fixed-RUB v2 writer. */
  createLegacyRubOrder(externalOrderId: string, money: string): Promise<LegacyRubOrder>;
  getLegacyRubOrder(externalOrderId: string): Promise<LegacyRubOrder>;
}

export interface ManualPaidV3Binding {
  /** Trusted local endpoint selection, not an unsigned value taken from the callback. */
  readonly projectId: string;
  readonly keyVersion: string;
  readonly signingKey: Uint8Array;
  /** Exact immutable order persisted from the authenticated v2 API response. */
  readonly saved: ManualFiatOrder;
}

export interface ManualPaidV3Event {
  readonly projectId: string;
  readonly tradeId: string;
  readonly externalOrderId: string;
  readonly eventId: string;
  readonly txHash: string;
  readonly receiptLogOrdinal: number;
  readonly original: ManualFiatMoney;
  readonly wireSha256: string;
}

/** Returns verified evidence only; it neither makes a merchant credit nor acknowledges delivery. */
export function verifyManualPaidV3(body: Uint8Array, binding: ManualPaidV3Binding): ManualPaidV3Event;

/** The selected endpoint's authority and saved order originate in trusted local storage. */
export interface PaidV1Binding {
  readonly projectId: string;
  /** Independently established frozen positive int64 generation as canonical decimal text. */
  readonly keyVersion: string;
  readonly signingKey: Uint8Array;
  readonly saved: Order;
}

export interface PaidV1Credit {
  readonly projectId: string;
  readonly tradeId: string;
  readonly externalOrderId: string;
  readonly txHash: string;
  readonly wireSha256: string;
  readonly keyVersion: string;
  readonly recipient: string;
  readonly usd: string;
  readonly usdt: string;
}

export interface PaidV1Receipt {
  readonly credit: PaidV1Credit;
  readonly kind: 'new' | 'exact-replay';
  /** Must be exactly one on a positively known commit and readback. */
  readonly effectCount: 1;
}

/** One endpoint's merchant-owned persistence, not a new Huetix ledger or key store. */
export interface PaidV1Store {
  readonly projectId: string;
  /** Untrusted trade hint, scoped to this project. No fallback to another project/current key. */
  lookupSaved(projectId: string, tradeId: string, signal?: { readonly aborted: boolean }):
    Promise<PaidV1Binding | null>;
  /** Recheck immutable terms and commit the callback identity + merchant effect atomically. */
  commitPaid(credit: PaidV1Credit, signal?: { readonly aborted: boolean }): Promise<PaidV1Receipt>;
}

/** Stock v1 USD/USDT-BSC only. Call with bounded unchanged bytes from the exact trusted HTTPS route. */
export function acceptPaidV1(body: Uint8Array, store: PaidV1Store, signal?: { readonly aborted: boolean }):
  Promise<200 | 400 | 404 | 503>;

export type PaidUTXOBinding = PaidV1Binding;

export interface PaidUTXOEvent {
  readonly projectId: string;
  readonly tradeId: string;
  readonly externalOrderId: string;
  readonly txHash: string;
  readonly eventId: string;
  readonly network: UTXOOrderInput['network'];
  readonly vout: number;
  readonly usd: string;
  readonly amount: string;
  readonly amountRaw: string;
  readonly wireSha256: string;
}

/** Verifies raw bytes and the saved binding. The caller commits the credit and sends the ACK. */
export function verifyPaidUTXO(body: Uint8Array, binding: PaidUTXOBinding): PaidUTXOEvent;
