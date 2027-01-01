# Huetix 0.0.1 · Beta

[Русский](#русский) · [English](#english) · [简体中文](#简体中文)

## Русский

**1 января 2027 года.** Подготовлен первый тестовый комплект Huetix. Полная проверка с реальными переводами в двух магазинах пока не завершена. Для знакомства используйте изолированный стенд и тестовые данные.

- С 1 января 2027 года исходники, список выпусков и ссылки в SDK ведут в [smisla-net/huetix](https://github.com/smisla-net/huetix). Путь модуля Go для магазинов — `github.com/smisla-net/huetix/sdk/go`. Формат подписанных уведомлений сохранён.
- Один образ обслуживает кабинет владельца и страницу оплаты. [Docker Compose](deploy/compose.yaml) запускает Huetix с PostgreSQL.
- Поддерживаются [шесть сетей](docs/capabilities.md). Источники данных общие для установки. Адреса и способы оплаты настраиваются отдельно в каждом проекте.
- [Merchant API](docs/api/README.md) позволяет работать со счетами, [ссылками с выбором способа оплаты](docs/api/paylink-v2.md) и квитанциями.
- [Финансовые отчёты](docs/api/project-report.md) показывают точные суммы по сети и активу. Доступен экспорт в CSV и JSON.
- В [справке](docs/operator/documentation.md) на трёх языках описаны проверка истории BSC и действия при отставании источника. Исправлен поиск по разделам без примеров команд. [Гостевой кабинет](docs/operator/demo.md) работает в отдельной установке.

[Установка](deploy/README.md) · [Обновление](BUILDING.md#versioning) · [Резервные копии](docs/operator/backup.md) · [История BEpusdt и благодарности](ACKNOWLEDGMENTS.md) · [Лицензия](LICENSE)

## English

**1 January 2027.** The first Huetix beta kit is ready for testing. End-to-end verification with real transfers to two stores is still pending. Start with synthetic data in an isolated environment.

- As of 1 January 2027, source, release listings and SDK links point to [smisla-net/huetix](https://github.com/smisla-net/huetix). The merchant Go module is `github.com/smisla-net/huetix/sdk/go`. Signed notifications keep the existing wire format.
- One image serves the owner dashboard and checkout. [Docker Compose](deploy/compose.yaml) runs Huetix with PostgreSQL.
- Huetix supports [six networks](docs/capabilities.md). Data sources apply to the entire installation. Each project has its own addresses and payment methods.
- The [Merchant API](docs/api/README.md) supports invoices, [links with payment method selection](docs/api/paylink-v2.md) and receipts.
- [Financial reports](docs/api/project-report.md) show exact amounts by network and asset. CSV and JSON exports are available.
- The [guide](docs/operator/documentation.md) covers BSC history checks and recovery from provider lag in three languages. Search now handles sections without command examples. The [guest dashboard](docs/operator/demo.md) runs on a separate installation.

[Installation](deploy/README.md) · [Updates](BUILDING.md#versioning) · [Backups](docs/operator/backup.md) · [BEpusdt history and acknowledgements](ACKNOWLEDGMENTS.md) · [License](LICENSE)

## 简体中文

**2027 年 1 月 1 日。** Huetix 首个测试版安装包已准备好。面向两家商店的真实转账端到端验证尚未完成。请先在隔离环境中使用模拟数据测试。

- 自 2027 年 1 月 1 日起，源代码、版本列表和 SDK 链接均指向 [smisla-net/huetix](https://github.com/smisla-net/huetix)。商户端 Go 模块路径为 `github.com/smisla-net/huetix/sdk/go`。签名通知格式保持不变。
- 同一个镜像提供所有者后台和收银台。[Docker Compose](deploy/compose.yaml) 可运行 Huetix 和 PostgreSQL。
- 支持[六个网络](docs/capabilities.md)。整个实例共用数据源，每个项目可单独设置地址和支付方式。
- [商户 API](docs/api/README.md) 支持账单、[可选择支付方式的链接](docs/api/paylink-v2.md)和回执。
- [财务报告](docs/api/project-report.md) 按网络和资产显示精确金额，可导出 CSV 和 JSON。
- 三语[帮助文档](docs/operator/documentation.md) 说明了如何检查 BSC 历史数据及处理数据源滞后。搜索功能现已支持没有命令示例的章节。[访客后台](docs/operator/demo.md) 在独立实例中运行。

[安装](deploy/README.md) · [更新](BUILDING.md#versioning) · [备份](docs/operator/backup.md) · [BEpusdt 历史与致谢](ACKNOWLEDGMENTS.md) · [许可证](LICENSE)
