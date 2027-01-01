"""Project-scoped Huetix Merchant API SDK."""

from .client import HuetixAPIError, HuetixClient, HuetixError, HuetixProtocolError, HuetixTransportError, Order

from .manual_fiat import ManualFiatClient, ManualFiatOrder
from .paid import PaidUTXOEvent, PaidV1Event, verify_paid_utxo, verify_paid_v1
from .paid_v3 import ManualPaidV3Event, verify_manual_paid_v3

from .utxo import UTXOOrder

__all__ = [
    "HuetixAPIError",
    "HuetixClient",
    "HuetixError",
    "HuetixProtocolError",
    "HuetixTransportError",
    "Order",
    "UTXOOrder",
    "ManualFiatClient",
    "ManualFiatOrder",
    "PaidV1Event",
    "PaidUTXOEvent",
    "verify_paid_v1",
    "verify_paid_utxo",
    "ManualPaidV3Event",
    "verify_manual_paid_v3",
]
