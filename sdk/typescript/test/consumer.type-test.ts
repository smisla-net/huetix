import {
  HuetixClient, HuetixError, MANUAL_PAID_V3_PROFILE, ManualFiatClient, verifyManualPaidV3, verifyPaidUTXO,
  type ManualFiatOrder, type ManualPaidV3Event, type Order, type OrderStatus, type UTXOOrderInput,
} from '@huetix/merchant-sdk';

const client = new HuetixClient('https://checkout.example.org', 'synthetic-type-check-only');

async function typedConsumer(): Promise<Order> {
  const order = await client.createOrder({ externalOrderId: 'example-14', money: '0.40' });
  const typedState: OrderStatus = order.status;
  const exactAmount: string = order.amount;
  const exactRaw: string | null = order.amountRaw;
  const fiat: 'USD' = order.fiat;
  void [typedState, exactAmount, exactRaw, fiat];

  // @ts-expect-error Numeric money would lose the intended exact representation.
  void client.createOrder({ externalOrderId: 'example-14', money: 0.4 });
  // @ts-expect-error V1 does not accept a currency override.
  void client.createOrder({ externalOrderId: 'example-14', money: '0.40', fiat: 'EUR' });
  // @ts-expect-error Order evidence is immutable to the consumer.
  order.amount = '12.00';
  return order;
}

function safeId(error: unknown): string | null {
  return error instanceof HuetixError ? error.requestId : null;
}
void [typedConsumer, safeId];

async function manualConsumer(raw: Uint8Array, signingKey: Uint8Array): Promise<ManualPaidV3Event> {
  const manual = new ManualFiatClient('https://checkout.example.org', 'synthetic-type-check-only');
  const order: ManualFiatOrder = await manual.createOrder({ externalOrderId: 'manual-01', fiat: 'KWD', money: '12.300' });
  const scale: 0 | 2 | 3 = order.original.scale;
  const chain: 56 = order.chainId;
  const profile: 'huetix-paid-v3' = MANUAL_PAID_V3_PROFILE;
  const exactRaw: string = order.amount.raw;
  void [scale, chain, profile, exactRaw];
  // @ts-expect-error No numeric money is admitted.
  void manual.createOrder({ externalOrderId: 'wrong', fiat: 'JPY', money: 3 });
  // @ts-expect-error The fixed fiat rail is not caller-selected.
  void manual.createOrder({ externalOrderId: 'wrong', fiat: 'JPY', money: '3', tradeType: 'usdt.ton' });
  // @ts-expect-error Fiat codes must match the declared fixed MANUAL catalog.
  void manual.createOrder({ externalOrderId: 'wrong', fiat: 'BTC', money: '3' });
  // @ts-expect-error Exact saved money cannot be edited.
  order.amount.raw = '33';
  // @ts-expect-error Verification requires original wire bytes.
  void verifyManualPaidV3('raw JSON text', { projectId: 'project', keyVersion: '1', signingKey, saved: order });
  return verifyManualPaidV3(raw, { projectId: 'project', keyVersion: '1', signingKey, saved: order });
}
void manualConsumer;

async function utxoConsumer(input: UTXOOrderInput, body: Uint8Array, signingKey: Uint8Array): Promise<string> {
  const created = await client.createUTXOOrder(input);
  const callbackVersion: string = created.callbackVersion;
  const candidate: string | null = created.freshCheckout();
  void candidate;
  // @ts-expect-error A callback version can be larger than a safe JS integer.
  void client.createUTXOOrder({ ...input, callbackVersion: 9007199254740993 });
  const evidence = verifyPaidUTXO(body, {
    projectId: created.projectId, saved: created.saved, keyVersion: callbackVersion, signingKey,
  });
  return evidence.amountRaw;
}

async function legacyRubConsumer(raw: Uint8Array, signingKey: Uint8Array): Promise<'RUB/USDT'> {
  const legacy = await new ManualFiatClient('https://checkout.example.org', 'synthetic-type-check-only')
    .getLegacyRubOrder('old-rub');
  // @ts-expect-error An explicitly selected paid-v2 invoice cannot feed a v3 verifier.
  void verifyManualPaidV3(raw, { projectId: 'project', keyVersion: '1', signingKey, saved: legacy });
  return legacy.rateUnit;
}
void [utxoConsumer, legacyRubConsumer];
