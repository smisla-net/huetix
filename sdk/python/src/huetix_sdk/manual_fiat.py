"""Explicit MANUAL v2 API for new BSC/USDT invoices with the signed v3 callback."""

from __future__ import annotations

from dataclasses import dataclass
from datetime import datetime, timedelta
import json
import re
from urllib.parse import urlencode

from .client import HuetixClient, HuetixProtocolError, _reference

_PATH = "/api/merchant/v2/order"
_SCHEMA = "huetix-bsc-usdt-checkout-v3"
PROFILE = "huetix-paid-v3"
_LEGACY_SCHEMA = "huetix-fixed-checkout-v2"
LEGACY_RUB_PAID_V2_PROFILE = "huetix-paid-v2"
CONTRACT = "0x55d398326f99059ff775485246999027b3197955"
_SCALES = {k: 2 for k in "USD EUR CHF GBP CNY RUB UAH BYN KZT PLN CZK NOK SEK DKK AUD CAD NZD SGD HKD INR TRY AED SAR".split()}
_SCALES.update(dict.fromkeys(("JPY", "CLP", "VND", "KRW"), 0))
_SCALES.update(dict.fromkeys(("KWD", "BHD", "OMR"), 3))


def _uint(s: object, maximum: int) -> bool:
    return isinstance(s, str) and len(s) <= maximum and re.fullmatch(r"[1-9][0-9]*", s) is not None


def _price(fiat: str, s: str) -> tuple[str, str, int]:
    if not isinstance(fiat, str) or fiat not in _SCALES or not isinstance(s, str):
        raise ValueError("unsupported MANUAL currency or amount")
    scale = _SCALES[fiat]
    pattern = r"(0|[1-9][0-9]{0,28})" + (rf"(?:\.([0-9]{{1,{scale}}}))?" if scale else "")
    m = re.fullmatch(pattern, s)
    if not m:
        raise ValueError("invalid exact fiat price")
    frac = (m.group(2) or "").ljust(scale, "0") if scale else ""
    raw = (m.group(1) + frac).lstrip("0")
    if not raw:
        raise ValueError("price must be positive")
    return m.group(1) + ("." + frac if scale else ""), raw, scale


def _valid_recipient(address: str) -> bool:
    return (isinstance(address, str) and re.fullmatch(r"0x[0-9a-f]{40}", address) is not None
            and address not in (CONTRACT, "0x" + "0"*40))


def _valid_asset(amount: str, raw: str) -> bool:
    return (isinstance(amount, str) and len(amount) <= 80
            and re.fullmatch(r"(?:0|[1-9][0-9]*)\.[0-9]{2}", amount) is not None
            and _uint(raw, 78) and int(raw).bit_length() <= 256
            and int(amount.replace(".", ""))*10**16 == int(raw))


def _text(d: dict[str, object], key: str) -> str:
    x = d.get(key)
    if not isinstance(x, str) or not x or not x.isprintable():
        raise ValueError("invalid field")
    return x


def _int(d: dict[str, object], key: str, expected: int) -> None:
    x = d.get(key)
    if type(x) is not int or x != expected:
        raise ValueError("unexpected denomination")


@dataclass(frozen=True)
class ManualFiatOrder:
    external_order_id: str
    trade_id: str
    trade_type: str
    fiat: str
    money: str
    minor: str
    scale: int
    rate: str
    rate_unit: str
    recipient: str
    actual_amount: str
    actual_amount_raw: str
    status: str
    payment_url: str
    created_at_utc: str
    expired_at_utc: str
    callback_profile: str
    created: bool | None


