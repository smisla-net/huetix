# Huetix SDK для TypeScript и JavaScript

SDK 0.0.1 (бета). Серверные клиенты Merchant API: **v1** для обычных USD-счетов и отдельный **MANUAL v2** для счёта в фиате с оплатой USDT в BSC. Node.js 22.13+, ESM, TypeScript-декларации в пакете, без зависимостей при исполнении.

[Матрица операций, архивы и подключение агента](../../docs/api/sdk.md).

## Установка из исходников

В каталоге серверного приложения установите локальный пакет. Замените путь на путь к этой копии Huetix.

```sh
npm install --offline --ignore-scripts --no-audit --no-fund /path/to/Huetix/sdk/typescript
node --input-type=module -e 'import { HuetixClient, ManualFiatClient } from "@huetix/merchant-sdk"; console.log(typeof HuetixClient, typeof ManualFiatClient)'
```

Проверка импорта выводит `function function`. Ключи и адрес сервера для неё не нужны.

## Первое подключение и чтение

Задайте в серверной конфигурации точную доверенную HTTPS-базу checkout/API, проектный токен с `orders:read` и ожидаемый ID проекта (`HUETIX_EXPECTED_PROJECT`). Для чтения возьмите **оба** локально сохранённых идентификатора: внешний номер заказа и точный `trade_id` (`HUETIX_TEST_TRADE_ID`) из своей БД или кабинета этого проекта. Не принимайте эти значения из формы покупателя. Штатная проверка подтверждает только право чтения указанного проекта, а не готовность платежей, право создания или привязку подписанного вебхука.

```ts
import { HuetixClient } from '@huetix/merchant-sdk';

const client = new HuetixClient(
  process.env.HUETIX_CHECKOUT_ORIGIN!,
  process.env.HUETIX_ORDER_TOKEN!,
);
const savedTrade = process.env.HUETIX_TEST_TRADE_ID;
if (!savedTrade || /^[A-Za-z0-9]{18}$/.exec(savedTrade)?.[0] !== savedTrade) {
  throw new Error('Read the saved trade_id in the expected project first.');
}
await client.confirmProject(process.env.HUETIX_EXPECTED_PROJECT!);
const current = await client.getOrder('shop-order-42'); // сохранённый внешний номер
if (current.tradeId !== savedTrade || current.created !== null) {
  throw new Error('Saved invoice not confirmed.');
}
console.log(current.status);
```

В JavaScript тот же пример работает без `!`. Скопируйте [CLI-пример](examples/create-read.mjs) из той же копии исходников, что и SDK. Команда принимает один внешний номер, а `trade_id` получает из `HUETIX_TEST_TRADE_ID`. Лишний аргумент с ценой или незаданный/некорректный `trade_id` отклоняется **до сети**. При несовпадении проекта команда не читает заказ; старый сервер без маршрута проверки также не подтверждён. После чтения другой `trade_id` не подтверждает сохранённый счёт, даже если внешний номер совпал. Команда не создаёт счёт, не печатает статус другого счёта, checkout-ссылку или токен.

Для собственного сценария создания нужен проектный токен с `orders:create` и `orders:read`. Сначала сохраните в БД магазина неизменяемое намерение: доверенный origin, ожидаемый проект, постоянный внешний номер, точную цену USD строкой, метод и локальную версию ключа подписи; не перезаписывайте его на повторе. Затем подтвердите проект и только после этого явно вызывайте `createOrder`. Сохраните полученный счёт и независимо подтверждённую привязку версии подписи до передачи ссылки. Предыдущий неопределённый ответ GET/POST не доказывает замороженную версию ключа и не позволяет автоматически сформировать привязку. [Готовый шаблон durable saved-intent с контрактом локальной транзакции](../go/examples/saved-intent/saved_intent.go) показывает эту границу; простой CLI её не подменяет.

- `money` — исходная цена USD, `amount` и `amountRaw` — точные суммы криптовалюты, `rate` — курс. Это строки, в том числе для 18 знаков и чисел больше `Number.MAX_SAFE_INTEGER`. Не пересчитывайте реквизиты.
- `created`: `true` при HTTP 201, `false` при точном повторе POST, `null` при GET. `status`: 1 ждёт, 2 оплачен, 3 истёк, 4 отменён.
- Пример выдачи: USDT/BSC. Метод и необязательный `paymentContract` передаются серверу; SDK не включает сеть и не определяет её готовность. Для `ton.gram` и `usdt.ton` в v1 передайте `paymentContract: 'ton-memo-v1'` и покажите обязательный сохранённый memo. SDK отклоняет неполные или противоречивые TON-реквизиты, включая несовпадение сохранённого raw-адреса получателя с каноническим friendly-адресом. Для перехода покупателя используйте проверенную `paymentUrl`, а не вспомогательный `paymentUri`.
- GET читает только состояние счёта. Он не подтверждает доставку или зачисление вебхука у магазина. Обработка подписанного уведомления и одно зачисление перед ответом 200: [пример получателя](../../examples/merchant-v1/README.md).

## Обычный подписанный callback Merchant v1

