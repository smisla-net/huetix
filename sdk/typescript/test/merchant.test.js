import assert from 'node:assert/strict';
import { execFile, execFileSync } from 'node:child_process';
import { createHash, createHmac } from 'node:crypto';
import { readFileSync, mkdtempSync, rmSync } from 'node:fs';
import { createServer } from 'node:https';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, before, test } from 'node:test';
import { inspect, promisify } from 'node:util';
import {
  HuetixAPIError, HuetixClient, HuetixProtocolError, HuetixTransportError, ManualFiatClient, verifyManualPaidV3, verifyPaidUTXO,
} from '../index.js';
import { smoke } from '../examples/manual-fiat-smoke.mjs';

const FILE_ENV = 'HUETIX_SDK_TEST_TLS_DIR';
const local = process.env[FILE_ENV];
const projectA = 'hxp1_' + Buffer.alloc(32, 11).toString('base64url');
const projectB = 'hxp1_' + Buffer.alloc(32, 22).toString('base64url');
const readA = 'hxp1_' + Buffer.alloc(32, 33).toString('base64url');
const requestId = '0123456789abcdef0123456789abcdef';
const hidden = 'private-raw-response-detail';
const buyId = 'AbCdEfGhIjKlMnOpQr';
const path = '/api/merchant/v1/order';
const manualPath = '/api/merchant/v2/order';
const connectionPath = '/api/merchant/v1/connection';
const expectedA = 'prj_' + 'a'.repeat(32);
const expectedB = 'prj_' + 'b'.repeat(32);
const manualTrade = 'HUETIXTESTORDER001';
const manualRef = 'sku /+ 24';
const manualContract = '0x55d398326f99059ff775485246999027b3197955';
const manualScaleCases = {
  USD: 2, EUR: 2, CHF: 2, GBP: 2, CNY: 2, RUB: 2, UAH: 2, BYN: 2, KZT: 2, PLN: 2,
  CZK: 2, NOK: 2, SEK: 2, DKK: 2, AUD: 2, CAD: 2, NZD: 2, SGD: 2, HKD: 2, INR: 2,
  TRY: 2, AED: 2, SAR: 2, JPY: 0, CLP: 0, VND: 0, KRW: 0, KWD: 3, BHD: 3, OMR: 3,
};
const signedVector = {"payload":"eyJhY3R1YWxfYW1vdW50IjoiMC4xMSIsImFjdHVhbF9hbW91bnRfcmF3IjoiMTEwMDAwMDAwMDAwMDAwMDAwIiwiYXNzZXQiOiJVU0RUIiwiYXNzZXRfZGVjaW1hbHMiOjE4LCJjaGFpbl9pZCI6NTYsImV2ZW50X2lkIjoiNDBmMTZlNzk4Y2JhMDBmNzBjZDA1ZDBmOWY0MDI2YWYwYTg0NGRiMTE5MWE5NjdhMjE5NGRlY2ViNGE4ZjA4MSIsImV4dGVybmFsX29yZGVyX2lkIjoic2t1IC8rIDI0IiwiZmlhdCI6IkpQWSIsImtleV92ZXJzaW9uIjoiNyIsIm9yaWdpbmFsX2Ftb3VudCI6IjMyMCIsIm9yaWdpbmFsX21pbm9yIjoiMzIwIiwib3JpZ2luYWxfc2NhbGUiOjAsInByb2plY3RfaWQiOiJwcmpfMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDEiLCJyZWNlaXB0X2xvZ19vcmRpbmFsIjozMSwicmVjaXBpZW50IjoiMHgyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyIiwidG9rZW5fY29udHJhY3QiOiIweDU1ZDM5ODMyNmY5OTA1OWZmNzc1NDg1MjQ2OTk5MDI3YjMxOTc5NTUiLCJ0cmFkZV9pZCI6IkhVRVRJWFRFU1RPUkRFUjAwMSIsInRyYWRlX3R5cGUiOiJ1c2R0LmJlcDIwIiwidHhfaGFzaCI6IjB4YWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYiJ9","profile":"huetix-paid-v3","signature":"f1f2e0e5482c0e3f956f4153f4e56918d060961ed6e0160c90ca1ac71a81d704"};
const nativeTONMemo = '48391726';
const tonAddress = 'UQAREREREREREREREREREREREREREREREREREREREREREbvW';
const tonRaw = '0:1111111111111111111111111111111111111111111111111111111111111111';
const badFriendly = {
  'ton-invalid-crc': 'UQAREREREREREREREREREREREREREREREREREREREREREbvX',
  'ton-bounceable': 'EQAREREREREREREREREREREREREREREREREREREREREREeYT',
  'ton-testnet': '0QAREREREREREREREREREREREREREREREREREREREREREQBc',
  'ton-masterchain': 'Uf8REREREREREREREREREREREREREREREREREREREREREUSe',
};
const tonMaster = 'EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs';
const tonContract = 'ton-memo-v1';

