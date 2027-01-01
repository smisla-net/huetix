"""Actual local HTTPS, durable simulated server COMMIT, separate merchant processes."""

from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import sqlite3
import ssl
import subprocess
import sys
import tempfile
from threading import Thread
import unittest

from recovery import CreateJournal, JournalConflict

TOKEN_A = "hxp1_" + "A" * 43   # Public synthetic fixture, never a real credential.
TOKEN_B = "hxp1_" + "Q" * 42 + "A"
TRADE = "TESTORDER000000001"
LOCAL = "cart-20261210-1"
EXTERNAL = "merchant-order-20261210-1"
API = "/api/merchant/v2/order"


class Remote(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        self.server.attempts.append(("GET", self.path))
        self.send_error(HTTPStatus.METHOD_NOT_ALLOWED)

    def do_POST(self):
        raw = self.rfile.read(int(self.headers["Content-Length"]))
        self.server.attempts.append(("POST", self.path, raw))
        if self.path != API or self.headers.get("Authorization") != "Bearer " + TOKEN_A:
            self.send_error(HTTPStatus.FORBIDDEN)
            return
        intent = json.loads(raw)
        with sqlite3.connect(self.server.ledger) as db:
            prior = db.execute("SELECT body FROM invoices WHERE external_id=?",
                               (intent["external_order_id"],)).fetchone()
            if prior is None:
                db.execute("INSERT INTO invoices VALUES(?,?,?)",
                           (intent["external_order_id"], raw, TRADE))
        if prior is None:
            # SQLite COMMIT returned normally, but the shopper's server sees
            # no HTTP status/headers/body at all.
            self.close_connection = True
            return
        if prior != (raw,):
            self.send_error(HTTPStatus.CONFLICT)
            return
        row = {
            "schema": "huetix-bsc-usdt-checkout-v3", **intent,
            "trade_id": TRADE, "minor": "1500", "scale": 0, "status": "waiting",
            "chain_id": 56, "asset_decimals": 18, "asset": "USDT",
            "token_contract": "0x55d398326f99059ff775485246999027b3197955",
            "rate": "150", "rate_unit": "JPY/USDT", "actual_amount": "10.00",
            "actual_amount_raw": "10000000000000000000", "recipient": "0x" + "a" * 40,
            "payment_url": self.server.origin + "/pay/checkout/" + TRADE,
            "created_at_utc": "2026-12-10T12:00:00Z", "expired_at_utc": "2026-12-10T12:20:00Z",
            "callback_profile": "huetix-paid-v3",
        }
        body = json.dumps({"code": 200, "data": row}).encode("utf-8")
        self.send_response(HTTPStatus.OK)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


CHILD = """
import os
from pathlib import Path
import sys
from recovery import CreateJournal
from huetix_sdk import HuetixTransportError

action, filename, origin, local_id, external_id = sys.argv[1:]
j = CreateJournal(Path(filename), checkout_origin=origin, project="synth-A",
                  token=os.environ["TEST_SDK_TOKEN"], timeout=3)
try:
    if action == "first":
        try:
            j.start(local_id=local_id, external_id=external_id, fiat="JPY", money="1500")
        except HuetixTransportError as err:
            assert err.outcome_unknown
            print("POST_OUTCOME_UNKNOWN")
        else:
            raise AssertionError("first response was not lost")
    else:
        result = j.recover_same(local_id)
        assert result.payment_url == origin + "/pay/checkout/" + result.trade_id
        assert result.status_when_saved == "waiting"
        print(result.trade_id)
finally:
    j.close()
"""


class RecoveryTest(unittest.TestCase):
    def test_lost_commit_restart_same_reference_one_remote_invoice(self):
        with tempfile.TemporaryDirectory(prefix="huetix-create-recovery-") as tmp:
            root = Path(tmp)
            path = root / "merchant.sqlite"
            cert, key = root / "cert.pem", root / "key.pem"
            subprocess.run(
                ["openssl", "req", "-new", "-newkey", "rsa:2048", "-x509", "-sha256",
                 "-nodes", "-days", "1", "-keyout", key, "-out", cert, "-subj", "/CN=127.0.0.1",
                 "-addext", "subjectAltName=IP:127.0.0.1"],
                check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=10,
            )
            with HTTPServer(("127.0.0.1", 0), Remote) as server:
                server.ledger = root / "receiver.sqlite"
                server.attempts = []
                server.origin = "https://127.0.0.1:" + str(server.server_port)
                with sqlite3.connect(server.ledger) as db:
                    db.execute("CREATE TABLE invoices(external_id TEXT PRIMARY KEY, body BLOB, trade TEXT)")
                tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
                tls.load_cert_chain(cert, key)
                server.socket = tls.wrap_socket(server.socket, server_side=True)
                thread = Thread(target=server.serve_forever, daemon=True)
                thread.start()

                def attempt(action):
                    env = {**os.environ, "TEST_SDK_TOKEN": TOKEN_A, "SSL_CERT_FILE": str(cert)}
                    found = subprocess.run(
                        [sys.executable, "-B", "-c", CHILD, action, str(path), server.origin, LOCAL, EXTERNAL],
                        cwd=Path(__file__).parent, env=env, text=True, capture_output=True, timeout=10,
                    )
                    self.assertEqual(found.returncode, 0, found.stderr)
                    return found.stdout.strip()

                try:
                    self.assertEqual(attempt("first"), "POST_OUTCOME_UNKNOWN")
                    with sqlite3.connect(path) as db:
                        self.assertEqual(db.execute("SELECT external_id,fiat,money,trade_id FROM orders").fetchall(),
                                         [(EXTERNAL, "JPY", "1500", None)])
                    self.assertEqual(path.stat().st_mode & 0o777, 0o600)
                    self.assertNotIn(TOKEN_A.encode("ascii"), path.read_bytes())
                    self.assertEqual(len(server.attempts), 1, "first process must not retry")
                    with sqlite3.connect(server.ledger) as db:
                        row = db.execute("SELECT external_id,body,trade FROM invoices").fetchall()
                    self.assertEqual(len(row), 1)
                    self.assertEqual((row[0][0], row[0][2]), (EXTERNAL, TRADE))
                    self.assertEqual(row[0][1], server.attempts[0][2])
                    self.assertEqual(json.loads(row[0][1]), {
                        "external_order_id": EXTERNAL, "trade_type": "usdt.bep20", "fiat": "JPY", "money": "1500",
                    })

                    # Same displayed project + a different token must not
                    # send a request, even before one replay has succeeded.
                    for origin, project, token in (
                        (server.origin, "synth-A", TOKEN_B),
                        (server.origin, "synth-B", TOKEN_A),
                        (server.origin + "/", "synth-A", TOKEN_A),
                    ):
                        with self.assertRaises(JournalConflict):
                            CreateJournal(path, checkout_origin=origin, project=project, token=token)
                    j = CreateJournal(path, checkout_origin=server.origin, project="synth-A", token=TOKEN_A)
                    try:
                        for local_id, external_id in ((LOCAL, "replacement"), ("another-cart", EXTERNAL)):
                            with self.assertRaises(JournalConflict):
                                j.start(local_id=local_id, external_id=external_id, fiat="JPY", money="1600")
                        with self.assertRaises(JournalConflict):
                            j.recover_same("missing-local-order")
                    finally:
                        j.close()
                    self.assertEqual(len(server.attempts), 1, "no request after refused local actions")

                    self.assertEqual(attempt("recover"), TRADE)
                    self.assertEqual(attempt("recover"), TRADE)
                    self.assertEqual(server.attempts, [("POST", API, row[0][1])] * 2)
                    with sqlite3.connect(server.ledger) as db:
                        self.assertEqual(db.execute("SELECT external_id,body,trade FROM invoices").fetchall(), row)
                finally:
                    server.shutdown()
                    thread.join(timeout=5)

    def test_refuses_public_file_before_network(self):
        with tempfile.TemporaryDirectory(prefix="huetix-create-permissions-") as tmp:
            path = Path(tmp) / "journal.sqlite"
            path.touch(mode=0o644)
            path.chmod(0o644)
            with self.assertRaises(JournalConflict):
                CreateJournal(path, checkout_origin="https://example.test", project="synth-A", token=TOKEN_A)
            self.assertEqual(path.stat().st_size, 0)
