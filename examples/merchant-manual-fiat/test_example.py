import base64
import hashlib
import hmac
import http.client
import json
import sqlite3
import struct
import unittest
from email.message import Message
from io import BytesIO
from unittest.mock import Mock, patch

from huetix_sdk import HuetixClient, HuetixProtocolError
from huetix_sdk.manual_fiat import CONTRACT, PROFILE, ManualFiatClient
from receiver import DDL, accept


ORIGIN = "https://pay.example.test"
TRADE = "JPYPAYDEMO00000001"
ADDR = "0x" + "b"*40
PROJECT = "prj_" + "a"*32
OTHER = "prj_" + "b"*32
SECRET = b"only-for-synthetic-fixture"
TOKEN = "hxp1_" + base64.urlsafe_b64encode(b"a"*32).rstrip(b"=").decode("ascii")


def order():
    return dict(schema="huetix-bsc-usdt-checkout-v3", trade_id=TRADE, status="waiting",
                trade_type="usdt.bep20", chain_id=56, token_contract=CONTRACT, asset="USDT", asset_decimals=18,
                fiat="JPY", money="201", minor="201", scale=0, rate="200", rate_unit="JPY/USDT",
                recipient=ADDR, actual_amount="1.01", actual_amount_raw="1010000000000000000",
                created_at_utc="2026-12-01T00:00:00Z", expired_at_utc="2026-12-01T00:20:00Z",
                external_order_id="demo-42", payment_url=ORIGIN+"/pay/checkout/"+TRADE, callback_profile=PROFILE)


def response(d, status):
    raw = json.dumps({"code": status, "data": d}).encode()
    h = Message()
    h["Content-Type"] = "application/json"
    fake = Mock()
    fake.status, fake.headers, fake.length = status, h, 0
    fake.read = BytesIO(raw).read
    fake.getheader = h.get
    return fake


def signed(s, *, project=PROJECT, domain=PROFILE, alter=None):
    tx = "0x" + "11"*32
    event = hashlib.sha256(b"huetix.project-paid.bsc.v1\x00" + struct.pack(">Q", 56) + bytes.fromhex(tx[2:]) + struct.pack(">I", 7)).hexdigest()
    # Constant independently copied from stock Go fixed_fiat_v2_test.go for this chain/tx/ordinal.
    assert event == "5fbdb8b1f1f4209d5b7361338026f4eb9b0ad50d52633f42b7d8b5ba3dea8590"
    d = dict(event_id=event, project_id=project, trade_id=s.trade_id, external_order_id=s.external_order_id,
             fiat=s.fiat, original_amount=s.money, original_minor=s.minor, original_scale=s.scale,
             trade_type="usdt.bep20", chain_id=56, token_contract=CONTRACT, asset="USDT", asset_decimals=18,
             recipient=ADDR, actual_amount=s.actual_amount, actual_amount_raw=s.actual_amount_raw,
             tx_hash=tx, receipt_log_ordinal=7, key_version="3")
    if alter:
        d.update(alter)
    payload = json.dumps(d, separators=(",", ":")).encode("utf8")
    return json.dumps(dict(profile=domain, payload=base64.urlsafe_b64encode(payload).rstrip(b"=").decode(),
                           signature=hmac.digest(SECRET, domain.encode()+b"\n"+payload, "sha256").hex()),
                      separators=(",", ":")).encode()


