#!/usr/bin/env bash
# Build from one committed tree. Only the test binary is mounted in PostgreSQL.
set -euo pipefail
umask 077
cd "$(git rev-parse --show-toplevel)"
rev=$(git rev-parse --verify 'HEAD^{commit}')
tree=$(git rev-parse "$rev^{tree}")
lock=$(git show "$rev:frontend/package-lock.json" | sha256sum | cut -d' ' -f1)
pg=postgres:18.7-bookworm@sha256:1757c628698dd1ca67ff7a5fc386bfd91040afc62a45484c346c788b0cbe5402
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

echo "Testing $rev"
git archive --format=tar "$rev" | docker buildx build \
    --platform linux/amd64 --file Dockerfile --target postgres-tests \
    --build-arg "BUILD_SHA=$rev" --build-arg "SOURCE_TREE=$tree" \
    --build-arg "FRONTEND_LOCK_SHA256=$lock" --output "type=local,dest=$work" -

for test in TestDemoMountedPostgres TestProviderDiagnosticsPostgres TestProviderCheckSchedule TestTRONWorkspaceProviderChecksCurrentGenerationPG TestTRONWorkspacePreviewResumePG TestTRONWorkspaceBalanceReadsActiveGenerationAndDurableGatePG TestWorkspaceIssuanceMountedPostgres TestWorkspaceSDKV2MountedPostgres \
    TestDemoDisplayUSDTRate TestShowcaseCatalog TestDemoUSDTBackgroundReadDoesNotWaitForProvider TestCompatibleCheckoutDemoHelpUsesOnlyTheGuestPage \
    TestWorkspaceBNBPacedPause TestBNBObservationPauseOnlyPacedDeepProgress TestWorkspaceBNBWindowRecoveryPostgres \
    TestBNBACLCutoverCompositionPostgres TestTONExactTradeOwnerHTTPSPostgres \
    TestUnselectedLinksStockPostgres TestCommandDispatchPostgres TestWorkspaceTelegramDeliveryMountedPostgres \
    TestWorkspaceOverviewActivityPostgres TestWorkspaceOverviewDailyPostgres TestWorkspaceWalletReceiptsMountedPostgres \
    TestPayLinkMountedPostgres TestPayLinkIssuanceOptionsMountedPostgres; do
    binary=gateway.test
    case $test in
        TestPayLinkMountedPostgres|TestPayLinkIssuanceOptionsMountedPostgres|TestDemoDisplayUSDTRate|TestShowcaseCatalog|TestCompatibleCheckoutDemoHelpUsesOnlyTheGuestPage) binary=orderhttp.test ;;
        TestUnselectedLinksStockPostgres|TestCommandDispatchPostgres|TestWorkspaceTelegramDeliveryMountedPostgres|TestWorkspaceOverviewActivityPostgres|TestWorkspaceOverviewDailyPostgres) binary=owner.test ;;
    esac
    echo "Running $test"
    docker run --rm -i --platform linux/amd64 --network none --user postgres \
        --read-only --cap-drop ALL --security-opt no-new-privileges \
        --tmpfs /tmp:rw,noexec,nosuid,size=768m -e GIN_MODE=release \
        --mount "type=bind,src=$work/$binary,dst=/check.test,readonly" \
        --entrypoint bash "$pg" -seu -- "$test" <<'PG'
name=$1
export PGHOST=/tmp
listen=127.0.0.1
case $name in
    TestWorkspaceBNBWindowRecoveryPostgres)
        PGHOST=$(mktemp -d /tmp/.huetix-bnb-cadence7.XXXXXXXX)/socket
        mkdir "$PGHOST"
        listen=''
        ;;
    TestBNBACLCutoverCompositionPostgres|TestTONExactTradeOwnerHTTPSPostgres|TestUnselectedLinksStockPostgres|TestCommandDispatchPostgres|TestWorkspaceTelegramDeliveryMountedPostgres|TestWorkspaceOverviewActivityPostgres|TestWorkspaceOverviewDailyPostgres|TestPayLinkMountedPostgres|TestPayLinkIssuanceOptionsMountedPostgres)
        PGHOST=$(mktemp -d /tmp/.huetix-bnb-post-stop.XXXXXXXX)/socket
        mkdir "$PGHOST"
        listen=''
        ;;
esac
initdb -D /tmp/data --auth=trust --encoding=UTF8 --locale=C >/dev/null
pg_ctl -D /tmp/data -o "-k $PGHOST -c listen_addresses=$listen -c max_prepared_transactions=2 -F" \
    -l /tmp/postgres.log -w start >/dev/null
sql() { psql -Xq -v ON_ERROR_STOP=1 "$@"; }
case $name in
    TestWorkspaceBNBWindowRecoveryPostgres)
        sql <<'SQL'
