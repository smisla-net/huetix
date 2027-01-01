from dataclasses import replace
import json
from pathlib import Path
from unittest import TestCase
from unittest.mock import patch

from huetix_sdk import HuetixClient, HuetixProtocolError, Order, verify_paid_utxo, verify_paid_v1
from huetix_sdk.manual_fiat import CONTRACT

from test_client import TOKEN_A


PROJECT = "prj_" + "a"*32
ORIGIN = "https://checkout.example.test"
VECTORS = Path(__file__).resolve().parents[2] / "go" / "testdata" / "paid_utxo.json"
USD_BSC_EVENT = (
    rb'{"actual_amount":"12.31","amount":12.3,'
    rb'"block_transaction_id":"0xabababababababababababababababababababababababababababababababab",'
    rb'"order_id":"demo=42\u0026batch=1","signature":"8ace86a74e2ef5548bd267947d2da2fb",'
    rb'"status":2,"token":"0x1111111111111111111111111111111111111111","trade_id":"A1b2C3d4E5f6G7h8J9"}'
)


class LegacyEventsTest(TestCase):
    def test_v1_stock_wire_and_exact_saved_binding(self):
        saved = Order(
            external_order_id="demo=42&batch=1", trade_id="A1b2C3d4E5f6G7h8J9", trade_type="usdt.bep20",
            money="12.30", amount="12.3100", rate="1", rate_unit="USD/USDT", fiat="USD", crypto="USDT",
            address="0x" + "1"*40, expired_at=1, status=1, payment_url=ORIGIN + "/pay/checkout/A1b2C3d4E5f6G7h8J9",
            created=None, chain_id=56, token_contract=CONTRACT, network=None, decimals=18,
            amount_raw="12310000000000000000", payment_contract=None, memo_required=None, memo=None, payment_uri=None,
        )
        binding = {"project": PROJECT, "key": b"synthetic-stock-v1-A-fixture-only", "key_version": "1", "saved": saved}
        verified = verify_paid_v1(USD_BSC_EVENT, **binding)
        self.assertEqual(verified.wire_sha256, "5d01b56461f2dfae89905f84c7c097fac7eb749490282fad3b66628c08b3825e")
        with self.assertRaises(HuetixProtocolError):
            verify_paid_v1(USD_BSC_EVENT.replace(b"12.3,", b"123e-1,"), **binding)
        with self.assertRaises(HuetixProtocolError):
            verify_paid_v1(USD_BSC_EVENT, **(binding | {"saved": replace(saved, money="12.31")}))

    def test_guarded_utxo_ordinary_read_replay_and_verified_paid(self):
        client = HuetixClient(ORIGIN, TOKEN_A)
        vectors = json.loads(VECTORS.read_text())
        for vector in (vectors[0], vectors[2]):
            saved = vector["order"]["data"]
            expected = {"project_id": PROJECT, "callback_version": "9007199254740993"}
            live = {**saved, "verified_receiver": expected}
            live["last_eligible_height"] = live["checked_height"] + (6 if saved["network"] == "bitcoin:main" else 24)
            args = {"external_order_id": saved["external_order_id"], "money": saved["money"],
                    "project_id": PROJECT, "network": saved["network"], "address": saved["address"],
                    "callback_version": expected["callback_version"]}
            with self.subTest(network=saved["network"]), patch.object(client, "_exchange") as wire:
                wire.return_value = live, 201, None
                fresh = client.create_utxo_order(**args)
                self.assertEqual(fresh.fresh_checkout(), saved["payment_url"])
                method, target, payload = wire.call_args.args
                self.assertEqual((method, target), ("POST", "/api/merchant/v1/order"))
                sent = json.loads(payload)
                self.assertEqual(sent["expected_callback_version"], expected["callback_version"])
                self.assertEqual(sent["expected_address"], saved["address"])
                wire.return_value = live, 200, None
                replay = client.create_utxo_order(**args)
                self.assertEqual(wire.call_args.args[2], payload)
                self.assertIsNone(replay.fresh_checkout())
                wire.return_value = saved, 200, None
                self.assertEqual(client.get_order(args["external_order_id"]).amount_raw, saved["amount_raw"])
                for altered in ({}, {"verified_receiver": {"project_id": PROJECT, "callback_version": "7"}},
                                {"verified_receiver": expected, "amount_raw": "5000"},
                                {"verified_receiver": expected, "payment_url": "https://other.test/pay/x"}):
                    wire.return_value = dict(saved, **altered), 201, "0203"*8
                    previous_calls = wire.call_count
                    with self.assertRaises(HuetixProtocolError) as unknown:
                        client.create_utxo_order(**args)
                    self.assertTrue(unknown.exception.outcome_unknown)
                    self.assertEqual(unknown.exception.request_id, "0203"*8)
                    self.assertEqual(wire.call_count, previous_calls + 1)
                callback = json.dumps(vector["body"]).encode()
                binding = {"project": PROJECT, "key_version": "7", "key": b"fake-merchant-test-key-7",
                           "saved": fresh.saved}
                event = verify_paid_utxo(callback, **binding)
                self.assertEqual(event.event_id, vector["body"]["event_id"])
                self.assertEqual(event.amount_raw, saved["amount_raw"])
                with self.assertRaises(HuetixProtocolError):
                    verify_paid_utxo(callback, **(binding | {"project": "prj_" + "b"*32}))
