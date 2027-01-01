# Merchant SDK 0.0.1 (бета)

Выберите [Go](../../sdk/go/README.md), [Python](../../sdk/python/README.md) или [JavaScript / TypeScript](../../sdk/typescript/README.md). Устанавливайте из одной версии исходников Huetix. Серверу магазина нужны точный HTTPS-адрес checkout/API, ожидаемый ID проекта и токен проекта. Настройте их в окружении сервера. Для первого подключения достаточно `orders:read`, для создания нужен `orders:create`. Подписанные события используют отдельный ключ, привязанный к счёту.

| Публичная операция | Go | Python | JavaScript / TypeScript |
| --- | --- | --- | --- |
| `GET /api/merchant/v1/connection` | `ConfirmProject` | `confirm_project` | `confirmProject` |
| `POST /api/merchant/v1/order` | `Client.CreateOrder` | `HuetixClient.create_order` | `HuetixClient.createOrder` |
| `GET /api/merchant/v1/order` | `Client.GetOrder` | `HuetixClient.get_order` | `HuetixClient.getOrder` |
| `POST /api/merchant/v2/order` | `ManualFiatClient.CreateOrder` | `ManualFiatClient.create_order` | `ManualFiatClient.createOrder` |
| `GET /api/merchant/v2/order` | `ManualFiatClient.GetOrder` | `ManualFiatClient.get_order` | `ManualFiatClient.getOrder` |

Для v2 с выбранным оператором историческим профилем фиксированного RUB используйте явную пару `CreateLegacyRUBOrder` / `GetLegacyRUBOrder` (Go), `create_legacy_rub_order` / `get_legacy_rub_order` (Python), `createLegacyRubOrder` / `getLegacyRubOrder` (JavaScript / TypeScript). Клиенты проверяют пару схемы и профиля callback из [Merchant API](README.md#выберите-один-режим). Правильный метод определяется сохранённым профилем заказа и конфигурацией установки. В общем MANUAL v2 тоже есть RUB.

## Первый вызов

После [локальной установки Python SDK](../../sdk/python/README.md#установка-из-исходников) выполните один запрос без счёта:

```python
import os
from huetix_sdk import HuetixClient

merchant = HuetixClient(os.environ["HUETIX_CHECKOUT_ORIGIN"], os.environ["HUETIX_READ_TOKEN"])
merchant.confirm_project(os.environ["HUETIX_EXPECTED_PROJECT"])
```

Затем прочитайте известный внешний номер через `get_order` и сверьте `trade_id` с вашей БД. Для создания сначала сохраните неизменяемое намерение, включая профиль API, метод, `payment_contract` при необходимости и точную цену строкой. Используйте `create_order` один раз с этим намерением, например `create_order(external_order_id=saved_reference, money="12.30")` для v1 USDT/BSC. Сохраните ответ и подтверждённую оператором версию ключа до выдачи ссылки. Для TON сохраните обязательный memo и используйте контракт `ton-memo-v1`.

SDK сохраняет точные суммы строками, различает POST 201, повтор 200 и чтение, возвращает безопасный код ошибки и проверенный `X-Request-ID` при наличии. При неопределённом результате сначала прочитайте тот же внешний номер. Сохраните проект, профиль, номер и все исходные параметры даже при GET 404. [Правила восстановления](merchant-payment-check.md#если-неизвестно-создался-ли-счёт).

## Подключение AI-агента

Передайте агенту этот файл, README выбранного SDK, доверенный origin и ожидаемый проект ID. Подключите отдельную серверную настройку для токена только с `orders:read`. Попросите агента выполнить локальные проверки, вызвать подтверждение проекта и при наличии сохранённых идентификаторов прочитать один заказ и сверить его `trade_id`. Поручайте создание отдельной задачей на тестовом проекте с явным неизменяемым намерением. В отчёте достаточно результата, кода ошибки и `X-Request-ID`. Ключи, raw callback и checkout-ссылку храните в серверном контуре.

## События и отдельные возможности

- **USD v1 BSC USDT.** Готовая граница проверки и подтверждения события в [Go](../../sdk/go/CALLBACK-V1.md) и [JavaScript / TypeScript](../../sdk/typescript/README.md#обычный-подписанный-callback-merchant-v1). В Python для этой же подписи используйте `verify_paid_v1` и транзакцию собственного хранилища. [Python-пример](../../examples/merchant-v1/README.md#2-разделяйте-зачисление-и-подтверждение-доставки) показывает запись кредита и ответ на повтор.
- **MANUAL paid-v3 BSC USDT.** Во всех трёх SDK есть проверка подписи по исходным байтам и сохранённой привязке. Сопоставьте подписанное событие со счётом, запишите одно зачисление и отпечаток события в транзакции магазина, подтвердите после известного COMMIT. [Пример магазина](../../examples/merchant-manual-fiat/README.md).
- **Bitcoin и Litecoin.** Обычные v1 create/read используют `bitcoin-v1` и `litecoin-v1`. Для выдачи с заранее настроенным получателем используйте `CreateUTXOOrder` (Go), `create_utxo_order` (Python) или `createUTXOOrder` (JavaScript / TypeScript). Передайте доверенные настройки проекта, сети, адреса и версии ключа. При выдаче SDK проверит подтверждение получателя, а подписанные UTXO-события проверяются отдельными операциями по сохранённой привязке счёта.
- **Исторический RUB paid-v2 и прочие профили событий.** Выбирайте реализацию по закреплённому контракту события. Совпадение валюты или состояние paid при GET не даёт основания для зачисления.
- **Кабинет, отчёты, управление платёжными ссылками и сети.** Эти возможности имеют собственные контракты и полномочия. Для Merchant SDK используйте API checkout с токеном проекта. [Другие сценарии Huetix](README.md).

## Сборка и проверка

Команды из корня одной копии исходников:

```sh
mkdir -p dist
python -m pip wheel --no-deps --wheel-dir dist ./sdk/python
npm pack --offline --ignore-scripts --pack-destination "$PWD/dist" ./sdk/typescript
(cd sdk/go && go test -p 2 ./...)
PYTHONPATH=sdk/python/src python -m unittest discover -s sdk/python/tests
(cd sdk/typescript && npm test)
```

Устанавливайте wheel `huetix_sdk-0.0.1-py3-none-any.whl` через `python -m pip install --no-deps <путь>`, архив `huetix-merchant-sdk-0.0.1.tgz` через `npm install --offline --ignore-scripts <путь>`. Для Python-сборки без сети используйте окружение с setuptools ≥77.0.3 и wheel и добавьте `--no-index --no-build-isolation`. Go подключается из каталога `sdk/go` через локальный `replace` и `require … v0.0.1`. Публикация в реестр пакетов для этой установки не нужна.
