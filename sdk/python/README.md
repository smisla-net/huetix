# Huetix SDK для Python

SDK 0.0.1 (бета) для сервера магазина и бота. Клиент Merchant API v1 работает с обычными счетами, отдельный клиент v2 — со счетами MANUAL. Требуется Python 3.10+. Во время исполнения сторонние библиотеки не нужны. В пакет входят проверки подписей USD/BSC USDT v1, MANUAL paid-v3 и Bitcoin/Litecoin. Примеры транзакционного приёма вебхуков поставляются отдельно.

## Установка из исходников

Из корня Huetix создайте окружение и установите локальный пакет. Для сборки `pip` получает `setuptools>=77.0.3` и `wheel` из настроенного источника пакетов. Готовый wheel содержит [текст лицензии](LICENSE). Для его установки сборочные зависимости не нужны.

```sh
python3 -m venv .venv
.venv/bin/python -m pip install --no-deps ./sdk/python
export HUETIX_SDK_PYTHON="$PWD/.venv/bin/python"
"$HUETIX_SDK_PYTHON" -I -c 'from importlib.metadata import version; print(version("huetix-sdk"))'
```

Для автономной установки подготовьте локальный каталог с файлами `.whl` для инструментов сборки и их зависимостей. Перед установкой задайте `PIP_NO_INDEX=1` и `PIP_FIND_LINKS` с абсолютным путём к этому каталогу.

Путь к интерпретатору используется в примерах ниже. Вы можете создать окружение в другом каталоге и передать `pip` абсолютный путь к `sdk/python`.

Для приложения, которое уже инициализировало `HuetixClient`, достаточно вызвать
`client.confirm_project(expected_project_id)` с доверенным ID. Выполняйте этот
шаг перед чтением или выдачей. [Матрица операций и подключение агента](../../docs/api/sdk.md).

## Первое подключение Python без создания счёта

