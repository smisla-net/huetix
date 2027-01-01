"""Synchronous Merchant API v1 client. Does not receive or acknowledge webhooks."""

from __future__ import annotations

import base64
import binascii
import http.client
import json
import math
import re
import ssl
import unicodedata
from contextlib import closing
from dataclasses import dataclass
from decimal import Decimal
from typing import Literal, overload
from urllib.parse import urlencode

from .utxo import UTXOOrder, _PROFILES, _recipient_script, _validate_order as _validate_utxo

_PATH = "/api/merchant/v1/order"
_CONNECTION_PATH = "/api/merchant/v1/connection"
_CONNECTION_PROOF = b'{"same_project":true}'
_PROJECT = re.compile(r"prj_[0-9a-f]{32}")
_LIMIT = 64 * 1024
_ORIGIN = re.compile(r"https://([a-zA-Z0-9.-]+)(?::([0-9]{1,5}))?/?")
_HOST_LABEL = re.compile(r"[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?")
_TRADE = re.compile(r"[A-Za-z0-9]{18}")
_TOKEN = re.compile(r"hxp1_[A-Za-z0-9_-]{43}")
_REQUEST_ID = re.compile(r"[0-9a-f]{32}")
_USD = re.compile(r"(?:0|[1-9][0-9]{0,28})(?:\.[0-9]{1,2})?")
_DECIMAL = re.compile(r"(?:0|[1-9][0-9]*)(?:\.[0-9]+)?")
_RAW = re.compile(r"(?:0|[1-9][0-9]*)")
_TON_CONTRACT = "ton-memo-v1"
_TON_USDT_MASTER = "EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs"
_TON_MAX_RAW = str(2**120 - 1)
_CODES = {
    400: {"invalid_request", "memo_contract_required"},
    401: {"credential_authentication_failed"},
    404: {"order_not_found"},
    409: {"intent_conflict", "amount_capacity_exhausted"},
    503: {"payment_not_ready", "order_create_unavailable", "order_read_unavailable"},
}


class HuetixError(Exception):
    """A failed request, optionally with a validated HTTPS response ID for support."""

    def __init__(self, code: str, http_status: int | None = None, *, outcome_unknown: bool = False,
                 request_id: str | None = None):
        self.code = code
        self.http_status = http_status
        self.outcome_unknown = outcome_unknown
        self.request_id = request_id if isinstance(request_id, str) and _REQUEST_ID.fullmatch(request_id) else None
        super().__init__(code if http_status is None else f"{code} (HTTP {http_status})")


class HuetixAPIError(HuetixError):
    """An HTTP error. Only recognized API codes are exposed."""


class HuetixProtocolError(HuetixError):
    """The response did not meet the supported API contract."""


class HuetixTransportError(HuetixError):
    """No reliable response due to TLS, connection, or socket timeout."""


@dataclass(frozen=True)
class Order:
    external_order_id: str
    trade_id: str
    trade_type: str
    money: str                  # original USD price
    amount: str                 # payable crypto amount
    rate: str
    rate_unit: str
    fiat: str
    crypto: str
    address: str
    expired_at: int             # epoch seconds, as returned
    status: int
    payment_url: str
    created: bool | None        # True: POST 201, False: POST 200, None: GET
    chain_id: int | None
    token_contract: str | None
    network: str | None
    decimals: int | None
    amount_raw: str | None
    payment_contract: str | None
    memo_required: bool | None
    memo: str | None
    payment_uri: str | None


def _origin(value: str) -> tuple[str, str, int | None]:
    match = _ORIGIN.fullmatch(value) if isinstance(value, str) else None
    if not match:
        raise ValueError("checkout_origin must be a configured HTTPS origin, without path or credentials")
    host, port_text = match.groups()
    host = host.lower()
    port = int(port_text) if port_text else None
    if (len(host) > 253 or "." not in host or any(not _HOST_LABEL.fullmatch(p) for p in host.split("."))
        or not (port is None or 1 <= port <= 65535)):
        raise ValueError("invalid checkout origin")
    return "https://" + host + (":" + port_text if port_text else ""), host, port


