"""Check one trusted Merchant API v1 connection without creating an order."""

import os
import re
import sys
from secrets import token_hex


_PROJECT_ID = re.compile(r"prj_[a-f0-9]{32}")


def _matches_expected_project(origin: str, token: str, expected: str) -> bool:
    from huetix_sdk import HuetixClient, HuetixError

    try:
        HuetixClient(origin, token, timeout=5.0).confirm_project(expected)
    except (HuetixError, ValueError):
        return False
    return True


def main(argv: list[str] | None = None) -> int:
    args = [] if argv is None else argv
    if args not in ([], ["--require-project"]):
        print("Use no arguments or --require-project.")
        return 2
    require_project = args == ["--require-project"]
    origin = os.environ.get("HUETIX_CHECKOUT_ORIGIN")
    token = os.environ.get("HUETIX_ORDER_TOKEN")
    expected = os.environ.get("HUETIX_EXPECTED_PROJECT")
    if not origin or not token:
        print("Configure the trusted checkout HTTPS origin and a project read token.")
        return 2
    if require_project and expected is None:
        print("Expected project is required for this check. No request was made.")
        return 2
    if expected is not None and not _PROJECT_ID.fullmatch(expected):
        print("Check the expected project ID in the server configuration.")
        return 2

    try:
        from huetix_sdk import HuetixAPIError, HuetixClient, HuetixError
    except ImportError:
        print("Install the verified Huetix Python SDK first.")
        return 2

    try:
        client = HuetixClient(origin, token, timeout=5.0)
    except ValueError:
        print("Check the checkout HTTPS origin and project token format.")
        return 2

    if expected is not None:
        try:
            client.confirm_project(expected)
        except HuetixError:
            print("Could not confirm the expected project. Check the origin, key and project setup.")
            return 3
        print("Huetix confirmed read access to the expected project.")
        return 0

    try:
        client.get_order("setup-probe-" + token_hex(16))
    except HuetixAPIError as error:
        if error.http_status == 404 and error.code == "order_not_found":
            print("Merchant API v1 accepted the read token; the probe order does not exist.")
            return 0
        if error.http_status == 401 and error.code == "credential_authentication_failed":
            print("The project token was not accepted for order reading.")
            return 2
    except HuetixError:
        pass
    else:
        print("The probe reference unexpectedly exists. Stop; do not reuse it.")
        return 4

    print("Could not verify the connection. Check the checkout/API origin or availability.")
    return 3


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
