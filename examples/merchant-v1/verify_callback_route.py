"""Rehearse exact callback routing on loopback with fresh synthetic state only."""

from contextlib import closing
import hashlib
from http.client import HTTPConnection, HTTPException
from http.server import HTTPServer
import json
from pathlib import Path
from runpy import run_path
import sqlite3
import sys
import tempfile
from threading import Thread


DEMO = run_path(str(Path(__file__).resolve().with_name("receiver.py")))
ReceiverHandler = DEMO["FIXTURE"]["ReceiverHandler"]
LOOPBACK = "127.0.0.1"
LANDING = "/"
CALLBACK = "/shop-a/callback"
SOCKET_TIMEOUT = 2.0
EMPTY = (((), ()), ((), ()))


class Unavailable(Exception):
    """No trustworthy local observation."""


class Mismatch(Exception):
    """The observed synthetic HTTP/persistence contract did not match."""


class LoopbackRoutes(ReceiverHandler):
    def setup(self):
        self.request.settimeout(SOCKET_TIMEOUT)
        super().setup()

    def do_POST(self):
        if self.path != LANDING:
            super().do_POST()
            return
        # A benign catch-all can respond OK without calling the merchant receiver.
        self.close_connection = True
        size = self.server.demo_body_size
        if (
            self.headers.get_all("Content-Length") != [str(size)]
            or self.headers.get_all("Transfer-Encoding") is not None
            or len(self.rfile.read(size)) != size
        ):
            self._respond(400)
            return
        self._respond(200)


class DemoAdapter:
    def __init__(self, path):
        self.receiver = DEMO["demo_store"](path, "A")

    def receive(self, project, body):
        if project != "site-a":
            return 404
        return self.receiver.receive(DEMO["SITES"]["A"][0], body)


class SingleRequest(HTTPServer):
    timeout = SOCKET_TIMEOUT

    def __init__(self, path, body_size):
        self.receiver = DemoAdapter(path)
        # The shared HTTP handler annotates its local fixture calls only.
        self.calls = {"site-a": 0, "site-b": 0}
        self.lose_ack_once = False
        self.demo_body_size = body_size
        self.expected_peer = None
        self.failed = False
        super().__init__((LOOPBACK, 0), LoopbackRoutes)

    def verify_request(self, _request, client_address):
        return client_address == self.expected_peer

    def handle_error(self, _request, _client_address):
        self.failed = True


def post_once(path, route, body):
    if route not in (LANDING, CALLBACK) or not 0 < len(body) <= DEMO["MAX_BODY"]:
        raise Unavailable
    statuses = []
    with SingleRequest(path, len(body)) as server:
        with closing(HTTPConnection(LOOPBACK, server.server_port, timeout=SOCKET_TIMEOUT)) as conn:
            conn.connect()
            if conn.sock is None:
                raise Unavailable
            server.expected_peer = conn.sock.getsockname()

            def client():
                try:
                    conn.request("POST", route, body=body, headers={"Content-Type": "application/json"})
                    with closing(conn.getresponse()) as response:
                        statuses.append(response.status)
                except (OSError, HTTPException):
                    return

            request = Thread(target=client, daemon=True)
            request.start()
            try:
                # Process exactly one request from our own connected peer here;
                # no asynchronous database writer survives the readback or cleanup.
                server.handle_request()
            finally:
                request.join(timeout=SOCKET_TIMEOUT)
            if request.is_alive() or server.failed or len(statuses) != 1:
                raise Unavailable
    return statuses[0]


def stored(path):
    state = []
    for site in ("A", "B"):
        uri = (path / f"merchant-{site}.sqlite").as_uri() + "?mode=ro"
        with closing(sqlite3.connect(uri, uri=True, timeout=1)) as db:
            events = db.execute(
                "SELECT project,trade_id,status,body_sha256,actual_units FROM received ORDER BY project,trade_id,status"
            )
            credits = db.execute(
                "SELECT project,trade_id,status,units FROM credits ORDER BY project,trade_id,status"
            )
            state.append((tuple(events), tuple(credits)))
    return tuple(state)


def run_check():
    with tempfile.TemporaryDirectory(prefix="huetix-hook-rehearsal-") as root:
        path = Path(root).resolve() / "fixture"
        DEMO["init_demo"](path)
        if (path / ".fixture").read_text(encoding="ascii") != DEMO["MARKER"]:
            raise Unavailable
        body = (path / "callback-A.json").read_bytes()
        project, trade, _, _ = DEMO["SITES"]["A"]
        digest = hashlib.sha256(body).hexdigest()
        identity = (project, trade, 2)
        event = identity + (digest, "12.31")
        credit = identity + ("12.31",)
        expected = (((event,), (credit,)), ((), ()))
        if stored(path) != EMPTY:
            raise Mismatch
        decoy = post_once(path, LANDING, body)
        if decoy != 200 or stored(path) != EMPTY:
            raise Mismatch
        first = post_once(path, CALLBACK, body)
        if first != 200 or stored(path) != expected:
            raise Mismatch
        # A new receiver and server must read the same committed SQLite state.
        repeat = post_once(path, CALLBACK, body)
        if repeat != 200 or stored(path) != expected:
            raise Mismatch
    return {
        "result": "PASS",
        "scope": "synthetic_loopback_only",
        "wrong_route": {"http_status": decoy, "credits": 0, "result": "not_verified"},
        "callback": {"first_http_status": first, "replay_http_status": repeat, "credits": 1, "other_project_credits": 0},
        "live_delivery": "NOT RUN",
    }


def main(args):
    try:
        if args:
            raise Unavailable
        result = run_check()
        code = 0
    except Mismatch:
        result = {"result": "FAIL", "reason": "synthetic_observation_mismatch", "live_delivery": "NOT RUN"}
        code = 1
    except (Unavailable, OSError, ValueError, sqlite3.Error, KeyboardInterrupt):
        result = {"result": "NOT RUN", "reason": "local_fixture_unavailable", "live_delivery": "NOT RUN"}
        code = 2
    print(json.dumps(result, sort_keys=True))
    return code


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
