from dataclasses import replace
import unittest
from unittest.mock import patch

from huetix_sdk import HuetixAPIError, HuetixClient, HuetixTransportError
from huetix_sdk.manual_fiat import ManualFiatClient

from readback import PaidReadback, recheck_paid


ORIGIN = "https://pay.example.invalid"
TOKEN = "hxp1_" + "A" * 43
REF = "shop /+ 17"
TRADE = "HUETIXTESTORDER001"


def terms(**changes):
    value = dict(
        schema="huetix-bsc-usdt-checkout-v3", external_order_id=REF, trade_id=TRADE,
        trade_type="usdt.bep20", fiat="JPY", money="320", minor="320", scale=0,
        chain_id=56, token_contract="0x55d398326f99059ff775485246999027b3197955",
        asset="USDT", asset_decimals=18, recipient="0x2222222222222222222222222222222222222222",
        actual_amount="0.11", actual_amount_raw="110000000000000000",
        rate="149.12", rate_unit="JPY/USDT", status="waiting",
        payment_url=ORIGIN + "/pay/checkout/" + TRADE,
        created_at_utc="2026-12-10T03:00:00Z", expired_at_utc="2026-12-10T03:20:00Z",
        callback_profile="huetix-paid-v3",
    )
    value.update(changes)
    return value


class ManualFiatReadbackTest(unittest.TestCase):
    def setUp(self):
        self.reader = ManualFiatClient(ORIGIN, TOKEN)
        with patch.object(self.reader._wire, "_exchange", return_value=(terms(), 201, None)):
            self.saved = self.reader.create_order(external_order_id=REF, fiat="JPY", money="320")

    def run_readback(self, expected, *, reply=None, error=None, saved=None):
        with patch.object(self.reader._wire, "_exchange", return_value=(reply, 200, None), side_effect=error) as exchange:
            self.assertIs(recheck_paid(self.reader, self.saved if saved is None else saved), expected)
            exchange.assert_called_once_with("GET", "/api/merchant/v2/order?external_order_id=shop+%2F%2B+17", None)

    def test_exact_paid_and_not_paid_are_distinct(self):
        self.run_readback(PaidReadback.SAME_ORDER_PAID, reply=terms(status="paid"))
        for state in ("waiting", "expired", "cancelled"):
            self.run_readback(PaidReadback.SAME_ORDER_NOT_PAID, reply=terms(status=state))

    def test_paid_does_not_regress_but_an_expired_invoice_can_book(self):
        paid = replace(self.saved, status="paid", created=None)
        self.run_readback(PaidReadback.SAME_ORDER_PAID, saved=paid, reply=terms(status="paid"))
        for reported in ("waiting", "expired", "cancelled"):
            with self.subTest(reported=reported):
                self.run_readback(PaidReadback.STATUS_CONFLICT, saved=paid, reply=terms(status=reported))
        self.run_readback(PaidReadback.SAME_ORDER_PAID,
                          saved=replace(self.saved, status="expired", created=None), reply=terms(status="paid"))

    def test_immutable_issue_identity_and_amount_never_confirm_wrong_orders(self):
        for changes in (
            dict(trade_id="HUETIXTESTORDER002", payment_url=ORIGIN + "/pay/checkout/HUETIXTESTORDER002"),
            dict(fiat="KWD", money="1.500", minor="1500", scale=3, rate_unit="KWD/USDT"),
            dict(actual_amount="0.12", actual_amount_raw="120000000000000000"),
            dict(recipient="0x3333333333333333333333333333333333333333"),
            dict(created_at_utc="2026-12-10T03:01:00Z", expired_at_utc="2026-12-10T03:21:00Z"),
            dict(rate="149.13"),
        ):
            self.run_readback(PaidReadback.TERMS_CONFLICT, reply=terms(status="paid", **changes))

    def test_no_fallback_or_create_on_unavailable(self):
        self.run_readback(PaidReadback.UNAVAILABLE, reply=terms(status="paid", callback_profile="huetix-paid-v2"))
        for error in (HuetixAPIError("order_not_found", 404), HuetixAPIError("credential_authentication_failed", 401),
                      HuetixAPIError("order_read_unavailable", 503), HuetixTransportError("transport_failed")):
            self.run_readback(PaidReadback.UNAVAILABLE, error=error)

    def test_refuses_legacy_reader_and_bad_local_profile_before_io(self):
        legacy = HuetixClient(ORIGIN, TOKEN)
        with patch.object(legacy, "_exchange") as exchange:
            self.assertIs(recheck_paid(legacy, self.saved), PaidReadback.INVALID_INPUT)
            exchange.assert_not_called()
        with patch.object(self.reader._wire, "_exchange") as exchange:
            self.assertIs(recheck_paid(self.reader, replace(self.saved, callback_profile="huetix-paid-v2")),
                          PaidReadback.INVALID_INPUT)
            exchange.assert_not_called()
