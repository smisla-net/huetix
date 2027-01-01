#!/bin/sh
# Only the two one-shot containers can write their respective receipts.
# The gateway can write UTXO reservations and the maintenance mailbox. The database migration credentials never reach it.
set -eu
umask 077
if [ "${0##*/}" = huetix-recovery ]; then
    [ "$#" -eq 0 ] || exit 2
    set -- recovery-token
fi
refuse() { echo "Huetix stopped ($1). See deploy/README.md and preserve all volumes." >&2; exit 1; }

[ "${HUETIX_DEPLOYMENT_MODE:-}" = networks ] || refuse mode
case "$DB_ROLE_PASSWORD" in *[!a-zA-Z0-9]*|'') refuse password ;; esac
[ "${#DB_ROLE_PASSWORD}" -ge 32 ] || refuse password
# Keep the bootstrap password out of child process environments.
if [ "$1" = prepare ]; then
    unset owner_password
    owner_password=$ADMIN_PASSWORD
    unset ADMIN_PASSWORD
fi
unset suffix
suffix=":$DB_ROLE_PASSWORD@db:5432/huetix?sslmode=verify-full&sslrootcert=/run/huetix-pg/ca.pem"
unset DB_ROLE_PASSWORD

oid=$(cat /run/huetix-pg/oid)
ca=$(sha256sum /run/huetix-pg/ca.pem)
target="${ca%% *} $oid $HUETIX_BUILD"
installed=/run/huetix-install/installed
receipt=/run/huetix-mode/selection
export HUETIX_RUNTIME_MODE=gateway
export HUETIX_M0_INSTALL_OID="$oid" HUETIX_M0_INSTALL_BUILD="$HUETIX_BUILD"
export HUETIX_M0_USDC_SCHEMA=1 HUETIX_M0_BNB_SCHEMA=1 HUETIX_M0_TRON_SCHEMA=1
export HUETIX_M0_ETH_SCHEMA=1 HUETIX_M0_ETH_USDC_SCHEMA=1 HUETIX_M0_ETH_NATIVE_SCHEMA=1
export HUETIX_M0_ETH_DELEGATED_SCHEMA=1 HUETIX_M0_USDC_PREVIEW_DEBT_SCHEMA=1

matches() { [ -f "$1" ] && [ "$(cat "$1")" = "$2" ]; }
record() { printf '%s\n' "$2" >"$1.tmp" && mv "$1.tmp" "$1"; }
probe() { huetix migrate --check-empty; }

# A replacement for the bootstrap task on an already commissioned stack.
# It has no fallback to prepare, no migration role, and no writable state.
if [ "$1" = verify-installed ]; then
    [ "$#" -eq 1 ] && [ "$(id -u)" = 10001 ] && [ -f "$installed" ] || refuse installation
    case "$HUETIX_BUILD" in *[!a-f0-9]*) refuse build ;; esac
    [ "${#HUETIX_BUILD}" = 40 ] || refuse build
    [ -z "${ADMIN_PASSWORD+x}${MIGRATE_PASSWORD+x}${POSTGRES_PASSWORD+x}${POSTGRESQL_MIGRATION_DSN+x}${PGPASSWORD+x}${HUETIX_DB_ADMIN_PASSWORD+x}${HUETIX_DB_MIGRATION_PASSWORD+x}${HUETIX_OWNER_PASSWORD+x}" ] || refuse credentials
    awk '
        BEGIN {
            required["/"]=1
            n=split("pg install mode networks bitcoin litecoin approval", names, " ")
            for (i=1;i<=n;i++) required["/run/huetix-" names[i]]=1
        }
        $5 in required { if ($6 !~ /^ro(,|$)/ || seen[$5]++) bad=1 }
        $5 ~ /^\/run\/huetix-[^\/]+\// { bad=1 }
        END { for (path in required) if (!seen[path]) bad=1; exit bad+0 }
    ' /proc/self/mountinfo || refuse mounts
fi

if [ "$1" = migrate ]; then
    if [ -e "$installed" ]; then
        matches "$installed" "$target" || refuse installation
        exit 0
    fi
    matches "$receipt" "networks $target" || refuse preparation
    export POSTGRESQL_MIGRATION_DSN="postgresql://huetix_migrate$suffix"
    export HUETIX_M0_DATABASE_ROLE=huetix_runtime
    probe
    # A failed multi-commit bootstrap must be inspected, never resumed blindly.
    mkdir /run/huetix-install/started || refuse partial
    # Never recreate missing reservation directories on a restart/restore.
    for coin in bitcoin litecoin; do
        root=/run/huetix-$coin
        [ ! -e "$root/binding" ] || refuse reservations
        mkdir -m 0700 "$root/receipts" || refuse reservations
        printf 'huetix-utxo-reservations-v1\n%s:main\n' "$coin" > "$root/receipts/format"
        record "$root/binding" "$coin $target"
    done
    huetix migrate --fresh
    record "$installed" "$target"
    exit 0
