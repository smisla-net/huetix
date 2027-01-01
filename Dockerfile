# Huetix · dashboard and checkout. See BUILDING.md for the three source pins.
ARG HUETIX_NPM_STAGE=ui-npm-online
ARG HUETIX_GO_STAGE=go-deps-online
ARG HUETIX_ALPINE_STAGE=alpine-runtime-online
FROM scratch AS frontend_npm_cache
FROM scratch AS huetix_go_proxy
FROM scratch AS huetix_apk_repo

FROM node:24.24.0-bookworm-slim@sha256:57701ab7c5e907b8a28c043c4ae5dad66156fc2016bc05602f07d688cf2c0202 AS ui-npm-input
ENV UV_THREADPOOL_SIZE=1
WORKDIR /frontend
ARG FRONTEND_LOCK_SHA256
COPY frontend/package.json frontend/package-lock.json ./
COPY frontend/scripts/seal-embedded-pair.mjs ./scripts/

FROM ui-npm-input AS ui-npm-online
RUN node scripts/seal-embedded-pair.mjs lock "$FRONTEND_LOCK_SHA256" && \
    npm ci --ignore-scripts --no-audit --no-fund --registry=https://registry.npmjs.org/ --userconfig=/dev/null

FROM ui-npm-input AS ui-npm-offline
RUN --network=none --mount=type=bind,from=frontend_npm_cache,source=/,target=/npm-cache,ro \
    node scripts/seal-embedded-pair.mjs lock "$FRONTEND_LOCK_SHA256" && \
    test -d /npm-cache/_cacache && \
    mkdir -p /tmp/huetix-npm-cache && \
    cp -a /npm-cache/_cacache /tmp/huetix-npm-cache/ && \
    npm cache verify --offline --cache=/tmp/huetix-npm-cache --userconfig=/dev/null && \
    npm ci --offline --cache=/tmp/huetix-npm-cache --ignore-scripts --no-audit --no-fund \
      --registry=https://registry.npmjs.org/ --userconfig=/dev/null && \
    rm -rf /tmp/huetix-npm-cache

