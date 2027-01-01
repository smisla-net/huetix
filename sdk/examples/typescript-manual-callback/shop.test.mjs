// Offline companion to TestInstalledSDKMerchantHTTPSPostgres. Only the Merchant
// API calls are simulated here. The installed v3 verifier and SQL store are real.
import assert from 'node:assert/strict';
import { createHmac } from 'node:crypto';
import { once } from 'node:events';
import { createServer, request } from 'node:http';
import { DatabaseSync } from 'node:sqlite';
import { test } from 'node:test';
import { HuetixClient, ManualFiatClient } from '@huetix/merchant-sdk';
import { GOLDEN, SAVED, TEST_KEY, PROJECT_A, PROJECT_B } from './fixture.mjs';
import { merchant } from './merchant.mts';

const endpoint = new URL('https://store.example.test/hook');
const rule = { projectId: PROJECT_A, origin:'https://checkout.example.test', fiat:'JPY',
  keyVersion:'7', callbackURL:endpoint.href, from:Math.min(Date.now(),Date.parse(SAVED.createdAtUtc))-3600000,
  to:Math.max(Date.now(),Date.parse(SAVED.createdAtUtc))+3600000 };
const config = {
  confirmedRules:[rule],
  origin: 'https://checkout.example.test', projectId: PROJECT_A, keyVersion: '7',
  token: 'hxp1_' + Buffer.alloc(32, 9).toString('base64url'),
};
const intent = { shopOrder: 'cart_1', fiat: 'JPY', money: '320' };
const keys = new Map([['7', TEST_KEY]]);

function setup(t) {
  const db = new DatabaseSync(':memory:');
  t.after(() => db.close());
  t.mock.method(HuetixClient.prototype, 'confirmProject', async project => assert.equal(project, PROJECT_A));
  return { db, shop: merchant(db, config, endpoint, keys) };
}

function callback(reference) {
  const data = JSON.parse(Buffer.from(JSON.parse(GOLDEN).payload, 'base64url'));
  data.external_order_id = reference;
  const bytes = Buffer.from(JSON.stringify(data));
  const profile = 'huetix-paid-v3';
  return Buffer.from(JSON.stringify({ profile, payload: bytes.toString('base64url'),
    signature: createHmac('sha256', TEST_KEY).update(profile+'\n').update(bytes).digest('hex') }));
}

// Local HTTP only for testing the handler before body parsing, under a fixed
// trusted route. The joined PostgreSQL test also uses TLS in both directions.
async function listener(t, shop) {
  const server = createServer(shop.notify);
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => server.close());
  return (body, path = '/hook', host = endpoint.host) => new Promise((resolve, reject) => {
    const req = request({ host:'127.0.0.1', port:server.address().port, method:'POST', path, agent:false,
      headers: { host, 'content-type':'application/json', 'content-length':body.length } }, res => {
      res.resume();
      res.on('end', () => resolve(res.statusCode));
    });
    req.on('error', reject);
    req.setTimeout(2000, () => req.destroy());
    req.end(body);
  });
}

test('one local order, one POST, no checkout after a changed quote or changed binding', async t => {
  const { db, shop } = setup(t);
  let saved;
  const create = t.mock.method(ManualFiatClient.prototype, 'createOrder', async ({ externalOrderId }) => {
    saved = { ...SAVED, externalOrderId, expiredAtUtc: new Date(Date.now()+600000).toISOString() };
    return saved;
  });
  t.mock.method(ManualFiatClient.prototype, 'getOrder', async () => ({ ...saved, created:null }));
  const [a,b] = await Promise.all([shop.checkout(intent), shop.checkout(intent)]);
  assert.equal(a.paymentUrl, SAVED.paymentUrl);
  assert.deepEqual(a,b);
  for (const patch of [{ money:'319' },{ fiat:'USD', money:'3.20' },{ money:320 },{ fiat:'ABC' }]) {
    await assert.rejects(shop.checkout({ ...intent, ...patch }));
  }
  for (const patch of [{ projectId:PROJECT_B }, { origin:'https://other.example.test' }]) {
    const changed = merchant(db, { ...config, ...patch }, endpoint, new Map([...keys,['8', TEST_KEY]]));
    await assert.rejects(changed.checkout(intent));
  }
  const rotated = merchant(db, { ...config, keyVersion:'8', confirmedRules:[] }, endpoint,
    new Map([...keys,['8',Buffer.from('rotated')]]));
  assert.deepEqual(await rotated.checkout(intent),a);
  await assert.rejects(rotated.checkout({ ...intent, shopOrder:'cart_2' }));
  const initial = saved;
  for (const patch of [{ tradeId:'HUETIXTESTORDER002' }, { rate:'1.00' },
    { amount:{ ...initial.amount, raw:'1' } }, { recipient:'0x'+'3'.repeat(40) }]) {
    saved = { ...initial, ...patch };
    await assert.rejects(shop.checkout(intent));
  }
  assert.equal(create.mock.callCount(),1);
  assert.equal(shop.credited(intent.shopOrder),false);
});

