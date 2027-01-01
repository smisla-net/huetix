// The embedded and standalone guide use the same locale, topic and section
// fragments. Search and navigation never need an application session.
const languages = ['ru', 'en', 'zh-Hans'];
const labels = {
  title: ['Документация', 'Documentation', '使用文档'],
  search: ['Поиск по руководству', 'Search the guide', '搜索文档'],
  none: ['Ничего не найдено. Попробуйте «TON» или «вебхук».', 'No matches. Try “TON” or “webhook”.', '未找到结果。试试“TON”或“回调”。'],
  menu: ['Содержание', 'Contents', '目录'],
  dark: ['Тёмная тема', 'Dark theme', '深色主题'],
  light: ['Светлая тема', 'Light theme', '浅色主题'],
  previous: ['Предыдущая статья', 'Previous article', '上一篇'],
  next: ['Следующая статья', 'Next article', '下一篇'],
  outline: ['На этой странице', 'On this page', '本页内容'],
  permalink: ['Ссылка на раздел', 'Section link', '章节链接'],
  openSearch: ['Поиск', 'Search', '搜索'],
  close: ['Закрыть поиск', 'Close search', '关闭搜索'],
  language: ['Язык', 'Language', '语言'],
  skip: ['К статье', 'Skip to article', '跳到正文'],
  openDemo: ['Открыть демо', 'Open demo', '打开演示'],
  copy: ['Копировать', 'Copy', '复制'],
  copied: ['Скопировано', 'Copied', '已复制'],
  copyFailed: ['Выделите и скопируйте код вручную.', 'Select and copy the code manually.', '请选中代码并手动复制。'],
  licenseTitle: ['О программе и лицензии', 'About and license', '关于与许可证'],
  licenseTerms: ['Исходный проект © BEpusdt, v03413 и участники. Изменения © 2026–2027, участники Huetix. Вы можете распространять программу по GNU GPLv3. Гарантии отсутствуют в пределах, допускаемых законом. Полный текст лицензии находится в файле LICENSE комплекта исходников.', 'Original project © BEpusdt, v03413 and contributors. Changes © 2026–2027 Huetix contributors. You may redistribute this software under GNU GPLv3. There is no warranty to the extent permitted by law. See LICENSE in the source package for the full terms.', '原项目 © BEpusdt、v03413 及其他贡献者。修改部分 © 2026–2027 Huetix 贡献者。您可以按照 GNU GPLv3 的条款再分发本软件。在法律允许的范围内，本软件不提供任何担保。许可证全文见源码包中的 LICENSE 文件。'],
  studio: ['Проект студии смысла.нет', 'A project by smisla.net studio', 'smisla.net 工作室出品'],
  beta: ['0.0.1 · Бета', '0.0.1 · Beta', '0.0.1 · 测试版'],
  betaNotice: ['Huetix пока не прошёл полноценную проверку на реальных магазинах. Возможны ошибки. Перед запуском проверьте свой сценарий от счёта до подтверждения и уведомления.',
    'Huetix has yet to undergo full testing in live stores. Bugs are possible. Before going live, check your flow from invoice to confirmation and notification.',
    'Huetix 尚未在真实店铺中进行完整验证，可能存在错误。正式使用前，请检查从开单、确认到通知的完整流程。'],
  resources: ['Ресурсы Huetix', 'Huetix resources', 'Huetix 资源'],
  getting: ['Начало работы', 'Getting started', '快速入门'],
  payments: ['Приём платежей', 'Accepting payments', '收款'],
  ops: ['Работа с Huetix', 'Operations', '日常管理'],
  technical: ['Технический раздел', 'Technical reference', '技术参考'],
};
const topics = [
  {
    slug: 'overview', group: 'getting',
    title: ['Знакомство', 'Meet Huetix', '认识 Huetix'],
    lead: ['Принимайте криптоплатежи на свой кошелёк. Создайте ссылку в кабинете или подключите магазин, чтобы выставлять счета автоматически.',
      'Accept crypto payments into your own wallet. Create a link in the dashboard or connect a store to issue invoices automatically.',
      '将加密货币直接收至自己的钱包。可在后台创建付款链接，也可接入商店自动开单。'],
    related: ['install', 'start', 'demo', 'staff'],
    steps: [
      [['Разверните у себя', 'Run it on your server', '自行部署'],
       ['Администратор настраивает Huetix, PostgreSQL и два HTTPS-домена. После первого входа владелец заводит проекты для магазинов и выбирает способы оплаты.',
        'An administrator sets up Huetix, PostgreSQL and two HTTPS domains. After signing in, the owner creates store projects and chooses payment methods.',
        '管理员配置 Huetix、PostgreSQL 和两个 HTTPS 域名。首次登录后，所有者创建店铺项目并选择支付方式。']],
      [['Выставьте счёт', 'Issue an invoice', '开出账单'],
       ['Отправьте покупателю ссылку или покажите QR-код. В заказе видно, сколько отправить, подтверждён ли перевод и получил ли магазин вебхук.',
        'Send the buyer a link or show them the QR code. The order shows the amount, transfer confirmation and store webhook status.',
        '向买家发送链接或展示二维码。在订单中查看应付金额、转账确认情况以及商店回调状态。']],
      [['Посмотрите кабинет', 'Explore the dashboard', '体验后台'],
       ['Попробуйте гостевое демо, чтобы познакомиться с заказами, настройками и страницей оплаты.',
        'Use the guest demo to explore orders, settings and checkout.',
        '通过访客演示了解订单、设置及付款页面。']],
      [['Подключите команду', 'Bring in your team', '添加团队成员'],
       ['Дайте сотруднику доступ к одному проекту. Он сможет просматривать заказы, отвечать покупателям или совмещать обе задачи в зависимости от прав.',
        'Grant staff access to one project. Their role determines whether they can look up orders, reply to buyers, or do both.',
        '授予员工单个项目的权限。根据角色，他们可查看订单、回复买家，或同时执行两项工作。']],
      [['Что изменилось после BEpusdt', 'Coming from BEpusdt', '从 BEpusdt 迁移'],
       ['Huetix использует PostgreSQL и разделяет магазины по проектам с отдельными реквизитами, ключами и правами. Набор сетей и форматы интеграции отличаются. Для закрытых заказов есть отдельный архив в «Настройки → Перенос BEpusdt». Открытые заказы завершайте в прежней системе.',
        'Huetix uses PostgreSQL and separates stores into projects with their own receiving details, keys and permissions. Supported networks and integration formats differ. Closed orders can go into a separate archive under Settings → BEpusdt migration. Finish open orders in the original system.',
        'Huetix 使用 PostgreSQL，每个店铺项目独立配置收款信息、密钥和权限。支持的网络和集成格式也有变化。可在“设置 → BEpusdt 迁移”中单独归档已关闭的订单，未结订单继续在原系统处理。']],
    ],
  },
  {
    slug: 'install', group: 'getting',
    related: [null, null, null, null, 'start'],
    title: ['Установка Huetix', 'Install Huetix', '安装 Huetix'],
    lead: ['Нужны два домена с HTTPS, пустая база и один экземпляр gateway. В Compose закреплён PostgreSQL 18.7. Поддерживаются стабильные версии ветки 18 начиная с 18.6. После запуска проверьте ответ 200 у /readyz внутри сети установки.',
      'Use two HTTPS domains, an empty database and one gateway instance. Compose pins PostgreSQL 18.7. Stable PostgreSQL 18 releases from 18.6 onward are supported. After startup, check for HTTP 200 from /readyz on the internal network.',
      '请准备两个 HTTPS 域名、空数据库和一个网关实例。Compose 固定使用 PostgreSQL 18.7，支持 18.6 及之后的 18 系列稳定版。启动后在内部网络确认 /readyz 返回 HTTP 200。'],
    steps: [
      [['Образ и конфигурация', 'Image and configuration', '镜像与配置'],
       ['Укажите в ⟦HUETIX_IMAGE⟧ готовый образ из выбранного контейнерного реестра с неизменяемым digest и запишите полный SHA коммита этого образа в ⟦HUETIX_BUILD⟧. Пример для Docker Compose и шаги запуска находятся в ⟦deploy/compose.yaml⟧ и ⟦deploy/README.md⟧ из той же ревизии.',
        'Set ⟦HUETIX_IMAGE⟧ to a prebuilt image from your chosen container registry, pinned by its immutable digest. Set ⟦HUETIX_BUILD⟧ to the full source commit SHA for that image. See the Docker Compose example and startup instructions in ⟦deploy/compose.yaml⟧ and ⟦deploy/README.md⟧ from that revision.',
        '在 ⟦HUETIX_IMAGE⟧ 中指定所选容器镜像仓库中的预构建镜像，并使用不可变摘要固定镜像。在 ⟦HUETIX_BUILD⟧ 中填写该镜像对应的完整源码提交 SHA。请查阅同一修订版中的 ⟦deploy/compose.yaml⟧ 和 ⟦deploy/README.md⟧，其中包含 Docker Compose 示例和启动步骤。']],
      [['Домены', 'Domains', '域名'],
       ['Направьте оба HTTPS-домена через прокси на ⟦gateway:8080⟧ в той же сети. Задайте ⟦HUETIX_OWNER_ORIGIN⟧ для админки и ⟦HUETIX_CHECKOUT_ORIGIN⟧ для оплаты. Укажите https:// и имя хоста без порта и завершающего слеша.',
        'Route both HTTPS domains through a proxy on the same network as ⟦gateway:8080⟧. Set ⟦HUETIX_OWNER_ORIGIN⟧ for the dashboard and ⟦HUETIX_CHECKOUT_ORIGIN⟧ for checkout. Use https:// and a host without a port or trailing slash.',
        '让两个 HTTPS 域名通过同一网络中的代理转发到 ⟦gateway:8080⟧。⟦HUETIX_OWNER_ORIGIN⟧ 用于后台，⟦HUETIX_CHECKOUT_ORIGIN⟧ 用于付款。地址使用 https:// 和主机名，不带端口或末尾斜杠。']],
      [['Прокси и первый вход', 'Proxy and login', '代理与登录'],
       ['В ⟦HUETIX_PROXY_CIDRS⟧ укажите адрес доверенного прокси, с которого gateway получает запросы, с маской /32 или /128. Прокси должен передавать исходный ⟦Host⟧ и устанавливать ⟦X-Forwarded-Proto: https⟧. После запуска откройте ⟦/login⟧ на домене админки и войдите с ⟦HUETIX_OWNER_USERNAME⟧ и начальным паролем ⟦HUETIX_OWNER_PASSWORD⟧.',
        'Set ⟦HUETIX_PROXY_CIDRS⟧ to the trusted proxy IP as seen by the gateway, with /32 or /128. The proxy must preserve the original ⟦Host⟧ and set ⟦X-Forwarded-Proto: https⟧. After startup, open ⟦/login⟧ on the dashboard host and sign in with ⟦HUETIX_OWNER_USERNAME⟧ and the initial ⟦HUETIX_OWNER_PASSWORD⟧.',
        '将 ⟦HUETIX_PROXY_CIDRS⟧ 设为网关实际接收请求的可信代理 IP，并加上 /32 或 /128 掩码。代理须保留原始 ⟦Host⟧ 并设置 ⟦X-Forwarded-Proto: https⟧。启动后打开后台域名下的 ⟦/login⟧，使用 ⟦HUETIX_OWNER_USERNAME⟧ 和初始密码 ⟦HUETIX_OWNER_PASSWORD⟧ 登录。']],
      [['Восстановление доступа', 'Restore owner access', '恢复所有者访问权限'],
       ['Если вы потеряли доступ, выполните ⟦/usr/local/bin/huetix-recovery⟧ в контейнере gateway этой установки. Для Docker Compose запустите приведённую ниже команду из каталога установки на сервере. Вставьте строку ⟦hxowner_…⟧ целиком в форму восстановления на странице входа. Код действует 10 минут.',
        'If you lose access, run ⟦/usr/local/bin/huetix-recovery⟧ in this installation’s gateway container. With Docker Compose, run the example below from the installation directory on the server. Paste the entire ⟦hxowner_…⟧ line into the recovery form on the sign-in page. The code expires in 10 minutes.',
        '如果无法登录，请在当前安装的 gateway 容器中运行 ⟦/usr/local/bin/huetix-recovery⟧。使用 Docker Compose 时，请在服务器上的安装目录中运行以下示例命令。将完整的 ⟦hxowner_…⟧ 行粘贴到登录页的恢复表单中。验证码有效期为 10 分钟。'],
       'docker compose exec -T gateway huetix-recovery'],
      [['Быстрый запуск через Compose', 'Start with Compose', '使用 Compose 启动'],
       ['Скачайте ⟦deploy/init.sh⟧ и ⟦deploy/compose.yaml⟧ одной ревизии в отдельный каталог. Подставьте полную ссылку на проверенный Linux amd64 образ с digest, оба своих домена и адрес прокси. Скрипт создаст защищённый ⟦.env⟧ с параметрами установки. Сохраните его копию вне сервера.',
        'Copy ⟦deploy/init.sh⟧ and ⟦deploy/compose.yaml⟧ from the same revision into a new directory. Substitute the complete digest-pinned Linux amd64 image reference, both HTTPS origins and the proxy address. The script creates a protected ⟦.env⟧. Keep a copy off the server.',
        '将同一修订版的 ⟦deploy/init.sh⟧ 和 ⟦deploy/compose.yaml⟧ 放入单独目录。替换为完整的带摘要 Linux amd64 镜像地址、自己的两个 HTTPS 域名及代理地址。脚本会生成受保护的 ⟦.env⟧，请在服务器外保管副本。'],
       "bash init.sh 'registry.example.org/shop/huetix@sha256:…' https://admin.example.org https://pay.example.org 192.0.2.10/32\ndocker compose up -d --wait gateway\ndocker compose ps -a",
       ['Убедитесь, что ⟦db⟧ и ⟦gateway⟧ имеют статус healthy, а ⟦prepare⟧ и ⟦migrate⟧ завершились с кодом 0. Откройте кабинет и перейдите к первому счёту.',
        'Check that ⟦db⟧ and ⟦gateway⟧ are healthy and ⟦prepare⟧ and ⟦migrate⟧ exited with code 0. Sign in and create your first invoice.',
        '确认 ⟦db⟧ 和 ⟦gateway⟧ 健康，⟦prepare⟧ 和 ⟦migrate⟧ 以代码 0 退出。登录后台后创建第一张账单。']],
    ],
    note: ['Перед первым запуском задайте и сохраните четыре разных пароля: ⟦HUETIX_OWNER_PASSWORD⟧ для первого входа владельца, ⟦HUETIX_DB_ADMIN_PASSWORD⟧ для администратора БД, ⟦HUETIX_DB_MIGRATION_PASSWORD⟧ для миграций и ⟦HUETIX_DB_RUNTIME_PASSWORD⟧ для приложения.',
      'Before starting Huetix for the first time, set and save four distinct passwords: ⟦HUETIX_OWNER_PASSWORD⟧ for the first owner sign-in, ⟦HUETIX_DB_ADMIN_PASSWORD⟧ for database administration, ⟦HUETIX_DB_MIGRATION_PASSWORD⟧ for migrations, and ⟦HUETIX_DB_RUNTIME_PASSWORD⟧ for the application.',
      '首次启动前请设置并保存四个不同的密码：⟦HUETIX_OWNER_PASSWORD⟧ 用于所有者首次登录，⟦HUETIX_DB_ADMIN_PASSWORD⟧ 用于管理数据库，⟦HUETIX_DB_MIGRATION_PASSWORD⟧ 用于数据库迁移，⟦HUETIX_DB_RUNTIME_PASSWORD⟧ 用于应用运行。'],
  },
  {
    slug: 'start', group: 'getting',
    title: ['Первый платёж', 'Your first payment', '第一笔收款'],
    related: ['networks', 'project', 'orders', 'diagnostics'],
    lead: ['Выставьте счёт и проверьте оплату в заказе. Магазин и вебхук необязательны.',
      'Issue an invoice and track payment in Orders. A store and webhook are optional.',
      '创建账单并在订单中查看付款。商店和回调均为可选项。'],
    steps: [
      [['Настройте сеть', 'Connect a network', '配置网络'],
       ['Откройте «Настройки → Сети». Выберите одну сеть и сохраните источник данных. Для первого проекта хватит одного способа оплаты.',
        'Open Settings → Networks. Choose a network and save its data source. You can start with just one payment method.',
        '打开“设置 → 网络”，选择一个网络并保存数据源。可先启用一种支付方式。']],
      [['Создайте проект', 'Create a project', '创建项目'],
       ['В «Проектах» создайте проект. В «Приём платежей → Сети и способы оплаты» добавьте публичный адрес, выделенный для этого проекта, и включите нужную валюту. Для интеграции магазина заранее настройте его вебхук.',
        'Create a project, then open Accept payments → Networks and methods to add a public address dedicated to the project and enable the currency. Set up your store webhook before connecting a store.',
        '创建项目，在“收款 → 网络和支付方式”中添加此项目专用的公开地址并启用币种。接入商店前，先配置商店回调。']],
      [['Проверьте путь покупателя', 'Check the buyer’s experience', '检查买家流程'],
       ['Откройте нужный проект и нажмите «Создать ссылку». Внизу формы выберите «Создать счёт». Укажите номер заказа, сумму и способ оплаты. Откройте полученную ссылку в другом браузере и сверьте актив, сеть, адрес, сумму и комментарий. Переводить деньги для проверки не нужно.',
        'Open your project and choose Create link. At the bottom of the form, select Create invoice. Enter an order reference, an amount and a payment method. Open the resulting link in another browser and check the asset, network, address, amount and comment. You can stop here without sending funds.',
        '打开项目，选择“创建链接”，再选择表单底部的“创建账单”。填写订单号和金额，选择支付方式。用另一个浏览器打开生成的链接，核对币种、网络、地址、金额和备注。无需实际转账。']],
      [['Сверьте результат', 'Reconcile the result', '核对结果'],
       ['После реального перевода откройте заказ. Проверьте подтверждение сети, зачисление в Huetix и, если подключён вебхук, ответ магазина.',
        'After a real transfer, open the order. Check network confirmation, payment credit in Huetix and the store’s response if connected.',
        '真实转账后打开订单，分别检查网络确认、Huetix 入账和商店响应（如已连接）。']],
    ],
    note: ['Huetix работает с публичными адресами. Никогда не вводите приватные ключи или фразу восстановления кошелька.',
      'Huetix uses public receiving addresses. Keep wallet keys and recovery phrases in your own secure storage.',
      'Huetix 使用公开收款地址。请勿输入私钥或钱包助记词。'],
  },
  {
    slug: 'demo', group: 'getting',
    title: ['Гостевое демо', 'Guest demo', '访客演示'],
    lead: ['Откройте кабинет Huetix без пароля. Просматривайте демонстрационные данные и создавайте платёжные ссылки, если для проекта включён гостевой приём.',
      'Open the Huetix dashboard without a password. Browse demo data and create payment links if the project accepts guest payments.',
      '无需密码即可打开 Huetix 后台。浏览演示数据，并在项目启用访客收款后创建付款链接。'],
    steps: [
      [['Откройте кабинет', 'Open the dashboard', '打开后台'],
       ['Кабинет откроется сразу. В «Заказах» выберите заказ, чтобы посмотреть сумму, сеть и историю событий. В «Проектах» и «Настройках» параметры доступны для просмотра.',
        'The dashboard opens without signing in. In Orders, select an order to see the amount, network and history. Explore Projects and Settings in read-only mode.',
        '无需登录即可进入后台。在“订单”中选择一笔订单，查看金额、网络和事件记录。“项目”和“设置”中的参数仅供查看。']],
      [['Создайте ссылку', 'Create a payment link', '创建付款链接'],
       ['В «Заказах» нажмите «Создать ссылку». Введите сумму, выберите её валюту и одну из разрешённых пар «актив и сеть» для оплаты. Остальные поля доступны только для просмотра. При пересчёте в USD подтвердите сумму и создайте ссылку.',
        'In Orders, select Create link. Enter the amount, choose its currency, and select one of the allowed asset and network pairs for payment. The remaining fields are read-only. Confirm the USD amount if prompted, then create the link.',
        '在“订单”中选择“创建链接”。输入金额、选择计价币种，再从所有者允许的币种与网络组合中选择一种付款方式。其余字段仅供查看。如需换算，请先确认美元金额，再创建链接。']],
      [['Найдите созданный заказ', 'Find your order', '查找新订单'],
       ['Откройте карточку своего заказа. Покажите QR-код ссылки или перейдите на страницу оплаты, чтобы сверить реквизиты. По той же ссылке можно проверить, подтверждена ли оплата.',
        'Open your order to display its link as a QR code or visit checkout to verify the payment details. Reopen the same link to check whether the payment was confirmed.',
        '打开订单详情，展示付款链接二维码或进入付款页核对收款信息。重新打开同一链接即可查看付款是否已确认。']],
      [['Проверьте доступность', 'Check availability', '检查可用性'],
       ['Гостевая выдача доступна после того, как владелец подключит проект, настроит источник сети и адрес получения и разрешит выдачу в заданных лимитах. При недоступном способе или превышении лимита ссылка не создаётся.',
        'Guest issuance becomes available once the owner connects the project, configures its network source and receiving address, and authorizes issuance within specified limits. An unavailable method or exceeded limit prevents link creation.',
        '所有者连接项目、配置网络数据源和收款地址并授权在指定限额内开单后，访客才可创建付款链接。支付方式不可用或超出限额时无法生成链接。']],
    ],
    note: ['Ссылка ведёт на настоящий счёт. Перевод поступит владельцу демо. Проверьте реквизиты без отправки средств.',
      'The link opens a payable invoice. Any payment goes to the demo owner. You can check the payment details without sending funds.',
      '链接打开可付款的账单。付款将发送给演示站所有者。无需转账即可核对付款信息。'],
  },
  {
    slug: 'project', group: 'payments',
    title: ['Проект и реквизиты', 'Project setup', '项目设置'],
    lead: ['У каждого магазина свои реквизиты, API-доступ и получатель уведомлений.',
      'Each store has its own receiving details, API credentials and notification destination.',
      '每家商店独立配置收款信息、API 凭据和通知目标。'],
    steps: [
      [['Подключение магазина по желанию', 'Optional store connection', '连接商店（可选）'],
       ['В «Проекты → Подключение магазина → Подписанный вебхук» сохраните HTTPS URL без параметров. Установите один и тот же ключ подписи в магазине и проекте. API-токен храните отдельно на сервере магазина.',
        'In Projects → Store connection → Signed webhook, save an HTTPS URL without query parameters. Set the same signing key in the store and the project. Keep the API token separate on the store server.',
        '在“项目 → 商店连接 → 签名回调”中保存不带参数的 HTTPS 地址。商店和项目使用相同的签名密钥。API 令牌单独保存在商店服务器上。']],
      [['Адрес получения', 'Receiving address', '收款地址'],
       ['В «Приём платежей → Сети и способы оплаты» выберите сеть. Закрепите отдельный адрес за проектом. Если подключён магазин, для TRON и Ethereum подтвердите поддержку уведомлений в карточке сети. Повторите подтверждение после смены вебхука.',
        'Under Payment acceptance → Networks and methods choose the network. Dedicate an address to the project. If a store is connected, confirm callback support for TRON and Ethereum on each network card and again after changing the webhook.',
        '在“收款 → 网络和支付方式”中选择网络，将独立地址分配给项目。连接商店后，TRON 和以太坊须在各自网络中确认回调支持，更换回调后重新确认。']],
      [['Проверка выдачи', 'Check readiness', '检查就绪状态'],
       ['Дождитесь синхронизации и убедитесь в карточке проекта, что выдача новых счетов включена. Статус «Источник проверен» в настройках показывает доступность источника. При выдаче Huetix отдельно проверяет готовность способа, курс и возможность выделить точную сумму.',
        'Wait for sync and check that the project can issue new invoices. “Source verified” in Settings shows that the source is reachable. At issuance, Huetix also checks method readiness, the rate and whether it can reserve the exact amount.',
        '等待同步完成，在项目卡片中确认可以开出新账单。设置中的“数据源已验证”表示该数据源可访问。开单时，Huetix 还会检查支付方式是否就绪、汇率以及能否预留精确金额。']],
      [['Разделите магазины', 'Separate stores', '分开管理店铺'],
       ['В «Проектах» создайте по проекту для каждого магазина. Перед изменением реквизитов или выдачей ссылки проверьте выбранный проект. Заказы, платёжные адреса, ключи магазина, вебхук, Telegram и права сотрудников относятся к конкретному проекту.',
        'Create one project per store in Projects. Check the selected project before editing receiving details or issuing a link. Orders, payment addresses, merchant keys, webhook, Telegram and staff grants are project-scoped.',
        '在“项目”中为每家店铺创建独立项目。编辑收款信息或生成链接前核对当前项目。订单、收款地址、商店密钥、回调、Telegram 和员工权限均按项目设置。']],
      [['Свой домен для ссылок', 'A domain for payment links', '自定义付款链接域名'],
       ['Настройте публичный DNS и HTTPS для дополнительного домена на прокси. Передавайте исходный Host и X-Forwarded-Proto: https в тот же шлюз через доверенный прокси. В проекте откройте «Домен страницы оплаты» и сохраните имя хоста без пути или порта. Создайте новую ссылку из проекта в кабинете и проверьте, что /pay/link/ перенаправляет покупателя на основной домен оплаты. Merchant API и готовые счета используют основной домен. Вебхук, ссылка поддержки и возврат в магазин настраиваются отдельно. При смене или удалении домена старые ссылки сохраняют исходный адрес. Оставьте DNS, HTTPS и маршрут на прокси для старого домена, пока нужны выданные на нём ссылки.',
        'Set up public DNS and HTTPS for the extra domain on your proxy. Forward the original Host and X-Forwarded-Proto: https to the same gateway through the trusted proxy. In the project, open Checkout domain and save the host name without a path or port. Create a new project link in the dashboard and check that /pay/link/ redirects buyers to the main checkout domain. The Merchant API and issued invoices use the main domain. Configure the webhook, support link, and return to store URL separately. Changing or removing a domain preserves the original URL of existing links. Keep DNS, HTTPS, and the proxy route for the old domain while those links are still needed.',
        '请在代理上为附加域名配置公共 DNS 和 HTTPS。通过受信任的代理将原始 Host 和 X-Forwarded-Proto: https 转发到同一网关。在项目中打开“付款页域名”，保存不带路径或端口的主机名。在后台为该项目创建新链接，验证 /pay/link/ 会将买家跳转到主付款域名。商户 API 和已签发的账单使用主域名。请单独配置 Webhook、支持链接和返回商店的地址。更改或删除域名后，现有链接会保留原地址。只要仍需使用旧域名上的链接，就应保留该域名的 DNS、HTTPS 和代理路由。']],
    ],
  },
  {
    slug: 'networks', group: 'payments',
    title: ['Сети и валюты', 'Networks and assets', '网络和币种'],
    lead: ['Настройте источники в «Настройки → Сети». Адреса и способы оплаты включаются в каждом проекте.',
      'Configure sources in Settings → Networks. Set receiving addresses and enable payment methods in each project.',
      '在“设置 → 网络”中配置数据源，再按项目设置收款地址和支付方式。'],
    steps: [
      ['BNB Smart Chain · USDT, USDC, BNB',
       ['Один HTTPS RPC для сети 56. Для нативного BNB укажите обычный адрес без кода контракта. Отправляйте BNB напрямую с другого адреса, без данных, с лимитом газа ровно 21 000. Если кошелёк не позволяет это проверить, остановитесь. Если подключён магазин, для USDC подтвердите поддержку уведомлений.',
        'Use one HTTPS RPC for chain 56. For native BNB choose an ordinary address with no contract code. Send BNB directly from a different address with empty data and a gas limit of exactly 21,000. Stop if your wallet cannot verify these settings. For connected stores confirm callback support for USDC.',
        '网络 56 共用一个 HTTPS RPC。原生 BNB 使用无合约代码的普通地址。请从另一个地址直接发送 BNB，数据留空，Gas 上限必须为 21,000。无法核对这些设置时请勿转账。USDC 需确认支持通知。']],
      ['Ethereum · USDT, USDC, ETH',
       ['Один HTTPS RPC для сети 1. Для ETH провайдер должен отдавать полные блоки с транзакциями.',
        'Use one HTTPS RPC for chain 1. Native ETH requires full blocks with transactions.',
        '网络 1 共用一个 HTTPS RPC。原生 ETH 需要能返回完整交易区块的节点。']],
      ['TRON · USDT, TRX',
       ['Введите ключ TronGrid без имени заголовка. Для новых счетов доступны USDT TRC-20 и нативный TRX.',
        'Enter a TronGrid key without a header name. Use USDT TRC-20 or native TRX for new invoices.',
        '输入 TronGrid 密钥，无需请求头名称。新账单支持 USDT TRC-20 和原生 TRX。']],
      ['TON · TON (GRAM), USDT',
       ['Введите ключ TON Center для основной сети и адрес владельца. Обязательный комментарий ⟦memo⟧ содержит восемь цифр. Скопируйте его целиком и проверьте в кошельке, даже если открыли ссылку или QR-код.',
        'Enter a TON Center mainnet key and the owner address. Copy the complete eight-digit ⟦memo⟧. Check it in the wallet even when using the payment link or QR code.',
        '填写 TON Center 主网密钥和所有者地址。必须完整复制八位数字 ⟦memo⟧，扫码或打开链接后也要在钱包核对。']],
      ['Bitcoin · BTC / Litecoin · LTC',
       ['Для BTC Huetix сверяет Blockstream и mempool.space, для LTC — ccnodes и RpcNode. Разрешите исходящий HTTPS к обоим источникам выбранной сети. Адрес P2WPKH начинается с ⟦bc1q⟧ или ⟦ltc1q⟧. Задайте лимиты в минимальных единицах и число подтверждений от 2 до 144. Курс к USD обновляется автоматически. Свой Core отдаёт полные блоки, а Huetix продолжает сверять цепочку с автоматическими источниками.',
        'Huetix compares Blockstream and mempool.space for BTC, and ccnodes and RpcNode for LTC. Allow outbound HTTPS to both sources for your network. Use P2WPKH addresses starting with ⟦bc1q⟧ or ⟦ltc1q⟧. Set limits in base units and choose 2 to 144 confirmations. USD rates update automatically. Your Core node supplies full blocks while Huetix continues to cross-check the chain against its automatic sources.',
        'Huetix 通过 Blockstream 和 mempool.space 核验 BTC，通过 ccnodes 和 RpcNode 核验 LTC。请允许向所选网络的两个数据源发起 HTTPS 请求。P2WPKH 地址以 ⟦bc1q⟧ 或 ⟦ltc1q⟧ 开头。按最小单位设置限额，确认数在 2 到 144 之间。美元汇率自动更新。自建 Core 节点提供完整区块，Huetix 仍会与自动数据源交叉核验链上记录。']],
      [['Сверка реквизитов и ограничения', 'Verify details and limits', '核对付款信息与限制'],
       ['Используйте свой постоянный адрес на нужной сети и выделите его одному проекту. Отправляйте ровно сохранённую сумму. Если адрес используется повторно с той же суммой, запоздалый перевод бывает невозможно однозначно отнести к нужному счёту. Разбирайте расхождения по истории заказа и сети.',
        'Use your own permanent address on the right network and dedicate it to one project. Send the exact saved amount. When an address and amount are reused, a delayed transfer can be ambiguous. Investigate discrepancies using the order and chain history.',
        '请使用对应网络中的自有永久地址，并仅分配给一个项目。按保存的精确金额转账。若重复使用同一地址与金额，迟到的转账可能无法准确归属，请结合订单与链上记录排查。']],
      [['Как проверяются источники', 'How sources are checked', '数据源检查'],
       ['Huetix проверяет настроенные источники BSC, Ethereum, TRON и TON при запуске, после сохранения и затем в фоне. Для ручной перепроверки откройте сеть и нажмите «Проверить подключение». У Bitcoin и Litecoin свои статусы.',
        'Huetix checks configured sources for BSC, Ethereum, TRON and TON at startup, after saving and periodically in the background. To recheck manually, open the network and select “Check connection”. Bitcoin and Litecoin have their own status indicators.',
        'Huetix 在启动时、保存后及后台定期检查已配置的 BSC、以太坊、TRON 和 TON 数据源。若需手动复查，请打开相应网络并点击“检查连接”。比特币和莱特币有各自的状态提示。']],
      [['BSC: источник проверен, а счёт не создаётся', 'BSC: source verified, invoice unavailable', 'BSC 数据源已验证，但无法开单'],
       ['В разделе «Настройки → Сети» откройте BNB Smart Chain и нажмите «Проверить подключение». Статус «Источник проверен» означает, что RPC вернул свежий финализированный блок сети 56. В проекте откройте «Приём платежей → BNB Smart Chain» и проверьте готовность выбранного способа. Huetix также проверяет курс и возможность зарезервировать точную сумму.',
        'In Settings → Networks, open BNB Smart Chain and select “Check connection”. “Source verified” means the RPC returned a recent finalized block on chain 56. In the project, open “Accept payments → BNB Smart Chain” and check whether the selected method is ready. Huetix also checks the rate and whether it can reserve the exact amount.',
        '在“设置 → 网络”中打开 BNB Smart Chain，点击“检查连接”。“数据源已验证”表示 RPC 返回了链 ID 为 56 的近期最终确认区块。在项目中打开“接收付款 → BNB Smart Chain”，检查所选支付方式能否开单。Huetix 还会检查汇率以及能否预留精确金额。'],
       null,
       ['В разделе «Наблюдение» сравните «Последний обработанный блок» и «Последний блок сети». Это снимок на момент открытия. Чтобы получить новые данные, закройте и снова откройте окно BSC. Небольшое отставание допустимо. Если при нескольких проверках обработка не продвигается или разрыв растёт, проверьте готовность способа в карточке проекта.',
        'Under Observation, compare “Last processed block” with “Network height”. The values are a snapshot. Close and reopen the BSC dialog for a new reading. A small gap is normal. If processing stalls or the gap grows across several readings, check the payment method on the project card.',
        '在“观测”中比较“上次处理的区块”和“最新区块”。数值为打开窗口时的快照。关闭并重新打开 BSC 窗口可获取新数据。少量滞后属正常现象。如果多次查看后进度仍然停滞或差距持续扩大，请在项目卡片中检查该支付方式是否可用。']],
      [['Что должен уметь RPC для BSC', 'BSC RPC requirements', 'BSC RPC 要求'],
       ['Нужен один HTTPS RPC для сети 56 со свежим блоком ⟦finalized⟧ и чтением истории минимум за 24 часа. Для USDT и USDC проверьте ⟦eth_getLogs⟧ по диапазону блоков с фильтром ⟦Transfer⟧ по контракту токена и двум адресам получателей в одном запросе. Нужны полные логи без усечения и квитанции ⟦eth_getTransactionReceipt⟧, согласованные с каноническими блоками.',
        'Use one HTTPS RPC for chain 56 that returns a recent ⟦finalized⟧ block and serves at least 24 hours of history. For USDT and USDC, verify that ⟦eth_getLogs⟧ can filter a block range by token contract and ⟦Transfer⟧ events for two receiving addresses in a single request. Logs must be complete, and ⟦eth_getTransactionReceipt⟧ receipts must match the canonical blocks.',
        '链 ID 为 56 的网络使用一个 HTTPS RPC，须能返回近期的 ⟦finalized⟧ 区块并读取至少 24 小时的历史。对 USDT 和 USDC，检查 ⟦eth_getLogs⟧ 能否在指定区块范围内按代币合约筛选 ⟦Transfer⟧ 事件，并在一次请求中指定两个收款地址。日志必须完整，⟦eth_getTransactionReceipt⟧ 返回的链上回执必须与规范链上的区块一致。'],
       null,
       ['Для нативного BNB дополнительно нужны полные блоки со всеми транзакциями и сверка их количества через ⟦eth_getBlockTransactionCountByHash⟧. При выдаче ⟦eth_getCode⟧ должен принимать хеш финализированного блока с ⟦requireCanonical: true⟧ и возвращать ⟦0x⟧ для адреса получения.',
        'Native BNB also requires full blocks with all transactions and a matching count from ⟦eth_getBlockTransactionCountByHash⟧. At issuance, ⟦eth_getCode⟧ must accept the finalized block hash with ⟦requireCanonical: true⟧ and return ⟦0x⟧ for the receiving address.',
        '原生 BNB 还需要包含全部交易的完整区块，且交易数量须与 ⟦eth_getBlockTransactionCountByHash⟧ 的结果一致。开单时，⟦eth_getCode⟧ 必须支持以最终确认区块的哈希和 ⟦requireCanonical: true⟧ 查询，并为收款地址返回 ⟦0x⟧。']],
      [['Что делать при сбое RPC BSC', 'Recover from a BSC RPC error', '处理 BSC RPC 故障'],
       ['При ⟦403⟧ проверьте, разрешён ли доступ к RPC и нужным методам из среды Huetix. При ⟦429⟧ подождите перед повторной проверкой и соблюдайте паузу ⟦Retry-After⟧, если источник её указал. При тайм-ауте проверьте доступность и скорость чтения истории, затем повторите проверку подключения. Оставьте адрес получения проекта прежним. После восстановления Huetix продолжит наблюдение с сохранённого курсора.',
        'For ⟦403⟧, verify that Huetix can access the RPC and the required methods from its runtime environment. For ⟦429⟧, wait before rechecking and honor ⟦Retry-After⟧ if provided. On a timeout, check availability and history read speed, then select “Check connection” again. Keep the project’s receiving address. Huetix resumes scanning from its saved cursor when the source recovers.',
        '遇到 ⟦403⟧ 时，检查 Huetix 运行环境是否有权访问 RPC 及所需方法。遇到 ⟦429⟧ 时请稍后复查，如有 ⟦Retry-After⟧，请等待指定时间。若请求超时，请检查可用性和历史读取速度，再点击“检查连接”。保留项目原有的收款地址。数据源恢复后，Huetix 会从已保存的游标继续扫描。'],
       null,
       ['Если ответ на создание счёта потерялся, сначала найдите исходный номер в «Заказах». Пока результат неизвестен, не создавайте второй заказ с новым номером.',
        'If you did not get a response when creating the invoice, look up the original reference in Orders first. While the outcome is uncertain, do not create a second order with a new reference.',
        '若创建账单时未收到响应，请先在“订单”中按原订单编号查找。结果未明时，请勿使用新编号创建第二笔订单。']],
    ],
  },
  {
    slug: 'orders', group: 'payments',
    title: ['Счета и ссылки', 'Invoices and links', '账单与链接'],
    lead: ['Покупатель должен видеть сумму и реквизиты, которые сохранил сервер при выдаче счёта.',
      'Show buyers the exact amount and receiving details saved when the invoice was issued.',
      '向买家展示开单时服务器保存的准确金额和收款信息。'],
    steps: [
      [['Обычный счёт', 'Standard invoice', '普通账单'],
       ['Выберите проект, задайте номер заказа, цену в USD и способ оплаты. Откройте созданную ссылку. Если курс изменится, используйте прежние условия уже выданного счёта.',
        'Choose a project, order reference, USD price and payment method. Open the resulting link. Keep the invoice terms even if rates change.',
        '选择项目，填写订单号、美元价格与支付方式，打开生成的链接。即使汇率变化，已开账单仍使用原有条款。']],
      [['Ссылка с исходной валютой', 'Original-currency link', '原币付款链接'],
       ['Проверьте валюту, сумму, курс и выбранный вебхук. Уведомление для такой ссылки имеет формат ⟦huetix-paylink-v2⟧. Уточните у магазина, что он умеет его принимать.',
        'Check the currency, amount, conversion rate and selected webhook. Have the store accept the ⟦huetix-paylink-v2⟧ notification format.',
        '核对原币种、金额、汇率及所选回调。确保商店可以接收 ⟦huetix-paylink-v2⟧ 格式的通知。']],
      [['Что сказать покупателю', 'Buyer instructions', '买家注意事项'],
       ['Отправьте точную сумму до окончания срока. Для BTC и LTC нужен один выход транзакции на всю сумму, комиссия оплачивается отдельно. Срок для BTC и LTC определяет высота блока, время на часах ориентировочное. Для TON обязателен комментарий. Кнопка «Я оплатил» сама по себе не подтверждает перевод.',
        'Send the exact amount before expiry. BTC and LTC need one output for the full amount with the fee paid separately. For BTC and LTC the block height determines the cutoff. Clock time is an estimate. TON needs the comment. Clicking “I’ve paid” cannot confirm a transfer.',
        '请在到期前支付准确金额。BTC 和 LTC 要求单个交易输出包含全额，另付手续费。BTC 和 LTC 的期限由区块高度决定，时间仅供参考。TON 必须填写备注。点击“已付款”不能确认到账。']],
      [['QR-код в карточке заказа', 'QR code in the order', '订单中的二维码'],
       ['Откройте «Заказы», выберите заказ и нажмите значок QR рядом со ссылкой. Покупатель сканирует код камерой телефона и открывает страницу оплаты. Перед переводом сверьте там сеть, адрес и точную сумму. Для TON скопируйте и проверьте все восемь цифр комментария.',
        'In Orders, open an order and select the QR icon next to its link. The buyer can scan the code with a phone camera to open checkout. Check the network, receiving address and exact amount there. For TON, copy and verify all eight digits of the comment.',
        '在“订单”中打开订单，点击链接旁的二维码图标。买家用手机相机扫描 QR 码即可打开付款页面。转账前请核对网络、收款地址和准确金额。使用 TON 时，请复制并核对备注的全部八位数字。']],
      [['После оплаты или истечения срока', 'After payment or expiry', '付款或到期后'],
       ['После подтверждения по той же ссылке виден статус оплаты. Если для этого способа доступна квитанция, откройте её на странице оплаты. QR-код доступен только для проверенной ссылки. Если проверка прервалась, повторите её в карточке. Если срок истёк, а покупатель уже перевёл деньги, дождитесь подтверждения сети и проверьте заказ ещё раз. Зачисление может отобразиться позже. Не просите платить повторно.',
        'The same link shows the confirmed payment status. If the payment method includes a receipt, open it on that page. A QR code is available only for a verified link. If verification is interrupted, retry it in the order. If the invoice expires after the buyer has sent funds, wait for network confirmation and check the order again. Credit may appear later. Do not ask for a second payment.',
        '付款确认后，打开同一链接即可查看付款状态。如果该付款方式支持收据，可在付款页面查看。只有通过验证的链接才会显示二维码。验证中断时，可在订单中重试。如果买家已转账而账单随后到期，请等待网络确认并再次查看订单。入账可能稍有延迟，请勿要求买家重复付款。']],
    ],
  },
  {
    slug: 'staff', group: 'ops',
    title: ['Доступ команды', 'Team access', '团队权限'],
    lead: ['Владелец управляет всеми проектами. Сотруднику можно выдать временный ключ к конкретному проекту.',
      'The owner manages all projects. Staff can use a temporary key for an individual project.',
      '所有者可管理全部项目，也可为员工签发仅限单个项目的临时密钥。'],
    related: [null, null, 'support'],
    steps: [
      [['Защитите вход владельца', 'Protect owner sign-in', '保护所有者登录'],
       ['Войдите на домене кабинета. Откройте «Настройки → Безопасность» и настройте двухфакторную аутентификацию. Сохраните резервные коды отдельно от пароля. Если потеряете пароль, для локального восстановления потребуется доступ к серверу.',
        'Sign in on the dashboard host. Open Settings → Security to set up two-factor authentication. Keep your recovery codes separate from your password. Local recovery after losing the password requires access to the server.',
        '在后台域名登录。在“设置 → 安全”中配置双重身份验证，恢复码和密码分开保存。忘记密码时，本地恢复需要服务器访问权限。']],
      [['Передайте ссылку на вход и ключ', 'Share the sign-in link and key', '发送登录链接和密钥'],
       ['В «Настройки → Безопасность → Доступ к проектам» выберите активный проект, введите имя и назначьте права. Скопируйте показанный один раз ключ и передайте его безопасно, отдельно от ссылки на ⟦/login⟧. Сотрудник открывает «Не получается войти? → Рабочее место сотрудника» и вводит ключ. Владелец может отозвать его до истечения 24 часов.',
        'Under Settings → Security → Project access, choose an active project, enter a name and assign permissions. Copy the key while it is shown and share it securely, separately from the ⟦/login⟧ link. Staff choose Can’t sign in? → Staff workspace and enter the key. The owner can revoke it before it expires after 24 hours.',
        '在“设置 → 安全 → 项目权限”中选择启用的项目，输入员工姓名并分配权限。密钥仅展示一次，请通过安全方式发送，与 ⟦/login⟧ 链接分开发送。员工选择“无法登录？→ 员工工作区”并输入密钥。密钥 24 小时后到期，所有者可提前撤销。']],
      [['Выдайте нужный минимум', 'Choose the permissions', '选择所需权限'],
       ['«Просмотр заказов» открывает список и карточки. «Ответы покупателям» открывают обращения. «Заказы и ответы» объединяют эти права. Дополнительный доступ к интеграции показывает статус вебхука и права ключей без отображения адресов или самих ключей.',
        'View orders opens the list and order details. Support replies opens customer conversations. Orders and replies combines both. Optional integration access shows webhook status and key permissions while keeping addresses and credentials hidden.',
        '“查看订单”可查看列表和详情，“回复买家”可访问对话，“订单与回复”则包含两者。可另行授权查看集成状态与密钥权限，地址及密钥本身仍不可见。']],
    ],
  },
  {
    slug: 'support', group: 'ops',
    title: ['Обращения покупателей', 'Customer conversations', '买家对话'],
    lead: ['Привяжите переписку к заказу и отвечайте покупателю из кабинета.',
      'Keep the conversation linked to the order and reply from the dashboard.',
      '将对话关联到订单，并在后台回复买家。'],
    related: [null, 'telegram', 'diagnostics'],
    steps: [
      [['Включите чат', 'Enable checkout chat', '启用客服聊天'],
       ['Откройте «Проекты → Поддержка» и включите «Принимать обращения». Проверьте, что покупатель может начать диалог на странице оплаты выбранного проекта.',
        'Open Projects → Support and turn on Accept tickets. Check that a buyer can start a conversation on checkout for that project.',
        '打开“项目 → 客服”并启用“接受工单”。确认买家能在该项目的付款页发起对话。']],
      [['Найдите и обработайте обращение', 'Find and handle a conversation', '查找并处理对话'],
       ['Откройте «Обращения» в проекте или общий список в кабинете. Найдите диалог по номеру счёта либо из карточки заказа. Ответьте в переписке и закройте обращение после решения вопроса. Для работы команды выдайте доступ к нужному проекту.',
        'Open Inbox in the project or the dashboard’s combined inbox. Find the conversation by invoice number or from the order details. Reply in the thread and close it when resolved. Give support staff access to the relevant project.',
        '打开项目中的“收件箱”或后台的总收件箱。按账单编号查找，也可从订单详情打开。请在线程内回复，处理完后关闭对话。给客服人员分配对应项目的权限。']],
      [['Разберите спорный платёж', 'Investigate a disputed payment', '核查有争议的付款'],
       ['Попросите номер заказа и идентификатор транзакции. Сверьте актив, сеть, реквизиты и время включения. Скриншот или сообщение покупателя помогают найти перевод, а факт оплаты определяет состояние заказа после проверки сети.',
        'Ask for the order reference and transaction ID. Check the asset, network, payment details and inclusion time. A screenshot or message can help locate the transfer. Use the order state after network verification to establish whether payment was credited.',
        '请买家提供订单编号和交易 ID。核对币种、网络、收款信息和入块时间。截图或消息有助于查找转账，是否入账应根据网络核验后的订单状态确定。']],
    ],
  },
  {
    slug: 'telegram', group: 'ops',
    title: ['Telegram и алерты', 'Telegram and alerts', 'Telegram 与告警'],
    lead: ['Для каждого проекта можно получать уведомления о счетах и оплатах. Сбои и восстановление установки отправляются дежурному отдельно.',
      'Each project can send invoice and payment notifications. Route outages and recovery to a separate operator channel.',
      '每个项目都可以发送开单和到账通知。可单独设置运维渠道接收故障与恢复通知。'],
    related: [null, null, 'diagnostics'],
    steps: [
      [['Уведомления проекта', 'Project notifications', '项目通知'],
       ['Откройте «Проекты → Telegram → Уведомления». Подключите бота, добавьте получателей по Chat ID и выберите доступные события. Запустите проверку и подтвердите, что сообщение появилось в нужном чате.',
        'Open Projects → Telegram → Notifications. Connect the bot, add destinations by Chat ID and choose the available events you want. Run the test and check that the message appeared in the expected chat.',
        '打开“项目 → Telegram → 通知”。连接机器人，按聊天 ID 添加接收者并选择所需事件。发送测试，并确认消息出现在正确的聊天中。']],
      [['Команды проекта', 'Project commands', '项目指令'],
       ['На вкладке «Команды» настройте доступ и откройте личный диалог с ботом. Для команды выдайте доступ сотрудникам, которым нужны эти действия. После смены настроек бота проверьте права ещё раз.',
        'On the Commands tab, configure access and open a direct chat with the bot. Grant staff only the permissions they need. Review them again after changing bot settings.',
        '在“指令”标签页配置权限并打开与机器人的私聊。按需为员工授权，变更机器人设置后重新检查权限。']],
      [['Оповещения дежурному', 'Operator alerts', '运维告警'],
       ['В «Настройки → Telegram и алерты» настройте «Канал дежурного», выберите события и задержку. Отправьте тест, проверьте сообщение в чате и подтвердите получение в кабинете. При сбое начните с сигнала нужной сети и «Настройки → Диагностика».',
        'Under Settings → Telegram & alerts, configure the Operator channel, events and delay. Send a test, check the chat, and confirm receipt in the dashboard. During an incident, check the affected network and Settings → Diagnostics.',
        '在“设置 → Telegram 与告警”中设置“运维通知渠道”、事件和延迟。发送测试，检查聊天消息并在后台确认收到。出现故障时，先检查相应网络的告警和“设置 → 诊断”。']],
    ],
  },
  {
    slug: 'reports', group: 'ops',
    title: ['Заказы и статистика', 'Orders and statistics', '订单与统计'],
    lead: ['Начните с карточки заказа. В ней видно, какой проект выставил счёт, сколько нужно перевести и подтверждена ли оплата.',
      'Start with the order. It shows which project issued the invoice, the exact transfer amount and whether payment was confirmed.',
      '先打开订单详情，查看开单项目、准确转账金额以及付款是否已确认。'],
    steps: [
      [['Найдите заказ', 'Find an order', '查找订单'],
       ['В «Заказах» выберите проект и период создания счёта. Найдите номер Huetix или номер магазина и откройте строку. В обзоре можно сразу нажать «Недавняя оплата», чтобы перейти к последнему зачислению.',
        'In Orders, select the project and the dates when the invoice was issued. Search for the Huetix ID or merchant reference and open the row. For the most recent payment, open it directly from Overview.',
        '在“订单”中选择项目和开单日期范围，搜索 Huetix 订单号或商户订单号，点击对应记录。也可在概览中直接打开最近一笔收款。']],
      [['Счёт через Merchant API v2', 'Invoices from Merchant API v2', '通过 Merchant API v2 开出的账单'],
       ['Для счёта по ручному курсу выберите проект в фильтре «Заказов». Под списком нажмите «Счета в исходной валюте». В карточке сравните сумму магазина в исходной валюте и сумму перевода в USDT. По значку QR открывается ссылка на оплату или квитанцию.',
        'For a manual-rate invoice, select the project in the Orders filter and choose Orders in original currency below the list. Compare the original store price with the USDT amount due. The QR icon opens the payment link or receipt.',
        '如需查看手动汇率账单，请在订单筛选器中选择项目，再点击列表下方的“原币订单”。核对商户原币金额与应付的 USDT 金额。二维码可打开付款链接或收据。']],
      [['Сверьте даты в UTC', 'Reconcile dates in UTC', '按 UTC 核对日期'],
       ['В проекте откройте «Статистика» и выберите период. Счета учитываются по дате создания, поступления — по времени включения перевода в блок. Если счёт создан в 23:58 UTC, а перевод попал в блок в 00:02 UTC, поступление относится к следующему дню. Подтверждение может прийти позже.',
        'Open Statistics in your project and choose the period. Invoices use the issue date. Payments use the time the transfer was included in a block. An invoice issued at 23:58 UTC with a transfer included at 00:02 UTC counts as a payment the next day. Confirmation may come later.',
        '在项目中打开“统计”并选择日期范围。账单按创建时间统计，收款按转账入块时间统计。例如，账单于 UTC 23:58 创建，转账于 UTC 00:02 入块，则收款计入次日。网络确认可能稍后才到达。']],
      [['Проверьте суммы по сетям', 'Check totals by network', '按网络核对金额'],
       ['Нажмите строку сети или монету в легенде. В таблице «Поступления по способам» проверьте итог в единицах актива. Знак ≈ обозначает оценку по текущим курсам. Если курс недоступен, сверьте точные суммы по отдельности.',
        'Select a network row or an asset in the chart legend. Check the totals in each asset in Receipts by method. The ≈ sign marks a current-rate estimate. If a rate is missing, reconcile the exact asset totals separately.',
        '点击网络行或图例中的币种。在“按方式收款”中按币种核对金额。≈ 表示按当前汇率估算的金额。若缺少汇率，请分别核对各币种的准确金额。']],
      [['Различайте состояния', 'Interpret status', '区分状态'],
       ['«Ожидает оплаты» означает, что зачисления ещё нет. «Подтверждается» означает, что перевод обнаружен и проверка продолжается. «Оплачен» означает зачисление Huetix. У заказа также может быть статус «Истёк» или «Отменён». Подтверждение магазина и доставки Telegram проверяйте отдельно в карточке.',
        'Waiting means no credit yet. Confirming means a transfer was seen and verification is ongoing. Paid means Huetix credited the transfer. An order can also be expired or cancelled. Check store and Telegram delivery separately in the order details.',
        '“等待付款”表示尚未入账，“确认中”表示已发现转账并继续核验，“已付款”表示 Huetix 已入账。订单也可能已过期或已取消。请在订单详情分别查看商店回调和 Telegram 投递状态。']],
      [['Сравните остаток и поступления', 'Compare balances and receipts', '对比余额与收款记录'],
       ['В разделе «Проекты» откройте магазин и выберите «Все балансы». Нажмите «Запросить балансы», чтобы получить текущие остатки у провайдеров сетей. «Нет данных» означает, что сумму пока нельзя подтвердить. Подтверждённые поступления показывают, сколько Huetix зачёл по каждому адресу и способу оплаты за всё время. Вывод средств с кошелька этот итог не уменьшает.',
        'In Projects, open a store and select All balances. Choose Fetch balances to request current holdings from network providers. Unavailable means the amount could not be verified. Confirmed receipts show the total credited by Huetix for each address and payment method over the lifetime of the project. Withdrawing funds from a wallet leaves that total unchanged.',
        '在“项目”中打开店铺，选择“全部余额”。点击“查询余额”，向网络服务商查询当前余额。“暂无数据”表示暂时无法核实金额。“已确认收款”按收款地址和支付方式汇总 Huetix 历来确认的款项。从钱包转出资产不会减少这一总额。']],
    ],
  },
  {
    slug: 'diagnostics', group: 'ops',
    title: ['Платёж не найден', 'Missing payments', '未找到付款'],
    lead: ['Сначала найдите исходный заказ. Не просите покупателя платить повторно, пока разбираетесь с первым переводом.',
      'Locate the original order. Avoid asking the buyer to pay again while investigating the first transfer.',
      '先查找原订单。核对第一笔转账期间，请勿要求买家再次付款。'],
    steps: [
      [['Перевод есть в сети', 'Transfer visible on chain', '链上已有交易'],
       ['Сравните сеть, токен, фактический адрес получателя и точную сумму. Для TON проверьте комментарий. Сохраните идентификатор транзакции и посмотрите количество подтверждений.',
        'Check the network, token, recipient and exact amount. On TON, compare the comment. Keep the transaction ID and check confirmations.',
        '对比网络、代币、收款人和精确金额。TON 还要核对备注。保存交易 ID 并查看确认数。']],
      [['Счёт ожидает оплаты', 'Invoice still waiting', '账单等待付款'],
       ['Проверьте состояние источника и синхронизацию. Сверьте время включения перевода в блок со сроком счёта. Подтверждения могут поступить позднее.',
        'Check provider health and sync. Compare block inclusion with the invoice window. Confirmations can arrive later.',
        '检查数据源和同步状态。对比交易入块时间和账单有效期。确认可能晚于入块。']],
      [['Счёт оплачен, заказ не выдан', 'Paid but unfulfilled', '已付款但未发货'],
       ['Откройте состояние доставки уведомления. Сверьте URL, версию приёмника и ключ на момент выдачи счёта. Проверьте, сохранил ли магазин результат перед ответом.',
        'Inspect webhook delivery. Check the URL, receiver version and key used when the invoice was issued. Confirm the store committed its result before replying.',
        '打开回调投递状态，核对开单时的地址、接收版本及密钥。确认商店在响应前已保存处理结果。']],
      [['Временно пропал QR-код BTC или LTC', 'The BTC or LTC payment QR is temporarily hidden', 'BTC 或 LTC 付款二维码暂时隐藏'],
       ['Если сведения о сети не удаётся сверить или сканер отстаёт, Huetix приостанавливает новые счета в этой сети и может скрыть реквизиты уже выданного счёта. В «Настройки → Сети» откройте Bitcoin или Litecoin и проверьте последний обработанный блок и время последней проверки. Дождитесь синхронизации или предложите другой способ для нового заказа. Страница оплаты проверяется автоматически. Реквизиты вернутся, если после сверки срок в блоках ещё не вышел и перевод не обнаружен. Если деньги уже отправлены, сохраните ID транзакции и проверьте исходный счёт. Не просите платить снова.',
        'If Huetix cannot cross-check network data or the scanner falls behind, it pauses new invoices on that network and may hide payment details on existing invoices. Open Bitcoin or Litecoin in Settings → Networks and check the last processed block and the time of the last check. Wait for the scanner to catch up or offer another method for a new order. The checkout rechecks automatically. Details return after verification if the block window is still open and no transfer has been detected. If the buyer already sent funds, keep the transaction ID and check the original invoice. Do not ask them to pay again.',
        '如果无法交叉核验网络数据，或扫描进度落后，Huetix 会停止该网络的新开单，并可能隐藏既有账单上的付款信息。请在“设置 → 网络”中打开 Bitcoin 或 Litecoin，查看上次处理的区块和上次检查时间。请等待扫描追上网络进度，或为新订单提供其他支付方式。付款页面会自动复查。完成核验后，如果仍在有效区块范围内且未检测到转账，付款信息会重新显示。如果买家已经转账，请保留交易 ID 并核对原账单。请勿要求买家再次付款。']],
      [['TRX и USDT в TRON недоступны', 'TRX and USDT on TRON are unavailable', 'TRON 网络上的 TRX 和 USDT 暂不可用'],
       ['Откройте «Настройки → Сети» и проверьте TRON. В TronGrid проверьте расход кредитов всего аккаунта. Все его ключи делят секундный и суточный лимиты. После краткого ограничения Huetix повторяет запросы сам. Суточный лимит обновляется в 00:00 UTC. Перед выдачей следующего счёта дождитесь синхронизации.',
        'Open Settings → Networks and check TRON. In TronGrid, check credit use across the account. Its keys share both per-second and daily limits. Huetix retries automatically after a short restriction. The daily allowance resets at 00:00 UTC. Wait for the scanner to catch up before issuing another invoice.',
        '在“设置 → 网络”中检查 TRON。查看 TronGrid 整个账户的额度用量。同一账户的所有密钥共享每秒和每日限额。短期限流结束后，Huetix 会自动重试。每日额度于 UTC 00:00 重置。请等待同步完成后再开单。']],
    ],
  },
  {
    slug: 'backup', group: 'ops',
    title: ['Копии и обновления', 'Backups and updates', '备份与更新'],
    lead: ['Сохраняйте базу, секреты и состояние резервирования вместе. При повторном развёртывании сохраняйте все тома.',
      'Keep the database, secrets and reservation state together. Preserve volumes on redeploy.',
      '数据库、密钥和预留状态须一同保留。重新部署时保留全部数据卷。'],
    steps: [
      [['До изменений', 'Before changes', '变更之前'],
       ['В «Настройки → Обновления и копии» создайте копию и дождитесь проверки. Вынесите проверенный архив за пределы сервера. Отдельно сохраните параметры сервиса и точный digest образа.',
        'In Settings → Updates and backups, create a backup and wait for verification. Keep a verified copy off the server. Save the service configuration and exact image digest separately.',
        '在“设置 → 更新与备份”中创建备份并等待验证。将已验证的副本保存在服务器之外，另存服务配置和镜像摘要。']],
      [['При перезапуске', 'On restart', '重启时'],
       ['Оставьте один активный gateway. При ошибке привязки остановитесь и сверьте сборку, домены, имя владельца, ключ и тома. Не пересоздавайте ключи или резервирования для обхода ошибки.',
        'Keep one gateway active. If binding verification fails, check the build, domains, owner name, key and volumes. Do not recreate keys or reservations to bypass a failure.',
        '仅运行一个网关。绑定检查失败时核对版本、域名、所有者名称、密钥和数据卷，切勿重建密钥或预留记录以绕过错误。']],
      [['Восстановление на другом сервере', 'Restore on another host', '恢复到另一台服务器'],
       ['Возьмите проверенную копию из ⟦/var/lib/huetix-backups/verified-<id>⟧ контейнера db. Проверьте VERIFIED, контрольные суммы и ⟦pg_verifybackup -q pgdata⟧. Восстанавливайте в отдельный отключённый от внешней сети сервис с чистыми томами и исходными версиями образов.',
        'Use a verified copy from ⟦/var/lib/huetix-backups/verified-<id>⟧ on the db container. Check VERIFIED, checksums and ⟦pg_verifybackup -q pgdata⟧. Restore to an isolated offline service with empty volumes and matching image versions.',
        '从 db 容器的 ⟦/var/lib/huetix-backups/verified-<id>⟧ 获取已验证的备份，核对 VERIFIED、校验和并运行 ⟦pg_verifybackup -q pgdata⟧。在隔离断网的服务中使用空数据卷及原镜像版本恢复。']],
      [['Что переносить', 'What to restore', '需恢复的内容'],
       ['Перенесите PostgreSQL, TLS, состояние установки, ключи сети и оба тома резервирования из одной копии с сохранением прав и владельцев. Точная карта файлов есть в ⟦docs/operator/backup.md⟧ вашей версии. До переключения доменов сверьте заказы и остановите старый gateway.',
        'Restore PostgreSQL, TLS, installation state, network keys and both reservation volumes together, preserving ownership and permissions. Use the volume map in ⟦docs/operator/backup.md⟧ for your version. Reconcile orders and stop the original gateway before switching traffic.',
        '从同一份备份恢复 PostgreSQL、TLS、安装状态、网络密钥和两个预留卷，保留权限与所有者。查看对应版本的 ⟦docs/operator/backup.md⟧。切换域名前核对订单并停止旧网关。']],
      [['Обновление и откат', 'Update and rollback', '更新与回滚'],
       ['Проверьте совместимость схемы и разрешённую версию gateway. Для обновления той же схемы сохраните исходные образы prepare и migrate. При несовместимой схеме остановите переключение. Прежде чем возвращать копию, учтите поступления и уведомления с момента её создания.',
        'Verify schema compatibility and the approved gateway version. Keep the original prepare and migrate images for same-schema updates. Stop if schemas differ. Before restoring a backup, reconcile transfers and callbacks since it was created.',
        '核对数据库兼容性和允许的网关版本。同一数据库版本升级时保留原 prepare 和 migrate 镜像。不兼容时停止切换。恢复前核对备份之后的收款及回调。']],
      [['Как узнать о новой версии', 'Check for a new release', '查看新版本'],
       ['В «Настройки → Обновления и копии» шлюз показывает список публичных выпусков GitHub. Он проверяет GitHub при запуске и раз в сутки. «Проверить версию» перечитывает локальные сведения о выпусках и запрашивает обновление списка GitHub, если это доступно. Между попытками обновить список проходит не менее пяти минут. В «О сборке» SHA становится ссылкой на публичный коммит при точном совпадении с коммитом тега выпуска. Для закрытой сети отключите запросы к GitHub переменной ⟦HUETIX_RELEASE_CHECK=off⟧ у шлюза.',
        'Settings → Updates & backups shows the public GitHub release list. The gateway checks GitHub at startup and once a day. “Check version” rereads local release information and requests a GitHub refresh when available. Refresh attempts are at least five minutes apart. In Build details, the SHA becomes a link when it matches the commit referenced by a public release tag. For a closed network, set ⟦HUETIX_RELEASE_CHECK=off⟧ in the gateway environment.',
        '在“设置 → 更新与备份”中可查看 GitHub 公开发布列表。网关在启动时及每天检查一次 GitHub。“检查版本”会重新读取本地版本信息，并在可用时刷新 GitHub 列表。两次刷新尝试至少相隔五分钟。在“构建信息”中，完整 SHA 与发布标签的提交完全一致时会显示公开提交链接。封闭网络可在网关环境中设置 ⟦HUETIX_RELEASE_CHECK=off⟧。']],
      [['Как установить обновление', 'Install an update', '安装更新'],
       ['Для установки нужен доверенный подписанный канал, внешний контроллер, совместимый выпуск и проверенная копия не старше 24 часов на момент запуска. В «Обновления и копии» запланируйте запуск на выбранное время в UTC или нажмите «Установить сейчас», если обновление ещё не запланировано. Для немедленного запуска отметьте, что копия проверена, и нажмите «Подтвердить установку». Контроллер перезапустит сервис после повторной проверки. После него сверьте готовность сервиса, SHA и digest работающего образа. См. ⟦docs/operator/updates.md⟧ для настройки канала и ⟦docs/operator/rollout.md⟧ для установки и проверки результата.',
        'Installation requires a trusted signed channel, an external controller, a compatible release and a verified backup no more than 24 hours old at launch. In Updates & backups, schedule a start time in UTC or select “Install now” if no update is scheduled. For an immediate update, mark the backup as verified and select “Confirm installation”. The controller restarts the service after the checks run again. Afterward, verify service health, the SHA and the running image digest. See ⟦docs/operator/updates.md⟧ for channel setup and ⟦docs/operator/rollout.md⟧ for installation and verification.',
        '安装更新需要可信的签名渠道、外部控制器、兼容的版本，以及启动时 24 小时以内的已验证备份。在“更新与备份”中按 UTC 时间安排启动，或在没有已安排更新时选择“立即安装”。如需立即安装，请勾选备份已验证并点击“确认安装”。复查通过后，控制器会重启服务。随后核对服务就绪状态、SHA 和正在运行的镜像摘要。 渠道配置见 ⟦docs/operator/updates.md⟧，安装及验证见 ⟦docs/operator/rollout.md⟧。']],
    ],
  },
  {
    slug: 'api', group: 'technical',
    title: ['API и вебхуки', 'API and webhooks', 'API 与回调'],
    lead: ['Вызывайте Merchant API с сервера магазина на домене оплаты. Передавайте токен проекта в заголовке ⟦Authorization: Bearer <token>⟧.',
      'Call the checkout domain from your store server. Use the project token in ⟦Authorization: Bearer <token>⟧.',
      '从商店服务器请求付款域名，使用项目令牌设置 ⟦Authorization: Bearer <token>⟧。'],
    steps: [
      ['GET /api/merchant/v1/connection',
       ['Передайте ID проекта в заголовке ⟦X-Huetix-Expected-Project⟧, чтобы проверить привязку токена. В разделе подключения магазина откройте примеры SDK. Для проверки соединения счёт не нужен.',
        'Send the project ID in ⟦X-Huetix-Expected-Project⟧ to check the token binding. Open the store connection page for SDK examples. The check does not issue an invoice.',
        '通过 ⟦X-Huetix-Expected-Project⟧ 请求头传递项目 ID 以检查令牌绑定。商店连接页面提供 SDK 示例，检查连接不会创建账单。'],
       {
         label: 'Shell',
         text: String.raw`printf 'Authorization: Bearer %s\nX-Huetix-Expected-Project: %s\n' \
  "$HUETIX_ORDER_TOKEN" "$HUETIX_EXPECTED_PROJECT" |
  curl -q --proto '=https' --silent --show-error --max-time 15 \
    --include --header @- \
    "$HUETIX_CHECKOUT_ORIGIN/api/merchant/v1/connection"`,
       },
       ['Задайте HTTPS-адрес оплаты, ID проекта и ключ с правом ⟦orders:read⟧ в защищённой конфигурации сервера. Продолжайте при HTTP 200 и ⟦{"same_project":true}⟧. При 404 проверьте маршрут, ID проекта, право чтения и срок действия ключа.',
        'Set your HTTPS checkout origin, project ID and token with ⟦orders:read⟧ in protected server configuration. Continue on HTTP 200 with ⟦{"same_project":true}⟧. For a 404, check the route, project ID, read scope and token validity.',
        '在受保护的服务端配置中设置 HTTPS 付款域名、项目 ID 和具有 ⟦orders:read⟧ 权限的令牌。仅在 HTTP 200 且返回 ⟦{"same_project":true}⟧ 时继续。遇到 404，请检查路由、项目 ID、读取权限和令牌是否有效。']],
      ['POST /api/merchant/v1/order',
       ['Сохраните внешний номер до запроса, а после ответа — ⟦trade_id⟧, сумму, способ, реквизиты и ссылку. При потере ответа запросите ⟦GET /api/merchant/v1/order?external_order_id=…⟧. Для повтора используйте тот же проект, номер и условия.',
        'Persist the external ID first. Save ⟦trade_id⟧, amount, method, destination and payment URL from the reply. After a timeout read ⟦GET /api/merchant/v1/order?external_order_id=…⟧. Retry with the same project, ID and terms.',
        '请求前先保存外部订单号。收到响应后保存 ⟦trade_id⟧、金额、方式、收款信息和链接。超时后通过 ⟦GET /api/merchant/v1/order?external_order_id=…⟧ 查询。重试时保持项目、订单号和条件一致。'],
       {
         label: 'JSON · USDT / BNB Smart Chain',
         text: '{\n  "external_order_id": "demo-42",\n  "trade_type": "usdt.bep20",\n  "money": "12.30",\n  "fiat": "USD"\n}',
       },
       ['Перед созданием счёта согласуйте с оператором способ подтверждения версии ключа подписи для этого счёта. Отправляйте цену строкой и храните выданную сумму без пересчёта. Подтвердите версию ключа отдельно и сохраните её со счётом, прежде чем показать ⟦payment_url⟧.',
        'Before issuing an invoice, agree with the operator on how to confirm its signing key version. Send the price as a string and store the returned amount exactly. Independently confirm the key version and record it with the invoice before showing ⟦payment_url⟧.',
        '开单前，请与运营方约定如何确认此账单的签名密钥版本。价格用字符串传递，原样保存返回金额。独立确认密钥版本并与账单一并保存后，再显示 ⟦payment_url⟧。']],
      [['Подписанное уведомление', 'Signed delivery', '签名通知'],
       ['Сохраните исходные байты запроса. Выберите проверку подписи для согласованной версии. Сверьте проект, идентификаторы, статус и сумму с сохранённым заказом. Для Paylink v2 проверяйте подпись исходного ⟦payload⟧ без повторной сериализации.',
        'Keep the raw request bytes and verify the agreed signature version. Match the project, IDs, status and amount against the saved order. Paylink v2 needs the original ⟦payload⟧ bytes without reserialization.',
        '保留请求原始字节，按约定版本验签。核对项目、编号、状态和金额。Paylink v2 必须使用原始 ⟦payload⟧ 字节，不能重新序列化。']],
    ],
    note: ['При переносе магазина с BEpusdt проверьте повторную выдачу. В Huetix повтор с тем же номером и условиями возвращает исходный счёт. Изменение условий под тем же номером вызывает конфликт. Исполняйте заказ один раз. При корректном повторе вебхука верните успешный ответ после проверки сохранённого результата.',
      'When moving a store from BEpusdt, test issuing the same invoice twice. In Huetix, retrying with the same order reference and terms returns the original invoice. Changed terms under the same reference cause a conflict. Fulfil the order once. Acknowledge a valid webhook retry after checking the stored result.',
      '从 BEpusdt 迁移商店时，请测试重复开单。在 Huetix 中，订单号和付款条件相同的重试会返回原账单。同一订单号下更改条件会产生冲突。每笔订单只履行一次。收到合法的重复回调时，请核对已保存的结果再返回成功。'],
  },
  {
    slug: 'sdk', group: 'technical',
    title: ['Установка SDK', 'Install the SDK', '安装 SDK'],
    lead: ['Найдите SHA в «Настройки → Обновления и копии → О сборке». Для публичной версии возьмите этот коммит из ⟦smisla-net/huetix⟧. Если его там нет, используйте проверенный архив этой сборки. Ветка ⟦main⟧ может отличаться. Замените ⟦/path/to/Huetix⟧ абсолютным путём к этой копии. Команды выполняются в проекте магазина.',
      'Find the SHA in Settings → Updates & backups → Build details. For a public build, get that commit from ⟦smisla-net/huetix⟧. If it is unavailable, use the verified archive for that build. The ⟦main⟧ branch may differ. Replace ⟦/path/to/Huetix⟧ with its absolute path. Run these commands in the store project.',
      '在“设置 → 更新与备份 → 构建信息”中查找构建 SHA。对于公开版本，请从 ⟦smisla-net/huetix⟧ 获取对应提交。如果找不到该提交，请使用该构建的已验证归档。⟦main⟧ 分支的内容可能不同。将 ⟦/path/to/Huetix⟧ 替换为其绝对路径，在商店项目内执行命令。'],
    steps: [
      ['Python 3.10+', ['В виртуальном окружении с setuptools и wheel установите локальный пакет.',
        'Install the local package in a virtual environment with setuptools and wheel.',
        '在已安装 setuptools 和 wheel 的虚拟环境中安装本地包。'],
        'python -m pip install --no-index --no-build-isolation --no-deps /path/to/Huetix/sdk/python'],
      ['TypeScript · Node.js 22.13+', ['Установите ⟦@huetix/merchant-sdk⟧ в серверном приложении.',
        'Install ⟦@huetix/merchant-sdk⟧ in your server application.',
        '在服务端安装 ⟦@huetix/merchant-sdk⟧。'],
        'npm install --ignore-scripts --offline /path/to/Huetix/sdk/typescript'],
      ['Go 1.22+', ['Команды ниже подходят для ⟦github.com/smisla-net/huetix/sdk/go⟧. Если в ⟦sdk/go/go.mod⟧ вашего архива указан другой путь, следуйте его ⟦sdk/go/README.md⟧. При переходе на новый путь обновите импорты SDK и подпакетов, удалите старые ⟦require⟧ и ⟦replace⟧ этого SDK и выполните команды рядом с ⟦go.mod⟧ магазина.',
        'These commands are for ⟦github.com/smisla-net/huetix/sdk/go⟧. If your archive declares another path in ⟦sdk/go/go.mod⟧, follow its ⟦sdk/go/README.md⟧. When switching to the new path, update SDK and subpackage imports, remove the old SDK ⟦require⟧ and ⟦replace⟧ entries and run these commands next to the store’s ⟦go.mod⟧.',
        '以下命令仅适用于 ⟦github.com/smisla-net/huetix/sdk/go⟧。如果归档中的 ⟦sdk/go/go.mod⟧ 声明了其他路径，请按该归档的 ⟦sdk/go/README.md⟧ 操作。迁移到新路径时，请更新 SDK 及其子包的导入路径，删除旧 SDK 的 ⟦require⟧ 和 ⟦replace⟧ 条目，然后在商店项目的 ⟦go.mod⟧ 所在目录中执行以下命令。'],
        'go mod edit -require=github.com/smisla-net/huetix/sdk/go@v0.0.1\ngo mod edit -replace=github.com/smisla-net/huetix/sdk/go=/path/to/Huetix/sdk/go'],
    ],
    note: ['Проверьте подключение без создания счёта. Примеры есть в разделе подключения магазина и в каталоге ⟦examples/merchant-v1⟧.',
      'Test connectivity before creating an invoice. See the store connection screen and ⟦examples/merchant-v1⟧.',
      '创建账单前先测试连接。示例位于商店连接页面和 ⟦examples/merchant-v1⟧。'],
  },
  {
    slug: 'delivery', group: 'technical',
    title: ['Проверка вебхука', 'Verify a webhook', '验证回调'],
    lead: ['Определите проект и формат по сохранённой настройке приёмника. До проверки подписи не используйте данные уведомления для выдачи товара.',
      'Resolve the project and format from the receiver configuration. Verify the signature before fulfilling an order.',
      '通过接收端配置确定项目和格式，验证签名后才可发货。'],
    steps: [
      ['Merchant API v1', ['Используйте проверку для способа оплаты из сохранённого заказа. Передайте обработчику исходные байты POST и сохранённые условия. Пример для TypeScript — ⟦acceptPaidV1⟧. Поддерживаемые методы указаны в ⟦sdk/typescript/README.md⟧.',
        'Use the verifier for the saved payment method. Pass the original POST bytes and saved terms to the handler. See ⟦acceptPaidV1⟧ and its supported methods in ⟦sdk/typescript/README.md⟧.',
        '按订单保存的支付方式选择验证器，传入 POST 原始字节和已保存的条款。参见 ⟦sdk/typescript/README.md⟧ 中的 ⟦acceptPaidV1⟧ 和支持的方法。']],
      ['Merchant API v2 · MANUAL', ['Берите ⟦callback_profile⟧ и валюту из сохранённого счёта. Сверьте точную сумму и отпечаток заказа по примеру в ⟦examples/merchant-manual-fiat⟧. Для общего формата MANUAL используется подпись v3.',
        'Use the saved ⟦callback_profile⟧ and currency. Check the exact amount and order fingerprint as shown in ⟦examples/merchant-manual-fiat⟧. The common MANUAL format uses signature v3.',
        '使用已保存的 ⟦callback_profile⟧ 和币种，按 ⟦examples/merchant-manual-fiat⟧ 核对精确金额和订单指纹。通用 MANUAL 使用 v3 签名。']],
      ['Huetix Paylink v2', ['Вычислите HMAC-SHA256 ключом ссылки на последовательности из ASCII ⟦huetix-paylink-v2⟧, одного нулевого байта и исходных байтов JSON-значения ⟦payload⟧. Сравните с ⟦signature⟧ в lowercase hex. Проверьте версию, статус paid, проект и условия ссылки.',
        'With the saved signing key, compute HMAC-SHA256 over ASCII ⟦huetix-paylink-v2⟧, a single zero byte and the raw JSON value of ⟦payload⟧. Compare to ⟦signature⟧ in lowercase hex. Check version, paid status, project and saved link terms.',
        '使用已保存的签名密钥对 ASCII ⟦huetix-paylink-v2⟧、一个零字节及 ⟦payload⟧ 的原始 JSON 值计算 HMAC-SHA256。与小写十六进制 ⟦signature⟧ 比较，核对版本、paid 状态、项目和链接条款。']],
    ],
    note: ['Фиксируйте результат и защиту от повторной выдачи в одной транзакции. Подтверждайте доставку только после сохранения.',
      'Commit the result and its deduplication record together. Acknowledge only after commit.',
      '处理结果与防重复记录要在同一事务中提交。提交后再确认收到通知。'],
  },
  {
    slug: 'architecture', group: 'technical',
    title: ['Как устроен Huetix', 'How Huetix works', 'Huetix 工作原理'],
    lead: ['Один gateway обслуживает кабинет, API и оплату. PostgreSQL хранит состояние, необходимое для продолжения работы после перезапуска.',
      'One gateway serves the dashboard, API and checkout. PostgreSQL holds the durable state needed to resume after a restart.',
      '一个网关提供后台、API 和付款页面。PostgreSQL 持久化保存服务重启后续跑所需的数据。'],
    related: ['project', 'networks', 'delivery'],
    steps: [
      [['Выдача счёта', 'Invoice issuance', '签发账单'],
       ['Владелец или сервер магазина действует в рамках проекта. При выдаче Huetix фиксирует цену, котировку, актив, сеть, адрес, точную сумму и срок. Сохраняйте условия ответа вместе с заказом: новый курс не пересчитывает старый счёт.',
        'The owner or store server acts within a project. At issuance, Huetix saves the price, quote, asset, network, address, exact amount and cutoff. Store the response with the order. A later rate change cannot recalculate an existing invoice.',
        '所有者或商店服务器在所属项目内操作。开单时 Huetix 保存价格、报价、币种、网络、地址、精确金额和有效期。请将返回的付款条件与订单一起保存。新汇率不会重算旧账单。']],
      [['Наблюдение за сетью', 'Chain observation', '链上观测'],
       ['Наблюдатель читает настроенный источник каждой сети и сопоставляет перевод с условиями счёта. Сбой источника отражается на доступности этой сети. Время включения и достижение требуемых подтверждений проверяются отдельно.',
        'The observer reads each network’s configured source and matches transfers against invoice terms. An upstream failure affects readiness for that network. Inclusion and the required confirmation threshold are checked separately.',
        '观测程序读取各网络配置的数据源，并按账单条件匹配转账。上游故障会影响对应网络的可用性。入块时间和所需确认数分别核验。']],
      [['Зачисление и доставка', 'Settlement and delivery', '入账与投递'],
       ['В транзакции PostgreSQL Huetix фиксирует результат оплаты и задание подписанной доставки, если она подключена. Очередь позволяет повторить отправку. Магазин проверяет исходные байты уведомления и выполняет заказ один раз, даже если уведомление пришло повторно.',
        'A PostgreSQL transaction records settlement and, when configured, the signed delivery job. The queue supports retries. The store verifies the original webhook bytes and fulfils the order once even if delivery repeats.',
        'PostgreSQL 事务记录入账结果，并在已配置时写入签名投递任务。队列支持重试。商店需核验回调原始字节，即使收到重复回调也只履行一次订单。']],
      [['Какой сервер выбрать', 'Sizing a server', '选择服务器配置'],
       ['Для небольшого магазина с внешними источниками начните с 2 vCPU, 2 ГиБ памяти и 10 ГиБ свободного места. Оставьте запас под рост базы, обновления и копии. Собственные узлы сетей рассчитывайте отдельно.',
        'For a small store using external providers, start with 2 vCPUs, 2 GiB of RAM and 10 GiB of free disk space. Leave room for database growth, upgrades and backups. Size any blockchain nodes separately.',
        '小型商店使用外部数据源时，建议从 2 个虚拟 CPU、2 GiB 内存和 10 GiB 可用磁盘空间开始。请为数据库增长、升级和备份预留空间。自建区块链节点需另行规划。']],
      [['Что меняется при включении BNB и ETH', 'What changes when you enable BNB and ETH', '启用 BNB 和 ETH 后的变化'],
       ['Для токенов Huetix запрашивает события перевода. Для BNB и ETH он читает полные блоки, даже когда заказов нет. В двухминутном тесте с одним адресом, тремя способами оплаты BSC и 150 посторонними переводами в блоке ответы RPC заняли 25,4 МиБ. Следите за трафиком, лимитами RPC и отставанием наблюдателя.',
        'Huetix requests transfer events for tokens. For BNB and ETH it reads full blocks even without orders. In a two-minute test with one address, three BSC methods and 150 unrelated transactions per block, RPC responses totaled 25.4 MiB. Monitor bandwidth, RPC limits and scanner lag.',
        '代币使用转账事件。启用 BNB 或 ETH 时，即使没有订单也要读取完整区块。模拟测试使用一个地址、三种 BSC 付款方式，每个区块有 150 笔无关交易。两分钟内 RPC 响应共 25.4 MiB。请关注流量、RPC 限额和扫描延迟。']],
    ],
  },
  {
    slug: 'faq', group: 'technical',
    title: ['Частые вопросы', 'Frequently asked questions', '常见问题'],
    lead: ['Короткие ответы о деньгах, ссылках и работе установки.',
      'Quick answers about funds, links and running an installation.',
      '快速解答有关资金、链接和运行实例的问题。'],
    related: ['start', 'diagnostics', 'orders', 'backup', 'overview'],
    steps: [
      [['Где лежат деньги?', 'Where do funds go?', '资金存在哪里？'],
       ['Перевод поступает на адрес проекта. Управляйте кошельком и резервной копией его ключей отдельно от Huetix. Для проверки страницы оплаты достаточно открыть ссылку и сверить реквизиты.',
        'Transfers go to the project address. Manage your wallet and key backups separately from Huetix. You can check the checkout page by opening the link and reviewing the payment details.',
        '转账进入项目的收款地址。钱包及其密钥备份请独立保管。打开链接并核对付款信息，即可检查付款页面。']],
      [['Что делать, если выбрали не ту сеть или сумму?', 'What if the network or amount was wrong?', '网络或金额选错了怎么办？'],
       ['Сохраните идентификатор перевода и проверьте фактическую сеть, токен, адрес и сумму. Неверная сеть, недоплата, переплата или пропущенный комментарий могут остаться без автоматического зачисления. Возможность возврата зависит от того, кто контролирует адрес в фактической сети.',
        'Keep the transaction ID and check the actual network, token, address and amount. A wrong network, underpayment, overpayment or missing memo may prevent automatic credit. Recovery depends on who controls the address on the actual network.',
        '保留交易 ID，核对实际网络、代币、地址和金额。网络错误、少付、多付或遗漏备注可能无法自动入账。能否追回取决于实际网络中谁控制收款地址。']],
      [['Можно ли продлить уже выданный счёт?', 'Can I extend an existing invoice?', '可以延长已开账单吗？'],
       ['У выданного счёта свой зафиксированный срок. Если перевод уже отправлен, проверьте по сети, когда он попал в блок. Перевод из допустимого окна может подтвердиться после истечения. Если оплаты ещё не было и нужен новый срок, создайте новый счёт и передайте новую ссылку.',
        'An issued invoice has a fixed cutoff. If payment was sent, check when it entered a block. A transfer included in time can confirm after expiry. If no transfer was sent and you need more time, issue a new invoice and share its link.',
        '已开账单的截止时间固定。如果已转账，请查询入块时间。有效期内入块的转账可能在到期后才确认。如尚未付款且需要更多时间，请重新开单并发送新链接。']],
      [['Почему вход работает, а счета не создаются?', 'Why can I sign in but cannot issue invoices?', '为何能登录却无法开单？'],
       ['Проверьте, выбран ли активный проект, включён ли нужный способ и готов ли источник. Проверьте лимиты и доступность курса. Если проблема сохраняется, откройте «Настройки → Диагностика» и сверьте версию установки.',
        'Check that the project is active, the method enabled and its source ready. Check limits and rate availability. If the issue persists, open Settings → Diagnostics and verify the installation version.',
        '检查项目是否启用、支付方式是否开启、数据源是否就绪，同时检查限额及汇率。问题持续时，打开“设置 → 诊断”核对安装版本。']],
      [['Можно ли перенести действующие счета BEpusdt?', 'Can I move open BEpusdt invoices?', '可以迁移未结的 BEpusdt 账单吗？'],
       ['Действующие счета остаются в BEpusdt. Для истории откройте «Настройки → Перенос BEpusdt», проверьте копию, сопоставьте проекты и сверьте пакет. Архивные отметки об оплате хранятся отдельно от поступлений Huetix.',
        'Open invoices stay in BEpusdt. For historical orders, open Settings → BEpusdt migration, inspect the snapshot, map projects and verify the batch. Archived paid markers stay separate from Huetix receipts.',
        '未结账单保留在 BEpusdt。迁移历史时，在“设置 → BEpusdt 迁移”中检查快照、映射项目并核对批次。归档付款标记与 Huetix 的实际入账分开保存。']],
    ],
  },
];

