"""Disposable, merchant-side EPUSDT receiver fixture, *not* a Huetix payment worker.

Uses a local SQLite transaction to demonstrate one merchant credit across retries.
The real gateway must use its own PostgreSQL financial booking and outbox.
"""

from __future__ import annotations

import hashlib
import hmac
import json
import re
import sqlite3
from contextlib import closing
from dataclasses import dataclass
from decimal import Decimal, localcontext
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from threading import Thread
from typing import Any

MAX_BODY = 4096
PAID = Decimal(2)
# These are the merchant's allowlisted attributes from an *earlier,
# authenticated* issuance. They are NOT inferred from EPUSDT callback fields.
BSC_USDT_METHOD = "usdt.bep20"
BSC_USDT_CHAIN_ID = 56
BSC_USDT_CONTRACT = "0x55d398326f99059ff775485246999027b3197955"
BSC_USDT_DECIMALS = 18
FIELDS = frozenset({
    "trade_id", "order_id", "amount", "actual_amount", "token",
    "block_transaction_id", "status", "signature",
})
PLAIN_UNITS = re.compile(r"(?:0|[1-9][0-9]*)(?:\.[0-9]{1,18})?\Z")
HEX_SIGNATURE = re.compile(r"[0-9a-f]{32}\Z")


class InvalidPayload(Exception):
    pass


class SignatureDenied(Exception):
    pass


class ContentConflict(Exception):
    pass


class UnknownOrder(Exception):
    pass


def canonical_decimal(value: Decimal) -> str:
    if not isinstance(value, Decimal) or not value.is_finite() or value < 0:
        raise InvalidPayload("invalid decimal")
    digits = value.as_tuple().digits
    exponent = value.as_tuple().exponent
    if len(digits) > 80 or exponent < -40 or exponent > 30:
        raise InvalidPayload("unbounded decimal")
    out = format(value, "f")
    if "." in out:
        out = out.rstrip("0").rstrip(".")
    return out or "0"


