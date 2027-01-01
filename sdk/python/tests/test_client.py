import base64
import http.client
import http.server
import io
import json
import os
import shutil
import socket
import ssl
import subprocess
import tempfile
import threading
import unittest
from pathlib import Path
from unittest.mock import Mock, patch
from urllib.parse import parse_qs, urlsplit

from huetix_sdk import HuetixAPIError, HuetixClient, HuetixProtocolError, HuetixTransportError


def _token(unit):
    return "hxp1_" + base64.urlsafe_b64encode(unit * 32).decode().rstrip("=")


TOKEN_A = _token(b"a")
TOKEN_B = _token(b"b")
READ_ONLY = _token(b"r")
CREATE_ONLY = _token(b"c")
HOST = "checkout.huetix.test"
PROJECT_A = "prj_" + "a" * 32
TON_ADDRESS = "UQAREREREREREREREREREREREREREREREREREREREREREbvW"
TON_MEMO = "48391726"
TON_URI = f"ton://transfer/{TON_ADDRESS}?amount=12310000001&text={TON_MEMO}"


class Fixture(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def reply(self, status, *, data=None, error=None, request_id=None):
        result = {"code": status, "msg": "success" if data is not None else "request rejected"}
        if data is not None:
            result["data"] = data
        if error is not None:
            result["error"] = {"code": error, "params": {"redaction_probe": TOKEN_A}}
        wire = json.dumps(result).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=UTF-8")
        self.send_header("Content-Length", str(len(wire)))
        self.send_header("Set-Cookie", "do-not-repeat=fixture")
        if request_id is not None:
            self.send_header("X-Request-ID", request_id)
        self.end_headers()
        self.wfile.write(wire)

    def serve(self, method):
        state = self.server
        state.hosts.append(self.headers.get("Host"))
        state.seen.append((method, self.path, self.headers.get("Authorization"),
                           self.headers.get("Cookie"), self.headers.get("X-Project-ID")))
        path = urlsplit(self.path)
        if path.path == "/api/merchant/v1/connection":
            matched = (method == "GET" and not path.query and self.headers.get("Content-Length") is None
                       and self.headers.get("X-Huetix-Expected-Project") == PROJECT_A
                       and self.headers.get("Authorization") in {f"Bearer {TOKEN_A}", f"Bearer {READ_ONLY}"})
            self.send_response(200 if matched else 404)
            self.send_header("Cache-Control", getattr(state, "connection_cache", "no-store"))
            self.send_header("Content-Type", "application/json")
            self.send_header("X-Request-ID", "0203" * 8)
            self.end_headers()
            if matched:
                self.wfile.write(b'{"same_project":true}')
            return
        if path.path != "/api/merchant/v1/order":
            return self.reply(404, error="order_not_found")
        raw_token = self.headers.get("Authorization")
        project = {f"Bearer {TOKEN_A}": "A", f"Bearer {TOKEN_B}": "B",
                   f"Bearer {READ_ONLY}": "A", f"Bearer {CREATE_ONLY}": "A"}.get(raw_token)
        if not project or raw_token == f"Bearer {READ_ONLY if method == 'POST' else CREATE_ONLY}":
            return self.reply(401, error="credential_authentication_failed")
        if method == "POST":
            intent = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            state.intents.append(intent)
            reference = intent["external_order_id"]
        else:
            intent = None
            params = parse_qs(path.query, strict_parsing=True)
            assert list(params) == ["external_order_id"] and len(params["external_order_id"]) == 1
            reference = params["external_order_id"][0]
        key = project, reference
        if reference == "redirect":
            self.send_response(307)
            self.send_header("Location", "https://never-forward.huetix.test/forbidden")
            self.end_headers()
            return
        broken = {
            "duplicate": b'{"code":201,"code":201,"data":{}}',
            "malformed": b"{not-json:",
            "oversize": b" " * 65537,
        }
        if reference in broken:
            self.send_response(201)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(broken[reference])
            return
        if reference == "request-id":
            return self.reply(503, error="order_read_unavailable", request_id="0203" * 8)
        if reference == "readiness":
            return self.reply(503, error="payment_not_ready")
        if reference == "unknown503":
            return self.reply(503, error="order_create_unavailable")
        if reference == "secret-error":
            return self.reply(400, error=TOKEN_A)
        if method == "GET":
            if key not in state.orders:
                return self.reply(404, error="order_not_found")
            return self.reply(200, data=state.orders[key][1])
        if key in state.orders:
            previous, saved = state.orders[key]
            if previous != intent:
                return self.reply(409, error="intent_conflict")
            return self.reply(200, data={**saved, "received_amount": None})
        trade = project * 18
        method_id = intent["trade_type"]
        if method_id == "ethereum.erc20":
            method_id = "ethereum.eth"
        # Captured from the stock merchantOrder envelope, with synthetic identifiers.
        order = {
            "external_order_id": reference, "trade_id": trade, "trade_type": method_id,
            "mode": "fixed", "chain_id": 56, "token_contract": "0x" + "33" * 20,
            "fiat": "USD", "crypto": "USDT", "money": "12.30", "rate": "1", "rate_unit": "USD/USDT",
            "address": "0x" + "11" * 20, "amount": "12.310000000000000001",
            "expired_at": 1_800_100_000, "status": 1, "reselect": False,
            "payment_url": state.origin + "/pay/checkout/" + trade,
        }
        if reference == "snapshot-scale":
            order["money"] = "12.3000"
        if reference == "wrong-price":
            order["money"] = "6.66"
        if reference == "foreign-link":
            order["payment_url"] = "https://not-checkout.huetix.test/pay/checkout/" + trade
        if reference == "numeric-money":
            order["amount"] = 12.31
        if method_id == "ton.gram":
            order.update(
                chain_id=None, token_contract=None, decimals=9, network="ton-mainnet",
                memo=TON_MEMO, memo_required=True,
                address=TON_ADDRESS, address_raw="0:" + "11"*32, crypto="GRAM", rate_unit="USD/GRAM",
                network_global_id=-239, amount_policy="ton-invoice-exact-v1", matching_policy="ton-invoice-memo-v1",
                payment_contract=intent["payment_contract"], amount="12.310000001",
                amount_raw="12310000001", payment_uri=TON_URI,
            )
        if reference == "ton-conflicting-raw":
            order["amount_raw"] = "12310000002"
        if reference == "truncated":
            wire = json.dumps({"code": 201, "msg": "success", "data": order}).encode()
            self.send_response(201)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(wire) + 10))
            self.end_headers()
            self.wfile.write(wire)
            return
        state.orders[key] = intent, order
        if reference == "gateway-after-save":
            # A gateway can supply an unrecognized 4xx after the order was saved.
            wire = ("<html>private-detail:" + TOKEN_A + "</html>").encode()
            self.send_response(403)
            self.send_header("Content-Type", "text/html")
            self.send_header("Content-Length", str(len(wire)))
            self.send_header("Set-Cookie", "do-not-repeat=fixture")
            self.send_header("X-Request-ID", "0203" * 8)
            self.end_headers()
            self.wfile.write(wire)
            return
        if reference == "lost-ack":
            self.close_connection = True
            return
        return self.reply(201, data={**order, "received_amount": None})

    def do_POST(self):
        self.serve("POST")

    def do_GET(self):
        self.serve("GET")


