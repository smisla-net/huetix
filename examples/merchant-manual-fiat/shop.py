"""Example storefront using Huetix SDK 0.0.1. See STORE.md."""
from __future__ import annotations

import base64
import json
import os
import re
import secrets
import sqlite3
import time
from contextlib import closing
from dataclasses import asdict, dataclass, replace
from datetime import datetime
from pathlib import Path
from urllib.parse import urlsplit

from check_connection import _matches_expected_project
from huetix_sdk.client import _origin
from huetix_sdk.manual_fiat import ManualFiatClient, ManualFiatOrder, _price
from receiver import DDL, accept


_ORDERS = """CREATE TABLE shop_orders (
    project TEXT NOT NULL, shop_id TEXT NOT NULL, account TEXT NOT NULL, item TEXT NOT NULL,
    origin TEXT NOT NULL, endpoint TEXT NOT NULL, fiat TEXT NOT NULL, money TEXT NOT NULL,
    ref TEXT NOT NULL UNIQUE, trade TEXT, version TEXT, saved TEXT,
    PRIMARY KEY(project, shop_id), UNIQUE(project, trade),
    CHECK ((trade IS NULL)=(version IS NULL) AND (trade IS NULL)=(saved IS NULL))
)"""
# The committed credit is the entitlement. No second write, secret URL or
# separate delivery flag can get lost between COMMIT and returning 200.
_ACCESS = """CREATE VIEW purchases AS
    SELECT o.project, o.shop_id, o.account, o.item, o.origin, o.endpoint, c.event
    FROM shop_orders o JOIN merchant_manual_paid_v3 c
      ON o.project=c.project AND o.trade=c.trade AND o.ref=c.external_ref
      AND o.fiat=c.fiat"""
_ID = re.compile(r"[A-Za-z0-9_-]{1,96}")
_VERSION = re.compile(r"[1-9][0-9]{0,18}")


def _require(ok):
    if not ok:
        raise ValueError("inconsistent or unavailable shop data")


def _open(path):
    db = sqlite3.connect(Path(path).as_uri() + "?mode=rw", uri=True,
                         isolation_level=None, timeout=1.0)
    db.row_factory = sqlite3.Row
    try:
        db.execute("PRAGMA synchronous=FULL")
        return db
    except BaseException:
        db.close()
        raise


def initialize(path):
    """One-time setup in a private directory. Never overwrite or recreate on startup."""
    path = Path(path).absolute()
    os.close(os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600))
    with closing(_open(path)) as db:
        db.execute("BEGIN IMMEDIATE")
        for statement in (DDL, _ORDERS, _ACCESS):
            db.execute(statement)
        db.execute("COMMIT")


@dataclass(frozen=True)
class Rule:
    project: str
    origin: str
    fiat: str
    endpoint: str
    version: str
    start_ms: int
    end_ms: int


@dataclass(frozen=True)
class Intent:
    shop_id: str
    account: str
    item: str
    fiat: str
    money: str


@dataclass(frozen=True)
class Checkout:
    trade_id: str
    status: str
    payment_url: str | None
    granted: bool


def _second(stamp):
    return int(datetime.fromisoformat(stamp.replace("Z", "+00:00")).timestamp())


def _terms(order):
    return replace(order, status="", created=None)


