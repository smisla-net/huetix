"""Synthetic transport tests for the non-charging merchant setup example."""

import contextlib
import io
import os
import unittest
from types import SimpleNamespace
from unittest.mock import Mock, patch

import check_connection


class FakeAPIError(Exception):
    def __init__(self, status, code):
        self.http_status = status
        self.code = code


class CheckConnectionTest(unittest.TestCase):
    ORIGIN = "https://Checkout.Example.org:443/"
    TOKEN = "hxp1_" + "A" * 43
    PROJECT = "prj_" + "a" * 32

    def setUp(self):
        self.env = {
            "HUETIX_CHECKOUT_ORIGIN": self.ORIGIN,
            "HUETIX_ORDER_TOKEN": self.TOKEN,
            "HUETIX_EXPECTED_PROJECT": self.PROJECT,
        }
        self.sdk = Mock()
        fake = SimpleNamespace(HuetixClient=self.sdk, HuetixAPIError=FakeAPIError, HuetixError=Exception)
        self.mocked(patch.dict("sys.modules", {"huetix_sdk": fake}))

    def mocked(self, patcher):
        result = patcher.start()
        self.addCleanup(patcher.stop)
        return result

    def run_example(self, argv=None):
        out, err = io.StringIO(), io.StringIO()
        with patch.dict(os.environ, self.env, clear=True), contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            result = check_connection.main(argv)
        for value in (self.ORIGIN, self.TOKEN, self.PROJECT):
            self.assertNotIn(value, out.getvalue())
        self.assertEqual(err.getvalue(), "")
        return result, out.getvalue()

    def test_true_calls_sdk_project_confirmation_without_a_second_request(self):
        self.assertEqual(self.run_example(["--require-project"])[0], 0)
        self.sdk.assert_called_once_with(self.ORIGIN, self.TOKEN, timeout=5.0)
        self.sdk.return_value.confirm_project.assert_called_once_with(self.PROJECT)
        self.sdk.return_value.get_order.assert_not_called()

    def test_unconfirmed_project_never_falls_back_and_redacts_the_error(self):
        self.sdk.return_value.confirm_project.side_effect = FakeAPIError(404, self.TOKEN)
        status, output = self.run_example(["--require-project"])
        self.assertEqual(status, 3)
        self.assertIn("Could not confirm the expected project.", output)
        self.sdk.return_value.confirm_project.assert_called_once_with(self.PROJECT)
        self.sdk.return_value.get_order.assert_not_called()

    def test_empty_explicit_project_does_not_send_or_fall_back(self):
        self.env["HUETIX_EXPECTED_PROJECT"] = ""
        self.assertEqual(self.run_example()[0], 2)
        self.sdk.assert_not_called()

    def test_required_missing_project_never_substitutes_reachability(self):
        del self.env["HUETIX_EXPECTED_PROJECT"]
        self.sdk.return_value.get_order.side_effect = FakeAPIError(404, "order_not_found")
        status, output = self.run_example(["--require-project"])
        self.assertEqual(status, 2)
        self.assertIn("No request was made", output)
        self.sdk.assert_not_called()

    def test_unknown_arguments_do_not_send(self):
        status, output = self.run_example(["--other", self.TOKEN])
        self.assertEqual(status, 2)
        self.assertIn("--require-project", output)
        self.sdk.assert_not_called()

    def test_origin_and_token_still_use_sdk_validation_before_transport(self):
        self.sdk.side_effect = ValueError(self.ORIGIN + self.TOKEN)
        self.assertEqual(self.run_example()[0], 2)
        self.sdk.assert_called_once_with(self.ORIGIN, self.TOKEN, timeout=5.0)

    def test_old_reachability_only_mode_still_uses_legacy_sdk_read(self):
        del self.env["HUETIX_EXPECTED_PROJECT"]
        self.sdk.return_value.get_order.side_effect = FakeAPIError(404, "order_not_found")
        status, output = self.run_example()
        self.assertEqual(status, 0)
        self.assertIn("probe order does not exist", output)
        self.assertNotIn("expected project", output)
        self.sdk.return_value.get_order.assert_called_once()
        self.assertRegex(self.sdk.return_value.get_order.call_args.args[0], r"^setup-probe-[a-f0-9]{32}$")


if __name__ == "__main__":
    unittest.main()