def _token(value: str) -> bool:
    if not isinstance(value, str) or not _TOKEN.fullmatch(value):
        return False
    raw = base64.urlsafe_b64decode(value[5:] + "=")
    return base64.urlsafe_b64encode(raw).decode("ascii").rstrip("=") == value[5:]


def _reference(value: str) -> None:
    if (not isinstance(value, str) or not value or value != value.strip()
        or any(unicodedata.category(c) in ("Cc", "Cs") for c in value)
        or len(value.encode("utf-8")) > 128):
        raise ValueError("invalid external_order_id")


def _unique_object(pairs: list[tuple[str, object]]) -> dict[str, object]:
    result: dict[str, object] = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON member")
        result[key] = value
    return result


def _reject_constant(_: str) -> None:
    raise ValueError("non-JSON constant")


def _json(raw: bytes) -> dict[str, object] | None:
    try:
        data = json.loads(raw.decode("utf-8"), object_pairs_hook=_unique_object,
                          parse_float=Decimal, parse_constant=_reject_constant)
        if isinstance(data, dict):
            return data
    except (ValueError, RecursionError, ArithmeticError):
        pass
    return None


def _response_request_id(response: http.client.HTTPResponse) -> str | None:
    # getheader joins duplicates; get_all lets us reject them without guessing.
    values = response.headers.get_all("X-Request-ID", [])
    if not response.headers.defects and len(values) == 1 and _REQUEST_ID.fullmatch(values[0]):
        return values[0]
    return None


@overload
def _text(data: dict[str, object], key: str, *, optional: Literal[False] = False) -> str: ...


@overload
def _text(data: dict[str, object], key: str, *, optional: Literal[True]) -> str | None: ...


def _text(data: dict[str, object], key: str, *, optional: bool = False) -> str | None:
    value = data.get(key)
    if value is None and optional:
        return None
    if not isinstance(value, str) or not value or any(unicodedata.category(c) in ("Cc", "Cs") for c in value):
        raise ValueError("invalid string field")
    return value


@overload
def _positive_int(data: dict[str, object], key: str, *, optional: Literal[False] = False) -> int: ...


@overload
def _positive_int(data: dict[str, object], key: str, *, optional: Literal[True]) -> int | None: ...


def _positive_int(data: dict[str, object], key: str, *, optional: bool = False) -> int | None:
    value = data.get(key)
    if value is None and optional:
        return None
    if type(value) is not int or not 1 <= value <= 9_007_199_254_740_991:
        raise ValueError("invalid integer field")
    return value


def _exact(data: dict[str, object], key: str) -> str:
    candidate = _text(data, key)
    if not _DECIMAL.fullmatch(candidate) or not any(c in "123456789" for c in candidate):
        raise ValueError("invalid positive amount")
    return candidate


def _validate_ton(data: dict[str, object], order: Order, requested_contract: str | None) -> None:
    if order.trade_type not in ("ton.gram", "usdt.ton"):
        return
    usdt = order.trade_type == "usdt.ton"
    crypto, decimals = ("USDT", 6) if usdt else ("GRAM", 9)
    master = _TON_USDT_MASTER if usdt else None
    raw, memo = order.amount_raw, order.memo
    if ((order.created is not None and requested_contract != _TON_CONTRACT)
            or order.payment_contract != _TON_CONTRACT or order.network != "ton-mainnet"
            or type(data.get("network_global_id")) is not int or data["network_global_id"] != -239
            or "chain_id" not in data or data["chain_id"] is not None
            or "token_contract" not in data or data["token_contract"] != master
            or data.get("amount_policy") != "ton-invoice-exact-v1"
            or data.get("matching_policy") != "ton-invoice-memo-v1"
            or order.decimals != decimals or order.crypto != crypto or order.rate_unit != "USD/" + crypto
            or order.memo_required is not True or memo is None or not re.fullmatch(r"[1-9][0-9]{7}", memo)
            or raw in (None, "0") or len(raw) > len(_TON_MAX_RAW) or int(raw) > int(_TON_MAX_RAW)
            or not re.fullmatch(r"[A-Za-z0-9_-]{48}", order.address)):
        raise ValueError("invalid TON payment profile")
    address = base64.urlsafe_b64decode(order.address)
    if (address[:2] != b"\x51\x00"
            or binascii.crc_hqx(address[:34], 0).to_bytes(2, "big") != address[34:]
            or data.get("address_raw") != "0:" + address[2:34].hex()):
        raise ValueError("invalid TON recipient")
    whole, _, fraction = order.amount.partition(".")
    jetton = f"jetton={master}&" if master else ""
    if (len(fraction) > decimals or (whole + fraction.ljust(decimals, "0")).lstrip("0") != raw
            or order.payment_uri != f"ton://transfer/{order.address}?{jetton}amount={raw}&text={memo}"):
        raise ValueError("invalid TON amount or payment URI")


