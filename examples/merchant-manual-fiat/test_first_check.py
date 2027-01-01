"""No-network guard tests for the installed-client MANUAL example."""
import contextlib
import io
import json
import os
import tempfile
import unittest
from dataclasses import replace
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, call, patch

from huetix_sdk import HuetixTransportError
from huetix_sdk.manual_fiat import ManualFiatOrder

import first_check as example


ORIGIN, KEY = "https://checkout.example.invalid", "hxp1_" + "A" * 43
PROJECT_A, PROJECT_B = "prj_" + "a" * 32, "prj_" + "b" * 32
REF, TRADE = "manual-fiat-fixture-A", "HUETIXTESTORDER001"
INVOICE = ManualFiatOrder(
    REF, TRADE, "usdt.bep20", "JPY", "201", "201", 0, "1827.2727", "JPY/USDT",
    "0x" + "2" * 40, "0.11", "110000000000000000", "waiting",
    ORIGIN + "/pay/checkout/" + TRADE, "2026-12-10T03:00:00Z", "2026-12-10T03:20:00Z",
    "huetix-paid-v3", True,
)


class FirstCheckGuard(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.intent = Path(tmp.name) / "intent.json"
        self.save_intent(PROJECT_A)
        self.env = {
            "HUETIX_CHECKOUT_ORIGIN": ORIGIN, "HUETIX_ORDER_TOKEN": KEY,
            "HUETIX_EXPECTED_PROJECT": PROJECT_A, "HUETIX_TEST_ORDER_REF": REF,
            "HUETIX_TEST_TRADE_ID": TRADE, "HUETIX_SDK_SMOKE_CREATE": "isolated-test-only",
            "HUETIX_SDK_SMOKE_INTENT": str(self.intent),
        }
        self.ops = Mock()
        for name, replacement in (("confirm", self.ops.confirm), ("ManualFiatClient", self.ops.open)):
            p = patch.object(example, name, replacement)
            p.start()
            self.addCleanup(p.stop)
        self.ops.confirm.return_value = True
        self.ops.open.return_value.create_order.return_value = INVOICE
        self.ops.open.return_value.get_order.return_value = replace(INVOICE, created=None)

    def save_intent(self, project):
        self.intent.write_text(json.dumps(
            {"origin": ORIGIN, "project": project, "external_order_id": REF, "fiat": "JPY", "money": "201"},
        ), encoding="utf-8")
        self.intent.chmod(0o600)

    def invoke(self, mode):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err), patch.dict(os.environ, self.env, clear=True):
            result = example.main([mode])
        self.last_error = err.getvalue()
        transcript = out.getvalue() + self.last_error
        for private in (KEY, PROJECT_A, PROJECT_B, REF, TRADE, INVOICE.payment_url):
            self.assertNotIn(private, transcript)
        return result, out.getvalue()

    def test_admission_create_read_and_unknown_have_no_replacement_or_link(self):
        self.save_intent(PROJECT_B)
        self.assertEqual(self.invoke("check"), (2, ""))
        self.assertEqual(self.ops.mock_calls, [])
        self.save_intent(PROJECT_A)

        self.ops.confirm.return_value = False
        self.assertEqual(self.invoke("check"), (3, ""))
        self.assertEqual(self.ops.mock_calls, [call.open(ORIGIN, KEY, timeout=10), call.confirm(ORIGIN, KEY, PROJECT_A)])
        self.ops.reset_mock()
        self.ops.confirm.return_value = True

        self.assertEqual(self.invoke("check"), (0, "create+read=ok status=waiting\n"))
        self.assertEqual(self.ops.mock_calls, [
            call.open(ORIGIN, KEY, timeout=10), call.confirm(ORIGIN, KEY, PROJECT_A),
            call.open().create_order(external_order_id=REF, fiat="JPY", money="201"), call.open().get_order(REF),
        ])
        self.ops.reset_mock()

        self.ops.open.return_value.get_order.return_value = replace(INVOICE, trade_id="OTHERTESTORDER0001", created=None)
        self.assertEqual(self.invoke("read"), (4, ""))
        self.assertEqual(self.ops.mock_calls, [
            call.open(ORIGIN, KEY, timeout=10), call.confirm(ORIGIN, KEY, PROJECT_A), call.open().get_order(REF),
        ])
        self.ops.reset_mock()

        self.ops.open.return_value.create_order.side_effect = HuetixTransportError(
            "transport_failed", outcome_unknown=True,
        )
        self.assertEqual(self.invoke("check"), (4, ""))
        self.assertEqual(self.ops.mock_calls, [
            call.open(ORIGIN, KEY, timeout=10), call.confirm(ORIGIN, KEY, PROJECT_A),
            call.open().create_order(external_order_id=REF, fiat="JPY", money="201"),
        ])
        self.assertIn("Do not run check again; use read with the trusted trade ID or the cabinet.", self.last_error)


class CompanionAdmission(unittest.TestCase):
    def test_substituted_companion_never_receives_bearer(self):
        retained = Path(__file__).resolve().parent.parent / "merchant-v1" / "check_connection.py"
        genuine = retained.read_bytes()
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            companion = root / "check_connection.py"
            alternate = root / "other.py"
            alternate.write_bytes(genuine)
            with patch.object(example, "__file__", str(root / "first_check.py")), \
                    patch.object(example.subprocess, "run") as spawn:
                companion.write_bytes(b"# local synthetic substitute\n")
                self.assertFalse(example.confirm(ORIGIN, KEY, PROJECT_A))
                spawn.assert_not_called()

                companion.unlink()
                companion.symlink_to(alternate)
                self.assertFalse(example.confirm(ORIGIN, KEY, PROJECT_A))
                spawn.assert_not_called()

                companion.unlink()
                companion.write_bytes(genuine)
                companion.chmod(0o600)
                exact_input = []

                def consume(args, **options):
                    # Later filesystem edits cannot alter the already verified stdin.
                    companion.write_bytes(b"# unrelated later fixture bytes\n")
                    self.assertEqual(args[1:], ["-I", "-B", "-", "--require-project"])
                    self.assertEqual(options["input"], genuine)
                    self.assertEqual(options["env"]["HUETIX_CHECKOUT_ORIGIN"], ORIGIN)
                    self.assertEqual(options["env"]["HUETIX_ORDER_TOKEN"], KEY)
                    self.assertEqual(options["env"]["HUETIX_EXPECTED_PROJECT"], PROJECT_A)
                    exact_input.append(True)
                    return SimpleNamespace(returncode=0, stdout=example.CONFIRMED, stderr=b"")

                spawn.side_effect = consume
                self.assertTrue(example.confirm(ORIGIN, KEY, PROJECT_A))
                self.assertEqual(exact_input, [True])
                spawn.assert_called_once()
                self.assertFalse(example.confirm(ORIGIN, KEY, PROJECT_A))
                spawn.assert_called_once()


if __name__ == "__main__":
    unittest.main()
