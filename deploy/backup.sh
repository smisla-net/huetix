#!/usr/bin/env bash
# Runs beside the stock PostgreSQL primary. The gateway can pass an opaque
# request ID. It has no access to cluster files, archives, or restore commands.
set -euo pipefail
umask 077

readonly archives=/var/lib/huetix-backups
readonly mailbox=/run/huetix-maintenance
readonly socket=/var/run/postgresql
readonly live_db=huetix
readonly data_root=/var/lib/postgresql
readonly request_pattern='^[0-9a-f]{32}$'
readonly -a volume_roots=(huetix-pg huetix-install huetix-mode huetix-networks huetix-bitcoin huetix-litecoin)

pg() {
    gosu postgres env -u PGPASSWORD -u PGSERVICE -u PGOPTIONS -u PGHOSTADDR PGCONNECT_TIMEOUT=3 \
        psql -XqAtw -v ON_ERROR_STOP=1 -h "$1" -p "$2" -U postgres -d "$live_db" "${@:3}"
}

phase() { printf 'Huetix backup: %s\n' "$1" >&2; }

# PostgreSQL 18.x release tokens, aligned with the gateway's Installed guard.
# Package annotations are separated from the token by a space.
postgres_release_number() {
    local release=$1
    [[ $release =~ ^18\.([1-9][0-9]{0,3})([[:blank:]].*)?$ ]] || return 1
    local minor=${BASH_REMATCH[1]}
    ((minor >= 6)) || return 1
    printf '%s\n' "$((180000 + minor))"
}

local_postgres_release_number() {
    local version
    version=$(LC_ALL=C postgres --version)
    [[ $version = 'postgres (PostgreSQL) '* ]] || return 1
    postgres_release_number "${version#postgres (PostgreSQL) }"
}

server_postgres_release_number() {
    local version number release
    version=$(pg "$1" "$2" -c "SELECT pg_catalog.current_setting('server_version_num') || ' ' || pg_catalog.current_setting('server_version')")
    number=${version%% *}
    release=$(postgres_release_number "${version#* }") || return 1
    [[ $number = "$release" ]] || return 1
    printf '%s\n' "$number"
}

check_restore() (
    local source_version target_version
    cd -- "$1" >/dev/null
    [[ -f VERIFIED && ! -L VERIFIED && -f POSTGRES_VERSION_NUM && ! -L POSTGRES_VERSION_NUM ]]
    [[ $(cat VERIFIED) =~ ^[0-9a-f]{32}\ [0-9]+\ [0-9a-f]{40}$ ]]
    source_version=$(cat POSTGRES_VERSION_NUM)
    [[ $source_version =~ ^18[0-9]{4}$ ]]
    target_version=$(local_postgres_release_number)
    if ((source_version < 180006 || target_version < source_version)); then
        phase 'the restore image is older than the backup or the source release is unsupported'
        exit 1
    fi
    grep -Eq '^[0-9a-f]{64}  POSTGRES_VERSION_NUM$' VOLUMES.SHA256
    sha256sum -c --strict --quiet VOLUMES.SHA256
    pg_verifybackup -q pgdata
)

copy_volumes() {
    local destination=$1 volume
    mkdir -- "$destination"
    for volume in "${volume_roots[@]}"; do
        cp -a -- "/run/$volume" "$destination/$volume"
    done
    mkdir -- "$destination/postgres"
    cp -a -- "$data_root/huetix.crt" "$data_root/huetix.key" "$destination/postgres/"
    [[ -z $(find -P "$destination" ! -type d ! -type f -printf x -quit) ]]
    [[ -z $(find -P "$destination" -type f -links +1 -printf x -quit) ]]
}

