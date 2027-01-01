"""Independent checks for the optional merchant-only route rehearsal."""

from contextlib import redirect_stdout
from io import StringIO
import json
from pathlib import Path
from runpy import run_path
import sqlite3
import subprocess
import sys
import unittest
from unittest.mock import patch


SCRIPT = Path(__file__).resolve().with_name("verify_callback_route.py")


class CallbackRouteRehearsal(unittest.TestCase):
    def test_same_http_status_requires_local_credit_proof(self):
        process = subprocess.run(
            [sys.executable, "-IB", str(SCRIPT)], capture_output=True, timeout=25, check=False,
        )
        self.assertEqual(process.returncode, 0, process.stdout)
        self.assertEqual(process.stderr, b"")
        self.assertEqual(json.loads(process.stdout), {
            "result": "PASS",
            "scope": "synthetic_loopback_only",
            "wrong_route": {"http_status": 200, "credits": 0, "result": "not_verified"},
            "callback": {"first_http_status": 200, "replay_http_status": 200, "credits": 1, "other_project_credits": 0},
            "live_delivery": "NOT RUN",
        })

    def run_with_fault(self, fault):
        check = run_path(str(SCRIPT))["main"]
        output = StringIO()
        with patch.dict(check.__globals__, {"run_check": fault}), redirect_stdout(output):
            return check([]), json.loads(output.getvalue())

    def test_storage_unavailable_never_claims_success(self):
        def fault():
            raise sqlite3.OperationalError("should_not_be_reported")

        self.assertEqual(self.run_with_fault(fault), (
            2, {"result": "NOT RUN", "reason": "local_fixture_unavailable", "live_delivery": "NOT RUN"},
        ))

    def test_cannot_point_rehearsal_at_another_host(self):
        check = run_path(str(SCRIPT))["main"]
        output = StringIO()
        with redirect_stdout(output):
            status = check(["https://wrong-host.invalid/"])
        self.assertEqual(status, 2)
        self.assertEqual(json.loads(output.getvalue())["result"], "NOT RUN")
        self.assertNotIn("wrong-host.invalid", output.getvalue())


if __name__ == "__main__":
    unittest.main()