class Scenario(unittest.TestCase):
    def test_v2_replay_get_signed_callback_and_lost_ack(self):
        conn = Mock()
        conn.getresponse.side_effect = (response(order(), 201), response(order(), 200),
                                        response(dict(order(),status="paid"), 200))
        client = ManualFiatClient(ORIGIN, TOKEN)
        with patch.object(http.client, "HTTPSConnection", return_value=conn):
            first = client.create_order(external_order_id="demo-42", fiat="JPY", money="201")
            retry = client.create_order(external_order_id="demo-42", fiat="JPY", money="201")
            paid = client.get_order("demo-42")
        self.assertEqual([first.created, retry.created, paid.created], [True, False, None])
        self.assertEqual((paid.status, paid.actual_amount), ("paid", "1.01"))
        calls = conn.request.call_args_list
        self.assertEqual([c.args[:2] for c in calls], [("POST", "/api/merchant/v2/order")]*2+
                         [("GET", "/api/merchant/v2/order?external_order_id=demo-42")])
        self.assertEqual(calls[0], calls[1])
        self.assertEqual(json.loads(calls[0].kwargs["body"]), {"external_order_id":"demo-42",
                         "trade_type":"usdt.bep20","fiat":"JPY","money":"201"})
        db = sqlite3.connect(":memory:", isolation_level=None)
        self.addCleanup(db.close)
        db.execute(DDL)
        args=dict(project=PROJECT, key_version="3", key=SECRET, saved=first)
        body=signed(first)
        accept(db, body, **args)
        accept(db, body, **args)  # first response lost; same durable effect
        for wrong in (signed(first,domain="huetix-paid-v2"), signed(first,project=OTHER),
                      signed(first,alter={"original_scale":False}), signed(first,alter={"key_version":"4"}),
                      signed(first,alter={"event_id":"0"*64}), signed(first,alter={"original_minor":"202"}),
                      body+b" ", b'{"status":2,"signature":"legacy"}'):
            with self.assertRaises(ValueError):
                accept(db, wrong, **args)
        self.assertEqual(db.execute("SELECT project,fiat,minor,scale FROM merchant_manual_paid_v3").fetchall(),
                         [(PROJECT, "JPY", "201", 0)])

    def test_wrong_wire_or_terms_fails_closed_without_another_post(self):
        c = ManualFiatClient(ORIGIN, TOKEN)
        for mutated in ({"schema":"huetix-fixed-checkout-v2","callback_profile":"huetix-paid-v2"},
                        {"fiat":"USD"}, {"minor":"202"}, {"scale":False}, {"chain_id":1},
                        {"payment_url":"https://else.example/pay"}, {"actual_amount_raw":"2"}):
            conn=Mock()
            conn.getresponse.return_value=response(dict(order(), **mutated), 201)
            with patch.object(http.client, "HTTPSConnection", return_value=conn), self.assertRaises(HuetixProtocolError) as err:
                c.create_order(external_order_id="demo-42", fiat="JPY", money="201")
            self.assertTrue(err.exception.outcome_unknown)
            conn.request.assert_called_once()
            self.assertEqual(conn.request.call_args.args[1], "/api/merchant/v2/order")
        for fiat, money in (("JPY","1.2"), ("UAH","0"), ("KWD","1.0001"), ("ZZZ","1"), ("RUB",1.2)):
            with patch.object(http.client, "HTTPSConnection") as transport, self.assertRaises(ValueError):
                c.create_order(external_order_id="demo-42", fiat=fiat, money=money)
            transport.assert_not_called()
        legacy=HuetixClient(ORIGIN, TOKEN)
        conn=Mock()
        conn.getresponse.return_value=response(order(), 201)
        with patch.object(http.client, "HTTPSConnection", return_value=conn), self.assertRaises(HuetixProtocolError):
            legacy.create_order(external_order_id="demo-42", money="201")
        self.assertEqual(conn.request.call_args.args[1], "/api/merchant/v1/order")

    def test_two_and_three_decimal_create_preserves_original_minor(self):
        client = ManualFiatClient(ORIGIN, TOKEN)
        for fiat, requested, decimal, minor, scale in (("UAH","10.4","10.40","1040",2),
                                                       ("KWD","3.234","3.234","3234",3)):
            conn=Mock()
            conn.getresponse.return_value=response(dict(order(), fiat=fiat,money=decimal,
                    minor=minor,scale=scale,rate_unit=fiat+"/USDT"),201)
            with patch.object(http.client, "HTTPSConnection", return_value=conn):
                result=client.create_order(external_order_id="demo-42",fiat=fiat,money=requested)
            self.assertEqual((result.fiat,result.money,result.minor,result.scale), (fiat,decimal,minor,scale))

    @unittest.skipUnless(hasattr(sqlite3.Connection, "autocommit"), "Python 3.12+ transaction mode")
    def test_explicit_sql_commit_under_native_autocommit(self):
        c=ManualFiatClient(ORIGIN, TOKEN)
        conn=Mock()
        conn.getresponse.return_value=response(order(),201)
        with patch.object(http.client, "HTTPSConnection", return_value=conn):
            saved=c.create_order(external_order_id="demo-42",fiat="JPY",money="201")
        db=sqlite3.connect(":memory:", isolation_level=None, autocommit=True)
        self.addCleanup(db.close)
        db.execute(DDL)
        for _ in range(2):
            accept(db, signed(saved), project=PROJECT, key_version="3", key=SECRET, saved=saved)
            self.assertFalse(db.in_transaction)
        self.assertEqual(db.execute("SELECT count(*) FROM merchant_manual_paid_v3").fetchone(), (1,))
