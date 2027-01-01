"""Optional server-side corroboration for a saved MANUAL v2 invoice.

Never use this result as a substitute for the signed callback, as an ACK, or
as authority to create, credit, refund or fulfil an order.
"""
from dataclasses import replace
from enum import Enum

from huetix_sdk import HuetixError
from huetix_sdk.manual_fiat import ManualFiatClient, ManualFiatOrder, PROFILE


class PaidReadback(str, Enum):
    SAME_ORDER_PAID = "same_order_paid"
    SAME_ORDER_NOT_PAID = "same_order_not_paid"
    TERMS_CONFLICT = "terms_conflict"
    STATUS_CONFLICT = "status_conflict"
    UNAVAILABLE = "unavailable"
    INVALID_INPUT = "invalid_input"


def recheck_paid(reader: ManualFiatClient, saved: ManualFiatOrder) -> PaidReadback:
    """Read one exact local reference using that project's read-only v2 client.

    Select both inputs from trusted merchant configuration/storage. In
    particular, never choose a project/token, API origin or order reference
    from unverified callback fields. This function performs no automatic retry
    and returns no customer data or raw error.
    """
    if (type(reader) is not ManualFiatClient or type(saved) is not ManualFiatOrder
            or saved.callback_profile != PROFILE or saved.trade_type != "usdt.bep20"):
        return PaidReadback.INVALID_INPUT
    try:
        current = reader.get_order(saved.external_order_id)
    except HuetixError:
        # 401, 404, proxy/transport failures and malformed responses are not
        # proof of non-payment. No other order/profile is requested.
        return PaidReadback.UNAVAILABLE
    except ValueError:
        return PaidReadback.INVALID_INPUT
    if (type(current) is not ManualFiatOrder or current.created is not None
            or replace(current, status=saved.status, created=saved.created) != saved):
        # Only status and HTTP creation metadata may differ. The store ID,
        # rail, quote, exact original and actual amounts, recipient, checkout
        # URL, invoice interval and callback profile remain bound.
        return PaidReadback.TERMS_CONFLICT
    if current.status == "paid":
        return PaidReadback.SAME_ORDER_PAID
    if current.status in ("waiting", "expired", "cancelled"):
        if saved.status == "paid":
            # A verified booked status does not regress for the same invoice.
            # This diagnostic must not undo or downgrade an existing effect.
            return PaidReadback.STATUS_CONFLICT
        return PaidReadback.SAME_ORDER_NOT_PAID
    return PaidReadback.UNAVAILABLE