`acceptPaidV1` входит в SDK из этой копии исходников. Область: обычный счёт в USD с оплатой USDT в BSC, не TON, другой актив, MANUAL v2 или callback v3.

1. На доверенном сервере магазина выберите отдельный точный HTTPS POST-адрес для проекта, проверяйте ожидаемые TLS-имя, Host и путь без query и редиректов. Не выбирайте проект из callback или переданного клиентом forwarded-заголовка. До JSON middleware ограничьте чтение тела 4096 байтами и коротким тайм-аутом; принимайте единственный `Content-Type: application/json`, без `Content-Encoding`. Не принимайте неполное тело и не пересобирайте JSON.
2. Передайте неизменённый `Uint8Array` и ваш `PaidV1Store`. `lookupSaved` ищет неподтверждённый `tradeId` **только** в уже настроенном проекте и достаёт ранее сохранённый счёт, подтверждённое именно для него поколение ключа и ключ этого поколения. Храните отдельный секрет подписи для каждого проекта, не используйте один секрет для нескольких магазинов. Обычный Create/GET v1 не удостоверяет поколение. Если оно неизвестно, не привязывайте счёт из callback и не пробуйте текущий или чужой ключ.
3. `commitPaid` в собственной транзакции магазина повторно сверяет закреплённые условия и версию ключа, атомарно сохраняет единственное зачисление (`projectId`, `tradeId`, `paid`) и отпечаток исходных байтов. После заведомого COMMIT читает точную запись с одним эффектом. При повторе возвращает `exact-replay` только для той же записи и исходных байтов; изменённое тело или условия, неизвестный COMMIT и неоднозначное чтение не подтверждает.

```ts
import { acceptPaidV1, type PaidV1Store } from '@huetix/merchant-sdk';

// В вашем уже настроенном обработчике: exactRouteBody — ограниченные
// неизменённые bytes, store — адаптер вашей БД, signal — отмена запроса.
const reply = (exactRouteBody: Uint8Array, store: PaidV1Store, signal: AbortSignal) =>
  acceptPaidV1(exactRouteBody, store, signal); // Передайте этот статус клиенту без подмены.
```

Только `200` подтверждает для Huetix одну уже сохранённую операцию. При неизвестном результате SDK не повторяет запись сам и не отвечает `200`; повтор приходит тем же подписанным событием и проверяется по сохранённой записи. Если `lookupSaved` возвращает `null`, TypeScript возвращает `404`; если чтение хранилища бросает исключение, возвращает `503`. Пример Go возвращает `404` в обоих случаях. Ни один из этих статусов не подтверждает доставку: Huetix может повторить исходное событие. Не подменяйте `400`, `404` и `503` на успешный HTTP. V1-подпись сверяет канонические поля (исторический MD5), а не JSON-представление и не проект/поколение; точный SHA-256 нужен для повтора, не вместо подписи. Суммы остаются строками. Не логируйте тело, ключ и реквизиты. SDK не запускает listener и не определяет TLS/маршрут или транзакцию за ваш магазин.

## Bitcoin и Litecoin

`createUTXOOrder({ externalOrderId, money, projectId, network, address, callbackVersion })`
проверяет выдачу по заранее настроенному получателю с `network` равным `bitcoin:main`
или `litecoin:main`. Задайте неизменяемую версию ключа десятичной строкой, например
`"7"`. Возвращённый `freshCheckout()` выдаёт ссылку только для нового ожидающего счёта.
До показа ссылки сохраните полученные условия и привязку. Для callback используйте
`verifyPaidUTXO(rawBytes, { projectId, keyVersion, signingKey, saved })`. В транзакции
магазина привяжите одно зачисление к счёту, идентичности выхода и хешу исходного
уведомления. Подтвердите HTTP 200 после известного COMMIT.

## Повторы и ошибки

SDK отправляет ровно один HTTPS-запрос, не следует редиректам, не использует cookies, прокси окружения или автоматические повторы. При `HuetixTransportError` либо `HuetixError.outcomeUnknown` **сохраните тот же ID и то же намерение**. Если нужно, повторите тот же POST с исходной ценой, методом и контрактом. Не создавайте заказ с новым ID даже после GET 404: сохранение первого счёта могло ещё не отразиться в ответе.

Неизвестный либо неполный HTTP 4xx из промежуточного сервера тоже считается неопределённым результатом POST. Проверенные отказы Merchant API по-прежнему возвращают точный безопасный код.

У `HuetixAPIError` есть `code` и `httpStatus`: например, конфликт намерения (409), метод не готов (503), недостаточно прав (401), неизвестный заказ своего проекта либо чужой номер (404). Не принимайте неизвестный ответ за успех. `HuetixProtocolError` означает неожиданный статус или неподходящий ответ. Никакая ошибка SDK не включает токен, ответ целиком или ссылку из редиректа. Не включайте транспортную отладку Node с рабочими ключами.