if (!local) {
  test('run the HTTPS contract on a fresh local trust root', () => {
    const dir = mkdtempSync(join(tmpdir(), 'huetix-sdk-tls-'));
    try {
      execFileSync('openssl', ['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
        '-subj', '/CN=Huetix SDK fixture', '-addext', 'subjectAltName=IP:127.0.0.1',
        '-keyout', join(dir, 'key.pem'), '-out', join(dir, 'cert.pem')], { stdio: 'pipe' });
      const report = execFileSync(process.execPath, ['--test', import.meta.filename], {
        encoding: 'utf8', timeout: 45_000, env: {
          PATH: process.env.PATH, [FILE_ENV]: dir, NODE_EXTRA_CA_CERTS: join(dir, 'cert.pem'),
          NODE_USE_ENV_PROXY: '1', HTTPS_PROXY: 'http://127.0.0.1:2', HTTP_PROXY: 'http://127.0.0.1:2',
        },
      });
      process.stdout.write(report.trimEnd().split('\n').map((line) => 'isolated: ' + line).join('\n') + '\n');
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
} else {
  test('legacy fixed RUB keeps its own creation, read and callback profile', async () => {
    const common = new ManualFiatClient(origin, projectA);
    await common.confirmProject(expectedA);
    const legacy = await common.createLegacyRubOrder('legacy-rub', '600.10');
    assert.equal(legacy.callbackProfile, 'huetix-paid-v2');
    assert.equal(legacy.original.minorUnits, '60010');
    assert.equal(legacy.created, true);
    assert.equal((await common.getLegacyRubOrder('legacy-rub')).created, null);
    await assert.rejects(common.getOrder('legacy-rub'), { code: 'invalid_manual_fiat_order' });
    await assert.rejects(common.createLegacyRubOrder('common-while-expecting-legacy', '600.10'),
      { code: 'invalid_manual_fiat_order', outcomeUnknown: true });
  });
  const utxoVectors = JSON.parse(readFileSync(new URL('../../go/testdata/paid_utxo.json', import.meta.url), 'utf8'));
  test('guarded UTXO creation preserves exact versions and verifies the corresponding paid output', async () => {
    const client = new HuetixClient(origin, projectA);
    for (const vector of [utxoVectors[0], utxoVectors[2]]) {
      const terms = vector.order.data;
      const input = { externalOrderId: terms.external_order_id, money: terms.money, projectId: expectedA,
        network: terms.network, address: terms.address, callbackVersion: '9007199254740993' };
      const invoice = await client.createUTXOOrder(input);
      assert.equal(invoice.callbackVersion, input.callbackVersion);
      assert.equal(invoice.freshCheckout(), origin + '/pay/checkout/' + terms.trade_id);
      const replay = await client.createUTXOOrder(input);
      assert.equal(replay.saved.tradeId, invoice.saved.tradeId);
      assert.equal(replay.freshCheckout(), null);
      assert.equal((await client.getOrder(input.externalOrderId)).amountRaw, terms.amount_raw);
      const binding = { saved: invoice.saved, projectId: expectedA, keyVersion: '7',
        signingKey: Buffer.from('fake-merchant-test-key-7') };
      const raw = Buffer.from(JSON.stringify(vector.body));
      const event = verifyPaidUTXO(raw, binding);
      assert.equal(event.eventId, vector.body.event_id);
      assert.equal(event.amountRaw, terms.amount_raw);
      assert.throws(() => verifyPaidUTXO(raw, { ...binding, projectId: expectedB }), { code: 'invalid_paid_utxo' });
      for (const ref of ['utxo-missing-ack', 'utxo-foreign-url', 'utxo-inconsistent-raw', 'utxo-rotated']) {
        const before = seenPaths.length;
        await assert.rejects(client.createUTXOOrder({ ...input, externalOrderId: ref }),
          { code: 'invalid_order_response', outcomeUnknown: true });
        assert.equal(seenPaths.length, before + 1);
      }
      await assert.rejects(client.createUTXOOrder({ ...input, address: input.address + 'x' }), TypeError);
    }
  });
  const actors = new Map([[projectA, ['A', true]], [projectB, ['B', true]], [readA, ['A', false]]]);
  const store = new Map();
  const seen = new Map();
  const manualSeen = new Map();
  const manualStore = new Map();
  const seenPaths = [];
  let redirectHit = 0;
  let connectionVariant = 'stock';
  let origin;
  let trapOrigin;
  let server;
  let trap;
  const post = (client, externalOrderId, money = '12.30', tradeType, paymentContract) =>
    client.createOrder({ externalOrderId, money, tradeType, paymentContract });
  const cert = { key: readFileSync(join(local, 'key.pem')), cert: readFileSync(join(local, 'cert.pem')) };

  function body(data, status, order, msg) {
    data.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'X-Request-ID': requestId });
    data.end(JSON.stringify(order ? { code: status, data: order } : { code: status, error: { code: msg } }));
  }

  const shortIDs = {
    short: requestId, 'short-missing': null, 'short-duplicate': [requestId, requestId],
    'short-combined': requestId + ', ' + requestId, 'short-malformed': projectA,
  };

  function shortResponse(res, status, raw, id) {
    const headers = { 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(raw) + 5 };
    if (id !== null) headers['X-Request-ID'] = id;
    res.writeHead(status, headers);
    res.end(raw);
  }

  function listen(srv) {
    return new Promise((resolve) => srv.listen(0, '127.0.0.1', () => resolve('https://127.0.0.1:' + srv.address().port)));
  }

  before(async () => {
    trap = createServer(cert, (_req, res) => { redirectHit++; res.end('no'); });
    trapOrigin = await listen(trap);
    server = createServer(cert, async (req, res) => {
      const u = new URL(req.url, origin);
      seenPaths.push(u.pathname);
      if (u.pathname === connectionPath) {
        const token = (req.headers.authorization ?? '').slice('Bearer '.length);
        const actor = actors.get(token);
        const expected = actor?.[0] === 'A' ? expectedA : actor?.[0] === 'B' ? expectedB : null;
        if (!expected || !req.headers.authorization?.startsWith('Bearer ') ||
            req.method !== 'GET' || u.search || req.headers.host !== origin.slice(8) ||
            req.headers.cookie || req.headers['content-length'] || req.headers['transfer-encoding'] ||
            req.headers['x-huetix-expected-project'] !== expected) {
          res.writeHead(404, { 'Cache-Control': 'no-store', 'X-Request-ID': requestId }); res.end(); return;
        }
        if (connectionVariant === 'redirect') { res.writeHead(307, { Location: trapOrigin + '/trap' }); res.end(); return; }
        const cache = connectionVariant === 'cacheable' ? 'public' : 'no-store';
        const proof = connectionVariant === 'wrong-exact-value' ? '{"same_project":null}' : '{"same_project":true}';
        res.writeHead(200, { 'Cache-Control': cache, 'Content-Type': 'application/json; charset=utf-8', 'X-Request-ID': requestId });
        res.end(proof); return;
      }
      if (![path, manualPath].includes(u.pathname) || req.headers.host !== origin.slice(8)) {
        body(res, 404, null, 'order_not_found'); return;
      }
      const actor = actors.get((req.headers.authorization ?? '').slice('Bearer '.length));
      if (!actor || !req.headers.authorization?.startsWith('Bearer ')) {
        body(res, 401, null, 'credential_authentication_failed'); return;
      }
      let request = null;
      if (req.method === 'POST') {
        if (!actor[1]) { body(res, 401, null, 'credential_authentication_failed'); return; }
        const result = [];
        for await (const chunk of req) result.push(chunk);
        request = JSON.parse(Buffer.concat(result).toString('utf8'));
      }
      const ref = request?.external_order_id ?? u.searchParams.get('external_order_id');
      const key = actor[0] + ':' + ref;
      if (u.pathname === manualPath) {
        manualSeen.set(key, (manualSeen.get(key) ?? 0) + 1);
        const prior = manualStore.get(key);
        if (req.method === 'GET') {
          if (ref === 'legacy-body') body(res, 200, { schema: 'legacy-usd', money: '12.30' });
          else if (prior) body(res, 200, prior);
          else body(res, 404, null, 'order_not_found');
          return;
        }
        if (req.method !== 'POST' || Object.keys(request).sort().join(',') !== 'external_order_id,fiat,money,trade_type' ||
            request.trade_type !== 'usdt.bep20' || !Object.hasOwn(manualScaleCases, request.fiat) || typeof request.money !== 'string') {
          body(res, 400, null, 'invalid_request'); return;
        }
        const scale = manualScaleCases[request.fiat];
        const [whole, fraction = ''] = request.money.split('.');
        const frac = fraction.padEnd(scale, '0');
        const money = scale ? whole + '.' + frac : whole;
        if (prior) {
          if (prior.money !== money || prior.fiat !== request.fiat) body(res, 409, null, 'intent_conflict');
          else body(res, 200, prior);
          return;
        }
        const row = {
          schema: 'huetix-bsc-usdt-checkout-v3', external_order_id: ref, trade_id: manualTrade, trade_type: 'usdt.bep20',
          chain_id: 56, token_contract: manualContract, recipient: '0x' + '2'.repeat(40),
          asset: 'USDT', asset_decimals: 18, fiat: request.fiat, money, minor: (whole + frac).replace(/^0+/, ''), scale,
          actual_amount: '0.11', actual_amount_raw: '110000000000000000', rate: '2990.1234', rate_unit: request.fiat + '/USDT',
          created_at_utc: '2026-12-10T03:00:00Z', expired_at_utc: '2026-12-10T03:20:00Z', status: 'waiting',
          callback_profile: 'huetix-paid-v3', payment_url: origin + '/pay/checkout/' + manualTrade,
        };
        if (ref === 'legacy-rub') {
          row.schema = 'huetix-fixed-checkout-v2';
          row.callback_profile = 'huetix-paid-v2';
        }
        const invalid = {
          'v2-bad-raw': { actual_amount_raw: '110000000000000001' }, 'v2-unsafe-decimal': { money: 320 },
          'v2-untrusted-rail': { chain_id: 1 }, 'v2-foreign-origin': { payment_url: trapOrigin + '/pay/checkout/' + manualTrade },
          'v2-overflow': { actual_amount: '9'.repeat(62) + '.00', actual_amount_raw: '9'.repeat(62) + '0'.repeat(18) },
          'v2-bad-profile': { callback_profile: 'huetix-paid-v2' }, 'v2-invalid-date': { created_at_utc: '2026-02-30T03:00:00Z', expired_at_utc: '2026-03-02T03:20:00Z' },
          'v2-paid-on-create': { status: 'paid' }, 'v2-wrong-origin-money': { money: '321', minor: '321' },
          'v2-noncanonical-wire-number': { scale: '0' }, 'v2-alt-contract': { token_contract: '0x' + '5'.repeat(40) },
        };
        if (Object.hasOwn(invalid, ref)) {
          body(res, 201, { ...row, ...invalid[ref] }); return;
        }
        manualStore.set(key, row);
        if (ref === 'v2-dropped') req.socket.destroy();
        else body(res, 201, row);
        return;
      }
      seen.set(key, (seen.get(key) ?? 0) + 1);

      const prior = store.get(key);
      if (req.method === 'GET') {
        if (ref === 'short-read') shortResponse(res, 200, hidden, requestId);
        else if (!prior) body(res, 404, null, 'order_not_found');
        else body(res, 200, prior);
        return;
      }
      if (['bitcoin.btc', 'litecoin.ltc'].includes(request.trade_type)) {
        const terms = utxoVectors.find((v) => v.order.data.network === request.expected_network)?.order.data;
        if (!terms || request.fiat !== 'USD' || request.expected_address !== terms.address || request.expected_project_id !== expectedA ||
            request.expected_callback_version !== '9007199254740993' || request.payment_contract !== terms.payment_contract) {
          body(res, 409, null, 'intent_conflict'); return;
        }
        const row = { ...terms, external_order_id: ref, payment_url: origin + '/pay/checkout/' + terms.trade_id,
          last_eligible_height: terms.checked_height + (terms.network === 'bitcoin:main' ? 6 : 24) };
        const verified = { project_id: expectedA, callback_version: request.expected_callback_version };
        if (ref === 'utxo-rotated') verified.callback_version = '9007199254740992';
        if (ref === 'utxo-foreign-url') row.payment_url = trapOrigin + '/pay/checkout/' + terms.trade_id;
        if (ref === 'utxo-inconsistent-raw') row.amount_raw = '501';
        if (!prior && !ref.startsWith('utxo-')) store.set(key, row);
        body(res, prior ? 200 : 201, ref === 'utxo-missing-ack' ? row : { ...row, verified_receiver: verified });
        return;
      }
      const creates = {
        external_order_id: ref, trade_id: buyId, trade_type: request.trade_type === 'ethereum.erc20' ? 'ethereum.eth' : request.trade_type,
        money: request.money, fiat: request.fiat, mode: 'fixed',
        amount: '12.309999999999999999', amount_raw: '12309999999999999999', rate: '0.999999999999999999999',
        rate_unit: 'USD/USDT', crypto: 'USDT', address: '0x' + 'a'.repeat(40),
        expired_at: 1800000000, status: 1, payment_url: origin + '/pay/checkout/' + buyId,
        chain_id: 56, token_contract: '0x' + 'b'.repeat(40), decimals: 18,
      };
      if (creates.trade_type === 'ethereum.eth') {
        Object.assign(creates, { crypto: 'ETH', rate_unit: 'USD/ETH', chain_id: 1, token_contract: null, network: 'ethereum' });
      }
      if (request.trade_type === 'ton.gram' || request.trade_type === 'usdt.ton') {
        if (request.payment_contract !== tonContract && ref !== 'ton-accepts-bad-request') {
          body(res, 400, null, 'memo_contract_required'); return;
        }
        const usdt = request.trade_type === 'usdt.ton';
        const tonMemo = usdt ? '48273160' : nativeTONMemo;
        const crypto = usdt ? 'USDT' : 'GRAM';
        const amount = '12.3';
        const raw = usdt ? '12300000' : '12300000000';
        const jetton = usdt ? 'jetton=' + tonMaster + '&' : '';
        Object.assign(creates, { crypto, rate_unit: 'USD/' + crypto, address: tonAddress, address_raw: tonRaw, chain_id: null,
          amount_policy: 'ton-invoice-exact-v1', matching_policy: 'ton-invoice-memo-v1',
          decimals: usdt ? 6 : 9, token_contract: usdt ? tonMaster : null, network: 'ton-mainnet', network_global_id: -239,
          amount, amount_raw: raw, rate: '1.00', memo_required: true, memo: tonMemo, payment_contract: tonContract,
          payment_uri: 'ton://transfer/' + tonAddress + '?' + jetton + 'amount=' + raw + '&text=' + tonMemo });
        switch (ref) {
          case 'ton-no-required': delete creates.memo_required; break;
          case 'ton-optional': creates.memo_required = false; break;
          case 'ton-no-memo': delete creates.memo; break;
          case 'ton-bad-memo':
            creates.memo = 'HX-' + 'ab'.repeat(16);
            creates.payment_uri = creates.payment_uri.replace('&text=' + tonMemo, '&text=' + creates.memo);
            break;
          case 'ton-bad-network': creates.network = 'ton'; break;
          case 'ton-bad-global': creates.network_global_id = -3; break;
          case 'ton-bad-decimals': creates.decimals = 18; break;
          case 'ton-bad-contract': creates.payment_contract = 'epusdt-ton-memo-v1'; break;
          case 'ton-bad-raw': creates.amount_raw = '1'; break;
          case 'ton-bad-link': creates.payment_uri = 'ton://transfer/synthetic'; break;
          case 'ton-bad-master': creates.token_contract = null; break;
          case 'ton-wrong-address-raw': creates.address_raw = '0:' + 'aa'.repeat(32); break;
          case 'ton-missing-address-raw': delete creates.address_raw; break;
          case 'ton-wrong-amount-policy': creates.amount_policy = 'legacy-usd'; break;
          case 'ton-wrong-matching-policy': creates.matching_policy = 'amount-only'; break;
          case 'ton-missing-matching-policy': delete creates.matching_policy; break;
        }
        if (Object.hasOwn(badFriendly, ref)) {
          creates.address = badFriendly[ref];
          creates.payment_uri = 'ton://transfer/' + creates.address + '?' + jetton + 'amount=' + raw + '&text=' + tonMemo;
        }
      }
      if (ref === 'redirect') {
        res.writeHead(307, { Location: trapOrigin + '/never', 'X-Request-ID': requestId });
        res.end(hidden);
      } else if (ref === 'not-ready') {
        body(res, 503, null, 'payment_not_ready');
      } else if (ref === 'safe-error' || ref === 'duplicate-id') {
        res.writeHead(503, { 'Content-Type': 'application/json', 'X-Request-ID': ref === 'duplicate-id' ? [requestId, requestId] : requestId });
        res.end(JSON.stringify({ code: 503, error: { code: hidden + projectA }, body: hidden }));
      } else if (ref === 'unexpected-4xx') {
        body(res, 409, null, hidden);
      } else if (ref === 'malformed-4xx') {
        res.writeHead(403, { 'Content-Type': 'text/html' });
        res.end(hidden);
      } else if (ref === 'large') {
        res.writeHead(201, { 'Content-Type': 'application/json', 'Content-Length': 65_537 });
        res.end('a'.repeat(65_537));
      } else if (Object.hasOwn(shortIDs, ref)) {
        shortResponse(res, 201, JSON.stringify({ code: 201, data: creates }), shortIDs[ref]);
      } else if (ref === 'slow') {
        res.writeHead(201, { 'Content-Type': 'application/json', 'X-Request-ID': requestId });
        res.flushHeaders();
        const trickle = setInterval(() => res.write(' '), 15);
        res.on('close', () => clearInterval(trickle));
      } else if (ref === 'other-link') {
        body(res, 201, { ...creates, payment_url: trapOrigin + '/pay/checkout/' + buyId });
      } else if (ref === 'other-identity') {
        body(res, 201, { ...creates, external_order_id: 'other-order' });
      } else if (ref === 'money-number') {
        body(res, 201, { ...creates, money: 12.3 });
      } else if (ref === 'duplicate-json' || ref === 'unsafe-epoch' || ref === 'fractional-status') {
        res.writeHead(201, { 'Content-Type': 'application/json' });
        const packet = JSON.stringify(creates);
        if (ref === 'duplicate-json') res.end('{"code":201,"data":' + packet + ',"\\u0064ata":' + packet + '}');
        else res.end('{"code":201,"data":' + (ref === 'unsafe-epoch'
          ? packet.replace('1800000000', '9007199254740993') : packet.replace('"status":1', '"status":1.0')) + '}');
      } else if (ref === 'missing-memo') {
        body(res, 201, { ...creates, memo_required: true });
      } else if (prior && (prior.money !== request.money || prior.trade_type !== creates.trade_type)) {
        body(res, 409, null, 'intent_conflict');
      } else if (prior) {
        body(res, 200, prior);
      } else {
        store.set(key, creates);
        if (ref === 'drop-ack') req.socket.destroy();
        else body(res, 201, creates);
      }
    });
    origin = await listen(server);
  });

  after(async () => {
    for (const srv of [server, trap]) {
      if (srv) {
        srv.closeAllConnections();
        await new Promise((resolve) => srv.close(resolve));
      }
    }
  });

  const client = () => new HuetixClient(origin, projectA);

  test('strict origin, canonical token and string money before I/O', async () => {
    for (const bad of ['http://merchant.example', 'https://user:pw@merchant.example',
      'https://merchant.example/path', 'https://merchant.example?x=y', 'https://merchant.example:0',
      'https://merchant.example\n', 'https://merchant.example/#x']) {
      assert.throws(() => new HuetixClient(bad, projectA), TypeError);
    }
    assert.throws(() => new HuetixClient(origin, projectA.slice(0, -1) + 'B'), TypeError);
    assert.throws(() => new HuetixClient(origin, projectA + '\n'), TypeError);
    const c = client();
    for (const money of [12.3, 0, '0.00', '01.00', '1e2', '12.300', '12.30\n']) {
      await assert.rejects(post(c, 'blocked', money), TypeError);
    }
    for (const bad of [' x', 'x\u0085', 'x\ud800', 'x'.repeat(129)]) {
      await assert.rejects(c.getOrder(bad), TypeError);
    }
    await assert.rejects(c.createOrder({ externalOrderId: 'blocked', money: '12.30', fiat: 'EUR' }), TypeError);
    assert.equal(seen.has('A:blocked'), false);
  });

  test('ordinary create, exact replay, read-only scope, and project isolation', async () => {
    const c = client();
    const ref = 'shop №42 / ? % &';
    const first = await post(c, ref);
    assert.equal(first.created, true);
    assert.equal(first.fiat, 'USD');
    assert.equal(first.money, '12.30');
    assert.equal(first.amount, '12.309999999999999999');
    assert.equal(first.amountRaw, '12309999999999999999');
    assert.equal(first.rate, '0.999999999999999999999');
    assert.equal(first.paymentUrl, origin + '/pay/checkout/' + buyId);
    assert.equal(first.status, 1);
    assert.ok(Object.isFrozen(first));
    assert.deepEqual(await post(c, ref), { ...first, created: false });
    await assert.rejects(post(c, ref, '12.31'), { code: 'intent_conflict', httpStatus: 409, outcomeUnknown: false });
    const read = new HuetixClient(origin, readA);
    assert.deepEqual(await read.getOrder(ref), { ...first, created: null });
    await assert.rejects(post(read, 'readonly-denied'), { code: 'credential_authentication_failed', httpStatus: 401 });
    await assert.rejects(new HuetixClient(origin, projectB).getOrder(ref), { code: 'order_not_found', httpStatus: 404 });
  });

  test('v1 ETH alias and TON memo remain method-specific', async () => {
    assert.equal((await post(client(), 'eth-alias', '12.30', 'ethereum.erc20')).tradeType, 'ethereum.eth');
    for (const [method, scale, master] of [['ton.gram', 9, null], ['usdt.ton', 6, tonMaster]]) {
      const ref = 'ton-good-' + method;
      const ton = await post(client(), ref, '12.30', method, tonContract);
      assert.equal(ton.memoRequired, true);
      assert.equal(ton.memo, method === 'usdt.ton' ? '48273160' : nativeTONMemo);
      assert.equal(ton.network, 'ton-mainnet');
      assert.equal(ton.paymentContract, tonContract);
      assert.equal(ton.decimals, scale);
      assert.equal(ton.tokenContract, master);
      assert.deepEqual(await client().getOrder(ref), { ...ton, created: null });
    }
    for (const ref of ['ton-no-required', 'ton-optional', 'ton-no-memo', 'ton-bad-memo', 'ton-bad-network',
      'ton-bad-global', 'ton-bad-decimals', 'ton-bad-contract', 'ton-bad-raw', 'ton-bad-link', 'ton-bad-master',
      ...Object.keys(badFriendly), 'ton-wrong-address-raw', 'ton-missing-address-raw',
      'ton-wrong-amount-policy', 'ton-wrong-matching-policy', 'ton-missing-matching-policy']) {
      await assert.rejects(post(client(), ref, '12.30', 'usdt.ton', tonContract), {
        name: 'HuetixProtocolError', code: 'invalid_order_response', outcomeUnknown: true,
      });
    }
    await assert.rejects(client().getOrder('ton-bad-network'), {
      name: 'HuetixProtocolError', code: 'invalid_order_response', outcomeUnknown: false,
    });
    assert.equal((await post(client(), 'unmodeled-rail', '12.30', 'future.example')).tradeType, 'future.example');
    await assert.rejects(post(client(), 'ton-required', '12.30', 'ton.gram'), { code: 'memo_contract_required' });
    await assert.rejects(post(client(), 'ton-accepts-bad-request', '12.30', 'ton.gram', 'epusdt-ton-memo-v1'), HuetixProtocolError);
    await assert.rejects(post(client(), 'missing-memo'), HuetixProtocolError);
  });

  test('never follow an authenticated redirect or expose its URI', async () => {
    await assert.rejects(post(client(), 'redirect'), (e) =>
      e instanceof HuetixProtocolError && e.httpStatus === 307 && e.outcomeUnknown && e.requestId === requestId &&
      !inspect(e).includes(trapOrigin) && !inspect(e).includes(projectA));
    assert.equal(seen.get('A:redirect'), 1);
    assert.equal(redirectHit, 0);
  });

  test('known statuses and exact request ID are safe; raw body and token are not exposed', async () => {
    await assert.rejects(post(client(), 'not-ready'), { code: 'payment_not_ready', outcomeUnknown: false, requestId });
    await assert.rejects(post(client(), 'safe-error'), (e) =>
      e instanceof HuetixAPIError && e.code === 'unexpected_http_error' && e.requestId === requestId &&
      e.outcomeUnknown && !inspect(e).includes(hidden) && !inspect(e).includes(projectA) &&
      !e.message.includes(requestId) && e.cause === undefined);
    await assert.rejects(post(client(), 'duplicate-id'), { httpStatus: 503, requestId: null });
    await assert.rejects(post(client(), 'unexpected-4xx'), {
      name: 'HuetixAPIError', code: 'unexpected_http_error', httpStatus: 409, outcomeUnknown: true,
    });
    await assert.rejects(post(client(), 'malformed-4xx'), {
      name: 'HuetixAPIError', code: 'unexpected_http_error', httpStatus: 403, outcomeUnknown: true,
    });
    assert.ok(!inspect(client()).includes(projectA));
  });

  test('duplicate JSON, dishonest identity or money, and unsafe integer never yield an invoice', async () => {
    for (const ref of ['duplicate-json', 'other-link', 'other-identity', 'money-number', 'unsafe-epoch', 'fractional-status']) {
      await assert.rejects(post(client(), ref), { name: 'HuetixProtocolError', code: 'invalid_order_response', outcomeUnknown: true });
    }
  });

  test('first-call example confirms the exact saved invoice in the expected project', async () => {
    const id = 'existing-first-call';
    await post(client(), id); // pre-existing synthetic shop invoice, not a CLI operation
    const before = seenPaths.length;
    const run = promisify(execFile);
    const exe = new URL('../examples/create-read.mjs', import.meta.url);
    const env = { ...process.env, HUETIX_CHECKOUT_ORIGIN: origin, HUETIX_ORDER_TOKEN: readA,
      HUETIX_EXPECTED_PROJECT: expectedA, HUETIX_TEST_TRADE_ID: buyId };
    const cli = (args, extra = {}) => run(process.execPath, [exe.pathname, ...args], { env: { ...env, ...extra }, timeout: 15000 });
    await assert.rejects(cli([id, '12.30']), e => e.code === 2 && e.stderr.includes('No request was made.'));
    for (const savedTradeId of ['', buyId + '\n', 'too-short']) {
      await assert.rejects(cli([id], { HUETIX_TEST_TRADE_ID: savedTradeId }), e =>
        e.code === 2 && e.stdout === '' && e.stderr.includes('No request was made.'));
    }
    assert.equal(seenPaths.length, before);
    const read = await cli([id]);
    assert.equal(read.stdout.trim(), 'Expected project confirmed. Saved order status: 1');
    assert.equal(read.stderr, '');
    assert.deepEqual(seenPaths.slice(before), [connectionPath, path]);
    const beforeWrong = seenPaths.length;
    await assert.rejects(cli([id], { HUETIX_EXPECTED_PROJECT: expectedB }), e =>
      e.code === 1 && e.stdout === '' && e.stderr.trim() === 'project_not_confirmed (HTTP 404)');
    assert.deepEqual(seenPaths.slice(beforeWrong), [connectionPath]);
    const beforeOther = seenPaths.length;
    await assert.rejects(cli([id], { HUETIX_TEST_TRADE_ID: 'OtherSavedOrder001' }), e =>
      e.code === 1 && e.stdout === '' && e.stderr.trim() ===
        'saved_order_not_confirmed: reconcile the original saved invoice.');
    assert.deepEqual(seenPaths.slice(beforeOther), [connectionPath, path]);

    const c = new HuetixClient(origin, readA);
    const beforeLocal = seenPaths.length;
    await assert.rejects(c.confirmProject(expectedA + '\n'), TypeError);
    assert.equal(seenPaths.length, beforeLocal);
    assert.equal(await c.confirmProject(expectedA), undefined);
    const oldHit = redirectHit;
    try {
      for (const [variant, code] of [['cacheable', 'invalid_connection_response'],
        ['wrong-exact-value', 'invalid_connection_response'], ['redirect', 'unexpected_http_status']]) {
        connectionVariant = variant;
        await assert.rejects(c.confirmProject(expectedA), { name: 'HuetixProtocolError', code, outcomeUnknown: false });
      }
    } finally {
      connectionVariant = 'stock';
    }
    assert.equal(redirectHit, oldHit);
    assert.deepEqual(seenPaths.slice(beforeLocal), [connectionPath, connectionPath, connectionPath, connectionPath]);
    assert.equal(seen.get('A:' + id), 3); // one seed, one exact read, one rejected read; never a second Create
  });

  test('lost acknowledgement is not retried; exact caller replay returns the saved invoice', async () => {
    const c = client();
    await assert.rejects(post(c, 'drop-ack'), { name: 'HuetixTransportError', outcomeUnknown: true, requestId: null });
    assert.equal(seen.get('A:drop-ack'), 1);
    assert.equal((await post(c, 'drop-ack')).created, false);
    assert.equal((await c.getOrder('drop-ack')).tradeId, buyId);
  });

  test('short body or timeout over HTTPS preserves only a validated request ID', async () => {
    await assert.rejects(post(client(), 'large'), { code: 'response_too_large', outcomeUnknown: true });
    const transportFailure = (id, outcomeUnknown) => (e) =>
      e instanceof HuetixTransportError && e.code === 'transport_failed' && e.httpStatus === null &&
      e.outcomeUnknown === outcomeUnknown && e.requestId === id && e.message === 'transport_failed' &&
      e.cause === undefined && !inspect(e).includes(hidden) && !inspect(e).includes(projectA);

    for (const ref of Object.keys(shortIDs)) {
      await assert.rejects(post(client(), ref), transportFailure(ref === 'short' ? requestId : null, true));
      assert.equal(seen.get('A:' + ref), 1);
    }
    await assert.rejects(client().getOrder('short-read'), transportFailure(requestId, false));
    assert.equal(seen.get('A:short-read'), 1);
    const quick = new HuetixClient(origin, projectA, { timeoutMs: 180 });
    await assert.rejects(post(quick, 'slow'), transportFailure(requestId, true));
    assert.equal(seen.get('A:slow'), 1);
  });

  test('an untrusted certificate is rejected even when Node disables default verification', async () => {
    const run = promisify(execFile);
    const proc = await run(process.execPath, ['--input-type=module', '-e',
      'import {HuetixClient} from ' + JSON.stringify(new URL('../index.js', import.meta.url).href) + ';' +
      'const x = new HuetixClient(process.env.X_ORIGIN, process.env.X_KEY, {timeoutMs:1000});' +
      'try { await x.getOrder("no-cert"); process.exitCode=1; }' +
      'catch(e) { if(e.code!=="transport_failed" || e.outcomeUnknown!==false) process.exitCode=2; }'],
    { env: { PATH: process.env.PATH, X_ORIGIN: origin, X_KEY: projectA, NODE_TLS_REJECT_UNAUTHORIZED: '0' }, timeout: 4000 });
    assert.equal(proc.stdout, '');
    assert.equal(seen.has('A:no-cert'), false);
  });

  test('v2 fixed fiat: exact v2 create/read/replay, official rail, project isolation and no fallback', async () => {
    const start = seenPaths.length;
    const c = new ManualFiatClient(origin, projectA);
    const reader = new ManualFiatClient(origin, readA);
    const input = { externalOrderId: manualRef, fiat: 'JPY', money: '320' };
    const first = await c.createOrder(input);
    assert.equal(first.created, true);
    assert.equal(first.paymentUrl, origin + '/pay/checkout/' + manualTrade);
    assert.deepEqual(first.original, { currency: 'JPY', decimal: '320', minorUnits: '320', scale: 0 });
    assert.deepEqual(first.amount, { asset: 'USDT', decimal: '0.11', raw: '110000000000000000', decimals: 18 });
    assert.ok(Object.isFrozen(first) && Object.isFrozen(first.original) && Object.isFrozen(first.amount));
    manualStore.get('A:' + manualRef).status = 'paid';
    assert.deepEqual(await c.createOrder(input), { ...first, status: 'paid', created: false });
    assert.deepEqual(await reader.getOrder(manualRef), { ...first, status: 'paid', created: null });
    await assert.rejects(c.createOrder({ ...input, money: '321' }), { code: 'intent_conflict', outcomeUnknown: false });
    await assert.rejects(reader.createOrder(input), { code: 'credential_authentication_failed' });
    await assert.rejects(new ManualFiatClient(origin, projectB).getOrder(manualRef), { code: 'order_not_found' });
    await assert.rejects(c.getOrder('legacy-body'), {
      code: 'invalid_manual_fiat_order', outcomeUnknown: false, requestId,
    });
    const lost = { ...input, externalOrderId: 'v2-dropped' };
    await assert.rejects(c.createOrder(lost), { code: 'transport_failed', outcomeUnknown: true });
    assert.equal(manualSeen.get('A:v2-dropped'), 1);
    assert.equal((await c.createOrder(lost)).created, false);
    for (const [fiat, scale] of Object.entries(manualScaleCases)) {
      const got = await c.createOrder({ externalOrderId: 'catalog-' + fiat, fiat, money: '1' });
      assert.equal(got.original.currency, fiat);
      assert.equal(got.original.scale, scale);
      assert.equal(got.original.minorUnits, '1' + '0'.repeat(scale));
    }
    for (const [fiat, money] of [['USD', 1], ['JPY', '1.0'], ['KWD', '1.0001'], ['USD', '01.00'], ['AAA', '1'],
      ['UAH', '2e4'], ['USD', '0.00'], ['USD', '9'.repeat(30)], ['uah', '1']]) {
      await assert.rejects(c.createOrder({ ...input, externalOrderId: 'invalid-v2', fiat, money }), TypeError);
    }
    assert.ok(!manualSeen.has('A:invalid-v2'));
    for (const ref of ['v2-bad-raw', 'v2-unsafe-decimal', 'v2-untrusted-rail', 'v2-foreign-origin', 'v2-bad-profile',
      'v2-invalid-date', 'v2-paid-on-create', 'v2-wrong-origin-money', 'v2-noncanonical-wire-number', 'v2-overflow',
      'v2-alt-contract']) {
      await assert.rejects(c.createOrder({ ...input, externalOrderId: ref }), {
        code: 'invalid_manual_fiat_order', outcomeUnknown: true, requestId,
      });
    }
    assert.ok(!inspect(c).includes(projectA));
    assert.ok(seenPaths.slice(start).every((p) => p === manualPath));
  });

  test('MANUAL example verifies A before its first v2 request and refuses the wrong project key', async () => {
    const ref = 'manual-project-bound-example';
    const exe = new URL('../examples/manual-fiat-smoke.mjs', import.meta.url);
    const run = promisify(execFile);
    const cli = (args, token, expected) => run(process.execPath, [exe.pathname, ...args], {
      env: { ...process.env, HUETIX_CHECKOUT_ORIGIN: origin, HUETIX_ORDER_TOKEN: token,
        HUETIX_EXPECTED_PROJECT: expected }, timeout: 15_000,
    });
    const create = ['check', ref, 'JPY', '201'];
    const before = seenPaths.length;
    await assert.rejects(cli(create, projectA, ''), e =>
      e.code === 1 && e.stdout === '' && e.stderr.includes('No request was made.'));
    await assert.rejects(cli(create, projectA, expectedA + '\n'), e =>
      e.code === 1 && e.stdout === '' && e.stderr.includes('No request was made.'));
    assert.equal(seenPaths.length, before);
    await assert.rejects(cli(create, projectB, expectedA), e =>
      e.code === 1 && e.stdout === '' && e.stderr.startsWith('project_not_confirmed'));
    assert.deepEqual(seenPaths.slice(before), [connectionPath]);
    assert.equal(manualSeen.has('B:' + ref), false);
    const accepted = await cli(create, projectA, expectedA);
    assert.equal(accepted.stderr, '');
    assert.equal(JSON.parse(accepted.stdout).replayChecked, true);
    assert.deepEqual(seenPaths.slice(before + 1), [connectionPath, manualPath, manualPath, manualPath]);
    assert.equal(manualSeen.get('A:' + ref), 3);
    const saved = await cli(['read', ref], readA, expectedA);
    assert.equal(saved.stderr, '');
    assert.equal(JSON.parse(saved.stdout).replayChecked, false);
    assert.deepEqual(seenPaths.slice(before + 5), [connectionPath, manualPath]);
    assert.equal(manualSeen.get('A:' + ref), 4);
  });

  test('v3 frozen signed wire requires an exact saved v2 invoice and no profile crossover', async () => {
    const c = new ManualFiatClient(origin, projectA);
    const saved = await c.createOrder({ externalOrderId: manualRef, fiat: 'JPY', money: '320' });
    const binding = {
      projectId: 'prj_00000000000000000000000000000001',
      keyVersion: '7', signingKey: Buffer.from('independent-synthetic-signature-test-key'), saved,
    };
    const raw = Buffer.from(JSON.stringify(signedVector));
    const got = verifyManualPaidV3(raw, binding);
    assert.equal(got.eventId, '40f16e798cba00f70cd05d0f9f4026af0a844db1191a967a2194deceb4a8f081');
    assert.equal(got.receiptLogOrdinal, 31);
    assert.deepEqual(got.original, saved.original);
    assert.equal(got.wireSha256, createHash('sha256').update(raw).digest('hex'));
    assert.deepEqual(verifyManualPaidV3(raw, binding), got);

    function signed(s, domain = 'huetix-paid-v3') {
      const payload = Buffer.from(s);
      return Buffer.from(JSON.stringify({ profile: 'huetix-paid-v3', payload: payload.toString('base64url'),
        signature: createHmac('sha256', binding.signingKey).update(domain + '\n').update(payload).digest('hex') }));
    }
    const decoded = Buffer.from(signedVector.payload, 'base64url').toString('utf8');
    const failed = { code: 'invalid_manual_paid_v3' };
    const mutate = (changes) => Buffer.from(JSON.stringify({ ...signedVector, ...changes }));
    for (const bad of [mutate({ profile: 'huetix-paid-v2' }), mutate({ signature: '0'.repeat(64) }),
      mutate({ payload: signedVector.payload + '=' }), Buffer.from('{"profile":"huetix-paid-v3",' + raw.subarray(1)),
      Buffer.alloc(16 * 1024 + 1), signed(decoded, 'huetix-paid-v2'),
      signed(decoded.replace('"receipt_log_ordinal":31', '"receipt_log_ordinal":31.0')),
      signed(decoded.replace(got.eventId, 'a'.repeat(64))),
      signed(decoded.replace('"original_minor":"320"', '"original_minor":"321"'))]) {
      assert.throws(() => verifyManualPaidV3(bad, binding), failed);
    }
    assert.throws(() => verifyManualPaidV3(raw, { ...binding, projectId: 'prj_' + '2'.repeat(32) }), failed);
    assert.throws(() => verifyManualPaidV3(raw, { ...binding, keyVersion: '8' }), failed);
    assert.throws(() => verifyManualPaidV3(raw, { ...binding, saved: { ...saved, callbackProfile: 'huetix-paid-v2' } }), failed);
    assert.throws(() => verifyManualPaidV3(raw.toString(), binding), failed);
  });

}

for (const scenario of [
  ['paid', 'paid', false],
  ['expired', 'paid', false],
  ['waiting', 'expired', false],
  ['paid', 'waiting', true],
  ['paid', 'expired', true],
  ['paid', 'cancelled', true],
]) {
  const [observed, repeated, refused] = scenario;
  test(`manual smoke preserves observed state: ${observed} -> ${repeated}`, async () => {
    const ref = 'synthetic-replay-state';
    const tracked = [];
    const terms = {
      externalOrderId: ref, tradeId: 'SYNTHETICORDER0001', tradeType: 'usdt.bep20', chainId: 56,
      tokenContract: 'synthetic-contract', recipient: 'synthetic-recipient',
      paymentUrl: 'https://synthetic.invalid/pay/checkout/SYNTHETICORDER0001',
      callbackProfile: 'huetix-paid-v3',
      original: { currency: 'JPY', decimal: '201', minorUnits: '201', scale: 0 },
      amount: { asset: 'USDT', decimal: '1.01', raw: '1010000000000000000', decimals: 18 },
      rate: '200', rateUnit: 'JPY/USDT', createdAtUtc: '2026-01-01T00:00:00Z', expiredAtUtc: '2026-01-01T00:20:00Z',
    };
    const client = {
      async createOrder(intent) {
        tracked.push(['POST', intent]);
        return tracked.length === 1 ? { ...terms, status: 'waiting', created: true } :
          { ...terms, status: repeated, created: false };
      },
      async getOrder(id) {
        tracked.push(['GET', id]);
        return { ...terms, status: observed, created: null };
      },
    };
    const result = smoke(client, ['check', ref, 'JPY', '201']);
    if (refused) {
      await assert.rejects(result, { message: 'REPLAY_MISMATCH' });
    } else {
      const verdict = await result;
      assert.equal(verdict.replayChecked, true);
      assert.equal(verdict.order.status, repeated);
    }
    const intent = { externalOrderId: ref, fiat: 'JPY', money: '201' };
    assert.deepEqual(tracked, [['POST', intent], ['GET', ref], ['POST', intent]]);
  });
}