const resources = [
  ['https://smisla.net/huetix/', ['Сайт Huetix', 'Huetix website', 'Huetix 官网'], 'globe'],
  ['https://github.com/smisla-net/huetix', 'GitHub', 'github'],
  ['https://demo.huetix.smisla.net/', labels.openDemo, 'play'],
  ['https://docs.huetix.smisla.net/', labels.title, 'book'],
];

function visitorLocale(languages = typeof navigator === 'undefined'
  ? [] : navigator.languages?.length ? navigator.languages : [navigator.language], zone) {
  if (zone === undefined) {
    try { zone = Intl.DateTimeFormat().resolvedOptions().timeZone; } catch { zone = ''; }
  }
  const russianRegions = new Set(['AM','AZ','BY','KZ','KG','MD','RU','TJ','TM','UZ']);
  const russianDefaults = new Set(['ru','hy','az','be','kk','ky','tg','tk','uz']);
  const chineseZones = new Set(['Asia/Shanghai','Asia/Urumqi','Asia/Chongqing','Asia/Chungking','Asia/Harbin','Asia/Kashgar','PRC']);
  const russianZones = new Set([
    'Asia/Yerevan','Asia/Baku','Europe/Minsk','Asia/Bishkek','Asia/Almaty','Asia/Qyzylorda','Asia/Qostanay',
    'Asia/Aqtobe','Asia/Aqtau','Asia/Atyrau','Asia/Oral','Europe/Chisinau','Europe/Tiraspol','Europe/Kaliningrad',
    'Europe/Moscow','Europe/Kirov','Europe/Volgograd','Europe/Astrakhan','Europe/Saratov','Europe/Ulyanovsk',
    'Europe/Samara','Asia/Yekaterinburg','Asia/Omsk','Asia/Novosibirsk','Asia/Barnaul','Asia/Tomsk',
    'Asia/Novokuznetsk','Asia/Krasnoyarsk','Asia/Irkutsk','Asia/Chita','Asia/Yakutsk','Asia/Khandyga',
    'Asia/Vladivostok','Asia/Ust-Nera','Asia/Magadan','Asia/Sakhalin','Asia/Srednekolymsk','Asia/Kamchatka',
    'Asia/Anadyr','Asia/Dushanbe','Asia/Ashgabat','Asia/Ashkhabad','Asia/Samarkand','Asia/Tashkent',
  ]);
  for (const tag of languages) {
    try {
      const {language,region} = new Intl.Locale(tag);
      if (region === 'CN') return 'zh-Hans';
      if (region && russianRegions.has(region)) return 'ru';
      if (language === 'zh') return 'zh-Hans';
      if (language === 'ru' || (!region && russianDefaults.has(language))) return 'ru';
      break;
    } catch { /* Skip malformed tags. */ }
  }
  if (chineseZones.has(zone)) return 'zh-Hans';
  return russianZones.has(zone) ? 'ru' : 'en';
}

