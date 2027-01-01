"""One explicit MANUAL v2 Create per action, with durable merchant-side recovery."""

from contextlib import contextmanager
from dataclasses import dataclass
import hmac
import os
from pathlib import Path
import secrets
import sqlite3
import stat

from huetix_sdk.manual_fiat import ManualFiatClient, ManualFiatOrder


class JournalConflict(RuntimeError):
    """No request was issued, or an invoice must be reviewed before another action."""


@dataclass(frozen=True)
class SavedCheckout:
    trade_id: str
    payment_url: str
    expires_at_utc: str
    status_when_saved: str


def _open_private(path: Path) -> sqlite3.Connection:
    # SQLite also opens transaction sidecars by pathname. This parent must
    # already be a merchant-owned private POSIX directory, not shared scratch.
    parent = path.parent.stat(follow_symlinks=False)
    uid = os.geteuid()
    if (not stat.S_ISDIR(parent.st_mode) or parent.st_uid != uid
            or stat.S_IMODE(parent.st_mode) != 0o700):
        raise JournalConflict("journal directory must be owned and mode 0700")
    fd = os.open(path, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600)
    try:
        info = os.fstat(fd)
        if (not stat.S_ISREG(info.st_mode) or info.st_uid != uid or info.st_nlink != 1
                or stat.S_IMODE(info.st_mode) & ~0o600):
            raise JournalConflict("journal must be a private regular file")
        db = sqlite3.connect(path, isolation_level=None, timeout=3.0)
        current = path.stat(follow_symlinks=False)
        if (current.st_dev, current.st_ino) != (info.st_dev, info.st_ino):
            db.close()
            raise JournalConflict("journal changed during open")
        return db
    finally:
        os.close(fd)


class CreateJournal:
    """Keep this private SQLite file on durable storage, one file per project."""

    def __init__(self, path: Path, *, checkout_origin: str, project: str,
                 token: str, timeout: float = 30.0):
        # The SDK validates the configured HTTPS origin and token before any work.
        self.client = ManualFiatClient(checkout_origin, token, timeout=timeout)
        if not isinstance(project, str) or not project or len(project) > 128:
            raise ValueError("expected a trusted merchant project label")
        self.db = _open_private(path)
        try:
            self.db.execute("PRAGMA synchronous=FULL")
            with self._transaction():
                self.db.execute("""
                    CREATE TABLE IF NOT EXISTS scope (
                        id INTEGER PRIMARY KEY CHECK(id=1), origin TEXT NOT NULL,
                        project TEXT NOT NULL, salt BLOB NOT NULL, key_binding BLOB NOT NULL)
                """)
                row = self.db.execute(
                    "SELECT origin,project,salt,key_binding FROM scope WHERE id=1"
                ).fetchone()
                salt = row[2] if row else secrets.token_bytes(32)
                binding = hmac.digest(
                    token.encode("ascii"), b"huetix-merchant-create-example/v1\0" + salt, "sha256")
                if row is None:
                    self.db.execute("INSERT INTO scope VALUES(1,?,?,?,?)",
                                    (checkout_origin, project, salt, binding))
                elif row[:2] != (checkout_origin, project) or not hmac.compare_digest(row[3], binding):
                    raise JournalConflict("journal belongs to a different configured merchant scope")
                self.db.execute("""
                    CREATE TABLE IF NOT EXISTS orders (
                        local_id TEXT PRIMARY KEY NOT NULL, external_id TEXT UNIQUE NOT NULL,
                        fiat TEXT NOT NULL, money TEXT NOT NULL, trade_id TEXT, url TEXT,
                        expires TEXT, status TEXT)
                """)
        except BaseException:
            self.db.close()
            raise

    def close(self) -> None:
        self.db.close()

    @contextmanager
    def _transaction(self):
        self.db.execute("BEGIN IMMEDIATE")
        try:
            yield
            self.db.commit()
        except BaseException:
            self.db.rollback()
            raise

    def start(self, *, local_id: str, external_id: str, fiat: str, money: str) -> SavedCheckout:
        """Persist one immutable intent before attempting one Create."""
        for v in (local_id, external_id, fiat, money):
            if not isinstance(v, str) or not v or len(v) > 128:
                raise ValueError("expected bounded merchant IDs and exact string price")
        try:
            with self._transaction():
                self.db.execute("INSERT INTO orders(local_id,external_id,fiat,money) VALUES(?,?,?,?)",
                                (local_id, external_id, fiat, money))
        except sqlite3.IntegrityError:
            raise JournalConflict(
                "intent already stored or reference assigned; inspect and recover the original"
            ) from None
        # All network I/O is outside the SQLite transaction. Any exception
        # or exit without a saved checkout leaves the same durable intent.
        return self._create_once(local_id, external_id, fiat, money)

    def recover_same(self, local_id: str) -> SavedCheckout:
        """Explicit recovery: never accept replacement terms or generate an ID."""
        row = self.db.execute(
            "SELECT external_id,fiat,money,trade_id,url,expires,status FROM orders WHERE local_id=?",
            (local_id,),
        ).fetchone()
        if row is None:
            raise JournalConflict("no original intent in this journal; do not issue a replacement")
        if row[3] is not None:
            return SavedCheckout(*row[3:])   # Stored evidence, not a live status.
        return self._create_once(local_id, *row[:3])

    def _create_once(self, local_id: str, external_id: str, fiat: str, money: str) -> SavedCheckout:
        order: ManualFiatOrder = self.client.create_order(
            external_order_id=external_id, fiat=fiat, money=money)
        with self._transaction():
            self.db.execute(
                "UPDATE orders SET trade_id=?,url=?,expires=?,status=? WHERE local_id=? AND trade_id IS NULL",
                (order.trade_id, order.payment_url, order.expired_at_utc, order.status, local_id),
            )
            saved = self.db.execute("SELECT trade_id,url,expires,status FROM orders WHERE local_id=?",
                                    (local_id,)).fetchone()
            if saved is None or saved[:3] != (order.trade_id, order.payment_url, order.expired_at_utc):
                raise JournalConflict("conflicting checkout evidence; do not issue another invoice")
        return SavedCheckout(*saved)
