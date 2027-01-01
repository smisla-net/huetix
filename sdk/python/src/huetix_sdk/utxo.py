"""Checked Bitcoin/Litecoin merchant projections and guarded issuance results."""

from __future__ import annotations

from dataclasses import dataclass
import re
from typing import TYPE_CHECKING

if TYPE_CHECKING:
    from .client import Order


@dataclass(frozen=True)
class UTXOOrder:
    saved: Order
    project_id: str
    callback_version: str
    last_eligible_height: int
    checked_height: int
    required_confirmations: int
    confirmations: int
    issue: str

    def fresh_checkout(self) -> str | None:
        """Return a candidate URL for a fresh order after the shop saves its binding."""
        if (self.saved.created is True and self.saved.status == 1 and not self.issue
                and self.confirmations == 0 and 0 < self.checked_height < self.last_eligible_height):
            return self.saved.payment_url
        return None


@dataclass(frozen=True)
class _Profile:
    method: str
    contract: str
    asset: str
    hrp: str
    window: int
    max_atoms: int


_PROFILES = {
    "bitcoin:main": _Profile("bitcoin.btc", "bitcoin-v1", "BTC", "bc", 6, 2_100_000_000_000_000),
    "litecoin:main": _Profile("litecoin.ltc", "litecoin-v1", "LTC", "ltc", 24, 8_400_000_000_000_000),
    "bitcoin:regtest": _Profile("bitcoin.btc", "bitcoin-v1", "BTC", "bcrt", 6, 2_100_000_000_000_000),
    "litecoin:regtest": _Profile("litecoin.ltc", "litecoin-v1", "LTC", "rltc", 24, 8_400_000_000_000_000),
}
_METHODS = {p.method for p in _PROFILES.values()}
_CONTRACTS = {p.contract for p in _PROFILES.values()}
_BECH32 = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"
_GENERATORS = (0x3B6A57B2, 0x26508E6D, 0x1EA119FA, 0x3D4233DD, 0x2A1462B3)


def _recipient_script(hrp: str, address: str) -> str:
    if not isinstance(address, str) or len(address) != len(hrp) + 40 or not address.startswith(hrp + "1q"):
        return ""
    symbols = [_BECH32.find(char) for char in address[len(hrp) + 1:]]
    if -1 in symbols:
        return ""
    check = 1
    for value in [ord(char) >> 5 for char in hrp] + [0] + [ord(char) & 31 for char in hrp] + symbols:
        top = check >> 25
        check = ((check & 0x1FFFFFF) << 5) ^ value
        for i, generator in enumerate(_GENERATORS):
            if top & (1 << i):
                check ^= generator
    if check != 1:
        return ""
    program = 0
    for value in symbols[1:33]:
        program = (program << 5) | value
    return "0014" + program.to_bytes(20, "big").hex()


def _canonical_decimal(value: object, scale: int) -> str | None:
    if not isinstance(value, str) or len(value) > 80 or not re.fullmatch(r"(0|[1-9][0-9]*)(\.[0-9]+)?", value):
        return None
    whole, _, fraction = value.partition(".")
    if len(fraction) > scale or not any(c in "123456789" for c in value):
        return None
    trimmed = fraction.rstrip("0")
    return whole + ("." + trimmed if trimmed else "")


def _progress(data: dict[str, object], order: Order) -> tuple[int, int, int, int, str]:
    def height(key: str) -> int:
        value = data.get(key)
        if type(value) is not int or not 0 <= value <= 0x7FFFFFFF:
            raise ValueError("invalid UTXO progress")
        return value

    last = height("last_eligible_height")
    checked = height("checked_height")
    depth = height("required_confirmations")
    confirmations = height("confirmations")
    issue = data.get("issue")
    if (last < 1 or not 2 <= depth <= 144 or confirmations > checked or
            issue not in ("", "source_unavailable", "ambiguous", "reorg", "late", "orphaned")):
        raise ValueError("invalid UTXO progress")
    state = data.get("payment_state")
    if order.status == 2:
        tx = data.get("tx_hash")
        if (state != "paid" or data.get("received_amount") != order.amount
                or not isinstance(tx, str) or not re.fullmatch(r"[0-9a-f]{64}", tx)
                or (issue not in ("source_unavailable", "reorg") and (issue or confirmations < depth))):
            raise ValueError("invalid paid UTXO response")
    elif (order.status not in (1, 3) or data.get("received_amount", False) is not None or "tx_hash" in data
            or state != ("waiting" if order.status == 1 else "expired") or (order.status == 3 and checked < last)):
        raise ValueError("invalid UTXO order state")
    return last, checked, depth, confirmations, str(issue)


def _validate_order(
    data: dict[str, object], order: Order, requested_contract: str | None,
) -> tuple[int, int, int, int, str] | None:
    if order.trade_type not in _METHODS:
        if order.network in _PROFILES or order.payment_contract in _CONTRACTS:
            raise ValueError("unexpected UTXO tags")
        return None
    profile = _PROFILES.get(order.network or "")
    raw = order.amount_raw
    if (profile is None or order.trade_type != profile.method or order.crypto != profile.asset
            or order.payment_contract != profile.contract
            or (order.created is not None and requested_contract != profile.contract)
            or order.decimals != 8 or order.memo_required is not False or order.payment_uri is not None
            or order.rate_unit != "USD/" + profile.asset or data.get("token") != order.address
            or data.get("actual_amount") != order.amount or data.get("actual_amount_raw") != raw
            or data.get("reselect") is not False
            or any(key not in data or data[key] is not None for key in ("chain_id", "token_contract", "memo"))):
        raise ValueError("invalid UTXO projection")
    script = _recipient_script(profile.hrp, order.address)
    whole, _, fraction = order.amount.partition(".")
    if (not script or data.get("address_raw") != script
            or _canonical_decimal(order.money, 2) != order.money or len(order.money.split(".")[0]) > 29
            or _canonical_decimal(order.rate, 8) != order.rate or _canonical_decimal(order.amount, 8) != order.amount
            or raw is None or len(raw) > 16 or not 294 <= int(raw) <= profile.max_atoms
            or (whole + fraction.ljust(8, "0")).lstrip("0") != raw):
        raise ValueError("invalid UTXO amount or recipient")
    return _progress(data, order)
