"""Local, synthetic EPUSDT merchant rehearsal for Huetix BSC USDT."""

import argparse
import json
from pathlib import Path
from runpy import run_path
import sys


ROOT = Path(__file__).resolve().parents[2]
FIXTURE = run_path(str(ROOT / "tests/pilot/epusdt_receiver/receiver.py"))
METHOD = FIXTURE["BSC_USDT_METHOD"]
CHAIN = FIXTURE["BSC_USDT_CHAIN_ID"]
CONTRACT = FIXTURE["BSC_USDT_CONTRACT"]
SCALE = FIXTURE["BSC_USDT_DECIMALS"]
MAX_BODY = FIXTURE["MAX_BODY"]
MARKER = "synthetic-huetix-merchant-v1\n"
SITES = {
    "A": ("site-A", "t-A", "0x" + "11" * 20, "test-A-v1"),
    "B": ("site-B", "t-B", "0x" + "22" * 20, "test-B-v1"),
}


def register_issued(receiver, project, key_version, expected_order_id, issued):
    """Save the result of your OWN authenticated Create before showing checkout.

    Never take this object, project, or signing-key version from a webhook
    or a buyer. This example admits only the fixed BSC USDT profile.
    """
    if (
        issued["external_order_id"] != expected_order_id
        or issued["mode"] != "fixed"
        or issued["fiat"] != "USD"
        or issued["trade_type"] != METHOD
        or type(issued["chain_id"]) is not int
        or issued["chain_id"] != CHAIN
        or issued["token_contract"].lower() != CONTRACT
        or not all(isinstance(issued[k], str) for k in ("money", "amount", "rate"))
    ):
        raise ValueError("unexpected issuance terms")
    receiver.register(FIXTURE["OrderExpectation"](
        project, issued["trade_id"], expected_order_id, issued["address"],
        key_version, "fixed", issued["money"], issued["amount"], issued["rate"],
        METHOD, CHAIN, CONTRACT, SCALE,
    ))


def demo_store(path, site):
    project, _, _, secret = SITES[site]
    return FIXTURE["MerchantReceiver"](
        path / f"merchant-{site}.sqlite", {project: {"v1": secret}},
    )


def init_demo(path):
    path.mkdir(mode=0o700)  # reject any pre-existing directory instead of overwriting it
    for site, (project, trade, token, secret) in SITES.items():
        issued = {
            "external_order_id": "demo-42", "trade_id": trade, "address": token,
            "mode": "fixed", "fiat": "USD", "trade_type": METHOD, "chain_id": CHAIN,
            "token_contract": CONTRACT, "money": "12.30", "amount": "12.31", "rate": "1",
        }
        register_issued(demo_store(path, site), project, "v1", "demo-42", issued)
        raw = FIXTURE["encode_signed_payload"](
            trade_id=trade, order_id="demo-42", amount="12.30", actual_amount="12.31",
            token=token, tx_hash="0x" + "ab" * 32, secret=secret,
        )
        (path / f"callback-{site}.json").write_bytes(raw)
    (path / ".fixture").write_text(MARKER, encoding="ascii")


def receive_demo(path, site, raw):
    if (path / ".fixture").read_text(encoding="ascii") != MARKER:
        raise ValueError("not initialized synthetic state")
    if not (path / f"merchant-{site}.sqlite").is_file():
        raise ValueError("missing synthetic merchant database")
    receiver = demo_store(path, site)
    project = SITES[site][0]  # models trusted route, not anything in the callback
    status = receiver.receive(project, raw)
    return status, len(receiver.credits(project))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    init = commands.add_parser("init", help="create A/B demo invoices and signed callbacks")
    init.add_argument("directory", type=Path)
    receive = commands.add_parser("receive", help="read one synthetic callback from stdin")
    receive.add_argument("directory", type=Path)
    receive.add_argument("--site", choices=SITES, required=True)
    receive.add_argument("--discard-ack", action="store_true", help="simulate no ACK after local credit")
    args = parser.parse_args()
    try:
        if args.command == "init":
            init_demo(args.directory)
            return 0
        status, count = receive_demo(args.directory, args.site, sys.stdin.buffer.read(MAX_BODY + 1))
    except (OSError, ValueError):
        print("unable to use the synthetic demo directory", file=sys.stderr)
        return 2
    if status == 200 and args.discard_ack:
        return 75  # no HTTP simulation, and no success output to the sender
    print(json.dumps({"http_status_to_return": status, "demo_credits": count}))
    return 0 if status == 200 else 1


if __name__ == "__main__":
    raise SystemExit(main())