def _order(data: dict[str, object], origin: str, reference: str, created: bool | None,
           method: str | None, price: str | None, requested_contract: str | None = None) -> Order:
    get = lambda key: _text(data, key)
    opt = lambda key: _text(data, key, optional=True)
    trade, rail, link, fiat = get("trade_id"), get("trade_type"), get("payment_url"), get("fiat")
    money, amount, rate = _exact(data, "money"), _exact(data, "amount"), _exact(data, "rate")
    status = _positive_int(data, "status")
    if (get("external_order_id") != reference or not _TRADE.fullmatch(trade)
        or link != origin + "/pay/checkout/" + trade or fiat != "USD" or get("mode") != "fixed"
        or status not in (1, 2, 3, 4) or (method is not None and rail != method)
        or (price is not None and Decimal(money) != Decimal(price))):
        raise ValueError("inconsistent order response")
    raw, memo, memo_required = opt("amount_raw"), opt("memo"), data.get("memo_required")
    if (raw is not None and not _RAW.fullmatch(raw)) or (
        memo_required is not None and type(memo_required) is not bool
    ) or (memo_required is True and memo is None):
        raise ValueError("invalid payment details")
    order = Order(
        external_order_id=reference, trade_id=trade, trade_type=rail, money=money, amount=amount,
        rate=rate, rate_unit=get("rate_unit"), fiat=fiat, crypto=get("crypto"), address=get("address"),
        expired_at=_positive_int(data, "expired_at"), status=status, payment_url=link, created=created,
        chain_id=_positive_int(data, "chain_id", optional=True), token_contract=opt("token_contract"),
        network=opt("network"), decimals=_positive_int(data, "decimals", optional=True), amount_raw=raw,
        payment_contract=opt("payment_contract"), memo_required=memo_required, memo=memo,
        payment_uri=opt("payment_uri"),
    )

    _validate_ton(data, order, requested_contract)
    return order


