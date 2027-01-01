import type { IncomingMessage } from 'node:http';
import type { DatabaseSync } from 'node:sqlite';
import type { ManualFiatCurrency, ManualFiatStatus } from '@huetix/merchant-sdk';

/** Operator-confirmed MANUAL issuance and delivery policy. Times are Unix milliseconds, [from,to). */
export interface IssuanceRule {
  readonly projectId: string;
  readonly origin: string;
  readonly fiat: ManualFiatCurrency;
  readonly callbackURL: string;
  readonly keyVersion: string;
  readonly from: number;
  readonly to: number;
}
export interface StoreConfig {
  readonly confirmedRules: readonly IssuanceRule[];
  readonly origin: string;
  readonly token: string;
  readonly projectId: string;
  /** The callback version configured for this order, never inferred from unverified input. */
  readonly keyVersion: string;
}
export interface ShopOrder {
  readonly shopOrder: string;
  readonly fiat: ManualFiatCurrency;
  readonly money: string;
}
export interface CheckoutResult {
  readonly tradeId: string;
  readonly status: ManualFiatStatus;
  readonly credited: boolean;
  readonly paymentUrl: string | null;
}
export function prepareShop(db: DatabaseSync): void;
export function checkout(db: DatabaseSync, config: StoreConfig & {
  readonly callbackURL: string;
  readonly signingKeys: ReadonlyMap<string, Uint8Array>;
}, intent: ShopOrder): Promise<CheckoutResult>;
export function hasCredit(db: DatabaseSync, projectId: string, shopOrder: string): boolean;
export function receivePayment(db: DatabaseSync, request: IncomingMessage, endpoint: {
  readonly projectId: string;
  readonly callbackURL: string;
  readonly signingKeys: ReadonlyMap<string, Uint8Array>;
}): Promise<'credited' | 'replay'>;