FROM ${HUETIX_NPM_STAGE} AS ui
# Keep unrelated browser fixtures out of Tailwind's class discovery even
# when BuildKit receives a Git archive as its context.
COPY frontend/.gitignore frontend/LICENSE frontend/tsconfig.json frontend/vite.config.ts frontend/vite.buyer.config.ts frontend/owner-cookie.html frontend/buyer-checkout.html ./
COPY frontend/src/ ./src/
COPY frontend/vendor/ ./vendor/
COPY frontend/scripts/seal-buyer.mjs ./scripts/
COPY frontend/tests/*.test.ts frontend/tests/*.test.mjs ./tests/
# Only an explicitly confirmed public commit may appear in browser assets.
ARG BUILD_SHA
ARG HUETIX_PUBLIC_SOURCE_SHA=
RUN --network=none node scripts/seal-embedded-pair.mjs lock "$FRONTEND_LOCK_SHA256" && \
    test ! -e dist && test ! -L dist && test ! -e dist-buyer && test ! -L dist-buyer && \
    npm run build && npm run build:buyer && \
    node vendor/browser-notices.mjs --verify-notices && \
    node scripts/seal-embedded-pair.mjs seal "$FRONTEND_LOCK_SHA256"

# The optional static site and the dashboard read the same localized articles.
FROM node:24.24.0-bookworm-slim@sha256:57701ab7c5e907b8a28c043c4ae5dad66156fc2016bc05602f07d688cf2c0202 AS guide-build
WORKDIR /src/tools/huetix-guide-site
COPY tools/huetix-guide-site/package.json tools/huetix-guide-site/package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund
COPY tools/huetix-guide-site/ ./
COPY backend/gateway/ownerweb/guide/guide.js backend/gateway/ownerweb/guide/mark.svg /src/backend/gateway/ownerweb/guide/
RUN --network=none npm run build -- /site

FROM scratch AS public-guide
COPY --from=guide-build /site/ /

FROM golang:1.26.12-alpine3.24@sha256:331a6c8bb44067c328e5bf9b1dece056b1583432ece8f14fd160166c12fc98ef AS go-deps-input
ENV GOTOOLCHAIN=local CGO_ENABLED=0 GOMAXPROCS=2
WORKDIR /src
COPY go.mod go.sum ./
COPY sdk/go/ sdk/go/

FROM go-deps-input AS go-deps-online
RUN go mod download

FROM go-deps-input AS go-deps-offline
RUN --network=none --mount=type=bind,from=huetix_go_proxy,source=/,target=/go-proxy,ro \
    sha256sum go.mod go.sum > /tmp/huetix-go-lock && \
    GOPROXY=file:///go-proxy go mod download && \
    sha256sum -c /tmp/huetix-go-lock && go mod verify && rm /tmp/huetix-go-lock
ENV GOPROXY=off

FROM ${HUETIX_GO_STAGE} AS builder
COPY backend/ backend/
COPY cmd/ cmd/
COPY static/ static/
RUN --network=none test ! -e static/checkout && test ! -L static/checkout && \
    test ! -e static/secure/simple-owner && test ! -L static/secure/simple-owner && \
    test ! -e static/secure/simple-buyer && test ! -L static/secure/simple-buyer
COPY --from=ui /frontend/dist/ static/secure/simple-owner/
COPY --from=ui /frontend/dist-buyer/ static/secure/simple-buyer/
COPY --from=ui /frontend/embedded-assets.SHA256 /embedded-assets.SHA256
ARG BUILD_SHA
ARG SOURCE_TREE
ARG HUETIX_PUBLIC_SOURCE_SHA=
RUN --network=none test "$(printf '%s' "$BUILD_SHA" | wc -c)" -eq 40 && \
    test "$(printf '%s' "$SOURCE_TREE" | wc -c)" -eq 40 && \
    printf '%s\n' "$BUILD_SHA" | grep -Eq '^[0-9a-f]{40}$' && \
    printf '%s\n' "$SOURCE_TREE" | grep -Eq '^[0-9a-f]{40}$' && \
    sha256sum -c /embedded-assets.SHA256 && \
    go build -trimpath -ldflags="-s -w -X github.com/smisla-net/huetix/backend/runtimecfg.buildRevision=$BUILD_SHA -X github.com/smisla-net/huetix/backend/runtimecfg.publicSourceRevision=$HUETIX_PUBLIC_SOURCE_SHA" -o /huetix ./cmd/huetix && \
    go build -trimpath -ldflags="-s -w" -o /huetix-rollout ./cmd/huetix-rollout && \
    go build -trimpath -ldflags="-s -w" -o /huetix-update-check ./cmd/huetix-update-check && \
    go build -trimpath -ldflags="-s -w" -o /huetix-password ./cmd/huetix-password && \
    sh cmd/huetix/licenses.sh && \
    /huetix migrate --help | grep -F 'migrate'

# Test-only export. The production stage below copies only named app binaries.
FROM builder AS utxo-checks
RUN --network=none go test -trimpath -mod=readonly -count=1 ./backend/gateway/utxoquote ./backend/gateway/bscrpc ./backend/gateway/networksettings && \
    go test -trimpath -mod=readonly -count=1 -run '^Test(PublicBitcoin|PublicPair|PublicRPCNode|Archive|DecodePublicCoreBlock|ManualCheck|CoreSourceEarly|Scanner|ScanFailure)' \
      ./backend/gateway/btcsource ./backend/gateway/ltcsource ./backend/gateway/coresources ./backend/gateway/utxo && \
    go test -trimpath -mod=readonly -run '^TestWorkspaceReplacementNeedsFullBlockAndReceipt$' ./backend/gateway/ethnative && \
    go test -trimpath -mod=readonly -c -o /utxo.test ./backend/gateway/utxo
FROM scratch AS gateway-checks
COPY --from=utxo-checks --chmod=0555 /utxo.test /utxo.test

FROM builder AS postgres-test-build
RUN --network=none go test -trimpath -mod=readonly -count=1 ./static ./backend/gateway/internal/paidwire ./backend/testutil/merchant
COPY deploy/compose.yaml deploy/compose.yaml
COPY tests/pilot/epusdt_receiver/ethereum_receiver_linux.go tests/pilot/epusdt_receiver/fixed_site.go tests/pilot/epusdt_receiver/receiver_wire_linux.go tests/pilot/epusdt_receiver/
COPY tests/gateway/ton-pilot/history.go tests/gateway/ton-pilot/
RUN --network=none go test -trimpath -mod=readonly -count=1 ./backend/gateway/internal/staticgzip ./backend/gateway/ownerweb && \
    go test -trimpath -mod=readonly -count=1 -run '^Test(BuyerUI|BuyerStaticGzip|WebBuyerSharesSavedOrderWireAndDefaultsToCompatibleCheckout)' ./backend/gateway/orderhttp && \
    go test -trimpath -mod=readonly -count=1 ./backend/cmd ./backend/gateway/publicreleases ./cmd/huetix-update-check ./cmd/huetix-rollout && \
    go test -trimpath -mod=readonly -count=1 -run '^Test(NativeProofRetry|WorkspaceProofWait|WalkWorkspace|ReadWindowNeverReleasesSuffix|WorkspaceBNB)' ./backend/gateway/bnbstore ./backend/gateway/bnbsource && \
    go test -trimpath -mod=readonly -count=1 -run '^Test(Archive|DecodePublicCoreBlock|ManualCheck)' ./backend/gateway/ltcsource ./backend/gateway/coresources && \
    go test -trimpath -mod=readonly -count=1 -run '^Test(LitecoinWalletBalance|WalletConfirmed|Owner(PublicReleases|UpdateStatus)|WorkspaceMaintenanceOwnerAndSignedSchedule)' ./backend/gateway/owner
ARG HUETIX_TEST_TAGS=
RUN --network=none CGO_ENABLED=0 go test -trimpath -mod=readonly -buildvcs=false -tags "$HUETIX_TEST_TAGS" -c -o /gateway.test ./backend/gateway && \
    /gateway.test -test.run '^Test(WorkspaceBNB(Issue|GrossWait|Waits|PacedPause|PollFloor)|BNBGross)'
RUN --network=none CGO_ENABLED=0 go test -trimpath -mod=readonly -c -o /owner.test ./backend/gateway/owner
RUN --network=none CGO_ENABLED=0 go test -trimpath -mod=readonly -c -o /orderhttp.test ./backend/gateway/orderhttp

FROM scratch AS postgres-tests
COPY --from=postgres-test-build --chmod=0555 /gateway.test /owner.test /orderhttp.test /

# Browser checks consume the sealed assets of the same candidate as the mounted HTTP tests.
FROM postgres-tests AS acceptance
COPY --from=public-guide / /guide/
COPY --from=ui /frontend/dist /dist
COPY --from=ui /frontend/dist-buyer /dist-buyer
COPY --from=ui /frontend/embedded-assets.SHA256 /embedded-assets.SHA256

FROM alpine:3.23.8@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2 AS alpine-runtime-input

FROM alpine-runtime-input AS alpine-runtime-online
RUN apk add --no-cache ca-certificates-bundle curl && addgroup -g 10001 huetix && adduser -D -u 10001 -G huetix huetix

FROM alpine-runtime-input AS alpine-runtime-offline
RUN --network=none --mount=type=bind,from=huetix_apk_repo,source=/,target=/apk-repo,ro \
    test -s /apk-repo/main/x86_64/APKINDEX.tar.gz && \
    printf '%s\n' /apk-repo/main > /tmp/huetix-apk-repositories && \
    apk --repositories-file /tmp/huetix-apk-repositories --no-cache add ca-certificates-bundle curl && \
    addgroup -g 10001 huetix && adduser -D -u 10001 -G huetix huetix && \
    rm /tmp/huetix-apk-repositories

FROM ${HUETIX_ALPINE_STAGE} AS runtime
RUN --network=none test -s /etc/ssl/certs/ca-certificates.crt && \
    cmp /etc/ssl/cert.pem /etc/ssl/certs/ca-certificates.crt && \
    test -x /usr/bin/curl && test ! -e /usr/sbin/update-ca-certificates
COPY --chmod=0555 deploy/docker-entrypoint.sh /usr/local/bin/huetix-entrypoint
COPY --chmod=0555 deploy/docker-entrypoint.sh /usr/local/bin/huetix-recovery
RUN --network=none mkdir -p /run/huetix-install /run/huetix-mode /run/huetix-networks /run/huetix-bitcoin /run/huetix-litecoin && \
    chown 10001:10001 /run/huetix-install /run/huetix-mode /run/huetix-networks /run/huetix-bitcoin /run/huetix-litecoin
COPY --from=builder /huetix /usr/local/bin/huetix
COPY --from=builder /huetix-password /usr/local/bin/huetix-password
COPY --from=builder /huetix-rollout /usr/local/bin/huetix-rollout
COPY --from=builder /huetix-update-check /usr/local/bin/huetix-update-check
COPY --from=builder /embedded-assets.SHA256 /usr/share/huetix/embedded-assets.SHA256
COPY LICENSE /usr/share/huetix/LICENSE
COPY --from=builder /licenses/ /usr/share/huetix/licenses/
COPY --from=ui /frontend/LICENSE /usr/share/huetix/licenses/frontend/LICENSE
RUN --network=none awk '/^P:/ {p=substr($0,3)} /^V:/ {v=substr($0,3)} /^L:/ {print p, v, substr($0,3)}' \
    /lib/apk/db/installed > /usr/share/huetix/licenses/alpine.txt && test -s /usr/share/huetix/licenses/alpine.txt
ARG BUILD_SHA
ARG SOURCE_TREE
ARG FRONTEND_LOCK_SHA256
LABEL io.huetix.version="0.0.1" \
      org.opencontainers.image.version="0.0.1" \
      org.opencontainers.image.source="https://github.com/smisla-net/huetix" \
      org.opencontainers.image.revision=$BUILD_SHA \
      io.huetix.package.ui=owner-buyer \
      io.huetix.package.source-tree=$SOURCE_TREE \
      io.huetix.package.frontend-lock-sha256=$FRONTEND_LOCK_SHA256
ENV HUETIX_RUNTIME_MODE=gateway
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/huetix"]
CMD ["start"]
