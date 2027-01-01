import assert from 'node:assert/strict';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import test from 'node:test';
import { acceptPaidV1 } from '../index.js';

// Exact independent stock Go golden from sdk/go/paid_v1_test.go.
const wire = Buffer.from(String.raw`{"actual_amount":"12.31","amount":12.3,"block_transaction_id":"0xabababababababababababababababababababababababababababababababab","order_id":"demo=42\u0026batch=1","signature":"8ace86a74e2ef5548bd267947d2da2fb","status":2,"token":"0x1111111111111111111111111111111111111111","trade_id":"A1b2C3d4E5f6G7h8J9"}`);
const projectA = 'prj_' + 'a'.repeat(32);
const projectB = 'prj_' + 'b'.repeat(32);
const saved = Object.freeze({
  tradeId: 'A1b2C3d4E5f6G7h8J9', externalOrderId: 'demo=42&batch=1',
  address: '0x' + '1'.repeat(40), tradeType: 'usdt.bep20', fiat: 'USD', money: '12.30',
  amount: '12.3100', crypto: 'USDT', chainId: 56, tokenContract: '0x55d398326f99059ff775485246999027b3197955',
  decimals: 18, amountRaw: '12310000000000000000', paymentContract: null, memo: null, memoRequired: null,
  expiredAt: 1, status: 1, // A delayed signed callback is independent of the saved Waiting status.
});
const expected = {
  projectId: projectA, tradeId: saved.tradeId, externalOrderId: saved.externalOrderId,
  txHash: '0x' + 'ab'.repeat(32), wireSha256: '5d01b56461f2dfae89905f84c7c097fac7eb749490282fad3b66628c08b3825e',
  keyVersion: '1', recipient: saved.address, usd: '12.30', usdt: '12.3100',
};

test('stock v1 package API gates ACK on the same one SQLite effect after restart', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'huetix-ts-paid-v1-'));
  const database = join(dir, 'merchant.db');
  let db;
  let commits = 0;
  let lookups = 0;
  let loseResult = true;
  const configured = {
    projectId: projectA,
    lookupSaved: async (projectId, tradeId) => {
      lookups++;
      assert.equal(projectId, projectA);
      assert.equal(tradeId, saved.tradeId);
      return { projectId: projectA, keyVersion: '1',
        signingKey: Buffer.from('synthetic-stock-v1-A-fixture-only'), saved };
    },
    commitPaid: async (credit) => {
      commits++;
      assert(Object.isFrozen(credit));
      // One real disposable merchant transaction, not a Huetix/PostgreSQL credit.
      db.exec('BEGIN IMMEDIATE');
      let row;
      try {
        assert.deepEqual({ ...credit, wireSha256: expected.wireSha256 }, expected);
        row = db.prepare('SELECT credit, effects FROM paid WHERE project=? AND trade=?')
          .get(credit.projectId, credit.tradeId);
        const frozen = JSON.stringify(credit);
        if (row && (row.credit !== frozen || row.effects !== 1)) throw new Error('conflicting delivery');
        if (!row) db.prepare('INSERT INTO paid VALUES(?,?,?,1)').run(credit.projectId, credit.tradeId, frozen);
        db.exec('COMMIT');
      } catch (e) {
        db.exec('ROLLBACK');
        throw e;
      }
      if (loseResult) { loseResult = false; throw new Error('simulate lost commit result'); }
      const confirmed = db.prepare('SELECT credit, effects FROM paid WHERE project=? AND trade=?')
        .get(credit.projectId, credit.tradeId);
      return { credit: JSON.parse(confirmed.credit), kind: row ? 'exact-replay' : 'new',
        effectCount: confirmed.effects };
    },
  };
  try {
    db = new DatabaseSync(database);
    db.exec('CREATE TABLE paid(project TEXT NOT NULL, trade TEXT NOT NULL, credit TEXT NOT NULL, effects INTEGER NOT NULL, PRIMARY KEY(project,trade)) STRICT');
    const malformed = Buffer.from(wire.toString('utf8').replace('"status":2', '"status":2,"status":2'));
    assert.equal(await acceptPaidV1(malformed, configured), 400);
    assert.equal(lookups, 0);
    assert.equal(await acceptPaidV1(wire, { ...configured, projectId: projectB,
      lookupSaved: async () => configured.lookupSaved(projectA, saved.tradeId) }), 404);
    assert.equal(await acceptPaidV1(wire, { ...configured, lookupSaved: async () => ({
      ...(await configured.lookupSaved(projectA, saved.tradeId)), signingKey: Buffer.from('other-local-key'),
    }) }), 404);
    assert.equal(commits, 0);
    assert.equal(await acceptPaidV1(wire, configured), 503);
    db.close();
    db = undefined;
    db = new DatabaseSync(database);
    assert.equal(await acceptPaidV1(wire, configured), 200);
    // The equivalent JSON has the same v1 signature, but cannot match exact wire replay.
    assert.equal(await acceptPaidV1(Buffer.concat([Buffer.from(' '), wire]), configured), 503);
    assert.equal(await acceptPaidV1(wire, { ...configured, commitPaid: async (credit) => ({
      credit: { ...credit, keyVersion: '2' }, kind: 'exact-replay', effectCount: 1,
    }) }), 503);
    const rows = db.prepare('SELECT project, credit, effects FROM paid').all();
    assert.equal(rows.length, 1);
    assert.equal(rows[0].project, projectA);
    assert.equal(rows[0].effects, 1);
    assert.deepEqual(JSON.parse(rows[0].credit), expected);
  } finally {
    if (db) db.close();
    rmSync(dir, { recursive: true });
  }
});
