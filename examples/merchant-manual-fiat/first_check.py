"""First MANUAL v2 read/create check through the installed SDK; never publish a link."""
import json
import os
import re
import stat
import subprocess
import sys
import unicodedata
from dataclasses import replace
from hashlib import sha256
from pathlib import Path

from huetix_sdk import HuetixError
from huetix_sdk.manual_fiat import ManualFiatClient


PROJECT = re.compile(r"prj_[a-f0-9]{32}")
TRADE = re.compile(r"[A-Za-z0-9]{18}")
CONFIRMED = b"Huetix confirmed read access to the expected project.\n"
# Reviewed merchant-v1/check_connection.py (Git blob 656852a9c89fab30ae41160484828f215e12798a).
COMPANION_SIZE = 2844
COMPANION_SHA256 = "46b122080de776a24a4bf23835b993b1d22c04ba1043437b39a5528ba919010f"
INTENT_KEYS = {"origin", "project", "external_order_id", "fiat", "money"}


def unique(pairs):
    out = {}
    for k, v in pairs:
        if k in out:
            raise ValueError("ambiguous saved intent")
        out[k] = v
    return out


def exact_ref(ref):
    return (bool(ref) and ref == ref.strip() and
            not any(unicodedata.category(c) in ("Cc", "Cs") for c in ref) and
            len(ref.encode("utf-8")) <= 128)


def read_intent(filename):
    # The caller records this nonsecret intent in durable storage first.
    # This example only reads its local projection, in a bounded private file.
    if os.name != "posix" or not hasattr(os, "O_NOFOLLOW"):
        raise ValueError("private saved intent requires the POSIX fixture")
    flags = os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW
    fd = os.open(filename, flags)
    with os.fdopen(fd, "rb") as src:
        before = os.fstat(src.fileno())
        if (not stat.S_ISREG(before.st_mode) or before.st_uid != os.geteuid()
                or before.st_nlink != 1 or before.st_mode & 0o077 or not 1 <= before.st_size <= 1024):
            raise ValueError("invalid saved intent file")
        raw = src.read(1025)
        after = os.fstat(src.fileno())
        if (len(raw) != before.st_size or before.st_size != after.st_size
                or before.st_ctime_ns != after.st_ctime_ns):
            raise ValueError("changed saved intent file")
    obj = json.loads(raw.decode("utf-8"), object_pairs_hook=unique)
    if (type(obj) is not dict or set(obj) != INTENT_KEYS or
            any(type(v) is not str for v in obj.values()) or
            not exact_ref(obj["external_order_id"]) or
            not re.fullmatch(r"[A-Z]{3}", obj["fiat"]) or
            not re.fullmatch(r"(?:0|[1-9][0-9]{0,28})(?:\.[0-9]{1,3})?", obj["money"]) or
            not any(c in "123456789" for c in obj["money"])):
        raise ValueError("invalid saved intent")
    return obj


def verified_companion(path):
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW)
        with os.fdopen(fd, "rb") as stream:
            item = os.fstat(stream.fileno())
            if (not stat.S_ISREG(item.st_mode) or item.st_size != COMPANION_SIZE
                    or item.st_nlink != 1 or item.st_mode & 0o022):
                return None
            data = stream.read(COMPANION_SIZE + 1)
    except (AttributeError, OSError):
        return None
    if len(data) != COMPANION_SIZE or sha256(data).hexdigest() != COMPANION_SHA256:
        return None
    return data


def confirm(origin, token, expected):
    # Authenticate bounded bytes before providing the bearer. Executing stdin
    # closes the path-swap gap; the genuine helper has no file-local imports.
    helper = Path(__file__).resolve().with_name("check_connection.py")
    source = verified_companion(helper)
    if source is None:
        return False
    env = {name: os.environ[name] for name in ("SSL_CERT_FILE", "SSL_CERT_DIR") if name in os.environ}
    env.update(HUETIX_CHECKOUT_ORIGIN=origin, HUETIX_ORDER_TOKEN=token, HUETIX_EXPECTED_PROJECT=expected)
    try:
        child = subprocess.run([sys.executable, "-I", "-B", "-", "--require-project"], input=source,
                               env=env, capture_output=True, timeout=12, check=False)
    except (OSError, subprocess.TimeoutExpired):
        return False
    return child.returncode == 0 and child.stdout == CONFIRMED and child.stderr == b""


def main(argv=None):
    args = sys.argv[1:] if argv is None else argv
    if args not in (["read"], ["check"]):
        print("Use read, or explicitly enabled check on an isolated test project.", file=sys.stderr)
        return 2
    origin = os.environ.get("HUETIX_CHECKOUT_ORIGIN", "")
    token = os.environ.get("HUETIX_ORDER_TOKEN", "")
    expected = os.environ.get("HUETIX_EXPECTED_PROJECT", "")
    create = args == ["check"]
    try:
        if not origin or not token or not PROJECT.fullmatch(expected):
            raise ValueError("expected project configuration required")
        if create:
            if os.environ.get("HUETIX_SDK_SMOKE_CREATE") != "isolated-test-only":
                raise ValueError("explicit isolated test required")
            intent = read_intent(os.environ.get("HUETIX_SDK_SMOKE_INTENT", ""))
            if intent["origin"] != origin or intent["project"] != expected:
                raise ValueError("retained intent does not match configured project/origin")
            ref = intent["external_order_id"]
        else:
            ref = os.environ.get("HUETIX_TEST_ORDER_REF", "")
            expected_trade = os.environ.get("HUETIX_TEST_TRADE_ID", "")
            if not exact_ref(ref) or not TRADE.fullmatch(expected_trade):
                raise ValueError("trusted saved order identity required")
        client = ManualFiatClient(origin, token, timeout=10)
    except (OSError, ValueError):
        print("CONFIGURATION_REFUSED: verify the local project, exact saved invoice or intent. No request was made.",
              file=sys.stderr)
        return 2
    if not confirm(origin, token, expected):
        print("PROJECT_NOT_CONFIRMED: check the companion and project settings. No order request was made.", file=sys.stderr)
        return 3

    try:
        opened = None
        if create:
            # An explicit one-off test POST only, not a public Create helper.
            opened = client.create_order(external_order_id=ref, fiat=intent["fiat"], money=intent["money"])
            if opened.created is not True:
                print("REFERENCE_NOT_FRESH: do not run check again; use read with the trusted trade ID or the cabinet.", file=sys.stderr)
                return 4
            expected_trade = opened.trade_id
        current = client.get_order(ref)
        if (current.created is not None or current.trade_id != expected_trade or
                (opened is not None and replace(current, status=opened.status, created=opened.created) != opened)):
            print("READBACK_MISMATCH: do not run check again; reconcile the original invoice with read or the cabinet.", file=sys.stderr)
            return 4
    except (HuetixError, ValueError, OSError):
        print("CHECK_NOT_CONFIRMED: preserve the original intent. Do not run check again; use read with the trusted trade ID or the cabinet.",
              file=sys.stderr)
        return 4
    print(("create+read=ok" if create else "read=ok") + " status=" + current.status)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