Единственный валидный заголовок `X-Request-ID` (32 строчные hex-цифры) возвращается отдельным `error.requestId`; он не добавляется к сообщению ошибки. Если заголовки уже получены по проверенному HTTPS, ID сохраняется даже при сбое чтения тела. При сбое до заголовков, отсутствии, повторе или неверном формате ID поле равно `null`. Этот ID помогает поддержке, но не доказывает оплату или доставку. Это поведение текущих исходников; ранее выданный `huetix-merchant-sdk-0.1.0-fb4c1f07.tgz` при транспортной ошибке по-прежнему возвращает `null`. Ожидание одного запроса по умолчанию 30 секунд; можно задать `timeoutMs`.

## Тесты

В каталоге SDK: `npm test`. Нужны Node и OpenSSL. HTTPS-тесты создают одноразовый сертификат и оба слушателя только на loopback. Отдельный v1 callback-тест использует только одноразовую SQLite (`node --test ./test/paid-v1.test.js`), без портов и внешних запросов. Они проверяют клиентский wire-контракт, область токена, сохранённый повтор и отказные сценарии. Это не испытание установленного Huetix, PostgreSQL, реальных платежей или вебхуков. Никакие реальные токены не нужны.

Проверка TypeScript-деклараций с уже установленным компилятором, из каталога SDK:

```sh
tsc --strict --target ES2022 --module NodeNext --noEmit test/consumer.type-test.ts
```

## Первая проверка MANUAL v2

После [локальной установки SDK](#установка-из-исходников) запустите [`manual-fiat-smoke.mjs`](examples/manual-fiat-smoke.mjs) из пакета, например `node ./node_modules/@huetix/merchant-sdk/examples/manual-fiat-smoke.mjs read existing-v2-reference`. Для v1 аналогичный путь заканчивается на `examples/create-read.mjs`. Используйте те же настройки `HUETIX_CHECKOUT_ORIGIN` и `HUETIX_ORDER_TOKEN`, что для v1. Также обязателен HUETIX_EXPECTED_PROJECT: точный ID выбранного проекта. При read и check SDK сначала подтверждает, что ключ чтения относится к этому проекту. При несовпадении, неподдерживаемом ответе или недоступности проверки он не вызывает MANUAL API. Это не проверка выпуска счетов или ключа вебхука. Тестовый проект должен отдельно разрешать MANUAL v2, иметь действующее правило для выбранного фиата и профиль подписанного уведомления `huetix-paid-v3`.

```sh
# Только прочитать существующий счёт; нужен orders:read.
node manual-fiat-smoke.mjs read existing-v2-reference

# В отдельном тестовом проекте: новый JPY-счёт, GET и точный повтор POST.
# Нужны orders:create и orders:read. Не отправляйте перевод.
node manual-fiat-smoke.mjs check fresh-jpy-reference JPY '201'
```

`check` создаёт настоящий счёт в указанном экземпляре Huetix. Повтор делает только после успешной выдачи и совпадения сохранённых условий. При любой ошибке останавливается: не меняйте номер, валюту или сумму и не переключайтесь на v1. `payment_not_ready` не включает метод и не означает, что нужно создавать счёт с другим номером. Успех проверяет выдачу, чтение и идемпотентность на выбранном экземпляре, но не перевод, зачисление или подтверждение вебхука.

## Fixed fiat v2 (BSC USDT only)

Use the explicit `ManualFiatClient` with a project key on a server. This is
the typed checkout-v3 path for all 30 fixed MANUAL currencies, with manual
quote and recipient independently enabled in the Huetix installation. This
client never calls v1 or a historical RUB callback. It does not enable any
payment method or set a rate.

```js
import { ManualFiatClient } from '@huetix/merchant-sdk';

const client = new ManualFiatClient(process.env.HUETIX_CHECKOUT_ORIGIN, process.env.HUETIX_ORDER_TOKEN);
const intent = { externalOrderId: 'order-42', fiat: 'KWD', money: '12.300' };
const order = await client.createOrder(intent);
// Persist the exact returned order before sending order.paymentUrl to the buyer.
const saved = await client.getOrder(intent.externalOrderId);
```

Money, converted amount, on-chain units and rate are exact decimal strings.
The v2 original amount is `order.original`; the BSC USDT amount is
`order.amount`. The API's `paid` readback is a store-scoped observation, not
a merchant credit, acknowledgement or reason to issue a replacement. Retry
an uncertain Create only with the same permanent reference, exact currency
and money. Never redirect or fall back to another version on an error.

For callbacks, pass the **raw request bytes** to `verifyManualPaidV3` with
the **locally configured** project ID, key version/bytes and exact saved v2
order. Do not select a merchant tenant or signing key from the unverified
request. The verifier binds the distinct `huetix-paid-v3` domain, exact
money, receipt identity and saved rail; it returns verified evidence only.
Before returning HTTP 200, commit the credit (or fulfillment outbox) and a unique
project/event record together. Use the returned exact wire SHA-256 to compare
a retry to the record; a conflicting retry is not a second credit. A valid
signature or a Paid GET alone must not acknowledge a delivery. Legacy v1/v2
callback protocols still require their own verifiers and endpoints.

From `sdk/typescript`, `npm test` runs the original v1 checks and
separate typed v2/signed v3 checks on synthetic local TLS, with no real funds
or server installation.
