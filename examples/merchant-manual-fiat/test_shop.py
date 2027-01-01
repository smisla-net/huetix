"""Offline website delivery tests. The real HTTPS witness is in tests/gateway/installed-sdk."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import closing
from dataclasses import replace
import http.client
import json
from io import BytesIO
from pathlib import Path
import sqlite3
import sys
import tempfile
from threading import Barrier
import unittest
from unittest.mock import Mock, patch

# In a source checkout the shared connection check lives with v1.
if not Path(__file__).with_name("check_connection.py").exists():
    sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "merchant-v1"))

from huetix_sdk import HuetixTransportError
from shop import Intent, Rule, Shop, initialize, _second
from test_example import ORIGIN, OTHER, PROJECT, SECRET, TOKEN, TRADE, order, response, signed
from huetix_sdk.manual_fiat import ManualFiatOrder


ENDPOINT = "https://shop.example.test/v3"
SECOND = _second(order()["created_at_utc"])
RULE = Rule(PROJECT, ORIGIN, "JPY", ENDPOINT, "3", SECOND * 1000, SECOND * 1000 + 1000)
SALE = Intent("sale_1", "reader_a", "book", "JPY", "201")


def fixture(path, **changes):
    settings = dict(project=PROJECT, origin=ORIGIN, endpoint=ENDPOINT, version="3",
                    keys={"3": SECRET, "4": b"synthetic-next-key"}, rules=(RULE,))
    settings.update(changes)
    return Shop(path, **settings)


def post(shop, body, **changes):
    env = {"wsgi.url_scheme": "https", "HTTP_HOST": "shop.example.test", "PATH_INFO": "/v3",
           "REQUEST_METHOD": "POST", "wsgi.input": BytesIO(body), "CONTENT_TYPE": "application/json",
           "CONTENT_LENGTH": str(len(body))}
    statuses = []
    shop({**env, **changes}, lambda status, headers: statuses.append(int(status.split()[0])))
    code, = statuses
    return code


def saved(path):
    with closing(sqlite3.connect(path)) as db:
        raw, = db.execute("SELECT saved FROM shop_orders WHERE shop_id=?", (SALE.shop_id,)).fetchone()
        return ManualFiatOrder(**json.loads(raw))


def payment(status="waiting", code=201, **changes):
    return response(dict(order(), status=status, external_order_id="shop-" + "a" * 40, **changes), code)


class Website(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.path = Path(directory.name) / "orders.sqlite"
        initialize(self.path)
        self.shop = fixture(self.path)
        self.conn = Mock()
        for target, value in (("shop._matches_expected_project", True), ("shop.time.time", SECOND),
                              ("shop.secrets.token_hex", "a" * 40), ("http.client.HTTPSConnection", self.conn)):
            p = patch(target, return_value=value)
            self.addCleanup(p.stop)
            p.start()

    def open_sale(self):
        self.conn.getresponse.return_value = payment()
        result = self.shop.checkout(TOKEN, SALE)
        self.assertEqual(result.payment_url, ORIGIN + "/pay/checkout/" + TRADE)
        self.assertFalse(result.granted)
        return signed(saved(self.path))

    def test_recover_get_only_and_reopen(self):
        self.conn.getresponse.side_effect = [http.client.RemoteDisconnected(), payment("paid", 200),
                                             payment("paid", 200)]
        with self.assertRaises(HuetixTransportError):
            self.shop.checkout(TOKEN, SALE)
        self.assertEqual(self.shop.pending(), [SALE])
        self.assertEqual(self.shop.pending(after=SALE.shop_id), [])
        rotated = fixture(self.path, version="4")
        result = rotated.checkout(TOKEN, rotated.pending()[0])
        self.assertFalse(result.granted)
        self.assertIsNone(result.payment_url)
        self.assertEqual(rotated.pending(), [])
        raw = signed(saved(self.path))
        self.assertEqual(post(rotated, raw), 200)
        restarted = fixture(self.path, version="4", rules=())
        self.assertEqual(post(restarted, raw), 200)
        self.assertTrue(restarted.checkout(TOKEN, SALE).granted)
        self.assertEqual([c.args[0] for c in self.conn.request.call_args_list], ["POST", "GET", "GET"])

    def test_concurrent_callbacks_and_scope(self):
        raw = self.open_sale()
        barrier = Barrier(2)
        def deliver(_):
            handler = fixture(self.path)
            barrier.wait(timeout=5)
            return post(handler, raw)
        with ThreadPoolExecutor(max_workers=2) as pool:
            self.assertEqual(list(pool.map(deliver, range(2))), [200, 200])
        self.assertTrue(self.shop.has_access("reader_a", "book"))
        self.assertFalse(self.shop.has_access("reader_b", "book"))
        self.assertFalse(self.shop.has_access("reader_a", "album"))
        self.assertFalse(fixture(self.path, project=OTHER).has_access("reader_a", "book"))
        with closing(sqlite3.connect(self.path)) as db:
            self.assertEqual(db.execute("SELECT count(*) FROM purchases").fetchone(), (1,))
        self.assertEqual(post(self.shop, raw + b" "), 503)

    def test_bad_request_no_grant(self):
        raw = self.open_sale()
        for changes in ({"wsgi.url_scheme": "http"}, {"HTTP_HOST": "wrong.example.test"},
                        {"PATH_INFO": "/other"}, {"CONTENT_LENGTH": "16385"},
                        {"CONTENT_LENGTH": str(len(raw)+1)}, {"HTTP_TRANSFER_ENCODING": "chunked"},
                        {"REQUEST_METHOD": "GET"}, {"CONTENT_TYPE": "text/plain"}, {"QUERY_STRING": "x"}):
            self.assertEqual(post(self.shop, raw, **changes), 400)
        for body in (b"[]", b"{}", b'{"payload":123}', b"not json",
                     signed(saved(self.path), project=OTHER),
                     signed(saved(self.path), alter={"original_minor": "202"})):
            self.assertEqual(post(self.shop, body), 503)
        self.assertEqual(post(fixture(self.path, project=OTHER), raw), 503)
        self.assertEqual(post(fixture(self.path, version="4", keys={"4": SECRET}), raw), 503)
        self.assertFalse(self.shop.has_access("reader_a", "book"))

    def test_suppressed_write_cannot_ack(self):
        raw = self.open_sale()
        with closing(sqlite3.connect(self.path)) as db:
            db.execute("""CREATE TRIGGER skip BEFORE INSERT ON merchant_manual_paid_v3
                          BEGIN SELECT RAISE(IGNORE); END""")
            self.assertEqual(post(self.shop, raw), 503)
            self.assertFalse(self.shop.has_access("reader_a", "book"))
            db.execute("DROP TRIGGER skip")
        self.assertEqual(post(self.shop, raw), 200)

    def test_project_and_rules_before_post(self):
        with patch("shop._matches_expected_project", return_value=False), self.assertRaises(ValueError):
            self.shop.checkout(TOKEN, SALE)
        for rules in ((), (replace(RULE, endpoint=ENDPOINT+"x"),), (replace(RULE, project=OTHER),),
                      (replace(RULE, start_ms=RULE.start_ms + 1),),
                      (RULE, replace(RULE, version="4", start_ms=RULE.end_ms - 1))):
            with self.assertRaises(ValueError):
                fixture(self.path, rules=rules).checkout(TOKEN, SALE)
        self.conn.request.assert_not_called()
        self.assertEqual(self.shop.pending(), [])

    def test_changed_intent_or_saved_terms(self):
        self.open_sale()
        for different in (dict(account="reader_b"), dict(item="album"), dict(money="202"),
                          dict(fiat="USD", money="2.01"), dict(money="201.00")):
            with self.assertRaises(ValueError):
                self.shop.checkout(TOKEN, replace(SALE, **different))
        self.conn.request.assert_called_once()
        self.conn.getresponse.return_value = payment("waiting", 200, rate="201")
        with self.assertRaises(ValueError):
            self.shop.checkout(TOKEN, SALE)
        with self.assertRaises(FileExistsError):
            initialize(self.path)
        with self.assertRaises(sqlite3.OperationalError):
            fixture(self.path.with_name("missing.sqlite")).checkout(TOKEN, SALE)
        self.assertEqual([c.args[0] for c in self.conn.request.call_args_list], ["POST", "GET"])
