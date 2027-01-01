#!/usr/bin/env bash
# Test the local SDK package without a registry or merchant configuration.
set -euo pipefail
umask 077
cd -- "$(dirname -- "$0")"
command -v openssl >/dev/null
node -e 'const [major,minor] = process.versions.node.split(".").map(Number); if (major !== 24 || minor < 17) throw Error("Use Node 24.17+ (24.x)")'
dir=$(mktemp -d)
trap 'rm -rf -- "$dir"' EXIT
npm pack --offline --ignore-scripts --cache "$dir/npm-cache" --pack-destination "$dir" ../../typescript
archive=huetix-merchant-sdk-0.0.1.tgz
cp -- merchant.mts shop.d.mts shop.mjs receiver.mjs raw-body.mjs fixture.mjs shop.test.mjs receiver.test.mjs "$dir/"
cd -- "$dir"
printf '%s\n' '{"private":true,"type":"module"}' > package.json
npm install --offline --ignore-scripts --no-audit --no-fund --package-lock=false --cache "$dir/npm-cache" "./$archive"
node --test shop.test.mjs receiver.test.mjs
