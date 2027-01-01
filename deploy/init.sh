#!/usr/bin/env bash
# Create credentials once, next to compose.yaml. Never print the passwords.
set -euo pipefail
set +x
umask 077
export LC_ALL=C
cd -- "$(dirname -- "$0")"

fail() { printf 'Huetix: %s\n' "$*" >&2; exit 1; }
[[ $# == 4 || $# == 5 ]] || fail 'usage: ./init.sh IMAGE@sha256:DIGEST OWNER_ORIGIN CHECKOUT_ORIGIN PROXY_CIDR [DEMO_ORIGIN]'
[[ ! -e .env && ! -L .env ]] || fail '.env already exists. Keep the original credentials.'
[[ -f compose.yaml ]] || fail 'Missing compose.yaml from this release.'
[[ $1 =~ ^[a-z0-9][a-z0-9._:/-]*@sha256:[0-9a-f]{64}$ ]] || fail 'Pin the image by sha256 digest.'
origin='^https://[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$'
[[ $2 =~ $origin && $3 =~ $origin && $2 != "$3" ]] || fail 'Use separate HTTPS hostnames for the owner and checkout.'
if [[ $# == 5 ]]; then
    [[ $5 =~ $origin && $5 != "$2" && $5 != "$3" ]] || fail 'The optional demo needs a third HTTPS hostname.'
fi
[[ $4 =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}/32$ || $4 =~ ^[0-9a-fA-F:]+:[0-9a-fA-F:]*/128$ ]] ||
    fail 'Specify the trusted proxy address as IPv4/32 or IPv6/128.'
for var in ${!HUETIX_@} COMPOSE_PROJECT_NAME COMPOSE_FILE COMPOSE_ENV_FILES COMPOSE_DISABLE_ENV_FILE; do
    [[ -v "$var" ]] || continue
    fail "Сбросьте $var перед установкой. Unset $var before installation. 请在安装前取消设置 $var。"
done
command -v openssl >/dev/null || fail 'OpenSSL is required.'
docker image inspect "$1" >/dev/null 2>&1 || docker pull --platform linux/amd64 "$1"
revision=$(docker image inspect "$1" --format '{{index .Config.Labels "org.opencontainers.image.revision"}}')
[[ $revision =~ ^[0-9a-f]{40}$ ]] || fail 'Missing source revision in the image.'
[[ $(docker image inspect "$1" --format '{{.Os}}/{{.Architecture}} {{index .Config.Labels "org.opencontainers.image.version"}}') == 'linux/amd64 0.0.1' ]] ||
    fail 'Expected a Huetix 0.0.1 image for Linux amd64.'

# Compose otherwise shares volumes between unrelated directories named deploy.
project_id=$(openssl rand -hex 10)
[[ $project_id =~ ^[0-9a-f]{20}$ ]] || fail 'Не создан ID установки. Installation ID generation failed. 无法生成安装标识。'
temp=$(mktemp .env.XXXXXXXX)
trap 'rm -f -- "$temp"' EXIT
{
    printf 'COMPOSE_PROJECT_NAME=huetix-%s\n' "$project_id"
    printf 'HUETIX_IMAGE=%s\nHUETIX_BUILD=%s\n' "$1" "$revision"
    printf 'HUETIX_OWNER_ORIGIN=%s\nHUETIX_CHECKOUT_ORIGIN=%s\n' "$2" "$3"
    printf 'HUETIX_PROXY_CIDRS=%s\nHUETIX_DEMO_ORIGIN=%s\n' "$4" "${5:-}"
    printf 'HUETIX_OWNER_USERNAME=admin\n'
    for role in OWNER DB_ADMIN DB_MIGRATION DB_RUNTIME; do
        password=$(openssl rand -hex 32)
        [[ $password =~ ^[0-9a-f]{64}$ ]] || fail 'Credential generation failed.'
        printf 'HUETIX_%s_PASSWORD=%s\n' "$role" "$password"
    done
} >"$temp"
unset password
docker compose --env-file "$temp" -f compose.yaml config --quiet
ln -T -- "$temp" .env
printf 'Created .env (0600) for Huetix 0.0.1, revision %s. Keep a private copy before starting.\n' "$revision"
