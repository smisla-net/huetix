"""Authenticated v3 delivery on a project-specific endpoint. See README before integrating."""
import base64
import hashlib
import hmac
import json
import re
import sqlite3

from huetix_sdk.client import _unique_object
from huetix_sdk.manual_fiat import CONTRACT, PROFILE, ManualFiatOrder


DDL = """CREATE TABLE IF NOT EXISTS merchant_manual_paid_v3 (
  project TEXT NOT NULL, trade TEXT NOT NULL, external_ref TEXT NOT NULL,
  event TEXT NOT NULL UNIQUE, wire_sha TEXT NOT NULL,
  fiat TEXT NOT NULL, minor TEXT NOT NULL, scale INTEGER NOT NULL,
  PRIMARY KEY(project,trade), UNIQUE(project,external_ref)
)"""
# One row IS the merchant credit, not a check followed by an external fulfillment.
# For another side effect, enqueue it transactionally with this row.


def _obj(raw):
    obj = json.loads(raw.decode("utf-8"), object_pairs_hook=_unique_object)
    if not isinstance(obj, dict):
        raise ValueError("expected object")
    return obj


def accept(db: sqlite3.Connection, body: bytes, *, project: str, key_version: str, key: bytes,
           saved: ManualFiatOrder) -> None:
    """Returns only after committed/new or exactly matching existing credit. Errors are not ACKs.

    The caller selects project, saved invoice, key/version from trusted local records and
    endpoint configuration, not from the unauthenticated wire. Use one protected database
    per Huetix installation; give every worker its own connection in autocommit mode.
    """
    if (not isinstance(body, bytes) or not 1 <= len(body) <= 16384 or
        not isinstance(key, bytes) or not key or not re.fullmatch(r"prj_[0-9a-f]{32}", project) or
        not re.fullmatch(r"[1-9][0-9]{0,18}", key_version) or db.in_transaction or db.isolation_level is not None or
        saved.callback_profile != PROFILE or saved.trade_type != "usdt.bep20"):
        raise ValueError("invalid trusted configuration or callback")
    try:
        envelope = _obj(body)
        if (set(envelope) != {"profile", "payload", "signature"} or envelope["profile"] != PROFILE
            or not isinstance(envelope["payload"], str) or not re.fullmatch(r"[A-Za-z0-9_-]+", envelope["payload"])
            or not isinstance(envelope["signature"], str) or not re.fullmatch(r"[a-f0-9]{64}", envelope["signature"])):
            raise ValueError
        encoded = envelope["payload"]
        payload = base64.b64decode(encoded + "="*(-len(encoded)%4), altchars=b"-_", validate=True)
        if base64.urlsafe_b64encode(payload).rstrip(b"=").decode("ascii") != encoded:
            raise ValueError
        sig = hmac.digest(key, PROFILE.encode("ascii") + b"\n" + payload, "sha256").hex()
        if not hmac.compare_digest(sig, envelope["signature"]):
            raise ValueError
        data = _obj(payload)
        expected = {"project_id": project, "trade_id": saved.trade_id, "external_order_id": saved.external_order_id,
                    "fiat": saved.fiat, "original_amount": saved.money, "original_minor": saved.minor,
                    "original_scale": saved.scale, "trade_type": "usdt.bep20", "chain_id": 56, "token_contract": CONTRACT,
                    "asset": "USDT", "asset_decimals": 18, "recipient": saved.recipient,
                    "actual_amount": saved.actual_amount, "actual_amount_raw": saved.actual_amount_raw,
                    "key_version": key_version}
        if set(data) != set(expected) | {"event_id", "tx_hash", "receipt_log_ordinal"} or any(
            type(data[k]) is not type(v) or data[k] != v for k, v in expected.items()
        ):
            raise ValueError
        tx, ordinal = data["tx_hash"], data["receipt_log_ordinal"]
        if (not isinstance(tx, str) or not re.fullmatch(r"0x[0-9a-f]{64}", tx) or tx == "0x"+"0"*64
            or type(ordinal) is not int or not 0 <= ordinal <= 0xffffffff):
            raise ValueError
        raw_id = b"huetix.project-paid.bsc.v1\x00" + (56).to_bytes(8, "big") + bytes.fromhex(tx[2:]) + ordinal.to_bytes(4, "big")
        event = hashlib.sha256(raw_id).hexdigest()
        if data["event_id"] != event:
            raise ValueError
    except (ValueError, TypeError, KeyError, RecursionError, UnicodeError):
        raise ValueError("invalid paid-v3 delivery") from None
    fingerprint = hashlib.sha256(body).hexdigest()
    values = (project, saved.trade_id, saved.external_order_id, event, fingerprint, saved.fiat, saved.minor, saved.scale)
    db.execute("BEGIN IMMEDIATE")
    try:
        lookup = ("SELECT project,trade,external_ref,event,wire_sha,fiat,minor,scale "
                  "FROM merchant_manual_paid_v3 WHERE project=? AND trade=?")
        prior = db.execute(lookup, values[:2]).fetchone()
        if prior is None:
            db.execute("INSERT INTO merchant_manual_paid_v3(project,trade,external_ref,event,wire_sha,fiat,minor,scale) "
                       "VALUES(?,?,?,?,?,?,?,?)", values)
            prior = db.execute(lookup, values[:2]).fetchone()
        if prior is None or tuple(prior) != values:
            raise ValueError("contradictory paid delivery")
        # SQL COMMIT, not Connection.commit(): Python 3.12 native autocommit=True
        # makes the latter a no-op even after an explicit BEGIN IMMEDIATE.
        db.execute("COMMIT")
    except BaseException:
        if db.in_transaction:
            db.execute("ROLLBACK")
        raise
