/** Disposable loopback-only fixture; all identities and keys are public test data. */
import { readFileSync } from 'node:fs';
import { createServer } from 'node:https';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { acceptManualPaidV3, prepareManualPaidV3 } from './receiver.mjs';
import { readManualPaidV3Body } from './raw-body.mjs';

export const PROJECT_A = 'prj_' + '0'.repeat(31) + '1';
export const PROJECT_B = 'prj_' + '0'.repeat(31) + '2';
export const TEST_KEY = Buffer.from('independent-synthetic-signature-test-key');
export const GOLDEN = Buffer.from(JSON.stringify({"payload":"eyJhY3R1YWxfYW1vdW50IjoiMC4xMSIsImFjdHVhbF9hbW91bnRfcmF3IjoiMTEwMDAwMDAwMDAwMDAwMDAwIiwiYXNzZXQiOiJVU0RUIiwiYXNzZXRfZGVjaW1hbHMiOjE4LCJjaGFpbl9pZCI6NTYsImV2ZW50X2lkIjoiNDBmMTZlNzk4Y2JhMDBmNzBjZDA1ZDBmOWY0MDI2YWYwYTg0NGRiMTE5MWE5NjdhMjE5NGRlY2ViNGE4ZjA4MSIsImV4dGVybmFsX29yZGVyX2lkIjoic2t1IC8rIDI0IiwiZmlhdCI6IkpQWSIsImtleV92ZXJzaW9uIjoiNyIsIm9yaWdpbmFsX2Ftb3VudCI6IjMyMCIsIm9yaWdpbmFsX21pbm9yIjoiMzIwIiwib3JpZ2luYWxfc2NhbGUiOjAsInByb2plY3RfaWQiOiJwcmpfMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDEiLCJyZWNlaXB0X2xvZ19vcmRpbmFsIjozMSwicmVjaXBpZW50IjoiMHgyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyIiwidG9rZW5fY29udHJhY3QiOiIweDU1ZDM5ODMyNmY5OTA1OWZmNzc1NDg1MjQ2OTk5MDI3YjMxOTc5NTUiLCJ0cmFkZV9pZCI6IkhVRVRJWFRFU1RPUkRFUjAwMSIsInRyYWRlX3R5cGUiOiJ1c2R0LmJlcDIwIiwidHhfaGFzaCI6IjB4YWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYiJ9","profile":"huetix-paid-v3","signature":"f1f2e0e5482c0e3f956f4153f4e56918d060961ed6e0160c90ca1ac71a81d704"}));
export const SAVED = Object.freeze({
  schema: 'huetix-bsc-usdt-checkout-v3', externalOrderId: 'sku /+ 24', tradeId: 'HUETIXTESTORDER001',
  tradeType: 'usdt.bep20', chainId: 56, tokenContract: '0x55d398326f99059ff775485246999027b3197955',
  recipient: '0x' + '2'.repeat(40), original: Object.freeze({ currency: 'JPY', decimal: '320', minorUnits: '320', scale: 0 }),
  amount: Object.freeze({ asset: 'USDT', decimal: '0.11', raw: '110000000000000000', decimals: 18 }),
  rate: '2909.09', rateUnit: 'JPY/USDT', status: 'waiting', created: true,
  createdAtUtc: '2026-12-10T12:00:00Z', expiredAtUtc: '2026-12-10T12:20:00Z',
  paymentUrl: 'https://checkout.example.test/pay/checkout/HUETIXTESTORDER001',
  callbackProfile: 'huetix-paid-v3',
});
export function localBinding(projectId) {
  // Deliberately equal synthetic keys and terms; the verifier still has to
  // reject a valid signature belonging to the wrong project.
  return { projectId, keyVersion: '7', signingKey: TEST_KEY, saved: SAVED };
}

if (process.argv[1] === import.meta.filename) {
  const [dir, mode] = process.argv.slice(2);
  if (!process.send || !dir || !['drop-ack', 'normal'].includes(mode)) process.exit(2);
  process.umask(0o077);
  const db = new DatabaseSync(join(dir, 'merchant.sqlite'), { timeout: 200 });
  prepareManualPaidV3(db);
  let drop = mode === 'drop-ack';
  const https = createServer({
    cert: readFileSync(join(dir, 'cert.pem')), key: readFileSync(join(dir, 'key.pem')),
    requestTimeout: 3000, headersTimeout: 2000,
  }, async (req, res) => {
    const project = req.url === '/hook/a' ? PROJECT_A : req.url === '/hook/b' ? PROJECT_B : null;
    if (req.method !== 'POST' || project === null || req.headers['content-type'] !== 'application/json') {
      res.writeHead(404).end(); return;
    }
    try {
      const body = await readManualPaidV3Body(req);
      acceptManualPaidV3(db, body, localBinding(project));
    } catch {
      if (!res.destroyed) res.writeHead(422).end();
      return;
    }
    // Fault injection only. The database COMMIT has returned, but no ACK
    // reaches the sender. The test restarts the whole merchant process.
    if (drop) {
      drop = false;
      res.destroy();
      return;
    }
    res.writeHead(200).end();
  });
  https.listen(0, '127.0.0.1', () => process.send({ port: https.address().port }));
  process.once('message', (message) => {
    if (message !== 'stop') process.exit(3);
    https.close(() => { db.close(); process.disconnect(); });
  });
}