fi

export POSTGRESQL_DSN="postgresql://huetix_runtime$suffix"
export HUETIX_M0_FIXED_FIAT_RUNTIME_PROFILE=manual-common
dir=/run/huetix-networks
identity=$(printf '%s\000' "$HUETIX_M0_OWNER_USERNAME" "$HUETIX_M0_OWNER_ORIGIN" \
    "$HUETIX_M0_CHECKOUT_ORIGIN" | sha256sum)
# An approved same-schema reader can use the original immutable receipts.
# The two writers (prepare and migrate) still require the original pin.
case "$1" in
    gateway|recovery-token|verify-installed)
        if [ -f "$installed" ] && ! matches "$installed" "$target"; then
            base=$(cat "$installed")
            initial=${base##* }
            case "$HUETIX_BUILD$initial" in *[!a-f0-9]*) refuse build ;; esac
            [ "${#initial}" = 40 ] && [ "${#HUETIX_BUILD}" = 40 ] || refuse build
            [ "$base" = "${ca%% *} $oid $initial" ] || refuse installation
            awk '$5=="/run/huetix-approval" && $6~/^ro(,|$)/ {ok=1} END{exit !ok}' /proc/self/mountinfo || refuse approval
            matches "/run/huetix-approval/$HUETIX_BUILD" "$base $HUETIX_BUILD" || refuse approval
            target=$base
        fi ;;
esac
binding="$target ${identity%% *}"
if [ -e "$installed" ]; then
    matches "$installed" "$target" && matches "$receipt" "networks $target" || refuse installation
    matches "$dir/binding" "$binding" || refuse identity
    if [ "$1" = verify-installed ]; then
        matches "/run/huetix-approval/$HUETIX_BUILD" "$target $HUETIX_BUILD" || refuse approval
        matches "$dir/state" ready || refuse preparation
        [ "$(stat -c '%u:%a:%s' "$dir/owner.hash")" = 10001:400:60 ] || refuse owner-password
        LC_ALL=C grep -Eq '^\$2[aby]\$12\$[./0-9A-Za-z]{53}$' "$dir/owner.hash" || refuse owner-password
        [ "$(stat -c '%u:%a:%s' "$dir/bsc-key")" = 10001:400:32 ] || refuse bsc-key
        for coin in bitcoin litecoin; do
            matches "/run/huetix-$coin/binding" "$coin $target" || refuse reservations
            matches "/run/huetix-$coin/receipts/format" "$(printf 'huetix-utxo-reservations-v1\n%s:main' "$coin")" || refuse reservations
        done
        exec huetix migrate --verify
    fi
    if [ "$1" = recovery-token ]; then
        huetix migrate --verify >/dev/null
    else
        huetix migrate --verify
    fi
elif [ "$1" = prepare ]; then
    if [ -e "$receipt" ]; then matches "$receipt" "networks $target" || refuse mode; fi
    probe
else
    refuse preparation
fi
if [ "$1" = prepare ]; then
    unset POSTGRESQL_DSN suffix
    stage=$(mktemp -d "$dir/.prepare.XXXXXXXX")
    trap 'rm -f "$stage"/*; rmdir "$stage"' EXIT
    printf '%s' "$owner_password" | /usr/local/bin/huetix-password > "$stage/owner.hash" || refuse owner-password
    # Persist one encryption key outside the database and mount it
    # read-only in the gateway. Never regenerate a lost key on restart.
    if [ -e "$dir/bsc-key" ]; then
        [ "$(stat -c '%u:%a:%s' "$dir/bsc-key")" = 10001:400:32 ] || refuse bsc-key
    else
        [ ! -e "$installed" ] || refuse bsc-key
        head -c 32 /dev/urandom > "$stage/bsc-key"
    fi
    chmod 0400 "$stage"/*
    # An interrupted copy is only usable after prepare completes again.
    record "$dir/state" preparing
    mv -f "$stage"/* "$dir/"
    record "$dir/binding" "$binding"
    record "$dir/state" ready
    record "$receipt" "networks $target"
    exit 0
fi
case "$1" in gateway|recovery-token) ;; *) refuse command ;; esac
matches "$dir/state" ready || refuse preparation
for coin in bitcoin litecoin; do
    matches "/run/huetix-$coin/binding" "$coin $target" || refuse reservations
done
[ "$(stat -c '%u:%a' "$dir/owner.hash")" = 10001:400 ] || refuse owner-password
HUETIX_M0_OWNER_PASSWORD_HASH=$(cat "$dir/owner.hash")
export HUETIX_M0_OWNER_PASSWORD_HASH
if [ "$1" = recovery-token ]; then
    exec huetix owner-recovery-token
fi
export HUETIX_RELEASE_CHECK="${HUETIX_RELEASE_CHECK:-on}"
exec huetix start --networks
