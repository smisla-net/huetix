# Third-party notices for Huetix 0.0.1

Huetix began as a modification of BEpusdt. We thank v03413 and the BEpusdt contributors for the code we started with. The terms for this Huetix release are in [GNU GPL version 3](LICENSE). Third-party components carry their respective notices and license terms. [Starting revision and upstream license](https://github.com/v03413/BEpusdt/blob/4d88040fd4096e77e8fb9ad2650e775753a977b6/LICENSE) · [BEpusdt contributors](https://github.com/v03413/BEpusdt/graphs/contributors)

## Source and artwork

| Component | Use in Huetix | Attribution and license |
| --- | --- | --- |
| SnowAdmin web template | The web-template notice inherited with the BEpusdt source | Copyright © 2024 兔子先森Ace. MIT. [Retained template license](frontend/LICENSE) · [SnowAdmin](https://github.com/imwangfan/SnowAdmin) |
| COSS UI and Origin UI | Copied and adapted UI components in `frontend/src/registry/` and `tools/huetix-guide-site/src/ui/` | Copyright © 2025 coss.com and Origin UI. MIT. [Application component license](frontend/vendor/UI-COMPONENTS-LICENSE) · [Guide component license](tools/huetix-guide-site/COSS-LICENSE) · [Upstream UI license](https://github.com/cosscom/ui/blob/main/LICENSE) |
| Solo VPS documentation UI | Documentation layout, search, syntax highlighting, styles, and UI helpers adapted for the standalone Huetix guide | Copyright © 2026 Alex (paracosm17). Apache-2.0 for the Solo VPS source used here. The guide uses Huetix articles and has changes to layout, navigation, language handling, and search. [Included license](tools/huetix-guide-site/SOLO-VPS-LICENSE) · [License at the source revision](https://github.com/paracosm17/solo-vps/blob/589272cbfdac4e77621b8d2f2f06f9b22cbd18d3/LICENSE) |
| Project Nayuki QR Code generator library | Adapted JavaScript used by the owner UI, buyer checkout and [built-in fallback](backend/gateway/orderhttp/compatible/qr.mjs) | Copyright © Project Nayuki. MIT. The source carries the full notice. [Included JavaScript and notice](frontend/src/vendor/qrcodegen.js) · [Upstream library](https://www.nayuki.io/page/qr-code-generator-library) · [MIT notice](frontend/vendor/licenses/NAYUKI-QRCODEGEN-LICENSE.txt). The alignment pattern calculation incorporates a simplification credited to Lean QR, © David Evans, [MIT notice](frontend/vendor/licenses/LEAN-QR-LICENSE.txt) |
| Circle Flags | 30 SVGs used for currency identification in the owner UI | Copyright © 2026 HatScripts. MIT. [Included notice](frontend/src/assets/rate-fiat-flags/LICENSE.md) · [Pinned upstream revision and license](https://github.com/HatScripts/circle-flags/blob/0f94d537e974943ed747e05f9f2c97b4320f85b4/LICENSE.md) |
| Web3 Icons | BNB, DAI, ETH, SOL, TON, TRX and USDC artwork | Copyright © 2024 0xa3k5. MIT for the Web3 Icons artwork. [Included license](frontend/vendor/WEB3ICONS-LICENSE.txt) · [Upstream project](https://github.com/0xa3k5/web3icons) |
| Inter variable font | WOFF2 subsets in the owner UI, buyer checkout, embedded guide, and standalone guide. The application and guide frontend locks pin `@fontsource-variable/inter` 5.3.0 | Copyright © 2016 The Inter Project Authors. SIL Open Font License 1.1. [Frontend font license](frontend/vendor/licenses/fontsource-variable-inter-LICENSE.txt) · [Embedded guide font license](backend/gateway/ownerweb/guide/OFL.txt) · [Inter project](https://github.com/rsms/inter) |

The SnowAdmin license credits the inherited web template. The COSS UI and Origin UI notices cover the components drawn from those projects. Cryptocurrency names and logos identify the relevant assets and networks. Rights in third-party marks remain with their respective holders.

BTC, LTC и USDT обозначены системными символами в круге. Названия активов указывают на совместимость и не означают одобрения правообладателями.

BTC, LTC and USDT use system glyphs in circles. Asset names identify supported formats and do not imply endorsement.

BTC、LTC 和 USDT 的图标使用圆形和系统字体符号。资产名称仅用于标识兼容性，不表示获得权利人认可。

## Browser JavaScript and CSS

The versions below are the dependency versions selected for the owner and buyer frontend builds and the standalone guide build. Each browser output includes the code or styles used by that entry point.

| Component | Owner and buyer build | Standalone guide build | Attribution and license |
| --- | --- | --- | --- |
| React and React DOM | 19.2.6 | 19.3.1 | Meta Platforms, Inc. and affiliates. MIT. [React license](frontend/vendor/licenses/react-LICENSE.txt) · [React DOM license](frontend/vendor/licenses/react-dom-LICENSE.txt) |
| Base UI | 1.9.0 | 1.10.0 | Material-UI SAS. MIT. [License](frontend/vendor/licenses/base-ui-react-LICENSE.txt) |
| Lucide React and Feather portions | 0.555.0 | 0.555.0 | Lucide Contributors and Cole Bemis. ISC and MIT. The guide also generates a navigation SVG sprite using Lucide. [License and Feather notice](frontend/vendor/licenses/lucide-react-LICENSE.txt) |
| DayPicker and date-fns | 10.0.1 and 4.1.0 | — | Giampaolo Bellavite and contributors, Sasha Koss and Lesha Koss. MIT. [DayPicker license](frontend/vendor/licenses/daypicker-react-LICENSE.txt) · [date-fns license](frontend/vendor/licenses/date-fns-LICENSE.txt) |
| Class Variance Authority and clsx | 0.7.1 and 2.1.1 | 0.7.1 and 2.1.1 | Joe Bell, Apache-2.0, and Luke Edwards, MIT. [Class Variance Authority license](frontend/vendor/licenses/class-variance-authority-LICENSE.txt) · [clsx license](frontend/vendor/licenses/clsx-LICENSE.txt) |
| Tailwind CSS and tailwind-merge | 4.1.17 and 3.4.0 | 4.3.5 and 3.7.3 | Tailwind Labs, Inc., and Dany Castillo. MIT. [Tailwind CSS license](frontend/vendor/licenses/tailwindcss-LICENSE.txt) · [tailwind-merge license](frontend/vendor/licenses/tailwind-merge-LICENSE.txt) |
| tw-animate-css | 1.4.0 | 1.5.0 | Copyright © 2025 Wombosvideo. MIT. [Included notice](frontend/vendor/licenses/tw-animate-css-LICENSE.txt) |

The application entry scripts carry the complete browser notices, including those for [Floating UI](frontend/vendor/licenses/floating-ui-LICENSE.txt), [Babel runtime](frontend/vendor/licenses/babel-runtime-LICENSE.txt), [Reselect](frontend/vendor/licenses/reselect-LICENSE.txt), [date-fns/tz](frontend/vendor/licenses/date-fns-tz-LICENSE.txt) and helpers from [Vite](frontend/vendor/licenses/vite-core-LICENSE.txt) and [Rollup](frontend/vendor/licenses/rollup-core-LICENSE.txt). The standalone guide includes its dependency notices in `assets/ui/third-party-licenses.txt`, plus separate component notices. It includes the [Rolldown helper credits](tools/huetix-guide-site/ROLLDOWN-HELPERS-LICENSE). Each list includes shared dependencies even when a particular screen omits them.

The [application lockfile](frontend/package-lock.json) and [guide lockfile](tools/huetix-guide-site/package-lock.json) record the full build dependency graphs, including transitive packages. TypeScript, Vite, Node.js, and their build plugins are used to prepare the browser outputs. Vite is 6.4.6 for the owner and buyer application and 8.4.6 for the guide. Retain the per-component license and copyright texts with each redistributed JavaScript and CSS output, including when the code is minified.

## Container, database and SDKs

- The image includes the project terms at `/usr/share/huetix/LICENSE`. In `/usr/share/huetix/licenses/`, `go/modules.txt` identifies the linked modules and their versions, each module directory contains its notices, `go/LICENSE` covers the Go runtime, and `alpine.txt` lists the runtime packages and their reported license identifiers.
- The Huetix application image contains the Go application and maintenance tools, embedded owner and buyer browser assets, the embedded guide, and an Alpine Linux 3.23.8 runtime. The runtime uses curl and the prebuilt Mozilla trust store from Alpine’s `ca-certificates-bundle` package, along with their resolved dependencies. Each Alpine package carries its own terms. [Alpine package index](https://pkgs.alpinelinux.org/packages?branch=v3.23) · [curl license](https://curl.se/docs/copyright.html)
- The Go executables are built with Go 1.26.12, including Go standard library code. The application links external Go modules, including btcd 0.24.2, Gin 1.12.0, pgx 5.9.2, quic-go 0.59.1, the Go SQLite ports, and Go supplementary libraries. See the versioned module inputs in [go.mod](go.mod) and [go.sum](go.sum). The upstream SQLite C source is dedicated to the public domain. The Go SQLite ports, translated runtime, and their other components carry their own terms. [Go license](https://github.com/golang/go/blob/go1.26.12/LICENSE) · [btcsuite license](https://github.com/btcsuite/btcd/blob/v0.24.2/LICENSE) · [quic-go license](https://github.com/quic-go/quic-go/blob/v0.59.1/LICENSE) · [SQLite copyright statement](https://sqlite.org/copyright.html) · [modernc.org/libc third-party notices](https://gitlab.com/cznic/libc/-/blob/v1.72.2/LICENSE-3RD-PARTY.md)
- The installation uses the PostgreSQL 18.7 Bookworm image as a separate service. PostgreSQL carries the PostgreSQL License and its image contains its own operating system packages. [PostgreSQL license](https://www.postgresql.org/about/licence/) · [PostgreSQL container packaging](https://github.com/docker-library/postgres)
- Huetix 0.0.1 supplies source SDKs for [Go](sdk/go/README.md), [Python](sdk/python/README.md), and [JavaScript/TypeScript](sdk/typescript/README.md). The SDKs use the host language runtimes without external runtime package dependencies. Include the Huetix license and notices applicable to the enclosed files with each separately distributed SDK package.