test('lost Create, early webhook, read recovery, wrong project/key, commit, identical replay', async t => {
  const { db, shop } = setup(t);
  const post = await listener(t,shop);
  let ref;
  const create = t.mock.method(ManualFiatClient.prototype, 'createOrder', async input => {
    ref = input.externalOrderId;
    throw new Error('synthetic lost response');
  });
  await assert.rejects(shop.checkout(intent), /synthetic lost response/);
  const body = callback(ref);
  assert.equal(await post(body),503);
  let response = { ...SAVED, externalOrderId:ref, created:null, status:'paid' };
  t.mock.method(ManualFiatClient.prototype, 'getOrder', async value => {
    assert.equal(value,ref);
    return response;
  });
  const good = response;
  response = { ...good, original:{ ...good.original, decimal:'321', minorUnits:'321' } };
  await assert.rejects(shop.checkout(intent));
  assert.equal(await post(body),503);
  response = good;
  const rotated = merchant(db, { ...config, keyVersion:'8' }, endpoint, new Map([...keys,['8',Buffer.from('new')]]));
  const recovered = await rotated.checkout(intent);
  assert.equal(recovered.paymentUrl,null);
  assert.equal(recovered.credited,false);
  assert.equal(create.mock.callCount(),1);
  assert.equal(await post(body,'/hook?extra=1'),404);
  assert.equal(await post(body,'/hook','other.example.test'),404);
  assert.equal(await post(GOLDEN),503);
  const foreign = await listener(t,merchant(db,{...config,projectId:PROJECT_B},endpoint,keys));
  assert.equal(await foreign(body),503);
  const wrong = await listener(t,merchant(db,config,endpoint,new Map([['7',Buffer.from('different-test-key')]])));
  assert.equal(await wrong(body),503);
  assert.equal(shop.credited(intent.shopOrder),false);
  assert.equal(await post(body),200);
  assert.equal(await post(body),200);
  assert.equal(await post(Buffer.concat([body,Buffer.from('\n')])),503);
  assert.equal(shop.credited(intent.shopOrder),true);
  assert.equal(db.prepare('SELECT count(*) AS n FROM merchant_manual_paid_v3').get().n,1);
});

test('checkout requires independent operator confirmation before POST and at the exact issue time', async t => {
  const { db } = setup(t);
  const create = t.mock.method(ManualFiatClient.prototype, 'createOrder', async ({ externalOrderId }) =>
    ({ ...SAVED, externalOrderId, createdAtUtc:new Date(rule.to).toISOString() }));
  for (const rules of [[], [rule,rule], [{...rule,keyVersion:'8'}], [{...rule,fiat:'USD'}],
    [{...rule,callbackURL:'https://other.example.test/hook'}], [{...rule,to:Date.now()-1}]]) {
    const shop = merchant(db, { ...config, confirmedRules:rules }, endpoint, new Map([...keys,['8',TEST_KEY]]));
    await assert.rejects(shop.checkout(intent));
  }
  assert.equal(create.mock.callCount(),0);
  const shop = merchant(db,config,endpoint,keys);
  await assert.rejects(shop.checkout(intent));
  assert.equal(create.mock.callCount(),1);
  assert.equal(db.prepare('SELECT count(*) AS n FROM merchant_orders WHERE trade IS NOT NULL').get().n,0);
});

test('lost Create spanning a subsecond rotation never binds an ambiguous key', async t => {
  const { db, shop } = setup(t);
  let ref;
  const create = t.mock.method(ManualFiatClient.prototype, 'createOrder', async input => {
    ref = input.externalOrderId;
    throw new Error('synthetic lost response');
  });
  await assert.rejects(shop.checkout(intent),/synthetic lost response/);
  t.mock.method(ManualFiatClient.prototype, 'getOrder', async () =>
    ({ ...SAVED, externalOrderId:ref, created:null, expiredAtUtc:new Date(Date.now()+600000).toISOString() }));
  const issued = Date.parse(SAVED.createdAtUtc);
  const after = { ...rule, from:issued+500, keyVersion:'8' };
  const rotated = confirmedRules => merchant(db, { ...config, keyVersion:'8', confirmedRules }, endpoint,
    new Map([...keys,['8',Buffer.from('new')]]));
  for (const rules of [[{...rule,to:issued+500},after], [rule,after], [{...rule,to:issued+999}], [after]]) {
    await assert.rejects(rotated(rules).checkout(intent));
    assert.equal(db.prepare('SELECT version FROM merchant_orders').get().version,null);
  }
  // A complete second, including an exact exclusive upper boundary, is sufficient.
  const old = { ...rule, from:issued, to:issued+1000 };
  assert.equal((await rotated([old, {...after,from:issued+1000}]).checkout(intent)).paymentUrl,SAVED.paymentUrl);
  assert.equal(db.prepare('SELECT version FROM merchant_orders').get().version,'7');
  assert.equal(create.mock.callCount(),1);
});