class Shop:
    """One trusted installation and project per handler. No API token on the receiver."""

    def __init__(self, path, *, project, origin, endpoint, version, keys, rules):
        url = urlsplit(endpoint)
        _require(_origin(origin)[0] == origin and re.fullmatch(r"prj_[0-9a-f]{32}", project))
        _require(_origin("https://" + url.netloc)[0] + url.path == endpoint
                 and re.fullmatch(r"/[A-Za-z0-9_/-]+", url.path))
        self.path = Path(path).absolute()
        self.origin, self.project, self.endpoint = origin, project, endpoint
        self.version, self.keys, self.rules = version, dict(keys), tuple(rules)
        _require(version in self.keys and all(_VERSION.fullmatch(v) and type(k) is bytes and k
                                              for v, k in self.keys.items()))
        _require(all(type(r.start_ms) is int and type(r.end_ms) is int
                     and r.start_ms < r.end_ms for r in self.rules))

    def _version(self, fiat, second):
        # MANUAL v2 exposes whole seconds and a profile, not a key version.
        start, end = second * 1000, (second + 1) * 1000
        matches = [r for r in self.rules if r.project == self.project and r.origin == self.origin
                   and r.fiat == fiat and r.start_ms < end and start < r.end_ms]
        _require(len(matches) == 1)
        rule = matches[0]
        _require(rule.start_ms <= start and end <= rule.end_ms and rule.endpoint == self.endpoint
                 and rule.version in self.keys)
        return rule.version

    def _row(self, db, intent):
        row = db.execute("SELECT * FROM shop_orders WHERE project=? AND shop_id=?",
                         (self.project, intent.shop_id)).fetchone()
        if row is not None:
            _require(row["origin"] == self.origin and row["endpoint"] == self.endpoint
                     and all(row[k] == v for k, v in asdict(intent).items()))
        return row

    def _claim(self, intent):
        with closing(_open(self.path)) as db:
            db.execute("BEGIN IMMEDIATE")
            row = self._row(db, intent)
            if row is not None:
                db.execute("COMMIT")
                return row["ref"], False
            _require(self._version(intent.fiat, int(time.time())) == self.version)
            ref = "shop-" + secrets.token_hex(20)
            result = db.execute("""INSERT INTO shop_orders
                (project, shop_id, account, item, origin, endpoint, fiat, money, ref)
                VALUES(?,?,?,?,?,?,?,?,?)""",
                (self.project, intent.shop_id, intent.account, intent.item, self.origin,
                 self.endpoint, intent.fiat, intent.money, ref))
            _require(result.rowcount == 1)
            db.execute("COMMIT")
            return ref, True

    def checkout(self, token: str, intent: Intent) -> Checkout:
        """Trusted account, SKU and price only. Reuse the same intent after any error."""
        _require(type(intent) is Intent and all(_ID.fullmatch(v) for v in
                                               (intent.shop_id, intent.account, intent.item)))
        _require(_price(intent.fiat, intent.money)[0] == intent.money)
        client = ManualFiatClient(self.origin, token, timeout=5)
        _require(_matches_expected_project(self.origin, token, self.project))
        ref, first = self._claim(intent)
        # No database transaction spans either HTTP request.
        if first:
            order = client.create_order(external_order_id=ref, fiat=intent.fiat, money=intent.money)
            _require(order.created is True)
        else:
            order = client.get_order(ref)
            _require(order.created is None)
        _require((order.external_order_id, order.fiat, order.money) == (ref, intent.fiat, intent.money))
        with closing(_open(self.path)) as db:
            db.execute("BEGIN IMMEDIATE")
            row = self._row(db, intent)
            _require(row is not None and row["ref"] == ref)
            if row["trade"] is None:
                version = self._version(order.fiat, _second(order.created_at_utc))
                _require(not first or version == self.version)
                result = db.execute("""UPDATE shop_orders SET trade=?, version=?, saved=?
                    WHERE project=? AND shop_id=? AND ref=? AND trade IS NULL""",
                    (order.trade_id, version, json.dumps(asdict(order)), self.project, intent.shop_id, ref))
                _require(result.rowcount == 1)
            else:
                _require(row["trade"] == order.trade_id and row["version"] in self.keys
                         and (not first or row["version"] == self.version)
                         and _terms(ManualFiatOrder(**json.loads(row["saved"]))) == _terms(order))
            granted = db.execute("SELECT 1 FROM purchases WHERE project=? AND shop_id=?",
                                 (self.project, intent.shop_id)).fetchone() is not None
            db.execute("COMMIT")
        show = not granted and order.status == "waiting" and _second(order.expired_at_utc) > time.time()
        return Checkout(order.trade_id, order.status, order.payment_url if show else None, granted)

    def pending(self, *, after="", limit=50):
        """Private recovery queue. Pass each result back to checkout for GET-only recovery."""
        _require(type(limit) is int and 1 <= limit <= 100)
        with closing(_open(self.path)) as db:
            return [Intent(*row) for row in db.execute("""SELECT shop_id, account, item, fiat, money
                FROM shop_orders WHERE project=? AND origin=? AND endpoint=? AND trade IS NULL
                AND shop_id>? ORDER BY shop_id LIMIT ?""",
                (self.project, self.origin, self.endpoint, after, limit))]

    def has_access(self, account: str, item: str) -> bool:
        """Use the authenticated local account, never an account supplied by a buyer."""
        with closing(_open(self.path)) as db:
            return db.execute("""SELECT 1 FROM purchases WHERE project=? AND origin=?
                AND endpoint=? AND account=? AND item=? LIMIT 1""",
                (self.project, self.origin, self.endpoint, account, item)).fetchone() is not None

    def _receive(self, raw):
        # Unauthenticated trade is only a project-scoped lookup hint. accept()
        # checks the original bytes against the saved order and selected key.
        encoded = json.loads(raw)["payload"]
        _require(isinstance(encoded, str))
        payload = base64.b64decode(encoded + "=" * (-len(encoded) % 4), altchars=b"-_", validate=True)
        trade = json.loads(payload)["trade_id"]
        _require(re.fullmatch(r"[A-Za-z0-9]{18}", trade))
        with closing(_open(self.path)) as db:
            row = db.execute("""SELECT * FROM shop_orders WHERE project=? AND origin=?
                AND endpoint=? AND trade=?""", (self.project, self.origin, self.endpoint, trade)).fetchone()
            _require(row is not None)
            order = ManualFiatOrder(**json.loads(row["saved"]))
            _require((order.trade_id, order.external_order_id, order.fiat, order.money)
                     == (trade, row["ref"], row["fiat"], row["money"]))
            accept(db, raw, project=self.project, key_version=row["version"],
                   key=self.keys[row["version"]], saved=order)

    def __call__(self, env, start_response):
        """WSGI callback. Use a bounded HTTPS server that rejects ambiguous request framing."""
        status = "400 Bad Request"
        try:
            route = "https://" + env["HTTP_HOST"] + env.get("SCRIPT_NAME", "") + env["PATH_INFO"]
            _require(env["wsgi.url_scheme"] == "https" and route == self.endpoint
                     and env["REQUEST_METHOD"] == "POST" and not env.get("QUERY_STRING")
                     and not env.get("HTTP_CONTENT_ENCODING") and not env.get("HTTP_TRANSFER_ENCODING")
                     and env["CONTENT_TYPE"] == "application/json")
            size = env["CONTENT_LENGTH"]
            _require(re.fullmatch("[1-9][0-9]{0,4}", size) and int(size) <= 16384)
            raw = env["wsgi.input"].read(int(size))
            _require(type(raw) is bytes and len(raw) == int(size))
            status = "503 Service Unavailable"
            self._receive(raw)
            status = "200 OK"
        except (ValueError, TypeError, KeyError, RecursionError, OSError, sqlite3.Error):
            pass
        start_response(status, [("Content-Length", "0")])
        return [b""]