class ClientInputTest(unittest.TestCase):
    def test_origin_credential_and_price_validation(self):
        for origin in ("http://" + HOST, f"https://{HOST}/api", f"https://{HOST}/?",
                       f"https://{HOST}#", f"https://user:pass@{HOST}", f"https://{HOST}:",
                       f"https://{HOST}:65536", "https://no-domain", f"https://\n{HOST}"):
            with self.subTest(origin=origin), self.assertRaises(ValueError):
                HuetixClient(origin, TOKEN_A)
        for token in (TOKEN_A + "\n", TOKEN_A[:-1] + "R", "Bearer " + TOKEN_A):
            with self.assertRaisesRegex(ValueError, "^invalid project bearer format$"):
                HuetixClient("https://" + HOST, token)
        client = HuetixClient("https://" + HOST, TOKEN_A)
        self.assertNotIn(TOKEN_A, repr(client))
        for amount in (12.3, "0.00", "12.345", "1e1", "+1.00", " 2", "\u0661.00"):
            with self.subTest(amount=amount), self.assertRaises(ValueError):
                client.create_order(external_order_id="mine", money=amount)
        for reference in ("", " tail", "\0hidden", "x" * 129, "я" * 65, "\ud800"):
            with self.assertRaises(ValueError):
                client.get_order(reference)

    def test_network_exception_does_not_expose_credentials(self):
        client = HuetixClient("https://" + HOST, TOKEN_A)
        with patch("http.client.HTTPSConnection.request", side_effect=OSError(TOKEN_A)):
            with self.assertRaises(HuetixTransportError) as saved:
                client.create_order(external_order_id="unknown", money="12.30")
        failure = saved.exception
        self.assertTrue(failure.outcome_unknown)
        self.assertNotIn(TOKEN_A, repr(failure))
        self.assertIsNone(failure.__context__)
        self.assertIsNone(failure.request_id)