def _parse(d: dict[str, object], origin: str, ref: str, created: bool | None,
           intent: tuple[str, str] | None, legacy_rub: bool = False) -> ManualFiatOrder:
    fiat, money, trade = (_text(d, k) for k in ("fiat", "money", "trade_id"))
    canonical, minor, scale = _price(fiat, money)
    for key, n in (("scale", scale), ("chain_id", 56), ("asset_decimals", 18)):
        _int(d, key, n)
    schema, profile = (_LEGACY_SCHEMA, LEGACY_RUB_PAID_V2_PROFILE) if legacy_rub else (_SCHEMA, PROFILE)
    if legacy_rub and fiat != "RUB":
        raise ValueError("legacy fixed fiat requires RUB")
    for key, wanted in {"schema": schema, "external_order_id": ref, "trade_type": "usdt.bep20",
                        "token_contract": CONTRACT, "asset": "USDT", "minor": minor,
                        "rate_unit": fiat + "/USDT", "callback_profile": profile,
                        "payment_url": origin + "/pay/checkout/" + trade}.items():
        if d.get(key) != wanted:
            raise ValueError("unexpected invoice profile or binding")
    status, address, rate, amount, raw, issued, expiry = (
        _text(d, k) for k in ("status", "recipient", "rate", "actual_amount", "actual_amount_raw",
                              "created_at_utc", "expired_at_utc")
    )
    if (canonical != money or (intent is not None and (fiat, money) != intent)
            or not re.fullmatch(r"[A-Za-z0-9]{18}", trade)
            or status not in ("waiting", "paid", "expired", "cancelled")
            or (created is True and status != "waiting")
            or not _valid_recipient(address)
            or len(rate) > 66 or not re.fullmatch(r"(?:0|[1-9][0-9]*)(?:\.[0-9]+)?", rate)
            or not any(c in "123456789" for c in rate)
            or not _valid_asset(amount, raw)):
        raise ValueError("inconsistent invoice")
    for stamp in (issued, expiry):
        if not re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z", stamp):
            raise ValueError("invalid invoice timestamps")
    if datetime.fromisoformat(expiry[:-1]) - datetime.fromisoformat(issued[:-1]) != timedelta(seconds=1200):
        raise ValueError("inconsistent invoice window")
    return ManualFiatOrder(ref, trade, "usdt.bep20", fiat, money, minor, scale, rate, fiat+"/USDT",
                           address, amount, raw, status, str(d["payment_url"]), issued, expiry, profile, created)


class ManualFiatClient:
    """BSC/USDT v2 with explicit profile selection for each operation."""

    def __init__(self, checkout_origin: str, token: str, *, timeout: float = 30.0):
        self._wire = HuetixClient(checkout_origin, token, timeout=timeout)

    def confirm_project(self, expected_project_id: str) -> None:
        self._wire.confirm_project(expected_project_id)

    def create_order(self, *, external_order_id: str, fiat: str, money: str) -> ManualFiatOrder:
        return self._create_order(external_order_id, fiat, money, False)

    def create_legacy_rub_order(self, *, external_order_id: str, money: str) -> ManualFiatOrder:
        """Use only on an installation explicitly configured for fixed-RUB v2."""
        return self._create_order(external_order_id, "RUB", money, True)

    def _create_order(self, external_order_id: str, fiat: str, money: str, legacy_rub: bool) -> ManualFiatOrder:
        _reference(external_order_id)
        canonical, _, _ = _price(fiat, money)
        data = {"external_order_id": external_order_id, "trade_type": "usdt.bep20", "fiat": fiat, "money": money}
        body = json.dumps(data, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        if len(body) > 2048:
            raise ValueError("order request too large")
        return self._request("POST", _PATH, external_order_id, body, (fiat, canonical), legacy_rub)

    def get_order(self, external_order_id: str) -> ManualFiatOrder:
        return self._get_order(external_order_id, False)

    def get_legacy_rub_order(self, external_order_id: str) -> ManualFiatOrder:
        """Read a saved fixed-RUB v2 invoice with the paid-v2 profile."""
        return self._get_order(external_order_id, True)

    def _get_order(self, external_order_id: str, legacy_rub: bool) -> ManualFiatOrder:
        _reference(external_order_id)
        return self._request("GET", _PATH+"?"+urlencode({"external_order_id": external_order_id}), external_order_id, legacy_rub=legacy_rub)

    def _request(self, verb: str, path: str, ref: str, body: bytes | None = None,
                 intent: tuple[str, str] | None = None, legacy_rub: bool = False) -> ManualFiatOrder:
        d, status, rid = self._wire._exchange(verb, path, body)
        try:
            return _parse(d, self._wire._origin, ref, status == 201 if verb == "POST" else None, intent, legacy_rub)
        except (ValueError, ArithmeticError):
            raise HuetixProtocolError("invalid_manual_fiat_order", status,
                                      outcome_unknown=verb == "POST", request_id=rid) from None