class HuetixClient:
    """Use the trusted checkout origin and a least-privilege project bearer, server-side."""

    def __init__(self, checkout_origin: str, token: str, *, timeout: float = 30.0):
        self._origin, self._host, self._port = _origin(checkout_origin)
        if not _token(token):
            raise ValueError("invalid project bearer format")
        if type(timeout) not in (int, float) or not math.isfinite(timeout) or not 0 < timeout <= 120:
            raise ValueError("timeout must be between 0 and 120 seconds")
        self._token = token
        self._timeout = float(timeout)
        self._tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
        self._tls.minimum_version = ssl.TLSVersion.TLSv1_2
        self._tls.load_default_certs()

    def confirm_project(self, expected_project_id: str) -> None:
        """Confirm read access to the expected project with one GET."""
        if not isinstance(expected_project_id, str) or not _PROJECT.fullmatch(expected_project_id):
            raise ValueError("expected project ID must be canonical")
        raw, status, request_id, is_json, valid_connection = self._receive(
            "GET", _CONNECTION_PATH, None, expected_project_id=expected_project_id)
        if status == 404:
            raise HuetixAPIError("project_not_confirmed", status, request_id=request_id)
        if 400 <= status <= 599:
            raise HuetixAPIError("connection_check_unavailable", status, request_id=request_id)
        if status != 200:
            raise HuetixProtocolError("unexpected_http_status", status, request_id=request_id)
        if not is_json or not valid_connection or raw != _CONNECTION_PROOF:
            raise HuetixProtocolError("invalid_connection_response", status, request_id=request_id)

    def create_order(self, *, external_order_id: str, money: str, trade_type: str = "usdt.bep20",
                     payment_contract: str | None = None) -> Order:
        """POST a fixed USD-priced order. Reuse the same ID and intent after ambiguous failures."""
        _reference(external_order_id)
        if not isinstance(money, str) or not _USD.fullmatch(money) or not any(c in "123456789" for c in money):
            raise ValueError("money must be a positive USD decimal string, up to two fractional digits")
        if not isinstance(trade_type, str) or not trade_type:
            raise ValueError("trade_type must be a nonempty string")
        data = {"external_order_id": external_order_id, "money": money, "trade_type": trade_type, "fiat": "USD"}
        if payment_contract is not None:
            if not isinstance(payment_contract, str) or not payment_contract:
                raise ValueError("payment_contract must be a nonempty string")
            data["payment_contract"] = payment_contract
        body = json.dumps(data, ensure_ascii=False, separators=(",", ":")).encode("utf-8", errors="strict")
        if len(body) > 2048:
            raise ValueError("order request exceeds the Merchant API limit")
        expected = "ethereum.eth" if trade_type == "ethereum.erc20" else trade_type
        return self._request("POST", _PATH, external_order_id, body, expected, money, payment_contract)

    def create_utxo_order(self, *, external_order_id: str, money: str, project_id: str,
                          network: str, address: str, callback_version: str) -> UTXOOrder:
        """Create a mainnet Bitcoin/Litecoin order with its trusted receiver preconditions."""
        _reference(external_order_id)
        profile = _PROFILES.get(network) if network in ("bitcoin:main", "litecoin:main") else None
        if (profile is None or not isinstance(project_id, str) or not _PROJECT.fullmatch(project_id)
                or not _recipient_script(profile.hrp, address)
                or not isinstance(callback_version, str) or not re.fullmatch(r"[1-9][0-9]{0,18}", callback_version)
                or int(callback_version) > 2**63 - 1
                or not isinstance(money, str) or not _USD.fullmatch(money) or not any(c in "123456789" for c in money)):
            raise ValueError("invalid UTXO order or receiver")
        fields = {"external_order_id": external_order_id, "money": money, "fiat": "USD",
                  "trade_type": profile.method, "payment_contract": profile.contract,
                  "expected_project_id": project_id, "expected_network": network, "expected_address": address,
                  "expected_callback_version": callback_version}
        body = json.dumps(fields, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        data, status, request_id = self._exchange("POST", _PATH, body)
        try:
            order = _order(data, self._origin, external_order_id, status == 201, profile.method, money, profile.contract)
            ack = {"project_id": project_id, "callback_version": callback_version}
            progress = _validate_utxo(data, order, profile.contract)
            if (data.get("verified_receiver") != ack or order.network != network
                    or order.address != address or progress is None):
                raise ValueError("unconfirmed UTXO receiver")
            last, checked, _depth, confirmations, _issue = progress
            if status == 201 and (order.status != 1 or confirmations != 0 or last - checked != profile.window):
                raise ValueError("invalid fresh UTXO invoice")
        except (ValueError, ArithmeticError):
            raise HuetixProtocolError("invalid_order_response", status, outcome_unknown=True,
                                      request_id=request_id) from None
        return UTXOOrder(order, project_id, callback_version, *progress)

    def get_order(self, external_order_id: str) -> Order:
        """GET one exact project order by the store's external ID (requires orders:read)."""
        _reference(external_order_id)
        target = _PATH + "?" + urlencode({"external_order_id": external_order_id})
        return self._request("GET", target, external_order_id)

    def _request(self, verb: str, target: str, reference: str, body: bytes | None = None,
                 method: str | None = None, price: str | None = None, requested_contract: str | None = None) -> Order:
        data, status, request_id = self._exchange(verb, target, body)
        try:
            order = _order(data, self._origin, reference, status == 201 if verb == "POST" else None,
                           method, price, requested_contract)
            _validate_utxo(data, order, requested_contract)
            return order
        except (ValueError, ArithmeticError):
            raise HuetixProtocolError("invalid_order_response", status, outcome_unknown=verb == "POST",
                                      request_id=request_id) from None

    def _receive(self, verb: str, target: str, body: bytes | None, *,
                 expected_project_id: str | None = None) -> tuple[bytes, int, str | None, bool, bool]:
        """Use one bounded HTTPS request against the configured authority."""
        post = verb == "POST"
        # Stock compares Host against the configured authority exactly, even for explicit :443.
        headers = {"Host": self._origin.removeprefix("https://"),
                   "Authorization": "Bearer " + self._token, "Accept": "application/json"}
        if body is not None:
            headers["Content-Type"] = "application/json"
        if expected_project_id is not None:
            headers["X-Huetix-Expected-Project"] = expected_project_id
        valid_connection = False
        conn = http.client.HTTPSConnection(self._host, self._port, timeout=self._timeout, context=self._tls)
        # HTTPSConnection does not follow redirects, use proxy env, or manage cookies.
        failed = False
        request_id: str | None = None
        try:
            conn.request(verb, target, body=body, headers=headers)
            with closing(conn.getresponse()) as response:
                # A validated response header survives a later failure reading its body.
                request_id = _response_request_id(response)
                status = response.status
                content_type = (response.getheader("Content-Type") or "").split(";", 1)[0].strip().lower()
                limit = _LIMIT
                if expected_project_id is not None:
                    lengths = response.headers.get_all("Content-Length", [])
                    transfers = response.headers.get_all("Transfer-Encoding", [])
                    limit = len(_CONNECTION_PROOF) if status == 200 else 0
                    valid_connection = (
                        not response.headers.defects
                        and response.headers.get_all("Cache-Control", []) == ["no-store"]
                        and len(response.headers.get_all("Content-Type", [])) == 1
                        and response.headers.get_all("Content-Encoding", []) in ([], ["identity"])
                        and lengths in ([], [str(limit)])
                        and (not transfers or (not lengths and [t.lower() for t in transfers] == ["chunked"]))
                    )
                    if not valid_connection:
                        limit = 0
                raw = response.read(limit + 1) if limit else b""
                complete = response.length in (0, None)
        except (OSError, http.client.HTTPException):
            failed = True
        finally:
            conn.close()
        if failed:
            raise HuetixTransportError("transport_failed", outcome_unknown=post, request_id=request_id)

        return raw, status, request_id, complete and content_type == "application/json", valid_connection

    def _exchange(self, verb: str, target: str, body: bytes | None = None) -> tuple[dict[str, object], int, str | None]:
        post = verb == "POST"
        raw, status, request_id, is_json, _ = self._receive(verb, target, body)
        packet = _json(raw) if len(raw) <= _LIMIT and is_json else None
        envelope = packet if packet and type(packet.get("code")) is int and packet["code"] == status else {}
        if status not in ((200, 201) if post else (200,)):
            error = envelope.get("error")
            code = error.get("code") if isinstance(error, dict) else None
            recognized = isinstance(code, str) and code in _CODES.get(status, ())
            if 400 <= status <= 599:
                raise HuetixAPIError(
                    code if recognized else "unexpected_http_error", status,
                    outcome_unknown=post and (not recognized or (status >= 500 and code != "payment_not_ready")),
                    request_id=request_id,
                )
            raise HuetixProtocolError("unexpected_http_status", status, outcome_unknown=post,
                                      request_id=request_id)

        data = envelope.get("data")
        if isinstance(data, dict):
            return data, status, request_id
        raise HuetixProtocolError("invalid_order_response", status, outcome_unknown=post, request_id=request_id)
