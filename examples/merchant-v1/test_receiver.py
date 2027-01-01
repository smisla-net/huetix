"""Exercise the documented CLI in distinct processes; no sockets or funds."""

from contextlib import closing
import json
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import unittest


HERE = Path(__file__).resolve().parent
# Independent from the demo's fixture signer: literals mirrored from the
# real Go Freeze + TestWireProjectKeyAndAmounts compatibility golden.
A_SIGNATURE = b"1ad8b57ded361dd2e04a7d0294a62d08"
A_WIRE = (
    b'{"actual_amount":"12.31","amount":12.3,"block_transaction_id":"0x'
    + b"ab" * 32
    + b'","order_id":"demo-42","signature":"' + A_SIGNATURE
    + b'","status":2,"token":"0x' + b"11" * 20 + b'","trade_id":"t-A"}'
)


class MerchantQuickstart(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.directory = Path(tmp.name) / "virgin"
        self.invoke("init", expect=0)

    def invoke(self, command, *flags, raw=b"", expect):
        p = subprocess.run(
            [sys.executable, "-IB", str(HERE / "receiver.py"), command, str(self.directory), *flags],
            input=raw, capture_output=True, timeout=10, check=False,
        )
        self.assertEqual(p.returncode, expect, p.stderr)
        return p.stdout

    def credits(self, site):
        with closing(sqlite3.connect(self.directory / f"merchant-{site}.sqlite")) as db:
            return db.execute("SELECT trade_id,units FROM credits ORDER BY trade_id").fetchall()

    def test_credit_precedes_ack_and_survives_restart(self):
        no_ack = self.invoke("receive", "--site", "A", "--discard-ack", raw=A_WIRE, expect=75)
        self.assertEqual(no_ack, b"")
        self.assertEqual(self.credits("A"), [("t-A", "12.31")])
        self.assertEqual(self.credits("B"), [])
        ack = json.loads(self.invoke("receive", "--site", "A", raw=A_WIRE, expect=0))
        self.assertEqual(ack, {"http_status_to_return": 200, "demo_credits": 1})
        self.assertEqual(self.credits("A"), [("t-A", "12.31")])

    def test_wrong_project_and_tampered_signature_never_credit(self):
        wrong = json.loads(self.invoke("receive", "--site", "B", raw=A_WIRE, expect=1))
        self.assertEqual(wrong, {"http_status_to_return": 404, "demo_credits": 0})
        damaged = A_WIRE.replace(b'"amount":12.3', b'"amount":12.4')
        bad = json.loads(self.invoke("receive", "--site", "A", raw=damaged, expect=1))
        self.assertEqual(bad, {"http_status_to_return": 403, "demo_credits": 0})
        self.assertEqual(self.credits("A"), [])
        self.assertEqual(self.credits("B"), [])
        b_wire = (self.directory / "callback-B.json").read_bytes()
        ack = json.loads(self.invoke("receive", "--site", "B", raw=b_wire, expect=0))
        self.assertEqual(ack, {"http_status_to_return": 200, "demo_credits": 1})
        self.assertEqual(self.credits("A"), [])
        self.assertEqual(self.credits("B"), [("t-B", "12.31")])


if __name__ == "__main__":
    unittest.main()
