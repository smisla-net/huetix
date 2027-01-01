import hashlib
import json
from dataclasses import replace
from unittest import TestCase
from unittest.mock import patch

from huetix_sdk import HuetixProtocolError, ManualFiatClient, verify_manual_paid_v3
from huetix_sdk.manual_fiat import CONTRACT

from test_client import TOKEN_A


ORIGIN = "https://checkout.huetix.test"
TRADE = "HUETIXTESTORDER001"
REF = "sku /+ 24"
PROJECT = "prj_" + "0"*31 + "1"

# Same synthetic, signed v3 wire vector exercised by the Go and Node SDKs.
SIGNED = b'{"payload":"eyJhY3R1YWxfYW1vdW50IjoiMC4xMSIsImFjdHVhbF9hbW91bnRfcmF3IjoiMTEwMDAwMDAwMDAwMDAwMDAwIiwiYXNzZXQiOiJVU0RUIiwiYXNzZXRfZGVjaW1hbHMiOjE4LCJjaGFpbl9pZCI6NTYsImV2ZW50X2lkIjoiNDBmMTZlNzk4Y2JhMDBmNzBjZDA1ZDBmOWY0MDI2YWYwYTg0NGRiMTE5MWE5NjdhMjE5NGRlY2ViNGE4ZjA4MSIsImV4dGVybmFsX29yZGVyX2lkIjoic2t1IC8rIDI0IiwiZmlhdCI6IkpQWSIsImtleV92ZXJzaW9uIjoiNyIsIm9yaWdpbmFsX2Ftb3VudCI6IjMyMCIsIm9yaWdpbmFsX21pbm9yIjoiMzIwIiwib3JpZ2luYWxfc2NhbGUiOjAsInByb2plY3RfaWQiOiJwcmpfMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDEiLCJyZWNlaXB0X2xvZ19vcmRpbmFsIjozMSwicmVjaXBpZW50IjoiMHgyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyIiwidG9rZW5fY29udHJhY3QiOiIweDU1ZDM5ODMyNmY5OTA1OWZmNzc1NDg1MjQ2OTk5MDI3YjMxOTc5NTUiLCJ0cmFkZV9pZCI6IkhVRVRJWFRFU1RPUkRFUjAwMSIsInRyYWRlX3R5cGUiOiJ1c2R0LmJlcDIwIiwidHhfaGFzaCI6IjB4YWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYiJ9","profile":"huetix-paid-v3","signature":"f1f2e0e5482c0e3f956f4153f4e56918d060961ed6e0160c90ca1ac71a81d704"}'


def wire_order(legacy):
    return {
        "external_order_id": REF, "trade_id": TRADE, "trade_type": "usdt.bep20",
        "payment_url": ORIGIN + "/pay/checkout/" + TRADE,
        "schema": "huetix-fixed-checkout-v2" if legacy else "huetix-bsc-usdt-checkout-v3",
        "callback_profile": "huetix-paid-v2" if legacy else "huetix-paid-v3",
        "fiat": "RUB" if legacy else "JPY", "money": "600.10" if legacy else "320",
        "minor": "60010" if legacy else "320", "scale": 2 if legacy else 0,
        "rate_unit": "RUB/USDT" if legacy else "JPY/USDT", "rate": "149.12",
        "chain_id": 56, "token_contract": CONTRACT, "asset": "USDT", "asset_decimals": 18,
        "recipient": "0x" + "22"*20, "actual_amount": "0.11", "actual_amount_raw": "110000000000000000",
        "created_at_utc": "2026-12-10T03:00:00Z", "expired_at_utc": "2026-12-10T03:20:00Z",
        "status": "waiting",
    }


class ProfilesTest(TestCase):
    def test_explicit_legacy_read_and_create(self):
        client = ManualFiatClient(ORIGIN, TOKEN_A)
        with patch.object(client._wire, "_exchange", return_value=(wire_order(True), 201, None)) as wire:
            order = client.create_legacy_rub_order(external_order_id=REF, money="600.10")
            method, path, payload = wire.call_args.args
            self.assertEqual((method, path), ("POST", "/api/merchant/v2/order"))
            self.assertEqual(json.loads(payload), {"external_order_id": REF, "trade_type": "usdt.bep20",
                                                  "fiat": "RUB", "money": "600.10"})
            self.assertEqual(order.minor, "60010")
            self.assertTrue(order.created)
        with patch.object(client._wire, "_exchange", return_value=(wire_order(True), 200, None)) as wire:
            self.assertEqual(client.get_legacy_rub_order(REF).callback_profile, "huetix-paid-v2")
            with self.assertRaises(HuetixProtocolError):
                client.get_order(REF)
            self.assertEqual(wire.call_count, 2)

    def test_signed_v3_event_and_saved_binding(self):
        client = ManualFiatClient(ORIGIN, TOKEN_A)
        with patch.object(client._wire, "_exchange", return_value=(wire_order(False), 200, None)):
            saved = client.get_order(REF)
        binding = {"project": PROJECT, "key_version": "7", "key": b"independent-synthetic-signature-test-key", "saved": saved}
        event = verify_manual_paid_v3(SIGNED, **binding)
        self.assertEqual(event.event_id, "40f16e798cba00f70cd05d0f9f4026af0a844db1191a967a2194deceb4a8f081")
        self.assertEqual((event.money, event.minor, event.scale), ("320", "320", 0))
        self.assertEqual(event.receipt_log_ordinal, 31)
        self.assertEqual(event.wire_sha256, hashlib.sha256(SIGNED).hexdigest())
        for override in ({"project": "prj_" + "b"*32}, {"key_version": "8"}, {"key": b"wrong"},
                         {"saved": replace(saved, callback_profile="huetix-paid-v2")},
                         {"saved": replace(saved, actual_amount_raw="110000000000000001")}):
            with self.subTest(fields=tuple(override)), self.assertRaises(HuetixProtocolError):
                verify_manual_paid_v3(SIGNED, **(binding | override))
