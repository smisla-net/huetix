<p align="center">
  <a href="https://github.com/smisla-net/huetix/releases/tag/v0.0.1"><img src="docs/media/huetix.svg" width="100%" alt="Huetix 0.0.1 · Бета"></a>
</p>

<p align="center">
  <a href="https://smisla.net/"><img src="docs/media/smisla-mark.svg" width="22" height="22" align="top" alt="">&nbsp;<strong>смысла.нет</strong></a><br>
  <strong>Русский</strong> &nbsp;·&nbsp; <a href="README.en.md">English</a> &nbsp;·&nbsp; <a href="README.zh-CN.md">简体中文</a>
</p>

<p align="center">
  <a href="https://github.com/smisla-net/huetix/releases"><img src="https://img.shields.io/github/v/release/smisla-net/huetix?include_prereleases&amp;style=flat&amp;label=%D0%B1%D0%B5%D1%82%D0%B0&amp;labelColor=242423&amp;color=c52f12" alt="Выпуски на GitHub"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/%D0%BB%D0%B8%D1%86%D0%B5%D0%BD%D0%B7%D0%B8%D1%8F-GPL--3.0-c52f12?style=flat&amp;labelColor=242423" alt="Лицензия GPL-3.0"></a>
</p>

<p align="center">
  <strong><a href="https://demo.huetix.smisla.net/">💳&nbsp;Демо</a></strong> &nbsp;·&nbsp; <a href="https://docs.huetix.smisla.net/ru/">📚&nbsp;Документация</a>
</p>

<p align="center">
  <a href="deploy/README.md">🚀&nbsp;Установка</a> &nbsp;·&nbsp; <a href="LICENSE">⚖️&nbsp;Лицензия</a>
</p>

# Huetix · Приём платежей

**Huetix** выставляет счета, проверяет переводы в шести сетях и сообщает магазину об оплате. Деньги поступают прямо на ваш кошелёк. Для приёма нужен только публичный адрес. Приватные ключи остаются у вас.

> [!IMPORTANT]
> **Бета 0.0.1.** Huetix пока не прошёл полноценную проверку на реальных магазинах. Возможны ошибки. До запуска проверьте весь путь от счёта до выдачи товара, повторную доставку уведомлений и восстановление из копии.

<a href="https://demo.huetix.smisla.net/">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/media/demo.png">
    <img src="docs/media/demo-light.png" width="1440" alt="Обзор Huetix с графиком поступлений за неделю, ожидающими счетами и балансами кошельков">
  </picture>
</a>

## От ссылки до оплаты

Укажите цену в кабинете или отправьте заказ через API. Покупатель увидит сеть, точную сумму и QR-код. По той же ссылке он сможет проверить статус оплаты. В карточке заказа вы увидите перевод и результат доставки вебхука.

<p align="center">
  <a href="docs/media/link.png"><img src="docs/media/link.png" width="32%" alt="Создание ссылки на оплату 39,90 USD в кабинете"></a>
  <a href="docs/media/receipt.png"><img src="docs/media/receipt.png" width="32%" alt="Квитанция с QR-кодом после оплаты 39,90 USDT в сети BNB Smart Chain"></a>
  <a href="docs/media/order.png"><img src="docs/media/order.png" width="32%" alt="Карточка заказа с подтверждением зачисления 39,90 USDT"></a>
</p>