verify_installation() {
    local volumes=$1 volume name entry cert oid target selection binding certificate_key private_key
    for entry in \
        huetix-pg/ca.pem huetix-pg/oid huetix-install/installed huetix-mode/selection \
        huetix-networks/{binding,state,owner.hash,bsc-key} huetix-{bitcoin,litecoin}/{binding,receipts/format} \
        postgres/{huetix.crt,huetix.key}; do
        test -s "$volumes/$entry"
    done
    cmp -s "$volumes/huetix-pg/ca.pem" "$volumes/postgres/huetix.crt"
    certificate_key=$(openssl x509 -in "$volumes/postgres/huetix.crt" -pubkey -noout)
    private_key=$(openssl pkey -in "$volumes/postgres/huetix.key" -pubout)
    [[ -n $certificate_key && $certificate_key = "$private_key" ]]
    [[ $(stat -c "%u:%a:%s" "$volumes/huetix-networks/bsc-key") = 10001:400:32 ]]
    [[ $(stat -c "%u:%a" "$volumes/huetix-networks/owner.hash") = 10001:400 ]]
    cert=$(sha256sum <"$volumes/huetix-pg/ca.pem")
    cert=${cert%% *}
    oid=$(cat "$volumes/huetix-pg/oid")
    [[ $oid =~ ^[0-9]+$ ]]
    target=$(cat "$volumes/huetix-install/installed")
    [[ $target =~ ^"$cert $oid "[0-9a-f]{40}$ ]]
    selection=$(cat "$volumes/huetix-mode/selection")
    [[ $selection = "networks $target" ]]
    binding=$(cat "$volumes/huetix-networks/binding")
    [[ $binding =~ ^"$target "[0-9a-f]{64}$ ]]
    [[ $(cat "$volumes/huetix-networks/state") = ready ]]
    cmp -s "$volumes/huetix-install/installed" /run/huetix-install/installed
    for name in bitcoin litecoin; do
        volume="$volumes/huetix-$name"
        [[ $(cat "$volume/binding") = "$name $target" ]]
        [[ $(stat -c "%u:%a" "$volume/receipts") = 10001:700 ]]
        [[ $(stat -c "%u:%a" "$volume/receipts/format") = 10001:600 ]]
        cmp -s "$volume/receipts/format" <(printf 'huetix-utxo-reservations-v1\n%s:main\n' "$name")
    done
}

verify_receipts() {
    local restore_socket=$1 volumes=$2 stage=$3 name file hash
    for name in bitcoin litecoin; do
        local directory="$volumes/huetix-$name/receipts"
        # Mirror the reservation ledger's filename and contents derivation.
        # Recovery must find exactly one receipt for every persisted invoice.
        pg "$restore_socket" 55432 -v network="$name:main" >"$stage/expected" <<'SQL'
WITH keys AS (
 SELECT trade_id, project_id, external_order_id,
   encode(sha256(convert_to('huetix.utxo.reservation.v1','UTF8') || '\x00'::bytea ||
     convert_to(network,'UTF8') || '\x00'::bytea ||
     convert_to(script,'UTF8') || '\x00'::bytea || convert_to(atoms::text,'UTF8')), 'hex') AS key
 FROM huetix_utxo.invoices WHERE network=:'network'
), receipts AS (
 SELECT key, encode(sha256(convert_to('huetix.utxo.reservation.invoice.v1','UTF8') || '\x00'::bytea ||
    convert_to(key,'UTF8') || '\x00'::bytea || convert_to(trade_id,'UTF8') || '\x00'::bytea ||
    convert_to(project_id,'UTF8') || '\x00'::bytea || convert_to(external_order_id,'UTF8')), 'hex') AS content
 FROM keys
)
SELECT key || '.receipt ' || encode(sha256(convert_to(content || chr(10),'UTF8')), 'hex')
FROM receipts
ORDER BY key COLLATE "C";
SQL
        (
            cd "$directory"
            shopt -s nullglob dotglob
            for file in *; do
                [[ "$file" = format ]] && continue
                [[ "$file" =~ ^[0-9a-f]{64}\.receipt$ && -f "$file" && ! -L "$file" ]] || exit 1
                [[ $(stat -c "%u:%a:%s:%h" "$file") = 10001:400:65:1 ]] || exit 1
                hash=$(sha256sum <"$file")
                printf '%s %s\n' "$file" "${hash%% *}"
            done
        ) >"$stage/actual"
        cmp -s "$stage/expected" "$stage/actual"
    done
    rm -f -- "$stage/expected" "$stage/actual"
}

