// Server-side example. One dedicated, private SQLite connection per process,
// one database per Huetix installation. API and callback credentials stay outside it.
import { randomBytes } from 'node:crypto';
import { isDeepStrictEqual } from 'node:util';
import { HuetixClient, ManualFiatClient } from '@huetix/merchant-sdk';
import { prepareManualPaidV3, acceptManualPaidV3 } from './receiver.mjs';
import { readManualPaidV3Body } from './raw-body.mjs';

export function prepareShop(db) {
  prepareManualPaidV3(db);
  db.exec('CREATE TABLE IF NOT EXISTS merchant_orders (' +
    'project TEXT NOT NULL, shop_order TEXT NOT NULL, origin TEXT NOT NULL, endpoint TEXT NOT NULL, version TEXT,' +
    'ref TEXT NOT NULL UNIQUE, fiat TEXT NOT NULL, money TEXT NOT NULL, trade TEXT, saved TEXT,' +
    'PRIMARY KEY(project,shop_order), UNIQUE(project,trade), CHECK((trade IS NULL)=(saved IS NULL) AND (trade IS NULL)=(version IS NULL))) STRICT');
}

function requireMatch(ok) {
  if (!ok) throw new Error('shop order unavailable or inconsistent');
}

function getRow(db, project, shopOrder) {
  requireMatch(db.isTransaction === false);
  return db.prepare('SELECT * FROM merchant_orders WHERE project=? AND shop_order=?').get(project, shopOrder);
}

function immutable({ status, created, ...terms }) {
  return terms;
}

// The Merchant API reports a profile, not a signing key version. Require one
// independently confirmed issuance rule, including the exact time window.
// Never choose a version from the notification or try every signing key.
function confirmedVersion(config, fiat, at) {
  // The issuer checks a precise clock, but the wire truncates createdAtUtc to
  // seconds. Refuse even a partial overlap with a different issuance rule.
  const start = Math.floor(at / 1000) * 1000;
  const end = start + 1000;
  const rules = config.confirmedRules.filter(rule =>
    rule.projectId === config.projectId && rule.origin === config.origin && rule.fiat === fiat &&
    rule.from < end && start < rule.to);
  requireMatch(rules.length === 1 && rules[0].from <= start && end <= rules[0].to &&
    rules[0].callbackURL === config.callbackURL);
  const version = rules[0].keyVersion;
  requireMatch(typeof version === 'string' && /^[1-9][0-9]{0,18}$/.test(version) &&
    config.signingKeys.get(version)?.length > 0);
  return version;
}

