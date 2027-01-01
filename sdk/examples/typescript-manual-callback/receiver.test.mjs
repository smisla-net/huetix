import assert from 'node:assert/strict';
import { execFileSync, fork } from 'node:child_process';
import { createHash, createHmac } from 'node:crypto';
import { once } from 'node:events';
import { mkdtempSync, readFileSync, rmSync, statSync } from 'node:fs';
import { request } from 'node:https';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { test } from 'node:test';
import { verifyManualPaidV3 } from '@huetix/merchant-sdk';
import { GOLDEN, localBinding, PROJECT_A, PROJECT_B, SAVED, TEST_KEY } from './fixture.mjs';

const profile = 'huetix-paid-v3';
const vector = JSON.parse(GOLDEN);
const facts = JSON.parse(Buffer.from(vector.payload, 'base64url'));
const expected = [
  PROJECT_A, SAVED.tradeId, SAVED.externalOrderId, facts.event_id,
  createHash('sha256').update(GOLDEN).digest('hex'), '7', 'JPY', '320', 0,
];

function signedForB() {
  const payload = Buffer.from(JSON.stringify({ ...facts, project_id: PROJECT_B }));
  return Buffer.from(JSON.stringify({
    profile, payload: payload.toString('base64url'),
    signature: createHmac('sha256', TEST_KEY).update(profile + '\n').update(payload).digest('hex'),
  }));
}

async function start(dir, mode) {
  const child = fork(join(import.meta.dirname, 'fixture.mjs'), [dir, mode], {
    execArgv: ['--disable-warning=ExperimentalWarning'],
    env: { PATH: process.env.PATH }, stdio: ['ignore', 'ignore', 'inherit', 'ipc'],
  });
  const controller = new AbortController();
  let port;
  try {
    const limit = setTimeout(() => controller.abort(), 4000);
    try {
      const result = await Promise.race([
        once(child, 'message', { signal: controller.signal }),
        once(child, 'exit', { signal: controller.signal }).then(() => { throw new Error('fixture exited'); }),
      ]);
      port = result[0]?.port;
      assert.ok(Number.isInteger(port) && port > 0 && port <= 65535);
    } finally {
      clearTimeout(limit);
      controller.abort();
    }
  } catch (err) {
    child.kill('SIGKILL');
    throw err;
  }
  return {
    port,
    async close() {
      if (child.exitCode !== null || child.signalCode !== null) return;
      const timer = setTimeout(() => child.kill('SIGKILL'), 3000);
      try {
        const finish = once(child, 'exit');
        child.send('stop');
        assert.deepEqual(await finish, [0, null]);
      } finally { clearTimeout(timer); }
    },
  };
}

function post(port, cert, route, body) {
  return new Promise((resolve, reject) => {
    const req = request({
      host: '127.0.0.1', port, path: route, method: 'POST', ca: cert,
      rejectUnauthorized: true, agent: false, timeout: 2500,
      headers: { 'Content-Type': 'application/json', 'Content-Length': body.length },
    }, (res) => {
      res.resume();
      res.once('end', () => resolve(res.statusCode));
      res.once('error', reject);
    });
    req.once('error', reject);
    req.once('timeout', () => req.destroy(new Error('fixture request timeout')));
    req.end(body);
  });
}

function readLedger(path) {
  const db = new DatabaseSync(path, { readOnly: true });
  try {
    return db.prepare(`
      SELECT project_id,trade_id,external_ref,event_id,wire_sha256,key_version,currency,minor,scale
      FROM merchant_manual_paid_v3 ORDER BY project_id,trade_id
    `).all().map(Object.values);
  } finally { db.close(); }
}

test('verified MANUAL v3: COMMIT, lost ACK, process restart, exact replay only', { timeout: 20_000 }, async () => {
  const dir = mkdtempSync(join(tmpdir(), 'huetix-js-manual-callback-'));
  let child;
  try {
    const certPath = join(dir, 'cert.pem');
    const file = join(dir, 'merchant.sqlite');
    execFileSync('openssl', ['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
      '-subj', '/CN=Huetix callback fixture', '-addext', 'subjectAltName=IP:127.0.0.1',
      '-keyout', join(dir, 'key.pem'), '-out', certPath], { stdio: 'pipe', timeout: 5000 });
    const cert = readFileSync(certPath);
    child = await start(dir, 'drop-ack');
    assert.deepEqual(readLedger(file), []);
    await assert.rejects(post(child.port, cert, '/hook/a', GOLDEN), { code: 'ECONNRESET' });
    assert.deepEqual(readLedger(file), [expected], 'first handler committed one credit before ACK was lost');
    assert.equal(statSync(file).mode & 0o777, 0o600);
    await child.close();

    child = await start(dir, 'normal');
    assert.equal(await post(child.port, cert, '/hook/a', GOLDEN), 200);
    assert.deepEqual(readLedger(file), [expected], 'exact replay ACKs after restart without another credit');

    const invalid = Buffer.from(JSON.stringify({ ...vector, signature: '0'.repeat(64) }));
    assert.notEqual(await post(child.port, cert, '/hook/a', invalid), 200, 'bad signature is not acknowledged');
    assert.notEqual(await post(child.port, cert, '/hook/b', GOLDEN), 200, 'A wire rejected on B even with same synthetic key');

    const other = signedForB();
    assert.equal(verifyManualPaidV3(other, localBinding(PROJECT_B)).eventId, facts.event_id,
      'B callback is otherwise cryptographically valid; existing event must not be credited twice');
    assert.notEqual(await post(child.port, cert, '/hook/b', other), 200);
    const changedWire = Buffer.concat([GOLDEN, Buffer.from('\n')]);
    assert.equal(verifyManualPaidV3(changedWire, localBinding(PROJECT_A)).eventId, facts.event_id);
    assert.notEqual(await post(child.port, cert, '/hook/a', changedWire), 200, 'same event but different frozen envelope is a conflict');

    const lock = new DatabaseSync(file);
    try {
      lock.exec('BEGIN IMMEDIATE');
      assert.notEqual(await post(child.port, cert, '/hook/a', GOLDEN), 200, 'database unable to commit must not ACK');
    } finally {
      lock.exec('ROLLBACK');
      lock.close();
    }
    assert.equal(await post(child.port, cert, '/hook/a', GOLDEN), 200);
    assert.deepEqual(readLedger(file), [expected], 'all controls preserve one credit for A and none for B');
  } finally {
    try { if (child) await child.close(); }
    finally { rmSync(dir, { recursive: true, force: true }); }
  }
});