create_backup() {
    local request=$1 build=$2 archive cluster restore_socket oid cluster_kib available_kib source_version
    [[ $request =~ $request_pattern ]]
    export LC_ALL=C
    phase 'checking PostgreSQL release and backup capacity'
    source_version=$(server_postgres_release_number "$socket" 5432)
    [[ $source_version = "$(local_postgres_release_number)" ]]
    # A preserved archive, a physical copy, and a transient recovery copy
    # can occupy the same disk as the primary. Keep room for both copies
    # and a fixed WAL allowance on the backup filesystem.
    [[ $(pg "$socket" 5432 -c "SELECT count(*) FROM pg_tablespace WHERE spcname NOT IN ('pg_default','pg_global')") = 0 ]]
    cluster_kib=$(du -sk -- "${PGDATA:?}" | cut -f1)
    available_kib=$(df -Pk -- "$archives" | awk 'NR == 2 {print $4}')
    [[ $cluster_kib =~ ^[0-9]+$ && $available_kib =~ ^[0-9]+$ ]]
    ((available_kib > 2*cluster_kib + 262144))
    stage=$(mktemp -d "$archives/.stage.XXXXXXXX")
    chown root:postgres "$stage"
    chmod 0710 "$stage"
    archive="$stage/archive"
    cluster="$archive/pgdata"
    rehearsal="$stage/rehearsal"
    restore_socket="$stage/socket"
    cleanup_backup() {
        if test -f "$rehearsal/postmaster.pid"; then
            if ! gosu postgres pg_ctl -s -D "$rehearsal" -w -t 30 -m immediate stop >/dev/null 2>&1; then
                phase 'could not stop the validation database; private staging directory retained'
                return 1
            fi
        fi
        rm -rf -- "$stage"
    }
    trap cleanup_backup EXIT
    trap 'exit 1' TERM INT
    install -d -m 0710 -o root -g postgres "$archive"
    install -d -m 0700 -o postgres -g postgres "$cluster" "$restore_socket"

    phase 'copying PostgreSQL'
    timeout -k 10s 15m gosu postgres env -u PGPASSWORD -u PGSERVICE -u PGOPTIONS -u PGHOSTADDR PGCONNECT_TIMEOUT=5 \
        pg_basebackup --host="$socket" --port=5432 --username=postgres --no-password \
        --pgdata="$cluster" --checkpoint=fast --wal-method=stream \
        --manifest-checksums=SHA256
    gosu postgres pg_verifybackup -q "$cluster"

    phase 'capturing volumes and checking installation bindings'
    copy_volumes "$archive/volumes"
    verify_installation "$archive/volumes"

    phase 'starting an isolated recovery copy'
    cp -a --reflink=auto -- "$cluster" "$rehearsal"
    # Use a separate, minimal configuration. The recovery check cannot pick
    # up any hooks, external listeners, or replay connections from the primary.
    [[ ! -L "$rehearsal/postgresql.auto.conf" ]]
    : >"$rehearsal/postgresql.auto.conf"
    printf 'local all postgres peer\n' >"$stage/rehearsal.hba"
    cat >"$stage/rehearsal.conf" <<CONF
listen_addresses = ''
port = 55432
unix_socket_directories = '$restore_socket'
unix_socket_permissions = 0700
hba_file = '$stage/rehearsal.hba'
ssl = off
archive_mode = off
logging_collector = off
CONF
    chmod 0644 "$stage/rehearsal.hba" "$stage/rehearsal.conf"
    gosu postgres pg_ctl -s -w -t 60 -D "$rehearsal" -l "$restore_socket/postgres.log" \
        -o "-c config_file=$stage/rehearsal.conf" start
    [[ $(server_postgres_release_number "$restore_socket" 55432) = "$source_version" ]]
    oid=$(cat "$archive/volumes/huetix-pg/oid")
    [[ $(pg "$restore_socket" 55432 -c "SELECT oid FROM pg_database WHERE datname=current_database() AND NOT pg_is_in_recovery() AND to_regclass('huetix_m0.orders') IS NOT NULL AND to_regclass('huetix_coss.link_contracts') IS NOT NULL AND to_regclass('huetix_utxo.invoices') IS NOT NULL") = "$oid" ]]
    verify_receipts "$restore_socket" "$archive/volumes" "$stage"
    gosu postgres pg_ctl -s -D "$rehearsal" -w -t 30 -m fast stop

    phase 'verifying and retaining the archive'
    (
        cd "$archive"
        find -P volumes -type f -print0 | sort -z | xargs -0 sha256sum >VOLUMES.SHA256
        printf '%s\n' "$source_version" >POSTGRES_VERSION_NUM
        sha256sum POSTGRES_VERSION_NUM >>VOLUMES.SHA256
        sha256sum -c --strict --quiet VOLUMES.SHA256
        printf '%s %s %s\n' "$request" "$(date +%s)" "$build" >VERIFIED
    )
    chmod 0700 "$archive"
    chgrp root "$archive"
    sync -f "$archive"
    mv -T -- "$archive" "$archives/verified-$request"
    sync -f "$archives"
}