CREATE ROLE cadence_migrate LOGIN NOINHERIT;
CREATE ROLE cadence_runtime LOGIN NOINHERIT;
CREATE DATABASE cadence8 OWNER cadence_migrate;
COMMENT ON DATABASE cadence8 IS 'huetix-test:bnb-cadence7';
REVOKE ALL ON DATABASE cadence8 FROM PUBLIC;
GRANT CONNECT ON DATABASE cadence8 TO cadence_runtime;
\c cadence8
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
SQL
        export HUETIX_BNB_CADENCE_FIXTURE_SOCKET=$PGHOST
        ;;
    TestUnselectedLinksStockPostgres)
        sql <<'SQL'
CREATE ROLE huetix_migrate LOGIN NOINHERIT;
CREATE ROLE huetix_runtime LOGIN NOINHERIT;
CREATE DATABASE huetix_unselected_links_fixture OWNER huetix_migrate;
COMMENT ON DATABASE huetix_unselected_links_fixture IS 'huetix-test:unselected-links:isolated-v1';
REVOKE ALL ON DATABASE huetix_unselected_links_fixture FROM PUBLIC;
GRANT CONNECT ON DATABASE huetix_unselected_links_fixture TO huetix_runtime;
\c huetix_unselected_links_fixture
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
SQL
        export HUETIX_UNSELECTED_LINKS_SOCKET=$PGHOST
        ;;
    TestCommandDispatchPostgres|TestWorkspaceTelegramDeliveryMountedPostgres|TestWorkspaceOverviewActivityPostgres|TestWorkspaceOverviewDailyPostgres|TestPayLinkMountedPostgres|TestPayLinkIssuanceOptionsMountedPostgres)
        export HUETIX_SIMPLE_M0_TEST_DSN="host=$PGHOST dbname=postgres user=postgres sslmode=disable"
        ;;
    TestBNBACLCutoverCompositionPostgres)
        sql <<'SQL'
CREATE ROLE bnb_stop_migrate LOGIN NOINHERIT;
CREATE ROLE bnb_stop_runtime LOGIN NOINHERIT;
CREATE ROLE bnb_stop_alternate LOGIN NOINHERIT;
CREATE ROLE bnb_stop_reader LOGIN INHERIT;
CREATE ROLE bnb_stop_blind LOGIN NOINHERIT;
GRANT pg_read_all_stats TO bnb_stop_reader;
CREATE DATABASE huetix_bnb_stop OWNER bnb_stop_migrate;
COMMENT ON DATABASE huetix_bnb_stop IS 'huetix-test:bnb-post-stop';
\c huetix_bnb_stop
GRANT EXECUTE ON FUNCTION pg_control_system() TO bnb_stop_reader,bnb_stop_blind;
SQL
        export HUETIX_BNB_POST_STOP_FIXTURE_SOCKET=$PGHOST
        ;;
    TestTONExactTradeOwnerHTTPSPostgres)
        sql <<'SQL'
CREATE ROLE diag_ton_migrate LOGIN NOINHERIT;
CREATE ROLE diag_ton_runtime LOGIN NOINHERIT;
CREATE DATABASE huetix_review_disposable OWNER diag_ton_migrate;
COMMENT ON DATABASE huetix_review_disposable IS 'huetix-test:ton-owner-exact-trade-v16';
SQL
        export HUETIX_REVIEW_QA_MIGRATION_DSN="host=$PGHOST dbname=huetix_review_disposable user=diag_ton_migrate sslmode=disable"
        export HUETIX_REVIEW_QA_RUNTIME_DSN="host=$PGHOST dbname=huetix_review_disposable user=diag_ton_runtime sslmode=disable"
        ;;
    *)
        db=huetix_issuance_fixture
        if [[ $name == TestWorkspaceSDKV2MountedPostgres ]]; then db=huetix_coss_sdk_fixture; fi
        sql -v db="$db" <<'SQL'
CREATE ROLE huetix_migrate LOGIN NOINHERIT;
CREATE ROLE huetix_runtime LOGIN NOINHERIT;
CREATE DATABASE :"db" OWNER huetix_migrate;
REVOKE ALL ON DATABASE :"db" FROM PUBLIC;
GRANT CONNECT ON DATABASE :"db" TO huetix_runtime;
SQL
        sql -d "$db" -c 'REVOKE CREATE ON SCHEMA public FROM PUBLIC'
        dsn="postgres://huetix_migrate@127.0.0.1/$db?sslmode=disable"
        if [[ $name == TestWorkspaceSDKV2MountedPostgres ]]; then
            export HUETIX_SDK_TEST_DSN=$dsn
        else
            export HUETIX_ISSUANCE_TEST_DSN=$dsn
        fi
        ;;
esac
# A missing test, skip or nonzero exit must fail the check.
if ! /check.test -test.v -test.timeout=150s -test.run "^$name$" >/tmp/result 2>&1 ||
    ! grep -q "^--- PASS: $name " /tmp/result; then
    tail -n 20 /tmp/result >&2
    exit 1
fi
grep "^--- PASS: $name " /tmp/result
PG
done
