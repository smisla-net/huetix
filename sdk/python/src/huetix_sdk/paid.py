"""Verify legacy Merchant payment callbacks against a saved invoice."""

from __future__ import annotations

from dataclasses import dataclass
import hashlib
import hmac
import json
import re

from .client import HuetixProtocolError, Order, _PROJECT, _TRADE, _USD, _reference, _reject_constant, _unique_object
from .manual_fiat import CONTRACT
from .utxo import _PROFILES, _canonical_decimal, _recipient_script

_V1_FIELDS = {
    "actual_amount", "amount", "block_transaction_id", "order_id", "status", "token", "trade_id", "signature",
}
_UTXO_FIELDS = _V1_FIELDS | {
    "actual_amount_raw", "crypto", "decimals", "event_id", "network", "project_id", "trade_type", "tx_hash", "vout",
}


@dataclass(frozen=True)
class PaidV1Event:
    project_id: str
    trade_id: str
    external_order_id: str
    tx_hash: str
    wire_sha256: str


@dataclass(frozen=True)
class PaidUTXOEvent(PaidV1Event):
    event_id: str
    network: str
    vout: int
    money: str
    amount: str
    amount_raw: str


@dataclass(frozen=True)
class _Number:
    raw: str


def _text(value: object, pattern: str | re.Pattern[str]) -> bool:
    return isinstance(value, str) and re.fullmatch(pattern, value) is not None


def _packet(body: bytes, project: str, key_version: str, key: bytes, saved: Order,
            fields: set[str], *, minimum_key_bytes: int) -> dict:
    if (not isinstance(body, bytes) or not 1 <= len(body) <= 4096
            or not _text(project, _PROJECT) or not _text(key_version, r"[1-9][0-9]{0,18}")
            or int(key_version) > 2**63 - 1 or not isinstance(key, bytes)
            or not minimum_key_bytes <= len(key) <= 4096 or not key.decode("utf-8").strip()
            or not isinstance(saved, Order)):
        raise ValueError
    data = json.loads(body.decode("utf-8"), object_pairs_hook=_unique_object,
                      parse_int=_Number, parse_float=_Number, parse_constant=_reject_constant)
    if not isinstance(data, dict) or set(data) != fields or data["status"] != _Number("2"):
        raise ValueError
    _reference(data["order_id"])
    price = data["amount"]
    if (not _text(data["trade_id"], _TRADE) or not _text(data["signature"], r"[0-9a-f]{32}")
            or data["trade_id"] != saved.trade_id or data["order_id"] != saved.external_order_id
            or data["token"] != saved.address or saved.fiat != "USD"
            or not isinstance(price, _Number) or _canonical_decimal(price.raw, 2) != price.raw
            or _canonical_decimal(saved.money, 2) != price.raw):
        raise ValueError
    # Merchant v1 signs these decoded canonical fields. Fingerprint the raw
    # bytes separately to make exact delivery retries identifiable.
    pairs = []
    for name in sorted(fields - {"signature"}):
        value = data[name]
        if isinstance(value, _Number):
            value = value.raw
        if not isinstance(value, str):
            raise ValueError
        pairs.append(f"{name}={value}")
    signed = "&".join(pairs).encode("utf-8")
    if not hmac.compare_digest(hashlib.md5(signed + key).hexdigest(), data["signature"]):
        raise ValueError
    return data


def verify_paid_v1(body: bytes, *, project: str, key_version: str, key: bytes, saved: Order) -> PaidV1Event:
    """Verify a stock USD/BSC USDT paid-v1 body against the trusted local binding."""
    try:
        data = _packet(body, project, key_version, key, saved, _V1_FIELDS, minimum_key_bytes=1)
        tx, amount = data["block_transaction_id"], data["actual_amount"]
        if (not _text(tx, r"0x[0-9a-f]{64}") or tx == "0x" + "0"*64 or
                not _text(saved.address, r"0x[0-9a-fA-F]{40}") or saved.address == "0x" + "0"*40
                or not isinstance(amount, str) or _canonical_decimal(amount, 18) != amount
                or _canonical_decimal(saved.amount, 18) != amount
                or saved.trade_type != "usdt.bep20" or saved.chain_id != 56 or saved.crypto != "USDT"
                or (saved.token_contract or "").lower() != CONTRACT or saved.decimals not in (None, 18)
                or saved.payment_contract is not None or saved.memo is not None or saved.memo_required not in (None, False)):
            raise ValueError
        whole, _, fraction = amount.partition(".")
        raw = (whole + fraction.ljust(18, "0")).lstrip("0")
        if int(raw).bit_length() > 256 or saved.amount_raw not in (None, raw):
            raise ValueError
        return PaidV1Event(project, saved.trade_id, saved.external_order_id, tx, hashlib.sha256(body).hexdigest())
    except (ValueError, RecursionError, ArithmeticError):
        raise HuetixProtocolError("invalid_paid_v1") from None


def verify_paid_utxo(body: bytes, *, project: str, key_version: str, key: bytes, saved: Order) -> PaidUTXOEvent:
    """Verify a paid Bitcoin/Litecoin mainnet output against the trusted local binding."""
    try:
        data = _packet(body, project, key_version, key, saved, _UTXO_FIELDS, minimum_key_bytes=16)
        network, index, tx = data["network"], data["vout"], data["tx_hash"]
        profile = _PROFILES.get(network) if network in ("bitcoin:main", "litecoin:main") else None
        amount, raw, usd = data["actual_amount"], data["actual_amount_raw"], data["amount"].raw
        if (profile is None or data["project_id"] != project or data["decimals"] != _Number("8")
                or not _text(tx, r"[0-9a-f]{64}") or tx == "0"*64 or data["block_transaction_id"] != tx
                or not _text(index, r"0|[1-9][0-9]{0,9}") or int(index) > 0xFFFFFFFF
                or data["event_id"] != f"{network}:{tx}:{index}" or not _recipient_script(profile.hrp, saved.address)
                or data["trade_type"] != profile.method or data["crypto"] != profile.asset
                or saved.network != network or saved.trade_type != profile.method or saved.crypto != profile.asset
                or saved.payment_contract != profile.contract or saved.rate_unit != "USD/" + profile.asset
                or saved.decimals != 8 or saved.chain_id is not None or saved.token_contract is not None
                or saved.memo is not None or saved.memo_required is not False
                or not _USD.fullmatch(usd) or not isinstance(amount, str) or _canonical_decimal(amount, 8) != amount
                or _canonical_decimal(saved.amount, 8) != amount or saved.amount_raw != raw
                or not _text(raw, r"[1-9][0-9]{0,15}") or int(raw) > profile.max_atoms):
            raise ValueError
        whole, _, fraction = amount.partition(".")
        if (whole + fraction.ljust(8, "0")).lstrip("0") != raw:
            raise ValueError
        return PaidUTXOEvent(project, saved.trade_id, saved.external_order_id, tx, hashlib.sha256(body).hexdigest(),
                             data["event_id"], network, int(index), saved.money, saved.amount, raw)
    except (ValueError, RecursionError, ArithmeticError):
        raise HuetixProtocolError("invalid_paid_utxo") from None