# The sticky shared directory allows UID 10001 to replace its own request
# atomically while protecting the root-owned result, temporary files included.
init_worker() {
    [[ -d $archives && ! -L $archives && -d $mailbox && ! -L $mailbox ]]
    chown root:postgres "$archives"
    chmod 0710 "$archives"
    chown root:root "$mailbox"
    chmod 1777 "$mailbox"
    exec 9>"$archives/.worker.lock"
    flock -n 9
    if [[ -L $mailbox/backup.result || ! -f $mailbox/backup.result ]] ||
       [[ $(stat -c "%u:%a:%h" "$mailbox/backup.result") != 0:644:1 ]]; then
        # Reset only our fixed result path. Never open a foreign target.
        publish_result 00000000000000000000000000000000 failed "$(date +%s)"
    fi
}

read_request() {
    local request
    # Do not follow a gateway-controlled link or block on a special file.
    # Execute the entire read with the gateway's numeric identity.
    request=$(timeout -k 1s 2s gosu 10001:10001 \
        dd if="$mailbox/backup.request" iflag=nofollow,nonblock bs=75 count=1 status=none 2>/dev/null \
        | LC_ALL=C od -An -tx1 -v | tr -d ' \n') || return 1
    [[ $request =~ ^(3[0-9]|6[1-6]){32}20(3[0-9]|6[1-6]){40}0a$ ]] || return 1
    gosu 10001:10001 printf '%b' "$(sed 's/../\\x&/g;s/\\x0a$//' <<<"$request")"
}

publish_result() {
    local id=$1 state=$2 timestamp=$3 result
    result=$(mktemp "$mailbox/.backup-result.XXXXXXXX")
    printf '%s %s %s %s\n' "$id" "$state" "$timestamp" "${4:-none}" >"$result"
    chmod 0644 "$result"
    mv -T -- "$result" "$mailbox/backup.result"
}

# Retain the last two validated archives. Deletion is limited to files
# created by this worker inside its root-controlled volume.
retain_archives() {
    local selected=$1 path remaining=0
    local -a saved=()
    while IFS= read -r path; do
        [[ $path =~ ^verified-[0-9a-f]{32}$ ]] || continue
        [[ -f "$archives/$path/VERIFIED" && ! -L "$archives/$path" ]] || continue
        [[ $path = "verified-$selected" ]] && continue
        saved+=("$path")
    done < <(find -P "$archives" -mindepth 1 -maxdepth 1 -type d -name 'verified-*' -printf '%T@ %f\n' \
        | LC_ALL=C sort -nr | cut -d' ' -f2)
    for path in "${saved[@]}"; do
        remaining=$((remaining+1))
        ((remaining==1)) && continue
        rm -rf -- "$archives/$path"
    done
}

if [[ ${1:-} == create && $# == 3 ]]; then
    [[ $3 =~ ^[0-9a-f]{40}$ ]]
    create_backup "$2" "$3"
    exit
fi
if [[ ${1:-} == check-restore && $# == 2 ]]; then
    check_restore "$2"
    exit
fi
[[ $# == 0 ]]
init_worker
while true; do
    sleep 2
    line=$(read_request) || continue
    read -r request build <<<"$line"
    [[ $build =~ ^[0-9a-f]{40}$ ]] || continue
    [[ $request =~ $request_pattern ]] || continue
    read -r previous _ < "$mailbox/backup.result" || previous=
    [[ $previous != "$request" ]] || continue
    [[ $(pg "$socket" 5432 -c "SELECT 1 WHERE to_regclass('huetix_coss.link_contracts') IS NOT NULL" 2>/dev/null) = 1 ]] || continue
    verified="$archives/verified-$request/VERIFIED"
    if [[ -f $verified ]] || /bin/bash "$0" create "$request" "$build" >/dev/null 2>"$archives/.latest-log"; then
        read -r checked timestamp saved_build < "$verified"
        [[ $checked = "$request" && $timestamp =~ ^[0-9]+$ ]]
        publish_result "$request" ok "$timestamp" "$saved_build"
        retain_archives "$request"
    else
        publish_result "$request" failed "$(date +%s)" "$build"
        phase 'copy or recovery check failed'
    fi
done
