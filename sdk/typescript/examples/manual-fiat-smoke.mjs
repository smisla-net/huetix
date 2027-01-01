// Copy beside your installed @huetix/merchant-sdk in a server-side test project.
import { pathToFileURL } from 'node:url';

class CheckStopped extends Error {}

function terms(order) {
  return JSON.stringify([
    order.externalOrderId, order.tradeId, order.tradeType, order.chainId,
    order.tokenContract, order.recipient, order.paymentUrl, order.callbackProfile,
    order.original.currency, order.original.decimal, order.original.minorUnits, order.original.scale,
    order.amount.asset, order.amount.decimal, order.amount.raw, order.amount.decimals,
    order.rate, order.rateUnit, order.createdAtUtc, order.expiredAtUtc,
  ]);
}

export async function smoke(client, args) {
  const [mode, externalOrderId, fiat, money] = args;
  if (mode === 'read' && args.length === 2) {
    return { order: await client.getOrder(externalOrderId), replayChecked: false };
  }
  if (mode !== 'check' || args.length !== 4) throw new CheckStopped('USAGE');
  const intent = Object.freeze({ externalOrderId, fiat, money });
  const opened = await client.createOrder(intent);
  if (opened.created !== true) throw new CheckStopped('REFERENCE_NOT_FRESH');
  const saved = await client.getOrder(externalOrderId);
  if (saved.created !== null || terms(saved) !== terms(opened)) {
    throw new CheckStopped('READBACK_MISMATCH');
  }
  // A deliberate same-intent replay only after a definite Create and matching GET.
  // If any call fails, stop; never retry automatically or fall back to v1.
  const repeated = await client.createOrder(intent);
  if (repeated.created !== false || terms(repeated) !== terms(opened) ||
      (saved.status === 'paid' && repeated.status !== 'paid')) {
    throw new CheckStopped('REPLAY_MISMATCH');
  }
  return { order: repeated, replayChecked: true };
}

// The CLI uses one trusted origin and bearer for both clients. The v1 endpoint
// is a read-only identity check, not a fallback order API or a callback proof.
export async function projectSmoke(sdk, { origin, token, expectedProject }, args) {
  const [mode, ref] = args;
  if (!((mode === 'read' && args.length === 2) || (mode === 'check' && args.length === 4)) ||
      typeof ref !== 'string' || !ref || ref.trim() !== ref || /[\p{Cc}\p{Cs}]/u.test(ref) ||
      Buffer.byteLength(ref, 'utf8') > 128) throw new CheckStopped('USAGE');
  if (!origin || !token || typeof expectedProject !== 'string' ||
      /^prj_[a-f0-9]{32}$/.exec(expectedProject)?.[0] !== expectedProject) {
    throw new CheckStopped('PROJECT_CONFIGURATION_REQUIRED');
  }
  const { HuetixClient, ManualFiatClient } = sdk;
  if (typeof HuetixClient?.prototype?.confirmProject !== 'function' || typeof ManualFiatClient !== 'function') {
    throw new CheckStopped('PROJECT_CONFIRMATION_REQUIRED');
  }
  const identity = new HuetixClient(origin, token);
  await identity.confirmProject(expectedProject);
  return smoke(new ManualFiatClient(origin, token), args);
}

async function main(args) {
  try {
    const sdk = await import('@huetix/merchant-sdk');
    const { order, replayChecked } = await projectSmoke(sdk, {
      origin: process.env.HUETIX_CHECKOUT_ORIGIN, token: process.env.HUETIX_ORDER_TOKEN,
      expectedProject: process.env.HUETIX_EXPECTED_PROJECT,
    }, args);
    console.log(JSON.stringify({
      replayChecked, status: order.status, fiat: order.original.currency,
      originalAmount: order.original.decimal, asset: order.amount.asset,
      assetAmount: order.amount.decimal, callbackProfile: order.callbackProfile,
    }));
  } catch (error) {
    const code = error instanceof CheckStopped ? error.message :
      ['payment_not_ready', 'intent_conflict', 'order_not_found', 'project_not_confirmed',
        'connection_check_unavailable', 'invalid_connection_response'].includes(error?.code) ? error.code : 'CHECK_FAILED';
    const id = typeof error?.requestId === 'string' && error.requestId.length === 32 && /^[0-9a-f]{32}$/.test(error.requestId)
      ? ' request_id=' + error.requestId : '';
    if (code === 'PROJECT_CONFIGURATION_REQUIRED') {
      console.error(code + ': configure HUETIX_CHECKOUT_ORIGIN, HUETIX_ORDER_TOKEN and a canonical HUETIX_EXPECTED_PROJECT. No request was made.');
    } else if (code === 'PROJECT_CONFIRMATION_REQUIRED') {
      console.error(code + ': use the reviewed SDK build with confirmProject. No request was made.');
    } else {
      console.error(code + id + ': preserve the same reference and intent; do not create a replacement.');
    }
    process.exitCode = 1;
  }
}

if (process.argv[1] && pathToFileURL(process.argv[1]).href === import.meta.url) {
  await main(process.argv.slice(2));
}