if (typeof module === 'object' && module.exports) {
  module.exports = {languages, labels, topics, resources, visitorLocale};
} else {
  runGuide();
}

function runGuide() {
  const $ = id => document.getElementById(id);
  const article = $('article');
  const localeButton = $('locale');
  const localeMenu = $('locale-menu');
  const languageNames = ['Русский', 'English', '简体中文'];
  const dialog = $('search-dialog');
  const find = $('find');
  const sidebar = document.querySelector('.sidebar');
  const themeKey = 'huetix.guide.theme';
  const localeKey = 'huetix.guide.locale';
  const demoURL = $('sidebar-demo').href;
  let lang, topic;

  const local = text => Array.isArray(text) ? text[languages.indexOf(lang)] : text;
  const route = (page, section = '') => '#' + lang + '/' + page.slug + (section ? '/' + section : '');

  const icons = {
    globe: 'M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0ZM2 12h20m-10-10c5 5 5 15 0 20-5-5-5-15 0-20Z',
    github: 'M9 19c-4.3 1.4-4.3-2.5-6-3m12 6v-3.9a3.4 3.4 0 0 0-.9-2.6c3-.3 6.2-1.5 6.2-6.7a5.2 5.2 0 0 0-1.4-3.6 4.8 4.8 0 0 0-.1-3.6s-1.1-.3-3.7 1.4a12.7 12.7 0 0 0-6.8 0C5.7 1.3 4.6 1.6 4.6 1.6a4.8 4.8 0 0 0-.1 3.6 5.2 5.2 0 0 0-1.4 3.6c0 5.2 3.2 6.4 6.2 6.7A3.4 3.4 0 0 0 8.4 18v4',
    users: 'M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2m20 0v-2a4 4 0 0 0-3-4m-2-12a4 4 0 0 1 0 8M13 7a4 4 0 1 1-8 0 4 4 0 0 1 8 0Z',
    chat: 'M21 11.5a8.5 8.5 0 0 1-8.5 8.5H4l1.7-4A8.5 8.5 0 1 1 21 11.5Z',
    send: 'M22 2 7 13m15-11-7 20-4-9-9-4 20-7Z',
    book: 'M12 7v14 M3 18V4a1 1 0 0 1 1-1h3a5 5 0 0 1 5 5 5 5 0 0 1 5-5h3a1 1 0 0 1 1 1v14a1 1 0 0 1-1 1h-4a4 4 0 0 0-4 2 4 4 0 0 0-4-2H4a1 1 0 0 1-1-1z',
    play: 'm9 5 12 7-12 7z',
    download: 'M12 3v12m-5-5 5 5 5-5M4 16v4a1 1 0 0 0 1 1h14a1 1 0 0 0 1-1v-4',
    store: 'M3 9l2-6h14l2 6v2a2 2 0 0 1-4 0 2 2 0 0 1-5 0 2 2 0 0 1-5 0 2 2 0 0 1-4 0z M5 13v8h14v-8 M10 21v-5h4v5',
    network: 'M9 3h6v6H9z M3 15h6v6H3z M15 15h6v6h-6z M12 9v3m-6 3v-3h12v3',
    receipt: 'M4 3l2 1 2-1 2 1 2-1 2 1 2-1 2 1 2-1v18l-2-1-2 1-2-1-2 1-2-1-2 1-2-1-2 1z M8 8h8m-8 4h8m-8 4h5',
    terminal: 'M4 4h16a1 1 0 0 1 1 1v14a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1z M7 9l3 3-3 3m6 0h4',
    package: 'm12 3 9 5v8l-9 5-9-5V8z M3 8l9 5 9-5m-9 5v8M7.5 5.5l9 5',
    webhook: 'M12 10a4 4 0 1 1 3.464-2 M10 15a4 4 0 1 1-3.464-2M15 13a4 4 0 1 1-1 5.5 M12 10l-3 5m7 2-4-7m-3 7h7',
    chart: 'M3 3v18h18 M8 16v-3 M13 16V6 M18 16V9',
    activity: 'M3 12h4l3-8 4 16 3-8h4',
    database: 'M3 6a9 3 0 1 0 18 0 9 3 0 1 0-18 0z M3 6v12a9 3 0 0 0 18 0V6 M3 12a9 3 0 0 0 18 0',
    right: 'M5 12h14m-7-7 7 7-7 7',
    link: 'M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71 M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71',
    left: 'M19 12H5m7 7-7-7 7-7',
    launch: 'M13 5h6v6m0-6-9 9 M19 13v5a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1h5',
    info: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0z M12 16v-4m0-4h.01',
    copy: 'M9 9h11a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1H10a1 1 0 0 1-1-1z M5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1',
    check: 'm5 12 4 4L19 6',
  };

  const topicIcons = {
    overview: 'book', start: 'right', demo: 'play', install: 'download', project: 'store',
    networks: 'network', orders: 'receipt', api: 'terminal', sdk: 'package',
    staff: 'users', support: 'chat', telegram: 'send', architecture: 'network', faq: 'info',
    delivery: 'webhook', reports: 'chart', diagnostics: 'activity', backup: 'database',
  };

  function node(tag, text, css) {
    const item = document.createElement(tag);
    if (text) {
      local(text).split(/[⟦⟧]/).forEach((part, i) => {
        if (i % 2) {
          const code = document.createElement('code');
          code.textContent = part;
          item.append(code);
        } else {
          item.append(part);
        }
      });
    }
    if (css) item.className = css;
    return item;
  }

  function icon(name) {
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    const path = document.createElementNS(svg.namespaceURI, 'path');
    svg.setAttribute('viewBox', '0 0 24 24');
    svg.setAttribute('aria-hidden', 'true');
    path.setAttribute('d', icons[name]);
    svg.append(path);
    return svg;
  }

  function anchor(href, text, css) {
    const a = node('a', text, css);
    a.href = href;
    return a;
  }

  function expand(open) {
    sidebar.classList.toggle('open', open);
    $('toggle').setAttribute('aria-expanded', String(open));
  }

  function navigation() {
    const list = $('topics');
    list.replaceChildren();
    let group, items;
    for (const page of topics) {
      if (group !== page.group) {
        group = page.group;
        items = node('ul');
        list.append(node('h2', labels[group]), items);
      }
      const li = node('li');
      const a = anchor(route(page), page.title);
      a.prepend(icon(topicIcons[page.slug]));
      if (page === topic) a.setAttribute('aria-current', 'page');
      li.append(a);
      items.append(li);
    }
  }

  function searchResults() {
    const words = value => local(value).normalize('NFKC').toLowerCase().replaceAll('ё', 'е');
    const query = words(find.value.trim()).split(/\s+/).filter(Boolean);
    const hits = text => query.filter(term => text.includes(term)).length;
    const matches = [];
    for (const page of topics) {
      const title = words(page.title);
      const context = [page.title, page.lead, page.note, labels[page.group]].filter(Boolean).map(words).join(' ');
      if (hits(context) === query.length) {
        matches.push({page, score: hits(title) * 4, heading: page.title});
        continue;
      }
      let best;
      const sections = page.steps.map(([heading, text, command, after], index) => {
        const prose = [heading, text, command?.text ?? command, after]
          .filter(Boolean).map(words).join(' ');
        const score = hits(title) * 4 + hits(words(heading)) * 2 + hits(prose);
        if (hits(context + ' ' + prose) === query.length && (!best || score > best.score)) {
          best = {page, heading, score, section: 'step-' + (index + 1)};
        }
        return prose;
      });
      if (best) matches.push(best);
      else if (hits([context, ...sections].join(' ')) === query.length) {
        matches.push({page, score: 0, heading: page.title});
      }
    }
    matches.sort((a, b) => b.score - a.score);
    const results = $('results');
    results.replaceChildren();
    for (const {page, heading, section} of matches) {
      const li = node('li');
      const a = anchor(route(page, section), null);
      const text = node('span');
      text.append(node('small', section ? page.title : labels[page.group]), node('span', heading));
      a.append(icon(topicIcons[page.slug]), text, icon('right'));
      li.append(a);
      results.append(li);
    }
    $('empty').hidden = matches.length !== 0;
    $('empty').textContent = matches.length ? '' : local(labels.none);
  }

  function showSearch() {
    expand(false);
    closeLocale();
    find.value = '';
    searchResults();
    dialog.showModal();
    dialog.scrollTop = 0;
    find.focus();
  }

  function focusArticle() {
    (article.querySelector('h1') || article).focus({preventScroll: true});
  }

  function codeBlock(command) {
    const {label = 'Shell', text} = typeof command === 'string' ? {text: command} : command;
    const block = node('div', null, 'code-block');
    const bar = node('div', null, 'code-bar');
    const copy = node('button', null, 'copy');
    const copyLabel = node('span', labels.copy);
    copy.append(icon('copy'), copyLabel);
    copy.type = 'button';
    const pre = node('pre');
    pre.tabIndex = 0;
    const code = node('code');
    code.textContent = text;
    pre.append(code);
    bar.append(node('span', label), copy);
    block.append(bar, pre);
    copy.onclick = async () => {
      const message = $('feedback');
      try {
        await navigator.clipboard.writeText(text);
        copy.firstChild.replaceWith(icon('check'));
        copyLabel.textContent = local(labels.copied);
        message.textContent = local(labels.copied);
      } catch {
        const selection = getSelection();
        const range = document.createRange();
        range.selectNodeContents(code);
        selection.removeAllRanges();
        selection.addRange(range);
        message.textContent = local(labels.copyFailed);
      }
    };
    return block;
  }

  function footer() {
    const foot = node('footer', null, 'article-footer');
    const credit = anchor('https://smisla.net/', labels.studio, 'studio-link');
    const license = node('details', null, 'huetix-license');
    license.append(node('summary', labels.licenseTitle), node('p', labels.licenseTerms));
    foot.append(credit, license, node('span', labels.beta));
    return foot;
  }

  function resourceLinks() {
    const links = node('nav', null, 'resource-links');
    links.setAttribute('aria-label', local(labels.resources));
    for (const [href, text, symbol] of resources) {
      const target = symbol === 'book' ? href + route(topics[0]) : href;
      const link = anchor(target, text);
      link.rel = 'noreferrer';
      link.prepend(icon(symbol));
      link.append(icon('launch'));
      links.append(link);
    }
    return links;
  }

  function renderArticle() {
    const outline = $('outline');
    outline.replaceChildren(node('h2', labels.outline));
    article.replaceChildren();

    const header = node('header', null, 'article-heading');
    const title = node('h1', topic.title);
    title.tabIndex = -1;
    header.append(title, node('p', topic.lead, 'lede'));
    if (topic.slug === 'overview') {
      const note = node('aside', null, 'note beta-note');
      const prose = node('div');
      prose.append(node('strong', labels.beta), node('p', labels.betaNotice));
      note.append(icon('info'), prose);
      header.append(note, resourceLinks());
    }
    if (topic.slug === 'demo') {
      const demo = anchor(demoURL, labels.openDemo, 'primary');
      demo.rel = 'noreferrer';
      demo.append(icon('launch'));
      header.append(demo);
    }

    const inlineOutline = node('details', null, 'inline-outline');
    inlineOutline.append(node('summary', labels.outline));
    const body = node('div', null, 'article-body');
    if (topic.slug === 'start') {
      body.id = 'steps';
      body.tabIndex = -1;
    }
    const steps = node('ol', null, 'steps');
    topic.steps.forEach(([title, text, command, after], index) => {
      const id = 'step-' + (index + 1);
      const step = node('li', null, 'step');
      const heading = node('h2', title);
      heading.id = id;
      heading.dataset.section = '';
      heading.tabIndex = -1;
      const permalink = anchor(route(topic, id), null, 'permalink');
      permalink.title = local(labels.permalink);
      permalink.setAttribute('aria-label', permalink.title + ' · ' + local(title));
      permalink.append(icon('link'));
      heading.append(permalink);
      step.append(heading, node('p', text));
      if (command) step.append(codeBlock(command));
      if (after) step.append(node('p', after));
      const related = topic.related && topics.find(page => page.slug === topic.related[index]);
      if (related) {
        const more = anchor(route(related), related.title, 'related');
        more.append(icon('right'));
        step.append(more);
      }
      steps.append(step);
      const link = anchor(route(topic, id), title);
      outline.append(link);
      inlineOutline.append(link.cloneNode(true));
    });
    body.append(steps);

    if (topic.note) {
      const note = node('aside', null, 'note');
      note.append(icon('info'), node('p', topic.note));
      body.append(note);
    }

    const articleNav = node('nav', null, 'article-nav');
    articleNav.setAttribute('aria-label', local(labels.menu));
    const index = topics.indexOf(topic);
    for (const [page, direction, label] of [
      [topics[index - 1], 'left', labels.previous],
      [topics[index + 1], 'right', labels.next],
    ]) {
      if (!page) continue;
      const previous = direction === 'left';
      const link = anchor(route(page), null, previous ? 'previous' : '');
      const text = node('span');
      text.append(node('small', label), node('strong', page.title));
      link.append(text);
      if (previous) link.prepend(icon(direction));
      else link.append(icon(direction));
      articleNav.append(link);
    }

    article.append(header, inlineOutline, body, articleNav, footer());
  }

  function resolveGuideLocale(requested) {
    if (languages.includes(requested)) return requested;
    const saved = readPreference(localeKey);
    return languages.includes(saved) ? saved : visitorLocale();
  }

  function readPreference(key) {
    try {
      return localStorage.getItem(key);
    } catch {
      return null;
    }
  }

  function savePreference(key, value) {
    try {
      localStorage.setItem(key, value);
    } catch {
      // Navigation and theme controls still work when storage is unavailable.
    }
  }

  function render(moveFocus = false) {
    const [requested, slug, section] = location.hash.slice(1).split('/');
    const newLang = resolveGuideLocale(requested);
    const newTopic = topics.find(t => t.slug === slug) || topics[0];
    if (newLang !== lang || newTopic !== topic) {
      lang = newLang;
      topic = newTopic;
      document.documentElement.lang = lang;
      document.title = local(topic.title) + ' · Huetix';
      $('brand').href = route(topics[0]);
      $('mobile-brand').href = route(topics[0]);
      $('context-label').textContent = local(topic.title);
      for (const [id, key] of [
        ['brand-label', 'title'], ['search-label', 'openSearch'], ['sidebar-demo-label', 'openDemo'],
        ['search-title', 'search'], ['skip', 'skip'],
      ]) $(id).textContent = local(labels[key]);
      for (const item of localeMenu.children) {
        item.setAttribute('aria-checked', String(item.dataset.language === lang));
      }
      for (const [id, key] of [
        ['locale', 'language'], ['toggle', 'menu'], ['topics', 'menu'], ['search', 'search'],
        ['outline', 'outline'], ['close-search', 'close'], ['find', 'search'],
      ]) $(id).setAttribute('aria-label', local(labels[key]));
      find.placeholder = local(labels.search);
      localeButton.title = local(labels.language) + ' · ' + languageNames[languages.indexOf(lang)];
      $('toggle').title = local(labels.menu);
      updateTheme();
      expand(false);
      navigation();
      renderArticle();
    }
    const heading = /^(step-\d+|steps)$/.test(section) ? $(section) : null;
    expand(false);
    article.querySelector('.inline-outline').open = false;
    markSection(heading?.dataset.section === '' ? heading.id : 'step-1');
    if (heading) {
      if (moveFocus) heading.focus({preventScroll: true});
      heading.scrollIntoView();
    } else {
      window.scrollTo(0, 0);
      if (moveFocus) focusArticle();
    }
  }

  function markSection(id) {
    const hash = route(topic, id);
    if ($('outline').querySelector('[aria-current]')?.hash === hash) return;
    for (const link of document.querySelectorAll('.outline a, .inline-outline a')) {
      if (link.hash === hash) link.setAttribute('aria-current', 'location');
      else link.removeAttribute('aria-current');
    }
  }

  function followReadingPosition() {
    const headings = [...article.querySelectorAll('[data-section]')];
    const top = document.querySelector('.topbar').getBoundingClientRect().bottom;
    const active = headings.find(heading => heading === document.activeElement) ||
      headings.find(heading => route(topic, heading.id) === location.hash);
    // A section near the end may be too short to scroll all the way to the top.
    if (active && active.getBoundingClientRect().top >= top - 1 &&
        active.getBoundingClientRect().bottom <= window.innerHeight) {
      markSection(active.id);
      return;
    }
    const bottom = window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 1;
    const reading = window.scrollY > 0 && bottom ? headings.at(-1) :
      headings.filter(heading => heading.getBoundingClientRect().top <= top + 24).at(-1);
    markSection(reading?.id || 'step-1');
  }

  function updateTheme() {
    const dark = document.documentElement.dataset.theme !== 'light';
    const button = $('theme');
    button.setAttribute('aria-pressed', String(dark));
    if (lang) {
      // Keep the toggle's accessible name stable across its pressed states.
      button.setAttribute('aria-label', local(labels.dark));
      button.title = local(dark ? labels.light : labels.dark);
    }
  }

  const savedTheme = readPreference(themeKey);
  if (savedTheme === 'light' || savedTheme === 'dark') document.documentElement.dataset.theme = savedTheme;

  $('theme').onclick = () => {
    const theme = document.documentElement.dataset.theme === 'light' ? 'dark' : 'light';
    document.documentElement.dataset.theme = theme;
    savePreference(themeKey, theme);
    updateTheme();
  };

  const demoIcon = node('span');
  demoIcon.append(icon('play'));
  $('sidebar-demo').prepend(demoIcon);
  $('sidebar-demo').append(icon('launch'));
  $('toggle').onclick = () => {
    const open = !sidebar.classList.contains('open');
    expand(open);
    if (open) ($('topics').querySelector('[aria-current="page"]') || $('topics').querySelector('a'))?.focus();
  };
  function closeLocale(returnFocus = false) {
    localeMenu.hidden = true;
    localeButton.setAttribute('aria-expanded', 'false');
    if (returnFocus) localeButton.focus();
  }

  function openLocale(index = languages.indexOf(lang)) {
    expand(false);
    localeMenu.hidden = false;
    localeButton.setAttribute('aria-expanded', 'true');
    localeMenu.children[index].focus();
  }

  for (const [index, language] of languages.entries()) {
    const item = node('button', languageNames[index]);
    item.type = 'button';
    item.lang = language;
    item.dataset.language = language;
    item.tabIndex = -1;
    item.setAttribute('role', 'menuitemradio');
    item.append(icon('check'));
    item.onclick = () => {
      closeLocale(true);
      const [, , section] = location.hash.slice(1).split('/');
      savePreference(localeKey, language);
      location.hash = language + '/' + topic.slug + (section ? '/' + section : '');
    };
    localeMenu.append(item);
  }

  localeButton.onclick = () => localeMenu.hidden ? openLocale() : closeLocale();
  localeButton.onkeydown = event => {
    if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return;
    event.preventDefault();
    openLocale(event.key === 'ArrowDown' ? 0 : languages.length - 1);
  };
  localeMenu.onkeydown = event => {
    if (event.key === 'Tab') {
      closeLocale(true);
      return;
    }
    if (event.key === 'Escape') {
      event.preventDefault();
      event.stopPropagation();
      closeLocale(true);
      return;
    }
    if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return;
    event.preventDefault();
    const items = [...localeMenu.children];
    const current = items.indexOf(document.activeElement);
    const offset = event.key === 'ArrowDown' ? 1 : -1;
    const next = event.key === 'Home' ? 0 : event.key === 'End' ? items.length - 1 :
      (current + offset + items.length) % items.length;
    items[next].focus();
  };
  $('skip').onclick = () => {
    window.scrollTo(0, 0);
    focusArticle();
  };
  $('search').onclick = showSearch;
  $('close-search').onclick = () => dialog.close();
  find.oninput = searchResults;
  dialog.addEventListener('keydown', event => {
    if (event.key === 'Escape') {
      event.preventDefault();
      dialog.close();
      return;
    }
    const links = [...$('results').querySelectorAll('a')];
    if (!links.length) return;
    if (event.target === find && event.key === 'Enter') {
      event.preventDefault();
      links[0].click();
    }
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      const current = links.indexOf(document.activeElement);
      const next = event.key === 'ArrowDown' ? current + 1 : current - 1;
      (links[next] || find).focus();
    }
  });
  document.addEventListener('focusin', event => {
    if (!localeMenu.hidden && !localeButton.parentElement.contains(event.target)) closeLocale();
  });
  document.addEventListener('click', event => {
    if (!localeButton.parentElement.contains(event.target)) closeLocale();
    if (!event.target.closest('.sidebar, #toggle')) expand(false);
    const a = event.target.closest('a[href^="#"]');
    if (!a || event.defaultPrevented || event.ctrlKey || event.metaKey || event.altKey || event.shiftKey) return;
    if (sidebar.contains(a)) expand(false);
    if (dialog.open) dialog.close();
    if (a.hash === location.hash) {
      event.preventDefault();
      render(true);
    }
  });

  document.addEventListener('keydown', event => {
    if (!dialog.open && event.key === 'Escape' && sidebar.classList.contains('open')) {
      expand(false);
      $('toggle').focus();
    }
    if ((event.key === '/' || ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k')) &&
        !event.altKey &&
        !dialog.open && !event.target.closest('input, textarea, select, [contenteditable]')) {
      event.preventDefault();
      showSearch();
    }
  });
  window.addEventListener('hashchange', () => render(true));
  window.addEventListener('scroll', followReadingPosition, {passive: true});
  render();
}
