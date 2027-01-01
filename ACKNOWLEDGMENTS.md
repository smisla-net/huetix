# История Huetix и благодарности

[Русский](#русский) · [English](#english) · [简体中文](#简体中文)

## Русский

В октябре 2026 года мы начали работать с кодом [BEpusdt](https://github.com/v03413/BEpusdt). Отправной точкой была [версия от 3 августа 2026 года](https://github.com/v03413/BEpusdt/tree/4d88040fd4096e77e8fb9ad2650e775753a977b6). Спасибо [v03413](https://github.com/v03413) и [всем участникам BEpusdt](https://github.com/v03413/BEpusdt/graphs/contributors), которые опубликовали и развивали этот проект.

В Huetix мы изменили обработку счетов и доставку уведомлений магазину, разделили данные проектов, создали кабинет владельца и страницу оплаты на React. Для интеграции с магазинами мы подготовили [SDK и примеры](docs/api/README.md). У Huetix свой план развития и свои выпуски. По вопросам работы Huetix обращайтесь к команде Huetix.

С 1 января 2027 года исходники, список выпусков и ссылки в SDK ведут в [smisla-net/huetix](https://github.com/smisla-net/huetix). Путь модуля Go для магазинов — `github.com/smisla-net/huetix/sdk/go`. Формат подписанных уведомлений сохранён.

## Условия этой версии

Исходное уведомление в интерфейсе BEpusdt — «© BEpusdt. All rights reserved.»

Код BEpusdt опубликован по [GNU GPL v3](https://github.com/v03413/BEpusdt/blob/4d88040fd4096e77e8fb9ad2650e775753a977b6/LICENSE). Команда Huetix внесла изменения в октябре — декабре 2026 года. На эту версию Huetix распространяется [GNU GPL v3](LICENSE). У сторонних компонентов сохраняются собственные условия.

## Другие проекты, которые мы используем

- [Исходный веб-шаблон](frontend/LICENSE), [COSS UI и Origin UI](frontend/vendor/UI-COMPONENTS-LICENSE).
- [Web3 Icons](frontend/vendor/WEB3ICONS-LICENSE.txt), [флаги HatScripts](frontend/src/assets/rate-fiat-flags/LICENSE.md), [Lucide](frontend/vendor/licenses/lucide-react-LICENSE.txt) и [Inter](frontend/vendor/licenses/fontsource-variable-inter-LICENSE.txt).
- Генератор QR-кодов [Project Nayuki](backend/gateway/orderhttp/compatible/qr.mjs). Текст MIT сохранён в начале файла.
- Интерфейс справки использует материалы [Solo VPS](tools/huetix-guide-site/SOLO-VPS-LICENSE) и [COSS UI](tools/huetix-guide-site/COSS-LICENSE).
- [Уведомления о других компонентах интерфейса](frontend/vendor/licenses/).

[Компоненты, авторы и полные тексты лицензий](THIRD_PARTY_NOTICES.md)

## English

The original BEpusdt interface displayed “© BEpusdt. All rights reserved.”

In October 2026 we started from the [3 August 2026 revision of BEpusdt](https://github.com/v03413/BEpusdt/tree/4d88040fd4096e77e8fb9ad2650e775753a977b6). We thank [v03413](https://github.com/v03413) and [the other BEpusdt contributors](https://github.com/v03413/BEpusdt/graphs/contributors) for sharing their work under [GNU GPL v3](https://github.com/v03413/BEpusdt/blob/4d88040fd4096e77e8fb9ad2650e775753a977b6/LICENSE).

From October through December 2026, the Huetix team changed invoice processing and notification delivery, isolated each project’s data, built the dashboard and checkout in React, and prepared the [SDKs and examples](docs/api/README.md). The Huetix team maintains and supports this version. As of 1 January 2027, source, release listings and SDK links point to [smisla-net/huetix](https://github.com/smisla-net/huetix). The merchant Go module is `github.com/smisla-net/huetix/sdk/go`. Signed notifications keep the existing wire format.

[GNU GPL v3](LICENSE) applies to this release. The web template, UI components, icons, fonts, QR generator and guide retain their respective notices and licenses. See the [complete list of components and licenses](THIRD_PARTY_NOTICES.md).

## 简体中文

BEpusdt 原始界面的版权声明为“© BEpusdt. All rights reserved.”

2026 年 10 月，我们以 [BEpusdt 于 2026 年 8 月 3 日的版本](https://github.com/v03413/BEpusdt/tree/4d88040fd4096e77e8fb9ad2650e775753a977b6) 为起点。感谢 [v03413](https://github.com/v03413) 和 [BEpusdt 的其他贡献者](https://github.com/v03413/BEpusdt/graphs/contributors)根据 [GNU GPL v3](https://github.com/v03413/BEpusdt/blob/4d88040fd4096e77e8fb9ad2650e775753a977b6/LICENSE) 分享代码。

2026 年 10 月至 12 月，Huetix 团队调整了账单处理和通知投递流程，隔离了各项目的数据，用 React 开发了控制台和收银台，并提供了 [SDK 和示例](docs/api/README.md)。本版本由 Huetix 团队维护并提供支持。自 2027 年 1 月 1 日起，源代码、版本列表和 SDK 链接均指向 [smisla-net/huetix](https://github.com/smisla-net/huetix)。商户端 Go 模块路径为 `github.com/smisla-net/huetix/sdk/go`。签名通知格式保持不变。

本版本采用 [GNU GPL v3](LICENSE)。网页模板、界面组件、图标、字体、二维码生成器和帮助文档均保留各自的声明和许可条款。详见[组件和许可证清单](THIRD_PARTY_NOTICES.md)。