class RequestIDTest(unittest.TestCase):
    request_id = "0123456789abcdef" * 2

    def connection(self, status, fields=(), payload=None, *, chunked=False):
        if payload is None:
            payload = json.dumps({"code": status, "error": {"code": "order_read_unavailable"}}).encode()
        framing = b"Transfer-Encoding: chunked" if chunked else f"Content-Length: {len(payload)}".encode()
        lines = [f"HTTP/1.1 {status} Fixture".encode(), b"Content-Type: application/json",
                 framing, *fields, b"", payload]
        sock = Mock()
        sock.makefile.return_value = io.BytesIO(b"\r\n".join(lines))
        response = http.client.HTTPResponse(sock)
        response.begin()
        conn = Mock()
        conn.getresponse.return_value = response
        return conn

    def test_connection_exact_proof_uses_one_bounded_request(self):
        client = HuetixClient("https://" + HOST + ":443", TOKEN_A)
        proof = b'{"same_project":true}'
        cache = (b"Cache-Control: no-store",)
        cases = [
            (200, cache, proof, None),
            (404, (), b"", "project_not_confirmed"),
            (503, (), b"", "connection_check_unavailable"),
            (302, (b"Location: https://other.example.org/",), b"", "unexpected_http_status"),
            (200, cache, b'{"same_project":false}', "invalid_connection_response"),
            (200, cache, b'{"same_project":true,"same_project":false}', "invalid_connection_response"),
            (200, cache, proof + b" ", "invalid_connection_response"),
            (200, cache + (b"Content-Length: 99",), proof, "invalid_connection_response"),
            (200, cache + (b"Content-Type: application/json",), proof, "invalid_connection_response"),
            (200, cache + (b"Transfer-Encoding: chunked",), b"15\r\n" + proof + b"\r\n0\r\n\r\n",
             "invalid_connection_response"),
        ]
        for status, extra, payload, code in cases:
            with self.subTest(status=status, extra=extra, payload=payload):
                conn = self.connection(status, extra, payload)
                with patch("http.client.HTTPSConnection", return_value=conn) as dial:
                    if code is None:
                        client.confirm_project(PROJECT_A)
                    else:
                        with self.assertRaises((HuetixAPIError, HuetixProtocolError)) as error:
                            client.confirm_project(PROJECT_A)
                        self.assertEqual(error.exception.code, code)
                    dial.assert_called_once()
                conn.request.assert_called_once_with(
                    "GET", "/api/merchant/v1/connection", body=None,
                    headers={"Host": HOST + ":443", "Authorization": "Bearer " + TOKEN_A,
                             "Accept": "application/json", "X-Huetix-Expected-Project": PROJECT_A},
                )
                conn.close.assert_called_once()

    def test_valid_api_response_id_is_separate_and_never_sent_upstream(self):
        client = HuetixClient("https://" + HOST, TOKEN_A)
        conn = self.connection(503, (b"x-ReQuEsT-iD: " + self.request_id.encode(),))
        with patch("http.client.HTTPSConnection", return_value=conn) as dial:
            with self.assertRaises(HuetixAPIError) as failure:
                client.get_order("lookup")
        error = failure.exception
        self.assertEqual((error.code, error.http_status, error.request_id),
                         ("order_read_unavailable", 503, self.request_id))
        self.assertFalse(error.outcome_unknown)
        self.assertEqual(str(error), "order_read_unavailable (HTTP 503)")
        self.assertNotIn(self.request_id, repr(error))
        self.assertNotIn(TOKEN_A, str(error))
        dial.assert_called_once()
        conn.request.assert_called_once()
        self.assertNotIn("x-request-id", {key.lower() for key in conn.request.call_args.kwargs["headers"]})
        conn.close.assert_called_once()

    def test_missing_ambiguous_or_noncanonical_response_id_is_not_exposed(self):
        client = HuetixClient("https://" + HOST, TOKEN_A)
        raw = self.request_id.encode()
        canonical = b"X-Request-ID: " + raw
        samples = {
            "absent": (),
            "duplicate_equal_mixed_case": (canonical, b"x-request-id: " + raw),
            "duplicate_different": (canonical, b"X-Request-ID: " + b"0" * 32),
            "coalesced": (canonical + b", " + raw,),
            "too_long": (canonical + b"0",),
            "too_short": (canonical[:-1],),
            "uppercase": (b"X-Request-ID: " + raw.upper(),),
            "trailing_whitespace": (canonical + b" ",),
            "folded": (b"X-Request-ID: " + raw[:16], b"\t" + raw[16:]),
            "invalid_octet": (canonical[:-1] + b"\xff",),
            "secret_probe": (b"X-Request-ID: " + TOKEN_A.encode(),),
            "malformed_header_block": (canonical, b"Not a field"),
        }
        for name, fields in samples.items():
            with self.subTest(name=name):
                conn = self.connection(503, fields)
                with patch("http.client.HTTPSConnection", return_value=conn):
                    with self.assertRaises(HuetixAPIError) as failure:
                        client.get_order("lookup")
                error = failure.exception
                self.assertIsNone(error.request_id)
                self.assertEqual(str(error), "order_read_unavailable (HTTP 503)")
                self.assertNotIn(TOKEN_A, repr(error))
                conn.request.assert_called_once()

    def test_protocol_failure_keeps_id_and_create_outcome_without_retry(self):
        client = HuetixClient("https://" + HOST, TOKEN_A)
        headers = (b"X-Request-ID: " + self.request_id.encode(),)
        for status, code, extra in ((201, "invalid_order_response", ()),
                                    (307, "unexpected_http_status",
                                     (b"Location: https://redirect.huetix.test/not-contacted",))):
            with self.subTest(status=status):
                conn = self.connection(status, headers + extra, b"{not-json")
                with patch("http.client.HTTPSConnection", return_value=conn) as dial:
                    with self.assertRaises(HuetixProtocolError) as failure:
                        client.create_order(external_order_id="reuse-this-intent", money="0.49")
                error = failure.exception
                self.assertEqual((error.code, error.http_status, error.request_id), (code, status, self.request_id))
                self.assertTrue(error.outcome_unknown)
                self.assertNotIn(self.request_id, str(error))
                dial.assert_called_once()
                conn.request.assert_called_once()

    def test_late_transport_failure_preserves_only_a_valid_unique_response_id(self):
        client = HuetixClient("https://" + HOST, TOKEN_A)
        header = b"X-Request-ID: " + self.request_id.encode()
        samples = (
            ("post_timeout", (header,), self.request_id),
            ("missing", (), None),
            ("malformed", (b"X-Request-ID: " + TOKEN_A.encode(),), None),
            ("duplicate", (header, header.lower()), None),
        )
        for name, fields, expected in samples:
            with self.subTest(name=name):
                conn = self.connection(503, fields)
                with patch("http.client.HTTPSConnection", return_value=conn) as dial, \
                     patch.object(conn.getresponse.return_value, "read", side_effect=TimeoutError(TOKEN_A)):
                    with self.assertRaises(HuetixTransportError) as failure:
                        client.create_order(external_order_id="reuse-this-intent", money="0.49")
                error = failure.exception
                self.assertEqual((error.code, error.http_status, error.outcome_unknown, error.request_id),
                                 ("transport_failed", None, True, expected))
                self.assertIsNone(error.__context__)
                self.assertEqual(str(error), "transport_failed")
                self.assertNotIn(TOKEN_A, repr(error))
                self.assertNotIn(self.request_id, repr(error))
                dial.assert_called_once()
                conn.request.assert_called_once()
                conn.close.assert_called_once()
                self.assertTrue(conn.getresponse.return_value.closed)

        # http.client itself raises IncompleteRead on the truncated chunk body.
        conn = self.connection(200, (header,), b"8\r\n{", chunked=True)
        with patch("http.client.HTTPSConnection", return_value=conn) as dial:
            with self.assertRaises(HuetixTransportError) as failure:
                client.get_order("lookup")
        error = failure.exception
        self.assertEqual((error.code, error.http_status, error.outcome_unknown, error.request_id),
                         ("transport_failed", None, False, self.request_id))
        self.assertIsNone(error.__context__)
        self.assertEqual(str(error), "transport_failed")
        self.assertNotIn(self.request_id, repr(error))
        dial.assert_called_once()
        conn.request.assert_called_once()
        conn.close.assert_called_once()
        self.assertTrue(conn.getresponse.return_value.closed)

