<p align="center">
  <a href="https://github.com/smisla-net/huetix/releases/tag/v0.0.1"><img src="docs/media/huetix.en.svg" width="100%" alt="Huetix 0.0.1 · Beta"></a>
</p>

<p align="center">
  <a href="https://smisla.net/"><img src="docs/media/smisla-mark.svg" width="22" height="22" align="top" alt="">&nbsp;<strong>smisla.net</strong></a><br>
  <a href="README.md">Русский</a> &nbsp;·&nbsp; <strong>English</strong> &nbsp;·&nbsp; <a href="README.zh-CN.md">简体中文</a>
</p>

<p align="center">
  <a href="https://github.com/smisla-net/huetix/releases"><img src="https://img.shields.io/github/v/release/smisla-net/huetix?include_prereleases&amp;style=flat&amp;label=beta&amp;labelColor=242423&amp;color=c52f12" alt="GitHub releases"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-GPL--3.0-c52f12?style=flat&amp;labelColor=242423" alt="License GPL-3.0"></a>
</p>

<p align="center">
  <strong><a href="https://demo.huetix.smisla.net/">💳&nbsp;Demo</a></strong> &nbsp;·&nbsp; <a href="https://docs.huetix.smisla.net/?lang=en">📚&nbsp;Docs</a>
</p>

<p align="center">
  <a href="deploy/README.md">🚀&nbsp;Install</a> &nbsp;·&nbsp; <a href="LICENSE">⚖️&nbsp;License</a>
</p>

# Huetix · Payments

**Huetix** issues invoices, verifies transfers across six networks, and lets your store know when an invoice is paid. Funds go straight to your wallet. All you need to receive payments is a public address. Your private keys stay with you.

> [!IMPORTANT]
> **Beta 0.0.1.** Huetix has yet to be fully tested with live stores and may contain bugs. Before going live, test the full flow from invoice to fulfillment, notification retries, and restoring from a backup.

<a href="https://demo.huetix.smisla.net/">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/media/demo.en.png">
    <img src="docs/media/demo-light.en.png" width="1440" alt="Huetix overview with a weekly receipts chart, pending invoices, and wallet balances">
  </picture>
</a>

## From payment link to payment

Set a price in the dashboard or submit an order via the API. The buyer sees the network, the exact amount, and a QR code. They can use the same link to check the payment status. The order details show the transfer and whether the webhook was delivered.

<p align="center">
  <a href="docs/media/link.en.png"><img src="docs/media/link.en.png" width="32%" alt="Creating a payment link for 39.90 USD in the dashboard"></a>
  <a href="docs/media/receipt.en.png"><img src="docs/media/receipt.en.png" width="32%" alt="Buyer’s receipt with a QR code for a 39.90 USDT payment on BNB Smart Chain"></a>
  <a href="docs/media/order.en.png"><img src="docs/media/order.en.png" width="32%" alt="Order details confirming that 39.90 USDT was credited"></a>
</p>