**[Демо без регистрации](https://demo.huetix.smisla.net/)** · Откройте **Заказы** и выберите закреплённый пример. В карточке видны сумма, этапы обработки и статус уведомлений. Для знакомства с интерфейсом достаточно примеров. Не переводите деньги.

## Сети и валюты

| Сеть | Приём платежей | Источник данных |
| :--- | :--- | :--- |
| BNB Smart Chain | USDT, USDC, BNB | BSC RPC |
| Ethereum | USDT, USDC, ETH | Ethereum RPC |
| TRON | USDT, TRX | TronGrid |
| TON | USDT, TON | TON Center |
| Bitcoin | BTC | Автоматически или свой Bitcoin Core |
| Litecoin | LTC | Автоматически или свой Litecoin Core |

Для каждого проекта можно выбрать свои адреса, способы оплаты, курсы и права сотрудников. Для TON покупателю нужен также комментарий из счёта. [Как Huetix сопоставляет переводы со счетами](docs/capabilities.md)

**Доступность BTC и LTC в бета 0.0.1.** Если два источника не подтверждают одни и те же данные о сети или сканер отстаёт, Huetix временно приостанавливает новые счета в этой сети. Пауза может затянуться, если один из источников перестал обновляться. Для LTC стандартная установка сверяет [ccnodes](https://ccnodes.net/explorer/litecoin/api) и [RpcNode](https://rpcnode.dev/rpc/litecoin). Свой Core по HTTPS может уменьшить зависимость от публичного источника полных блоков, но сверка с автоматическими источниками сохраняется.

В **Настройки → Сети** откройте Bitcoin или Litecoin и проверьте **Последний обработанный блок** и **Последнюю проверку**. Дождитесь, пока сканер догонит сеть, или предложите другой способ для нового заказа. Если покупатель уже отправил деньги, сохраните идентификатор транзакции и проверьте исходный счёт. Не просите платить повторно. [Устранение проблем с оплатой](https://docs.huetix.smisla.net/ru/diagnostics/#step-4)

## Запуск на своём сервере

Для установки нужны Linux amd64, Docker Engine с хранилищем образов containerd, Compose v2, Bash, OpenSSL, HTTPS-прокси и два домена. В [выпуске 0.0.1](https://github.com/smisla-net/huetix/releases/tag/v0.0.1) выберите **Huetix-0.0.1.zip**. Внутри есть готовый образ, исходники и три SDK. Архив **Source code** содержит только исходники.

1. Сверьте контрольную сумму ZIP, распакуйте архив и откройте **START.md**. Образ Huetix загрузится с диска. Для PostgreSQL понадобится доступ к Docker Hub. Если используете свой реестр, следуйте [инструкции для реестра](deploy/README.md).
2. Войдите в кабинет по пути `/login`. В **Настройки → Сети** [выберите и проверьте RPC](docs/operator/rpc.md), затем [создайте проект](docs/operator/README.md).
3. Включите способ оплаты и выставьте первый счёт. Сверьте адрес, сеть и сумму. Перед приёмом денег проверьте зачисление и [восстановление из копии](docs/operator/backup.md).

<details>
<summary>Как проверить запуск и найти причину ошибки</summary>

В каталоге с `compose.yaml` выполните

```sh
docker compose ps --all
```

У `db` и `gateway` должен появиться статус `healthy`. Контейнеры `prepare` и `migrate` выполняют разовые задачи и завершаются с кодом `0`.

Если кабинет открывается, а счёт не создаётся, [проверьте источник и курс](docs/operator/troubleshooting.md). Если деньги уже отправлены, [сверьте перевод с исходным счётом](docs/api/merchant-payment-check.md). Не просите покупателя платить повторно.

</details>

[Сборка из исходников](BUILDING.md) · [Встроенная справка](docs/operator/documentation.md) · [Обновление](docs/operator/updates.md) · [История изменений](CHANGELOG.md)

### Какой сервер выбрать

Для небольшого магазина с внешними RPC начните с **2 vCPU, 2 ГиБ памяти и 10 ГиБ свободного места**. Учитывайте рост базы и резервных копий. Собственные узлы блокчейнов потребуют отдельных ресурсов.

| Включённые способы оплаты | Память | CPU одного ядра | Ответы RPC за 2 мин |
| --- | ---: | ---: | ---: |
| Без проектов | 101 МиБ | 4,4% | — |
| BSC · USDT и USDC | 103 МиБ | 6,4% | 37 КиБ |
| BSC · USDT, USDC и BNB | 106 МиБ | 7,2% | 25,4 МиБ |
| Ethereum · USDT, USDC и ETH | 103 МиБ | 3,3% | 1,37 МиБ |

Измерили Huetix вместе с PostgreSQL на тестовых сетевых данных без продаж. **BNB и ETH требуют чтения полных блоков** даже в ожидании первого счёта. Проверьте лимиты и трафик провайдера. [Условия замера](docs/operator/README.md#ресурсы-сервера)

## Подключение магазина

Начните с [проверки доступа](examples/merchant-v1/README.md) без создания счёта. После подтверждения перевода Huetix отправит подписанное уведомление. Сохраните результат перед ответом и обрабатывайте повторную доставку одного события только один раз.

| Задача | Руководство |
| :--- | :--- |
| Выставлять счета из магазина | [Merchant API](docs/api/README.md) · [Пример с ручным курсом](examples/merchant-manual-fiat/README.md) |
| Принимать уведомления по ссылкам из кабинета | [Платёжные ссылки и подпись вебхука](docs/api/paylink-v2.md) |
| Подключить SDK | [Python](sdk/python/README.md) · [JavaScript и TypeScript](sdk/typescript/README.md) · [Go](sdk/go/README.md) |
| Проверить покрытие API или поручить интеграцию агенту | [Операции, проверка проекта и обработка ошибок](docs/api/sdk.md) |

<details>
<summary>Карта репозитория</summary>

- **Установка** · [deploy](deploy/README.md) — запуск и настройка сервера. [docs/operator](docs/operator/README.md) — руководство владельца.
- **Интеграция** · [docs/api](docs/api/README.md) — запросы и уведомления. [sdk](sdk) — клиенты для трёх языков. [examples](examples) — примеры для магазина.
- **Приложение** · [backend](backend) — счета, наблюдение за сетями и зачисления. [frontend](frontend) — кабинет и страница оплаты.
- **Проверка и сборка** · [tests](tests) — сквозные сценарии. [tools/huetix-guide-site](tools/huetix-guide-site/README.md) — сборка справки.

</details>

---

**[smisla.net](https://smisla.net/)** · [Huetix на GitHub](https://github.com/smisla-net/huetix) · Go, PostgreSQL, React, TypeScript и [COSS UI](frontend/vendor/UI-COMPONENTS-LICENSE)

## Как появился Huetix

Huetix начинался с доработки [BEpusdt](https://github.com/v03413/BEpusdt). Мы благодарны [автору и участникам проекта](https://github.com/v03413/BEpusdt/graphs/contributors) за код, с которого начали работу.

К 30 декабря 2026 года история закрытой ветки Huetix насчитывала **6 074 коммита**. Из них 668 мы унаследовали от [BEpusdt](https://github.com/v03413/BEpusdt/tree/4d88040fd4096e77e8fb9ad2650e775753a977b6), ещё 5 406 добавили после ответвления. История этого репозитория начинается с бета-версии 0.0.1.

Со временем Huetix вырос в самостоятельный продукт. Мы заново разработали кабинет и страницу оплаты, изменили обработку платежей и добавили SDK для Go, Python и TypeScript. Сегодня мы сами определяем, как развивается Huetix, выпускаем обновления и отвечаем за поддержку.

[История и благодарности](ACKNOWLEDGMENTS.md) · [GNU GPL v3](LICENSE) · [Лицензия веб-шаблона](frontend/LICENSE)
