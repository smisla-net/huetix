/** Example only: authenticate frozen MANUAL v3 bytes, then commit before HTTP 200. */
import { DatabaseSync } from 'node:sqlite';
import { verifyManualPaidV3 } from '@huetix/merchant-sdk';

const COLUMNS = 'project_id, trade_id, external_ref, event_id, wire_sha256, key_version, currency, minor, scale';

function requireAutocommit(db) {
  if (!(db instanceof DatabaseSync) || db.isTransaction !== false) {
    throw new Error('dedicated autocommit SQLite connection required');
  }
}

/** Initialize one durable, merchant-private SQLite database per Huetix installation. */
export function prepareManualPaidV3(db) {
  requireAutocommit(db);
  db.exec(`
    PRAGMA synchronous=FULL;
    CREATE TABLE IF NOT EXISTS merchant_manual_paid_v3 (
      project_id TEXT NOT NULL, trade_id TEXT NOT NULL, external_ref TEXT NOT NULL,
      event_id TEXT NOT NULL UNIQUE, wire_sha256 TEXT NOT NULL, key_version TEXT NOT NULL,
      currency TEXT NOT NULL, minor TEXT NOT NULL, scale INTEGER NOT NULL CHECK(scale IN (0,2,3)),
      PRIMARY KEY(project_id,trade_id), UNIQUE(project_id,external_ref)
    ) STRICT;
  `);
}

/**
 * Only the caller's trusted project, verification key/version and saved v2 order
 * may supply binding. Raw callback bytes never choose the project/key/profile.
 * Within this example one row IS one merchant credit.
 *
 * @param {DatabaseSync} db
 * @param {Uint8Array} raw
 * @param {import('@huetix/merchant-sdk').ManualPaidV3Binding} binding
 * @returns {'credited'|'replay'} HTTP 200 is allowed only after this returns.
 */
export function acceptManualPaidV3(db, raw, binding) {
  requireAutocommit(db);
  const event = verifyManualPaidV3(raw, binding);
  const values = [event.projectId, event.tradeId, event.externalOrderId, event.eventId,
    event.wireSha256, binding.keyVersion, event.original.currency, event.original.minorUnits, event.original.scale];

  db.exec('BEGIN IMMEDIATE');
  try {
    const prior = db.prepare(`SELECT ${COLUMNS} FROM merchant_manual_paid_v3 WHERE project_id=? AND trade_id=?`)
      .get(event.projectId, event.tradeId);
    if (prior === undefined) {
      // Never use INSERT OR IGNORE: an event or external reference collision
      // may belong to a different order and is NOT a matching replay.
      db.prepare(`INSERT INTO merchant_manual_paid_v3(${COLUMNS}) VALUES(?,?,?,?,?,?,?,?,?)`).run(...values);
    } else if (!COLUMNS.split(', ').every((column, i) => prior[column] === values[i])) {
      throw new Error('conflicting frozen delivery');
    }
    db.exec('COMMIT');
    return prior === undefined ? 'credited' : 'replay';
  } catch (err) {
    if (db.isTransaction) {
      try { db.exec('ROLLBACK'); } catch { /* no ACK; replace this connection */ }
    }
    throw err;
  }
}