// Only use the merchant's own immutable order ID, currency and canonical decimal text.
// A repeated call uses the same persisted reference and can only READ from Huetix.
export async function checkout(db, config, { shopOrder, fiat, money }) {
  const { origin, token, projectId, keyVersion, callbackURL } = config;
  requireMatch(typeof shopOrder === 'string' && /^[A-Za-z0-9_-]{1,96}$/.test(shopOrder) &&
    typeof keyVersion === 'string' && /^[1-9][0-9]{0,18}$/.test(keyVersion) &&
    typeof fiat === 'string' && /^[A-Z]{3}$/.test(fiat) && typeof money === 'string');
  const scale = ['JPY CLP VND KRW', '', 'USD EUR CHF GBP CNY RUB UAH BYN KZT PLN CZK NOK SEK DKK AUD CAD NZD SGD HKD INR TRY AED SAR', 'KWD BHD OMR']
    .findIndex(group => group.split(' ').includes(fiat));
  requireMatch(scale !== -1);
  const parts = money.split('.');
  requireMatch(/^(0|[1-9][0-9]{0,28})(\.[0-9]{2,3})?$/.test(money) &&
    (parts[1]?.length ?? 0) === scale && /[1-9]/.test(money));
  const client = new ManualFiatClient(origin, token);
  await new HuetixClient(origin, token).confirmProject(projectId);
  requireMatch(db.isTransaction === false);
  // Commit the mapping before POST. Even simultaneous calls can only win once.
  if (!getRow(db, projectId, shopOrder)) {
    requireMatch(confirmedVersion(config, fiat, Date.now()) === keyVersion);
  }
  const ref = 'shop-' + randomBytes(20).toString('hex');
  const first = db.prepare('INSERT INTO merchant_orders(project,shop_order,origin,endpoint,ref,fiat,money) ' +
    'VALUES(?,?,?,?,?,?,?) ON CONFLICT(project,shop_order) DO NOTHING')
    .run(projectId, shopOrder, origin, callbackURL, ref, fiat, money).changes === 1;
  const row = getRow(db, projectId, shopOrder);
  requireMatch(row && row.origin === origin && row.fiat === fiat && row.money === money &&
    row.endpoint === callbackURL && (!first || row.ref === ref));
  const order = first ? await client.createOrder({ externalOrderId: row.ref, fiat, money })
    : await client.getOrder(row.ref);
  requireMatch(order.created === (first ? true : null) && order.externalOrderId === row.ref &&
    order.original.currency === fiat && order.original.decimal === money);
  requireMatch(db.isTransaction === false);
  // A restart after a lost Create can span a rotation. Resolve an unbound
  // order by its authenticated issue time, never by today's default.
  const version = row.version ?? confirmedVersion(config, fiat, Date.parse(order.createdAtUtc));
  requireMatch(config.signingKeys.get(version)?.length > 0 && (!first || keyVersion === version));
  db.prepare('UPDATE merchant_orders SET trade=?, version=?, saved=? WHERE project=? AND shop_order=? AND ref=? AND saved IS NULL')
    .run(order.tradeId, version, JSON.stringify(order), projectId, shopOrder, row.ref);
  const bound = getRow(db, projectId, shopOrder);
  requireMatch(bound?.ref === row.ref && bound.trade === order.tradeId && bound.version === version &&
    isDeepStrictEqual(immutable(JSON.parse(bound.saved)), immutable(order)));
  const credited = hasCredit(db, projectId, shopOrder);
  return {
    tradeId: order.tradeId, status: order.status, credited,
    paymentUrl: !credited && order.status === 'waiting' && Date.parse(order.expiredAtUtc) > Date.now()
      ? order.paymentUrl : null,
  };
}

export function hasCredit(db, projectId, shopOrder) {
  const row = getRow(db, projectId, shopOrder);
  requireMatch(row);
  return !!db.prepare('SELECT 1 FROM merchant_manual_paid_v3 WHERE project_id=? AND trade_id=? AND external_ref=?')
    .get(projectId, row.trade, row.ref);
}

// Call only after selecting a fixed project from your own HTTPS route.
// Unsigned trade_id is a lookup hint within that project, never authority.
export async function receivePayment(db, request, { projectId, signingKeys, callbackURL }) {
  const raw = await readManualPaidV3Body(request);
  const envelope = JSON.parse(raw.toString('utf8'));
  requireMatch(typeof envelope?.payload === 'string');
  const hint = JSON.parse(Buffer.from(envelope.payload, 'base64url').toString('utf8')).trade_id;
  requireMatch(typeof hint === 'string' && /^[A-Za-z0-9]{18}$/.test(hint) && db.isTransaction === false);
  const row = db.prepare('SELECT * FROM merchant_orders WHERE project=? AND trade=?').get(projectId, hint);
  requireMatch(row?.saved && row.endpoint === callbackURL);
  const saved = JSON.parse(row.saved);
  requireMatch(saved.tradeId === hint && saved.externalOrderId === row.ref &&
    saved.original.currency === row.fiat && saved.original.decimal === row.money);
  // The SDK verifies the entire original byte sequence against the saved order.
  // The existing merchant credit transaction is the only way to return success.
  return acceptManualPaidV3(db, raw, {
    projectId, keyVersion: row.version, signingKey: signingKeys.get(row.version), saved,
  });
}