@unittest.skipUnless(shutil.which("openssl"), "OpenSSL CLI is required for actual loopback HTTPS")
class TLSContractTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        scratch = tempfile.TemporaryDirectory()
        cls.addClassCleanup(scratch.cleanup)
        cert = Path(scratch.name) / "fixture-cert.pem"
        key = Path(scratch.name) / "fixture-key.pem"
        subprocess.run(
            ["openssl", "req", "-new", "-newkey", "rsa:2048", "-x509", "-sha256", "-nodes", "-days", "1",
             "-keyout", str(key), "-out", str(cert), "-subj", f"/CN={HOST}", "-addext", f"subjectAltName=DNS:{HOST}"],
            check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        )
        cls.cert = cert
        cls.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Fixture)
        cls.addClassCleanup(cls.server.server_close)
        cls.port = cls.server.server_address[1]
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(cert, key)
        cls.server.socket = context.wrap_socket(cls.server.socket, server_side=True)
        cls.server.origin = f"https://{HOST}:{cls.port}"
        runner = threading.Thread(target=cls.server.serve_forever, kwargs={"poll_interval": 0.02}, daemon=True)
        runner.start()
        cls.addClassCleanup(runner.join, 2)
        cls.addClassCleanup(cls.server.shutdown)

    def setUp(self):
        self.server.orders = {}
        self.server.seen = []
        self.server.intents = []
        self.server.hosts = []
        self.connections = []
        env = patch.dict(os.environ, {"SSL_CERT_FILE": str(self.cert)})
        env.start()
        self.addCleanup(env.stop)
        connect = socket.create_connection

        def loopback(address, *args, **kwargs):
            host, port = address
            self.connections.append(address)
            if host not in (HOST, "wrong-name.huetix.test") or port not in (self.port, 443):
                raise AssertionError(f"unexpected outbound connection: {address}")
            return connect(("127.0.0.1", self.port), *args, **kwargs)

        safe = patch("socket.create_connection", side_effect=loopback)
        safe.start()
        self.addCleanup(safe.stop)

    def client(self, token=TOKEN_A):
        return HuetixClient(self.server.origin, token, timeout=2.0)

    def create(self, client, reference, **kwargs):
        return client.create_order(external_order_id=reference, money="12.30", **kwargs)

    def test_create_read_replay_exact_contract_and_project_scope(self):
        client = self.client()
        reference = "магазин/+a&b=2"
        issued = self.create(client, reference)
        self.assertTrue(issued.created)
        self.assertEqual(issued.amount, "12.310000000000000001")
        self.assertEqual(issued.money, "12.30")
        self.assertEqual(issued.rate, "1")
        self.assertEqual(issued.chain_id, 56)
        self.assertEqual(self.server.intents, [{"external_order_id": reference, "money": "12.30",
                                                "trade_type": "usdt.bep20", "fiat": "USD"}])
        read = client.get_order(reference)
        self.assertIsNone(read.created)
        self.assertEqual(read.payment_url, issued.payment_url)
        self.assertIn("%2F%2Ba%26b%3D2", self.server.seen[-1][1])
        self.assertTrue(all(cookie is None and project is None for _, _, _, cookie, project in self.server.seen))
        with self.assertRaises(HuetixAPIError) as foreign:
            self.client(TOKEN_B).get_order(reference)
        self.assertEqual((foreign.exception.http_status, foreign.exception.code), (404, "order_not_found"))
        second_project = self.create(self.client(TOKEN_B), reference)
        self.assertNotEqual(second_project.trade_id, issued.trade_id)
        replay = self.create(client, reference)
        self.assertFalse(replay.created)
        self.assertEqual(replay.payment_url, issued.payment_url)
        self.assertEqual(replay.expired_at, issued.expired_at)
        with self.assertRaises(HuetixAPIError) as conflict:
            client.create_order(external_order_id=reference, money="9.99")
        self.assertEqual((conflict.exception.http_status, conflict.exception.code), (409, "intent_conflict"))
        self.assertFalse(conflict.exception.outcome_unknown)

    def test_read_and_create_permissions_are_separate(self):
        client = self.client()
        self.create(client, "scoped")
        self.assertEqual(self.client(READ_ONLY).get_order("scoped").external_order_id, "scoped")
        for action in (lambda: self.create(self.client(READ_ONLY), "no-write"),
                       lambda: self.client(CREATE_ONLY).get_order("scoped")):
            with self.assertRaises(HuetixAPIError) as blocked:
                action()
            self.assertEqual((blocked.exception.http_status, blocked.exception.code),
                             (401, "credential_authentication_failed"))

    def test_ambiguous_create_does_not_retry_and_explicit_replay_is_one(self):
        client = self.client()
        with self.assertRaises(HuetixTransportError) as lost:
            self.create(client, "lost-ack")
        self.assertTrue(lost.exception.outcome_unknown)
        self.assertEqual(len(self.server.seen), 1)
        replay = self.create(client, "lost-ack")
        self.assertFalse(replay.created)
        self.assertEqual(replay.trade_id, client.get_order("lost-ack").trade_id)
        self.assertEqual(self.server.intents[0], self.server.intents[1])
        self.assertEqual(len(self.server.orders), 1)

    def test_https_verifies_chain_and_host_and_never_follows_redirect(self):
        client = self.client()
        with self.assertRaises(HuetixProtocolError) as redirected:
            self.create(client, "redirect")
        self.assertEqual(redirected.exception.http_status, 307)
        self.assertTrue(redirected.exception.outcome_unknown)
        self.assertEqual(self.connections, [(HOST, self.port)])
        self.assertEqual(len(self.server.seen), 1)
        wrong = HuetixClient(f"https://wrong-name.huetix.test:{self.port}", TOKEN_A, timeout=2)
        with self.assertRaises(HuetixTransportError):
            wrong.get_order("test")
        with patch.dict(os.environ, {"SSL_CERT_FILE": "/missing-fixture-trust.pem"}):
            untrusted = self.client()
            with self.assertRaises(HuetixTransportError):
                untrusted.get_order("test")
        self.assertEqual(len(self.server.seen), 1)

    def test_request_id_from_loopback_https_error(self):
        with self.assertRaises(HuetixAPIError) as failure:
            self.client().get_order("request-id")
        self.assertEqual(failure.exception.request_id, "0203" * 8)
        self.assertEqual(failure.exception.code, "order_read_unavailable")
        self.assertEqual(len(self.server.seen), 1)

    def test_unknown_gateway_4xx_preserves_saved_intent_without_retry(self):
        client = self.client()
        ref = "gateway-after-save"
        with self.assertRaises(HuetixAPIError) as raised:
            self.create(client, ref)
        error = raised.exception
        self.assertEqual((error.code, error.http_status, error.outcome_unknown, error.request_id),
                         ("unexpected_http_error", 403, True, "0203" * 8))
        self.assertEqual(str(error), "unexpected_http_error (HTTP 403)")
        self.assertNotIn("private-detail", repr(error))
        self.assertNotIn(TOKEN_A, repr(error))
        self.assertNotIn("do-not-repeat", repr(error))
        self.assertIsNone(error.__cause__)
        self.assertIsNone(error.__context__)
        self.assertEqual(len(self.connections), 1)
        self.assertEqual(len(self.server.orders), 1)
        self.assertEqual([item[0] for item in self.server.seen], ["POST"])

        saved = client.get_order(ref)
        self.assertEqual((saved.external_order_id, saved.trade_id), (ref, "A" * 18))
        retry = self.create(client, ref)
        self.assertFalse(retry.created)
        self.assertEqual(retry.trade_id, saved.trade_id)
        self.assertEqual(self.server.intents, [self.server.intents[0]] * 2)
        self.assertEqual(len(self.server.orders), 1)

        with self.assertRaises(HuetixAPIError) as read_failure:
            client.get_order("secret-error")
        self.assertEqual((read_failure.exception.code, read_failure.exception.http_status,
                          read_failure.exception.outcome_unknown), ("unexpected_http_error", 400, False))
        self.assertEqual([item[0] for item in self.server.seen], ["POST", "GET", "POST", "GET"])
        self.assertTrue(all(cookie is None for _, _, _, cookie, _ in self.server.seen))

    def test_non_success_codes_and_inconsistent_success(self):
        client = self.client()
        for ref, expected, unknown in (
            ("readiness", "payment_not_ready", False),
            ("unknown503", "order_create_unavailable", True),
            ("secret-error", "unexpected_http_error", True),
        ):
            with self.subTest(ref=ref), self.assertRaises(HuetixAPIError) as failure:
                self.create(client, ref)
            self.assertEqual(failure.exception.code, expected)
            self.assertEqual(failure.exception.outcome_unknown, unknown)
            self.assertNotIn(TOKEN_A, repr(failure.exception))
        for ref in ("duplicate", "malformed", "oversize", "wrong-price", "foreign-link", "numeric-money", "truncated"):
            with self.subTest(ref=ref), self.assertRaises(HuetixProtocolError) as invalid:
                self.create(client, ref)
            self.assertTrue(invalid.exception.outcome_unknown)

    def test_preserves_configured_default_port_and_response_snapshot_scale(self):
        origin_with_port = f"https://{HOST}:443"
        with patch.object(self.server, "origin", origin_with_port):
            client = HuetixClient(origin_with_port, TOKEN_A)
            snapshot = self.create(client, "snapshot-scale")
            self.assertEqual(snapshot.money, "12.3000")
            self.assertEqual(self.server.hosts, [f"{HOST}:443"])
            self.assertEqual(self.connections, [(HOST, 443)])
            self.assertTrue(snapshot.payment_url.startswith(origin_with_port + "/"))

    def test_confirm_project_read_only_and_fail_closed(self):
        HuetixClient(self.server.origin, READ_ONLY).confirm_project(PROJECT_A)
        self.assertEqual([(verb, path) for verb, path, *_ in self.server.seen],
                         [("GET", "/api/merchant/v1/connection")])
        with self.assertRaises(HuetixAPIError) as denied:
            self.client().confirm_project("prj_" + "b"*32)
        self.assertEqual(denied.exception.code, "project_not_confirmed")
        self.assertEqual(denied.exception.request_id, "0203"*8)
        self.server.connection_cache = "public"
        try:
            with self.assertRaises(HuetixProtocolError):
                self.client().confirm_project(PROJECT_A)
        finally:
            del self.server.connection_cache
        self.assertEqual(len(self.server.seen), 3)

    def test_preserves_verified_optional_ton_fields(self):
        order = self.create(self.client(), "ton-amount", trade_type="ton.gram", payment_contract="ton-memo-v1")
        self.assertEqual(order.amount_raw, "12310000001")
        self.assertEqual(order.amount, "12.310000001")
        self.assertIsNone(order.chain_id)
        self.assertIsNone(order.token_contract)
        self.assertEqual(order.payment_contract, "ton-memo-v1")
        self.assertTrue(order.memo_required)
        self.assertEqual(order.memo, TON_MEMO)
        self.assertEqual(order.payment_uri, TON_URI)
        with self.assertRaises(HuetixProtocolError) as mismatch:
            self.create(self.client(), "ton-conflicting-raw", trade_type="ton.gram", payment_contract="ton-memo-v1")
        self.assertTrue(mismatch.exception.outcome_unknown)


if __name__ == "__main__":
    unittest.main()