def unique_pairs(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    result = {}
    for key, value in pairs:
        if key in result:
            raise InvalidPayload("duplicate JSON member")
        result[key] = value
    return result


def reject_constant(_: str) -> None:
    raise InvalidPayload("non-finite JSON number")


def signed_fields(payload: dict[str, Any]) -> str:
    """Encode sorted, decoded EPUSDT key=value fields with exact decimals."""
    pieces = []
    for key in sorted(payload):
        if key == "signature":
            continue
        value = payload[key]
        if value is None or value == "":
            continue
        if isinstance(value, Decimal):
            encoded = canonical_decimal(value)
        elif isinstance(value, str):
            encoded = value
        else:
            raise InvalidPayload("unsupported signed field type")
        pieces.append(f"{key}={encoded}")
    return "&".join(pieces)


def epusdt_signature(payload: dict[str, Any], secret: str) -> str:
    if not isinstance(secret, str) or not secret.strip():
        raise InvalidPayload("missing signing version")
    return hashlib.md5((signed_fields(payload) + secret).encode("utf-8")).hexdigest()


def canonical_token_units(value: str) -> Decimal:
    if not isinstance(value, str) or len(value) > 80 or not PLAIN_UNITS.fullmatch(value):
        raise InvalidPayload("invalid exact USDT string")
    amount = Decimal(value)
    if amount <= 0 or canonical_decimal(amount) != value:
        raise InvalidPayload("noncanonical or zero USDT string")
    return amount


def encode_signed_payload(
    *, trade_id: str, order_id: str, amount: str, actual_amount: str,
    token: str, tx_hash: str, secret: str,
) -> bytes:
    """Producer for synthetic P07 vectors. JSON amount is a *number*, not string."""
    canonical_amount = canonical_decimal(Decimal(amount))
    fields = {
        "trade_id": trade_id, "order_id": order_id, "amount": Decimal(canonical_amount),
        "actual_amount": actual_amount, "token": token,
        "block_transaction_id": tx_hash, "status": PAID,
    }
    signature = epusdt_signature(fields, secret)
    wire = {**fields, "signature": signature}
    # json cannot serialize Decimal; replace a known quoted sentinel in this
    # test generator only. The receiver decodes numeric tokens as Decimal.
    wire["amount"] = "_EXACT_DECIMAL_TOKEN_"
    wire["status"] = 2
    body = json.dumps(wire, separators=(",", ":"), ensure_ascii=True)
    return body.replace('"_EXACT_DECIMAL_TOKEN_"', canonical_amount).encode("utf-8")


@dataclass(frozen=True)
class OrderExpectation:
    project: str
    trade_id: str
    order_id: str
    token: str
    key_version: str
    mode: str
    money: str
    fixed_units: str
    rate: str
    trade_type: str
    chain_id: int
    token_contract: str
    token_decimals: int


class MerchantReceiver:
    """Single local merchant's durable, transactional credit fixture."""

    def __init__(self, path: Path, secrets: dict[str, dict[str, str]]) -> None:
        self.path = Path(path)
        self.secrets = secrets
        self.fail_before_commit = False  # deterministic test-only failure point
        self._schema()

    def _conn(self) -> sqlite3.Connection:
        conn = sqlite3.connect(self.path, timeout=5, isolation_level=None)
        conn.execute("PRAGMA busy_timeout = 5000")
        conn.execute("PRAGMA foreign_keys = ON")
        return conn

    def _schema(self) -> None:
        with closing(self._conn()) as conn, conn:
            conn.executescript("""
                PRAGMA journal_mode=WAL;
                CREATE TABLE IF NOT EXISTS shop_orders (
                    project TEXT NOT NULL, trade_id TEXT NOT NULL,
                    order_id TEXT NOT NULL, token TEXT NOT NULL,
                    key_version TEXT NOT NULL, mode TEXT NOT NULL,
                    money TEXT NOT NULL, fixed_units TEXT NOT NULL, rate TEXT NOT NULL,
                    trade_type TEXT NOT NULL, chain_id INTEGER NOT NULL,
                    token_contract TEXT NOT NULL, token_decimals INTEGER NOT NULL,
                    PRIMARY KEY(project,trade_id)
                );
                CREATE TABLE IF NOT EXISTS received (
                    project TEXT NOT NULL, trade_id TEXT NOT NULL, status INTEGER NOT NULL,
                    body_sha256 TEXT NOT NULL, actual_units TEXT NOT NULL,
                    PRIMARY KEY(project,trade_id,status)
                );
                CREATE TABLE IF NOT EXISTS credits (
                    project TEXT NOT NULL, trade_id TEXT NOT NULL, status INTEGER NOT NULL,
                    units TEXT NOT NULL,
                    PRIMARY KEY(project,trade_id,status),
                    FOREIGN KEY(project,trade_id,status)
                      REFERENCES received(project,trade_id,status)
                );
            """)

    def register(self, order: OrderExpectation) -> None:
        if order.mode not in ("fixed", "exclusive"):
            raise ValueError("fixture mode")
        if order.project not in self.secrets or order.key_version not in self.secrets[order.project]:
            raise ValueError("no merchant-local signing key version")
        secret = self.secrets[order.project][order.key_version]
        if not isinstance(secret, str) or not secret.strip():
            raise ValueError("empty merchant-local signing key version")
        # Other real network/asset issuances may exist at the merchant. Save
        # their authenticated facts, too, but do not mistake them for BSC USDT
        # when a syntactically valid EPUSDT payload eventually arrives.
        if (not isinstance(order.trade_type, str) or not order.trade_type or
            type(order.chain_id) is not int or order.chain_id <= 0 or
            not isinstance(order.token_contract, str) or
            not re.fullmatch(r"0x[0-9a-fA-F]{40}", order.token_contract) or
            type(order.token_decimals) is not int or not 0 <= order.token_decimals <= 36):
            raise ValueError("malformed authenticated issuance identity")
        # This callback profile is specific to BSC USDT. Reject invalid or
        # zero EVM recipients at authenticated issuance time, not after credit.
        # Keep other network profiles storable for negative merchant tests.
        if (order.trade_type == BSC_USDT_METHOD and
            order.chain_id == BSC_USDT_CHAIN_ID and
            order.token_contract.lower() == BSC_USDT_CONTRACT and
            order.token_decimals == BSC_USDT_DECIMALS):
            if (not re.fullmatch(r"0x[0-9a-fA-F]{40}", order.token) or
                int(order.token[2:], 16) == 0):
                raise ValueError("invalid BSC recipient in saved issuance")
        with closing(self._conn()) as conn, conn:
            conn.execute("""
                INSERT INTO shop_orders(
                    project,trade_id,order_id,token,key_version,mode,money,fixed_units,rate,
                    trade_type,chain_id,token_contract,token_decimals
                ) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
            """, (order.project, order.trade_id, order.order_id, order.token,
                  order.key_version, order.mode, order.money, order.fixed_units, order.rate,
                  order.trade_type, order.chain_id, order.token_contract, order.token_decimals))

    def receive(self, project: str, body: bytes) -> int:
        if project not in self.secrets or len(body) == 0 or len(body) > MAX_BODY:
            return 400
        try:
            payload = json.loads(
                body.decode("utf-8"), parse_int=Decimal, parse_float=Decimal,
                parse_constant=reject_constant, object_pairs_hook=unique_pairs,
            )
            if not isinstance(payload, dict) or payload.keys() != FIELDS:
                return 400
            if not all(isinstance(payload[k], str) for k in FIELDS - {"amount", "status"}):
                return 400
            if not isinstance(payload["amount"], Decimal) or not isinstance(payload["status"], Decimal):
                return 400
            amount = canonical_decimal(payload["amount"])
            if payload["status"] != PAID or not HEX_SIGNATURE.fullmatch(payload["signature"]):
                return 400
            units = canonical_token_units(payload["actual_amount"])
            if len(payload["trade_id"]) == 0 or len(payload["trade_id"]) > 128:
                return 400
            # SQLite BEGIN IMMEDIATE serializes both the duplicate-key insert
            # and the credit in one merchant-owned transaction.
            conn = self._conn()
            try:
                conn.execute("BEGIN IMMEDIATE")
                found = conn.execute("""
                    SELECT order_id, token, key_version, mode, money, fixed_units, rate,
                           trade_type, chain_id, token_contract, token_decimals
                    FROM shop_orders WHERE project=? AND trade_id=?
                """, (project, payload["trade_id"])).fetchone()
                if found is None:
                    raise UnknownOrder
                (order_id, token, version, mode, money, fixed_units, rate,
                 trade_type, chain_id, token_contract, token_decimals) = found
                secret = self.secrets[project].get(version, "")
                if not isinstance(secret, str) or not secret.strip() or not hmac.compare_digest(
                    payload["signature"], epusdt_signature(payload, secret)
                ):
                    raise SignatureDenied("signature not valid for recorded version")
                if payload["order_id"] != order_id or payload["token"] != token:
                    raise ContentConflict
                # The callback has no authenticated chain, method or contract
                # fields. They MUST be recovered from this saved issuance,
                # independently of its signed trade ID and recipient address.
                # Even an otherwise valid signature cannot credit a different
                # chain/contract/scale through the BSC USDT callback profile.
                if (trade_type != BSC_USDT_METHOD or chain_id != BSC_USDT_CHAIN_ID or
                    token_contract.lower() != BSC_USDT_CONTRACT or
                    token_decimals != BSC_USDT_DECIMALS):
                    raise ContentConflict
                if (not re.fullmatch(r"0x[0-9a-f]{64}", payload["block_transaction_id"]) or
                    payload["block_transaction_id"] == "0x" + "0" * 64):
                    raise InvalidPayload("transaction hash malformed or zero")
                with localcontext() as ctx:
                    ctx.prec = 100
                    expected_money = canonical_decimal(Decimal(money)) if mode == "fixed" else canonical_decimal(units * Decimal(rate))
                    if amount != expected_money:
                        raise ContentConflict
                    if mode == "fixed" and units != Decimal(fixed_units):
                        raise ContentConflict
                fingerprint = hashlib.sha256(body).hexdigest()
                previous = conn.execute("""
                    SELECT body_sha256, actual_units FROM received
                    WHERE project=? AND trade_id=? AND status=2
                """, (project, payload["trade_id"])).fetchone()
                if previous is not None:
                    # An interrupted restore or independent merchant SQL edit
                    # may keep received but lose/change the durable credit.
                    # Never ACK such a replay: a successful HTTP200 would
                    # cause the gateway to stop retrying with zero credit.
                    # All checks happen under the same BEGIN IMMEDIATE lock.
                    credit = conn.execute("""
                        SELECT units FROM credits
                        WHERE project=? AND trade_id=? AND status=2
                    """, (project, payload["trade_id"])).fetchone()
                    if (previous[0] != fingerprint or
                        previous[1] != payload["actual_amount"] or
                        credit is None or credit[0] != previous[1]):
                        raise ContentConflict
                    conn.commit()
                    return 200
                conn.execute("""
                    INSERT INTO received(project,trade_id,status,body_sha256,actual_units)
                    VALUES(?,?,?,?,?)
                """, (project, payload["trade_id"], 2, fingerprint, payload["actual_amount"]))
                if self.fail_before_commit:
                    raise sqlite3.OperationalError("synthetic pre-commit abort")
                conn.execute("""
                    INSERT INTO credits(project,trade_id,status,units) VALUES(?,?,2,?)
                """, (project, payload["trade_id"], payload["actual_amount"]))
                conn.commit()
                return 200
            except Exception:
                conn.rollback()
                raise
            finally:
                conn.close()
        except json.JSONDecodeError:
            return 400
        except UnknownOrder:
            return 404  # same for absent and foreign local order
        except ContentConflict:
            return 409
        except SignatureDenied:
            return 403
        except (InvalidPayload, ValueError, UnicodeError, TypeError, OverflowError):
            return 400
        except sqlite3.Error:
            return 503

    def credits(self, project: str) -> list[tuple[str, str]]:
        with closing(self._conn()) as conn, conn:
            return conn.execute("SELECT trade_id,units FROM credits WHERE project=? ORDER BY trade_id", (project,)).fetchall()

    def received_count(self, project: str) -> int:
        with closing(self._conn()) as conn, conn:
            return conn.execute("SELECT count(*) FROM received WHERE project=?", (project,)).fetchone()[0]


class ReceiverHTTPServer(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, receiver: MerchantReceiver, lose_ack_once: bool = False) -> None:
        self.receiver = receiver
        self.lose_ack_once = lose_ack_once
        self.calls = {"site-a": 0, "site-b": 0}
        super().__init__(("127.0.0.1", 0), ReceiverHandler)

    def start(self) -> Thread:
        worker = Thread(target=self.serve_forever, daemon=True)
        worker.start()
        return worker


class ReceiverHandler(BaseHTTPRequestHandler):
    def do_POST(self) -> None:
        project = {"/shop-a/callback": "site-a", "/shop-b/callback": "site-b"}.get(self.path)
        if project is None:
            self.send_error(404)
            return
        # BaseHTTPRequestHandler does not resolve conflicting lengths or
        # decode chunked bodies. Ambiguous framing must not reach merchant SQL.
        content_lengths = self.headers.get_all("Content-Length") or []
        if len(content_lengths) != 1 or self.headers.get_all("Transfer-Encoding") is not None:
            self._respond(400)
            return
        # RFC 9110 Content-Length is 1*DIGIT. int() also admits +N and
        # digit separators, whose interpretation can differ across proxies.
        if re.fullmatch(r"[0-9]+", content_lengths[0]) is None:
            self._respond(400)
            return
        try:
            size = int(content_lengths[0])
        except ValueError:
            size = -1
        if size < 1 or size > MAX_BODY or self.headers.get("Content-Type") != "application/json":
            self._respond(400)
            return
        server: ReceiverHTTPServer = self.server  # type: ignore[assignment]
        server.calls[project] += 1
        raw = self.rfile.read(size)
        # EOF may return a shorter but otherwise perfectly signed JSON body.
        # Never ACK or credit a callback with incomplete HTTP framing.
        if len(raw) != size:
            self._respond(400)
            return
        status = server.receiver.receive(project, raw)
        if status == 200 and server.lose_ack_once:
            server.lose_ack_once = False
            # Simulate the merchant COMMIT succeeding but the transport losing
            # the ACK. A real gateway must retry *the same signed body*.
            self.close_connection = True
            try:
                self.connection.shutdown(2)
            except OSError:
                pass
            self.connection.close()
            return
        self._respond(status)

    def _respond(self, code: int) -> None:
        self.send_response(code)
        self.send_header("Content-Length", "0")
        self.send_header("Cache-Control", "no-store")
        self.end_headers()

    def log_message(self, _format: str, *_args: Any) -> None:
        # Never log signed bodies or private receiver URLs in this fixture.
        return
