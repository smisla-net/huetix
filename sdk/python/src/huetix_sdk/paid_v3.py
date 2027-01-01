"""Verify authenticated MANUAL paid-v3 events against a saved invoice."""

from __future__ import annotations

import base64
from dataclasses import dataclass
import hashlib
import hmac
import re

from .client import HuetixProtocolError, _PROJECT, _TRADE, _json, _reference
from .manual_fiat import CONTRACT, PROFILE, ManualFiatOrder, _price, _valid_asset, _valid_recipient


@dataclass(frozen=True)
class ManualPaidV3Event:
    project_id: str
    trade_id: str
    external_order_id: str
    event_id: str
    tx_hash: str
    receipt_log_ordinal: int
    fiat: str
    money: str
    minor: str
    scale: int
    wire_sha256: str


def verify_manual_paid_v3(body: bytes, *, project: str, key_version: str, key: bytes,
                          saved: ManualFiatOrder) -> ManualPaidV3Event:
    """Verify raw signed bytes using the store's configured project and saved key binding.

    The caller persists the unique credit and acknowledges only after durable commit.
    """
    if (not isinstance(body, bytes) or not 1 <= len(body) <= 16384
            or not isinstance(key, bytes) or not key
            or not isinstance(project, str) or not _PROJECT.fullmatch(project)
            or not isinstance(key_version, str) or not re.fullmatch(r"[1-9][0-9]{0,18}", key_version)
            or int(key_version) > 2**63 - 1
            or not isinstance(saved, ManualFiatOrder)
            or saved.callback_profile != PROFILE or saved.trade_type != "usdt.bep20"):
        raise HuetixProtocolError("invalid_manual_paid_v3")
    try:
        _reference(saved.external_order_id)
        if (not _TRADE.fullmatch(saved.trade_id) or type(saved.scale) is not int
                or _price(saved.fiat, saved.money) != (saved.money, saved.minor, saved.scale)
                or not _valid_recipient(saved.recipient) or not _valid_asset(saved.actual_amount, saved.actual_amount_raw)):
            raise ValueError
        envelope = _json(body)
        if (envelope is None or set(envelope) != {"profile", "payload", "signature"} or envelope["profile"] != PROFILE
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
        data = _json(payload)
        expected = {"project_id": project, "trade_id": saved.trade_id, "external_order_id": saved.external_order_id,
                    "fiat": saved.fiat, "original_amount": saved.money, "original_minor": saved.minor,
                    "original_scale": saved.scale, "trade_type": "usdt.bep20", "chain_id": 56, "token_contract": CONTRACT,
                    "asset": "USDT", "asset_decimals": 18, "recipient": saved.recipient,
                    "actual_amount": saved.actual_amount, "actual_amount_raw": saved.actual_amount_raw,
                    "key_version": key_version}
        if data is None or set(data) != set(expected) | {"event_id", "tx_hash", "receipt_log_ordinal"} or any(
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
        raise HuetixProtocolError("invalid_manual_paid_v3") from None
    return ManualPaidV3Event(
        project, saved.trade_id, saved.external_order_id, event, tx, ordinal,
        saved.fiat, saved.money, saved.minor, saved.scale, hashlib.sha256(body).hexdigest(),
    )