1. [Установите SDK из исходников](#установка-из-исходников) и задайте `HUETIX_SDK_PYTHON` как абсолютный путь к интерпретатору этого окружения.
2. В кабинете возьмите ID своего проекта и выпустите для подключения отдельный ключ **только** с разрешением `orders:read`. Укажите ID в `HUETIX_EXPECTED_PROJECT`, доверенный HTTPS-адрес checkout/API в `HUETIX_CHECKOUT_ORIGIN`, а ключ передайте в `HUETIX_READ_TOKEN` через секреты сервера бота или магазина. Не используйте пароль или cookie кабинета. Не берите адрес, ID или ключ из запроса покупателя.
3. Из корня Huetix запустите [`check_connection.py`](../../examples/merchant-v1/check_connection.py) с обязательным подтверждением проекта.

```sh
(
  set +x
  HUETIX_ORDER_TOKEN="${HUETIX_READ_TOKEN:?Set the project read token securely}" \
    "${HUETIX_SDK_PYTHON:?Set the SDK interpreter}" -I examples/merchant-v1/check_connection.py --require-project
)
```

`Huetix confirmed read access to the expected project.` означает, что Huetix подтвердил чтение именно этого проекта. При корректной локальной настройке команда отправляет только один GET, не создаёт счёт, не требует номера заказа, не открывает checkout и не выводит ключ. Она не подтверждает включение валют, приём платежей, доставку вебхука или отсутствие у ключа других прав. Если ожидание не подтвердилось (в том числе если маршрут не включён на сервере), проверьте настройки или версию Huetix. Не убирайте `--require-project` и не проверяйте доступ созданием счёта. Для известного заказа см. [«Только чтение заказов»](#только-чтение-заказов).

## Первая проверка установленного SDK: создать счёт и прочитать его

Если нужна проверка **выдачи**, а не только чтения, на тестовом проекте с рабочим `USDT/BSC` этот сценарий создаёт **один счёт на тестовом стенде** на 12.30 USD. **Не отправляйте перевод**: проверяются только выдача и чтение. Для первого запуска используйте API v1, USD и проектный ключ с `orders:create` и `orders:read`. Настройте `HUETIX_ORDER_TOKEN` через защищённую серверную настройку и `HUETIX_CHECKOUT_ORIGIN` как доверенный HTTPS-адрес checkout/API.

Локальная установка не проверяет работающий Huetix. До первого Create проверьте **именно** совпадение ключа с ожидаемым тестовым проектом. Задайте `HUETIX_EXPECTED_PROJECT` как ID этого проекта из кабинета, а не из пользовательского ввода. Сохраните [проверенный файл `check_connection.py`](../../examples/merchant-v1/check_connection.py) рядом с `huetix_smoke.py`. Пример сам запускает строгий режим `--require-project` тем же установленным Python **перед каждой операцией со счётом**. Проверка одной доступности API не подходит. Если маршрут не поддерживается или принадлежность не подтверждена, не запускайте тестовый Create. Успех этого GET не подтверждает готовность USDT/BSC, правил конкретной валюты или MANUAL v2.

Сгенерируйте свежий внешний номер **один раз**. Сохраните вывод у себя и задайте его в `HUETIX_TEST_ORDER_REF`. При повторе не генерируйте другой номер и не меняйте сумму или способ оплаты.

```sh
"$HUETIX_SDK_PYTHON" -I -c 'import uuid; print("sdk-smoke-" + uuid.uuid4().hex)'
```

Сохраните следующий код в новый файл `huetix_smoke.py` в текущем каталоге:

```python
import os
import re
import subprocess
import sys
from pathlib import Path

from huetix_sdk import HuetixClient, HuetixError

if sys.argv[1:] not in (["create-read"], ["read-only"]):
    raise SystemExit("Choose create-read or read-only.")
origin, token, ref = (
    os.environ.get("HUETIX_CHECKOUT_ORIGIN"),
    os.environ.get("HUETIX_ORDER_TOKEN"),
    os.environ.get("HUETIX_TEST_ORDER_REF"),
)
if not (origin and token and ref):
    raise SystemExit("Configure checkout origin, project token and the saved test reference.")

mode = sys.argv[1]
expected_trade = os.environ.get("HUETIX_TEST_TRADE_ID", "")
if mode == "read-only" and not re.fullmatch(r"[A-Za-z0-9]{18}", expected_trade):
    raise SystemExit("Set the trusted saved trade ID. No request was made.")

companion = Path(__file__).resolve().with_name("check_connection.py")
if not companion.is_file():
    raise SystemExit("The checked project verifier must be next to this script.")
try:
    check = subprocess.run(
        [sys.executable, "-I", str(companion), "--require-project"],
        check=False, timeout=15,
    )
except (OSError, subprocess.TimeoutExpired):
    raise SystemExit("Expected project was not confirmed. No order request was made.") from None
if check.returncode != 0:
    raise SystemExit("Expected project was not confirmed. No order request was made.")

step = "configure"
issued = None
try:
    client = HuetixClient(origin, token, timeout=10)
    if mode == "create-read":
        step = "create"
        issued = client.create_order(external_order_id=ref, money="12.30", trade_type="usdt.bep20")
        print("create=created" if issued.created else "create=replayed", flush=True)
    step = "read"
    current = client.get_order(ref)
    trusted_trade = issued.trade_id if issued is not None else expected_trade
    if current.trade_id != trusted_trade:
        raise SystemExit("read=invoice_mismatch")
    print(f"read=ok status={current.status} trade_id={current.trade_id}")
except HuetixError as err:
    print(f"step={step} code={err.code} http_status={err.http_status or '-'} "
          f"request_id={err.request_id or '-'}", file=sys.stderr)
    if step == "create" and err.outcome_unknown:
        print("Unknown create outcome. Keep the same reference and intention.", file=sys.stderr)
    raise SystemExit(1) from None
except ValueError:
    raise SystemExit("Invalid SDK configuration or test reference.") from None
```

```sh
"$HUETIX_SDK_PYTHON" -I huetix_smoke.py create-read
```

Новому счёту соответствуют `create=created` и `read=ok` с тем же счётом. Если нужно прочитать уже сохранённый счёт, возьмите его точный `trade_id` из доверенной записи или кабинета выбранного тестового проекта. Задайте его как `HUETIX_TEST_TRADE_ID`, оставьте прежний `HUETIX_TEST_ORDER_REF` и запустите `"$HUETIX_SDK_PYTHON" -I huetix_smoke.py read-only`. Для этого режима достаточно `orders:read`; проверки проекта и точного счёта не открывают ссылку и не создают замену. Если достоверного `trade_id` нет, сначала сверьте счёт в кабинете, не принимайте совпадение одного внешнего номера за подтверждение. Если результат создания неизвестен, SDK ничего не повторяет сам. Не создавайте счёт с новым номером даже после немедленного 404 при чтении: повторите `create-read` только с тем же номером и исходным намерением. Для поддержки достаточно `step`, `code`, `http_status` и `request_id` (если есть). Не передавайте токен, тело запроса или платёжную ссылку. Успешное чтение счёта не подтверждает зачисление или доставку вебхука.

## Merchant API v1: счёт в USD

В кабинете подготовьте проект с рабочим USDT/BSC. Выдайте проектный токен с `orders:create` и `orders:read`. `HUETIX_CHECKOUT_ORIGIN` должен быть доверенной HTTPS-базой checkout/API, не кабинета. Укажите `HUETIX_ORDER_TOKEN` только на сервере магазина в защищённой настройке. Если боту нужно только читать, используйте отдельный ключ с `orders:read`.

```python
import os

from huetix_sdk import HuetixClient

client = HuetixClient(
    os.environ["HUETIX_CHECKOUT_ORIGIN"],
    os.environ["HUETIX_ORDER_TOKEN"],
)
invoice = client.create_order(
    external_order_id="shop-order-42",  # постоянный номер в базе вашего магазина
    money="12.30",                      # USD, передаётся как строка
    trade_type="usdt.bep20",
)
# Сначала сохраните выдачу у заказа, затем выдайте покупателю invoice.payment_url.
current = client.get_order("shop-order-42")
# current.status: 1 ожидание, 2 оплачено, 3 истёк, 4 отменён.
```

`Order.created`: `True` при первой выдаче (HTTP 201), `False` при точном повторе (HTTP 200), `None` при чтении. `money` — исходные USD, `amount` — точная сумма криптовалюты, `rate` — курс. SDK не переводит их в float. Реквизиты и срок не вычисляйте сами. Метод и дополнительный `payment_contract` передаются серверу: доступность зависит от настроек магазина, заявленный пример проверяет USDT/BSC. Для других методов не додумывайте отсутствующие необязательные поля; если Huetix требует memo, используйте реквизиты из его checkout.

SDK синхронный. В асинхронном Python-боте вызывайте его через `asyncio.to_thread` с ограничением числа параллельных вызовов; не блокируйте цикл обработки событий. Нет зависимости от Telegram или фреймворка бота.

## Merchant API v2: MANUAL-счёт в выбранном фиате

Для нового MANUAL-счёта Huetix должен разрешать выдачу **USDT в BSC** для этого проекта. Нужны настроенное правило для выбранной валюты и callback v3. SDK не включает способ оплаты и не меняет курс. Старые USD-счета v1 продолжайте читать клиентом v1.

```python
import os

from huetix_sdk.manual_fiat import ManualFiatClient

client = ManualFiatClient(
    os.environ["HUETIX_CHECKOUT_ORIGIN"],
    os.environ["HUETIX_ORDER_TOKEN"],
)
invoice = client.create_order(external_order_id="shop-order-jpy-42", fiat="JPY", money="2459")
# Сохраните счёт и версию ключа до выдачи ссылки покупателю.
current = client.get_order("shop-order-jpy-42")
# current.status: waiting, paid, expired или cancelled.
```

Деньги передавайте строкой. JPY принимает целые единицы, UAH до двух дробных цифр, KWD до трёх. Клиент не заменяет отказ или старый RUB-профиль новым счётом v1 и не включает v3 автоматически. Используйте отдельный профиль подписи и ранее сохранённый счёт. [Пример подписанного v3 webhook](../../examples/merchant-manual-fiat/README.md). При неизвестном результате повторите создание только с тем же ID и намерением в той же версии API.

## Только чтение заказов

Для мониторинга или бота, который проверяет состояние уже созданного счёта, выдайте **отдельный ключ проекта только с `orders:read`**. При выдаче через API кабинета передайте `{"label":"Мониторинг","scopes":["orders:read"]}`. Не опускайте `scopes`: без него сохраняется совместимый режим с правами и на чтение, и на создание. Положите ключ в защищённую серверную настройку, например `HUETIX_READ_TOKEN`. Не передавайте его браузеру покупателя и не используйте пароль или cookie кабинета вместо токена.

```python
import os

from huetix_sdk import HuetixClient

reader = HuetixClient(
    os.environ["HUETIX_CHECKOUT_ORIGIN"],
    os.environ["HUETIX_READ_TOKEN"],
)
order = reader.get_order("shop-order-42")  # внешний номер своего проекта
```

Ключ привязан к одному проекту: чужой или неизвестный номер возвращает HTTP 404 без данных о счёте. Попытка создать счёт с таким ключом получает 401; после отзыва ключа чтение также получает 401. Это машинный ключ для поиска отдельного заказа, а не учётная запись сотрудника, доступ в админку или разрешение на просмотр отчётов.

## Ошибки и подписанные уведомления

- `HuetixTransportError` или `HuetixError.outcome_unknown`: неизвестно, создался ли заказ. Сохраните ID и то же намерение, повторите **тот же POST** с ним. SDK не повторяет POST, не выдаёт новый ID и не посылает токен на адрес редиректа. Даже GET 404 сразу после неоднозначного ответа не повод выдавать ещё один счёт с новым ID.

- Неизвестный или неполный HTTP 4xx после POST означает, что результат создания неизвестен: такой ответ мог прийти от прокси после сохранения заказа. Распознанные отказы Huetix не меняются; ошибка чтения GET не помечается как неизвестное создание.
- У ошибки API, протокола или транспорта `HuetixError.request_id` может содержать ID запроса для поддержки: SDK принимает только один заголовок `X-Request-ID` из ответа настроенного HTTPS-адреса, ровно 32 строчные шестнадцатеричные цифры. При `HuetixTransportError` проверенный ID сохраняется только если SDK уже получил заголовки, а ошибка возникла при чтении тела. До получения заголовков или при отсутствующем, неоднозначном либо невалидном ID значение остаётся `None`. Код ошибки и политика повторов не меняются. В `str(error)` ID не добавляется: если нужен, передайте поддержке отдельно вместе с `error.code`, без токена или тела запроса. Прокси может удалить или заменить заголовок; ID не подтверждает зачисление, доставку вебхука или наличие записи в выборочных логах Huetix.
- `HuetixAPIError.code` и `.http_status` позволяют различить, например, 409 `intent_conflict` (изменённое намерение), 409 `amount_capacity_exhausted` (заняты суммы), 503 `payment_not_ready` (выдача не готова), 401 недействительного права и 404 для неизвестного/чужого номера. После временного отказа показывайте отсутствие выдачи, а не фиктивный адрес. Тексты ошибок не содержат заголовков, тела ответа или токена.
- GET читает состояние счёта, а не доставку webhook. Обработчик проверяет подпись, сверяет сохранённый счёт и записывает одно зачисление **перед HTTP 200**. Храните исходные реквизиты и версию ключа. Используйте отдельные примеры для [USD v1](../../examples/merchant-v1/README.md) и [MANUAL v2 с подписанным callback v3](../../examples/merchant-manual-fiat/README.md). Не зачисляйте деньги по одному GET, ссылке checkout или сообщению бота.

SDK не выдаёт ключи, не меняет проекты/кошельки, не ищет историю, не отменяет/не редактирует счета, не выполняет переводы/возвраты и не отправляет вебхуки. Настройки проекта и отдельные экраны отчётности остаются в кабинете.

## Проверка без реальных заказов

```sh
PYTHONPATH=sdk/python/src python3 -B -m unittest discover -s sdk/python/tests -v
PYTHONPATH=sdk/python/src python3 -B -m unittest discover -s examples/merchant-manual-fiat -v
```

Транспортные тесты используют одноразовый сертификат от OpenSSL и сервер только на loopback. Не требуют магазина, токена Huetix, RPC, денег или доступа к стенду. Они проверяют клиентский контракт, а не зачисление реального платежа.


## Проверка MANUAL paid-v3

`from huetix_sdk import verify_manual_paid_v3` импортирует проверку подписанного
сырого тела. Передайте `verify_manual_paid_v3(body, project=project_id,
key_version=saved_key_version, key=signing_key_bytes, saved=saved_invoice)` с
данными из доверенной конфигурации и сохранённого счёта. Успешный результат
содержит ID события, точную цену и SHA-256 исходного тела. Зафиксируйте кредит и
идентичность доставки в одной транзакции магазина до HTTP 200.
[Пример привязки и обработки](../../examples/merchant-manual-fiat/README.md).


Для Bitcoin/Litecoin вызовите `client.create_utxo_order(external_order_id=ref,
money=price, project_id=project, network=network, address=recipient,
callback_version=version)`. Передавайте версию ключа десятичной строкой,
например `"7"`. SDK проверяет закреплённого получателя и точные суммы.
`fresh_checkout()` возвращает ссылку только для нового ожидающего счёта.
До показа ссылки сохраните счёт, версию подписи и локальную привязку.
Функции `verify_paid_utxo` и `verify_paid_v1` принимают те же именованные
параметры привязки, что `verify_manual_paid_v3`, и возвращают данные для
единственной транзакции зачисления. Ключ и версия выбираются по сохранённому
счёту в проекте, заданном точным маршрутом магазина.
