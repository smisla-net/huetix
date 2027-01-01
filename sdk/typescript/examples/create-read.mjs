import { HuetixClient, HuetixError } from '@huetix/merchant-sdk';

const args = process.argv.slice(2);
const origin = process.env.HUETIX_CHECKOUT_ORIGIN;
const token = process.env.HUETIX_ORDER_TOKEN;
const expected = process.env.HUETIX_EXPECTED_PROJECT;
const savedTradeId = process.env.HUETIX_TEST_TRADE_ID;
const [ref] = args;
const projectMatch = typeof expected === 'string' && /^prj_[a-f0-9]{32}$/.exec(expected)?.[0] === expected;
const tradeMatch = typeof savedTradeId === 'string' && /^[A-Za-z0-9]{18}$/.exec(savedTradeId)?.[0] === savedTradeId;
if (args.length !== 1 || !origin || !token || !projectMatch || !tradeMatch || !ref ||
    ref.trim() !== ref || /[\p{Cc}\p{Cs}]/u.test(ref) || Buffer.byteLength(ref, 'utf8') > 128) {
  console.error('Pass only the saved external reference; configure HUETIX_CHECKOUT_ORIGIN, HUETIX_ORDER_TOKEN, HUETIX_EXPECTED_PROJECT and the trusted HUETIX_TEST_TRADE_ID. No request was made.');
  process.exitCode = 2;
} else {
  try {
    const client = new HuetixClient(origin, token);
    await client.confirmProject(expected);
    const order = await client.getOrder(ref);
    if (order.tradeId !== savedTradeId || order.created !== null) {
      console.error('saved_order_not_confirmed: reconcile the original saved invoice.');
      process.exitCode = 1;
    } else {
      console.log('Expected project confirmed. Saved order status:', order.status);
    }
  } catch (error) {
    if (error instanceof HuetixError) console.error(error.message);
    else console.error('Invalid SDK configuration or order input.');
    process.exitCode = 1;
  }
}
