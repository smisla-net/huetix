# Сборка Huetix

[Корневой Dockerfile](Dockerfile) собирает кабинет и страницу оплаты из одного коммита. В образ входят шлюз, инструменты обновления и встроенная справка. Для сервиса нужны отдельные домены HTTPS и стабильная версия PostgreSQL 18 начиная с 18.6. В комплекте закреплён образ 18.7. Все роли базы и тома описаны в [Compose](deploy/compose.yaml).

## Локальный образ

Понадобятся Git, Bash, Docker с Buildx и `sha256sum`. Для развёртывания готового образа переходите сразу к [установке](deploy/README.md). Команда берёт только файлы из выбранного коммита. Проверьте `git status` и сохраните нужные изменения в Git до сборки.

```bash
set -euo pipefail
rev=$(git rev-parse --verify HEAD)
tree=$(git rev-parse "$rev^{tree}")
lock=$(git show "$rev:frontend/package-lock.json" | sha256sum | cut -d' ' -f1)
git archive --format=tar "$rev" | docker buildx build \
  --platform linux/amd64 --file Dockerfile \
  --build-arg "BUILD_SHA=$rev" --build-arg "SOURCE_TREE=$tree" \
  --build-arg "FRONTEND_LOCK_SHA256=$lock" \
  --tag "huetix:$rev" --load -
test "$(docker run --rm --network none "huetix:$rev" version --build-sha)" = "$rev"
docker run --rm --network none "huetix:$rev" version
```

Первая команда запуска сверяет полный SHA, вторая показывает версию Huetix. Для [установки](deploy/README.md) откройте доступ к образу на сервере. В `HUETIX_IMAGE` передайте ссылку с digest из доверенного реестра, в `HUETIX_BUILD` — полный SHA этой же сборки.

## Ссылки на исходный код и лицензию · Source and license · 源代码与许可证

**Русский.** Для публичной сборки сначала проверьте, что точная версия доступна без авторизации в [Huetix](https://github.com/smisla-net/huetix). Добавьте к команде сборки `--build-arg "HUETIX_PUBLIC_SOURCE_SHA=$rev"`. В кабинете и на страницах оплаты появятся ссылки на исходный код и лицензию этой ревизии. Пустое значение скрывает ссылки. При несовпадении с `BUILD_SHA` сборка прервётся. До передачи сборки проверьте комплект исходников, уведомления и обе ссылки в браузере без входа в GitHub.

**English.** For a public build, first check that the exact revision is accessible in [Huetix](https://github.com/smisla-net/huetix) without signing in. Add `--build-arg "HUETIX_PUBLIC_SOURCE_SHA=$rev"` to the build command. The dashboard and checkout pages will link to that revision and its license. An empty value hides the links. A mismatch with `BUILD_SHA` stops the build. Before distributing the build, verify its corresponding source package, notices and both links in a browser signed out of GitHub.

**简体中文。** 构建公开版本前，请在未登录时确认 [Huetix](https://github.com/smisla-net/huetix) 中的对应提交可以访问。将 `--build-arg "HUETIX_PUBLIC_SOURCE_SHA=$rev"` 加入构建命令。管理后台和付款页面会显示该提交的源代码和许可证链接。空值会隐藏链接，若与 `BUILD_SHA` 不匹配则构建失败。分发前请核对对应的源码包和声明，并在未登录 GitHub 的浏览器中检查这两个链接。

## Передать образ серверу

Войдите в реестр на компьютере со сборкой и на сервере установки. Замените пример ниже именем репозитория, которым вы управляете. Следующие команды публикуют образ в этом реестре. Выполните их в том же сеансе, где определена переменная `rev`.

```bash
repo=registry.example.org/shop/huetix
docker tag "huetix:$rev" "$repo:$rev"
docker push "$repo:$rev"
docker image inspect "$repo:$rev" --format '{{range .RepoDigests}}{{println .}}{{end}}'
printf 'HUETIX_BUILD=%s\n' "$rev"
```

Возьмите строку с вашим репозиторием и `@sha256:` для `HUETIX_IMAGE`. Сверьте digest с ответом `docker push`. Сохраните этот образ и ревизию вместе с [резервной копией](docs/operator/backup.md).

## Проверки

```bash
go test -mod=readonly ./...
(cd sdk/go && go test ./...)
bash scripts/test-postgres.sh
```

Используйте Linux amd64, Go 1.26.12, Node.js 24 и Python 3. Для проверки исходников не передавайте переменные подключения к рабочей базе. Тесты со специальными требованиями к хранилищу пропускаются без своих временных окружений.

[Сценарий с PostgreSQL](scripts/test-postgres.sh) собирает тесты шлюза и кабинета из Git HEAD вместе с интерфейсом покупателя. Для каждой проверки запускается отдельный контейнер PostgreSQL 18.7 без внешней сети. Имена баз и ролей заданы в сценарии, каталог данных находится в памяти. Проверяются гостевые счета, выдача и вебхуки, доступ к ссылкам в кабинете и через Telegram, изоляция ролей BNB, продолжение сканирования TRON после смены источника и сверка перевода TON по HTTPS. Запросы к Telegram обрабатываются внутри теста. Пропуск любой из этих проверок завершает сценарий с ошибкой. При первой сборке Docker потребуется сеть для загрузки образов и зависимостей.

## Изменить интерфейс

Используйте Node.js 24.24.0 с npm и Go 1.26.12. Админка и страница оплаты используют общие модули TypeScript из `frontend/src`. Все компоненты Huetix и их зависимости находятся в `frontend/`. Dockerfile собирает оба набора ресурсов и встраивает их в исполняемый файл.

```bash
cd frontend
npm ci --ignore-scripts --no-audit --no-fund
npm run build
npm run build:buyer
npm test
node --test src/checkout/tests/*.test.mjs ../tests/checkout-compatible-support.test.mjs
```

[Справка](docs/operator/documentation.md) работает без npm. Команда `go test ./backend/gateway/ownerweb` из корня проверяет доступ со стороны админки и покупателя.

<a id="versioning"></a>

## Версии

Первая бета Huetix — **0.0.1**. Пока она готовится, сборки различаются SHA коммита и digest образа. Номер продукта меняется при подготовке следующего выпуска. До 1.0.0 совместимость уточняйте в [истории изменений](CHANGELOG.md).

| Изменение | Пример следующего номера |
| --- | --- |
| Исправление ошибки без изменения контракта | 0.0.1 → 0.0.2 |
| Новая возможность с сохранением прежних сценариев | 0.0.2 → 0.1.0 |
| Изменение контракта до стабильного выпуска | 0.1.0 → 0.2.0 с инструкцией по переходу |
| Первый стабильный выпуск после приёмки | 1.0.0 |
| Несовместимое изменение стабильной версии | 1.4.2 → 2.0.0 с инструкцией по переходу |

Выберите самое значимое изменение и обнулите младшие разряды. Версия в `backend/version.go`, интерфейсе, метках OCI, установщике, SDK, примерах и документации должна совпадать. Для тега Git добавляйте префикс `v`. Статус предварительного выпуска указывайте отдельно. Версии API и форматов данных меняются по своим правилам.
