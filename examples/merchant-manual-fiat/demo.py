"""Run the offline shop demo with the installed Python SDK."""
from contextlib import closing
from importlib.metadata import version
import http.client
from pathlib import Path
import sqlite3
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch


def check(ok):
    if not ok:
        raise RuntimeError("Проверка магазина не пройдена")


def demo():
    from huetix_sdk import HuetixTransportError
    from shop import initialize
    from test_example import TOKEN, signed
    from test_shop import SECOND, SALE, fixture, payment, post, saved

    print("Демо • Книга за 201 JPY • вымышленные покупатели и платёж", flush=True)
    connection = Mock()
    connection.getresponse.side_effect = [http.client.RemoteDisconnected(), payment("paid", 200)]
    with tempfile.TemporaryDirectory() as tmp, patch("shop._matches_expected_project", return_value=True), \
         patch("shop.time.time", return_value=SECOND), patch("shop.secrets.token_hex", return_value="a"*40), \
         patch("http.client.HTTPSConnection", return_value=connection):
        path = Path(tmp) / "store.sqlite"
        initialize(path)
        try:
            fixture(path).checkout(TOKEN, SALE)
        except HuetixTransportError as error:
            check(error.outcome_unknown)
        else:
            raise RuntimeError("Ожидался обрыв")
        store = fixture(path, version="4")
        check(store.pending() == [SALE])
        print("1. Ответ на создание потерян. Магазин сохранил заказ.")
        result = store.checkout(TOKEN, store.pending()[0])
        check([c.args[0] for c in connection.request.call_args_list] == ["POST", "GET"])
        check(result.status == "paid" and not result.granted and not store.has_access("reader_a", "book"))
        print("2. Счёт найден по прежнему номеру. Статус paid, книга пока закрыта.")
        raw = signed(saved(path))
        check(post(store, raw) == 200 and store.has_access("reader_a", "book"))
        print("3. Подпись верна. Покупатель получил доступ к книге.")
        reopened = fixture(path, version="4")
        check(post(reopened, raw) == 200 and not reopened.has_access("reader_b", "book"))
        with closing(sqlite3.connect(path)) as db:
            check(db.execute("SELECT account, item FROM purchases").fetchall() == [("reader_a", "book")])
        print("4. Повтор подтверждён. Одна покупка, у второго пользователя доступа нет.", flush=True)


if __name__ == "__main__":
    root = Path(__file__).resolve().parent
    check(version("huetix-sdk") == "0.0.1")
    sys.path[:0] = [str(root), str(root.parent / "merchant-v1")]
    demo()
    tests = unittest.defaultTestLoader.loadTestsFromNames(["test_shop", "test_example"])
    if not unittest.TextTestRunner(stream=sys.stdout).run(tests).wasSuccessful():
        sys.exit(1)