**[Explore the demo without signing up](https://demo.huetix.smisla.net/)** · Open **Orders** and choose a pinned example to see the amount, processing history and notification status. The examples are enough to explore the interface. Do not send funds.

## Networks and currencies

| Network | Accepted payments | Data source |
| :--- | :--- | :--- |
| BNB Smart Chain | USDT, USDC, BNB | BSC RPC |
| Ethereum | USDT, USDC, ETH | Ethereum RPC |
| TRON | USDT, TRX | TronGrid |
| TON | USDT, TON | TON Center |
| Bitcoin | BTC | Automatic or your own Bitcoin Core node |
| Litecoin | LTC | Automatic or your own Litecoin Core node |

Set receiving addresses, payment methods, exchange rates, and staff permissions per project. To pay on TON, buyers also need the memo shown on the invoice. [How Huetix matches transfers to invoices](docs/capabilities.md)

**BTC and LTC availability in beta 0.0.1.** If two sources cannot confirm the same network data or the scanner falls behind, Huetix temporarily pauses new invoices on that network. A pause can last longer if a source stops updating. For LTC the standard installation compares [ccnodes](https://ccnodes.net/explorer/litecoin/api) with [RpcNode](https://rpcnode.dev/rpc/litecoin). Your own Core node over HTTPS can reduce reliance on a public source for full blocks. Huetix still cross-checks against its automatic sources.

Open Bitcoin or Litecoin in **Settings → Networks** and check **Last processed block** and **Last check**. Wait for the scanner to catch up or offer another method for a new order. If the buyer has already sent funds, keep the transaction ID and check the original invoice. Do not ask them to pay again. [Troubleshoot missing payments](https://docs.huetix.smisla.net/diagnostics/#step-4)

## Run on your own server

You need Linux amd64, Docker Engine with the containerd image store, Compose v2, Bash, OpenSSL, an HTTPS reverse proxy and two domains. Choose **Huetix-0.0.1.zip** on the [0.0.1 release page](https://github.com/smisla-net/huetix/releases/tag/v0.0.1). It includes the prebuilt image, sources and three SDKs. **Source code** archives contain sources only.

1. Verify the ZIP checksum, extract it and open **START.md**. Docker loads Huetix from disk. PostgreSQL requires access to Docker Hub. For your own registry, follow the [registry instructions](deploy/README.md).
2. Sign in at `/login`. Open **Settings → Networks**, [choose and test your RPC](docs/operator/rpc.en.md) and [create a project](docs/operator/README.md).
3. Enable a payment method and issue your first invoice. Check the address, network, and amount. Before accepting funds, test payment settlement and [restoring from a backup](docs/operator/backup.md).

<details>
<summary>How to check startup and troubleshoot</summary>

In the directory containing `compose.yaml`, run

```sh
docker compose ps --all
```

The `db` and `gateway` containers should report `healthy`. The `prepare` and `migrate` containers run one-time tasks and exit with code `0`.

If the dashboard opens but invoice creation fails, [check the data source and exchange rate](docs/operator/troubleshooting.md). If funds have already been sent, [check the transfer against the original invoice](docs/api/merchant-payment-check.md). Avoid asking the buyer to pay again.

</details>

[Build from source](BUILDING.md) · [Built-in help](docs/operator/documentation.md) · [Updates](docs/operator/updates.md) · [Changelog](CHANGELOG.md)

### Server sizing

For a small store using external RPC providers, start with **2 vCPUs, 2 GiB RAM, and 10 GiB of free disk space**. Plan for the database and backups to grow. Running your own blockchain nodes requires separate resources.

| Enabled payment methods | Memory | Single-core CPU usage | RPC responses over 2 min |
| --- | ---: | ---: | ---: |
| No projects | 101 MiB | 4.4% | — |
| BSC · USDT and USDC | 103 MiB | 6.4% | 37 KiB |
| BSC · USDT, USDC, and BNB | 106 MiB | 7.2% | 25.4 MiB |
| Ethereum · USDT, USDC, and ETH | 103 MiB | 3.3% | 1.37 MiB |

Measurements include Huetix and PostgreSQL running on test network data without sales. **BNB and ETH require reading full blocks** even before the first invoice. Check your provider’s limits and traffic usage. [Measurement conditions](docs/operator/README.md#ресурсы-сервера)

## Connect your store

Start by [checking your access](examples/merchant-v1/README.md) without creating an invoice. Once the transfer is confirmed, Huetix sends a signed notification. Save the result before responding and process each event only once, even when it is redelivered.

| Task | Guide |
| :--- | :--- |
| Issue invoices from your store | [Merchant API](docs/api/README.md) · [Example with a manual exchange rate](examples/merchant-manual-fiat/README.md) |
| Receive notifications for links created in the dashboard | [Payment links and webhook signatures](docs/api/paylink-v2.md) |
| Integrate an SDK | [Python](sdk/python/README.md) · [JavaScript and TypeScript](sdk/typescript/README.md) · [Go](sdk/go/README.md) |
| Check API coverage or hand off integration to an agent | [Operations, project checks, and error handling](docs/api/sdk.md) |

<details>
<summary>Repository layout</summary>

- **Installation** · [deploy](deploy/README.md) for server installation and setup. [docs/operator](docs/operator/README.md) for the owner’s guide.
- **Integration** · [docs/api](docs/api/README.md) for requests and notifications. [sdk](sdk) for clients in three languages. [examples](examples) for store integrations.
- **Application** · [backend](backend) for invoicing, chain monitoring, and settlement. [frontend](frontend) for the dashboard and checkout.
- **Testing and builds** · [tests](tests) for end-to-end scenarios. [tools/huetix-guide-site](tools/huetix-guide-site/README.md) for building the help site.

</details>

---

**[smisla.net](https://smisla.net/)** · [Huetix on GitHub](https://github.com/smisla-net/huetix) · Go, PostgreSQL, React, TypeScript, and [COSS UI](frontend/vendor/UI-COMPONENTS-LICENSE)

## How Huetix began

Huetix began as a set of changes to [BEpusdt](https://github.com/v03413/BEpusdt). We thank [the original author and contributors](https://github.com/v03413/BEpusdt/graphs/contributors) for the code that gave us our start.

By 30 December 2026, the private Huetix branch contained **6,074 commits**. We inherited 668 from [BEpusdt](https://github.com/v03413/BEpusdt/tree/4d88040fd4096e77e8fb9ad2650e775753a977b6) and added 5,406 after the fork. This repository starts with the 0.0.1 beta.

Huetix has grown into an independent product. We rebuilt the dashboard and checkout, changed how payments are processed, and added SDKs for Go, Python and TypeScript. Today we set the direction for Huetix, ship updates and provide support.

[History and acknowledgments](ACKNOWLEDGMENTS.md) · [GNU GPL v3](LICENSE) · [Web template license](frontend/LICENSE)
