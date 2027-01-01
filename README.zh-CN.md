<p align="center">
  <a href="https://github.com/smisla-net/huetix/releases/tag/v0.0.1"><img src="docs/media/huetix.zh-CN.svg" width="100%" alt="Huetix 0.0.1 · 测试版"></a>
</p>

<p align="center">
  <a href="https://smisla.net/"><img src="docs/media/smisla-mark.svg" width="22" height="22" align="top" alt="">&nbsp;<strong>smisla.net</strong></a><br>
  <a href="README.md">Русский</a> &nbsp;·&nbsp; <a href="README.en.md">English</a> &nbsp;·&nbsp; <strong>简体中文</strong>
</p>

<p align="center">
  <a href="https://github.com/smisla-net/huetix/releases"><img src="https://img.shields.io/github/v/release/smisla-net/huetix?include_prereleases&amp;style=flat&amp;label=%E6%B5%8B%E8%AF%95%E7%89%88&amp;labelColor=242423&amp;color=c52f12" alt="GitHub 版本"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/%E8%AE%B8%E5%8F%AF-GPL--3.0-c52f12?style=flat&amp;labelColor=242423" alt="许可证 GPL-3.0"></a>
</p>

<p align="center">
  <strong><a href="https://demo.huetix.smisla.net/">💳&nbsp;演示</a></strong> &nbsp;·&nbsp; <a href="https://docs.huetix.smisla.net/zh/">📚&nbsp;文档</a>
</p>

<p align="center">
  <a href="deploy/README.md">🚀&nbsp;安装</a> &nbsp;·&nbsp; <a href="LICENSE">⚖️&nbsp;许可证</a>
</p>

# Huetix · 收款

**Huetix** 可以创建账单、核验六个网络上的转账，并在账单付清后通知店铺。款项直接进入你的钱包。只需提供公开的收款地址，私钥始终由你保管。

> [!IMPORTANT]
> **测试版 0.0.1。** Huetix 尚未在真实店铺经过全面验证，可能出现错误。上线前，请验证从创建账单到发货的完整流程、通知重发和备份恢复。

<a href="https://demo.huetix.smisla.net/">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/media/demo.zh-CN.png">
    <img src="docs/media/demo-light.zh-CN.png" width="1440" alt="Huetix 概览，显示最近一周的收款图表、待付款账单和钱包余额">
  </picture>
</a>

## 从创建付款链接到收款

在控制台设置价格，或通过 API 提交订单。买家会看到付款网络、准确金额和二维码，也可以通过同一链接查询付款状态。你可以在订单详情中查看转账记录和 Webhook 投递结果。

<p align="center">
  <a href="docs/media/link.zh-CN.png"><img src="docs/media/link.zh-CN.png" width="32%" alt="在控制台创建金额为 39.90 USD 的付款链接"></a>
  <a href="docs/media/receipt.zh-CN.png"><img src="docs/media/receipt.zh-CN.png" width="32%" alt="买家通过 BNB Smart Chain 支付 39.90 USDT 后收到的带二维码的收据"></a>
  <a href="docs/media/order.zh-CN.png"><img src="docs/media/order.zh-CN.png" width="32%" alt="订单详情显示 39.90 USDT 已到账"></a>
</p>

**[免注册查看演示](https://demo.huetix.smisla.net/)** · 打开**订单**，选择一条置顶示例，查看金额、处理记录和通知状态。使用示例即可了解界面，请勿转账。

## 网络与币种

| 网络 | 支持的币种 | 数据源 |
| :--- | :--- | :--- |
| BNB Smart Chain | USDT、USDC、BNB | BSC RPC |
| Ethereum | USDT、USDC、ETH | Ethereum RPC |
| TRON | USDT、TRX | TronGrid |
| TON | USDT、TON | TON Center |
| Bitcoin | BTC | 自动配置或自建 Bitcoin Core 节点 |
| Litecoin | LTC | 自动配置或自建 Litecoin Core 节点 |

每个项目可以单独设置收款地址、付款方式、汇率和员工权限。通过 TON 付款时，买家还需要填写账单中的备注。[Huetix 如何匹配转账与账单](docs/capabilities.md)

**0.0.1 测试版中的 BTC 和 LTC 可用性。** 如果两个数据源无法确认同一份网络数据，或扫描进度落后，Huetix 会暂时停止该网络的新开单。如果某个数据源停止更新，暂停可能持续较长时间。标准安装会对 [ccnodes](https://ccnodes.net/explorer/litecoin/api) 和 [RpcNode](https://rpcnode.dev/rpc/litecoin) 的 LTC 数据进行交叉核验。通过 HTTPS 使用自建 Core 节点可减少对公共完整区块数据源的依赖，Huetix 仍会与自动数据源交叉核验。

在**设置 → 网络**中打开 Bitcoin 或 Litecoin，查看**上次处理的区块**和**上次检查**。请等待扫描追上网络进度，或为新订单提供其他支付方式。如果买家已经转账，请保留交易 ID 并核对原账单。请勿要求买家再次付款。[排查未找到的付款](https://docs.huetix.smisla.net/zh/diagnostics/#step-4)

## 在自己的服务器上运行

安装需要 Linux amd64、使用 containerd 镜像存储的 Docker Engine、Compose v2、Bash、OpenSSL、HTTPS 反向代理和两个域名。在 [0.0.1 发布页](https://github.com/smisla-net/huetix/releases/tag/v0.0.1)选择 **Huetix-0.0.1.zip**。其中包含预构建镜像、源代码和三种 SDK。**Source code** 压缩包仅含源代码。

1. 核对 ZIP 校验和，解压后打开 **START.md**。Docker 从本地文件加载 Huetix。获取 PostgreSQL 需要访问 Docker Hub。使用自有仓库时，请参阅[镜像仓库安装说明](deploy/README.md)。
2. 访问 `/login` 登录控制台。打开**设置 → 网络**，[选择并测试 RPC](docs/operator/rpc.zh-CN.md)，然后[创建项目](docs/operator/README.md)。
3. 启用一种付款方式，创建第一张账单。核对地址、网络和金额。正式收款前，请验证到账流程和[备份恢复](docs/operator/backup.md)。

<details>
<summary>如何检查启动状态和排查问题</summary>

在包含 `compose.yaml` 的目录中运行

```sh
docker compose ps --all
```

`db` 和 `gateway` 容器应显示 `healthy`。`prepare` 和 `migrate` 容器各执行一次任务，完成后以状态码 `0` 退出。

如果能打开控制台却无法创建账单，请[检查数据源和汇率](docs/operator/troubleshooting.md)。如果买家已经转账，请[根据原账单核对转账](docs/api/merchant-payment-check.md)，请勿要求买家重复付款。

</details>

[从源码构建](BUILDING.md) · [内置帮助](docs/operator/documentation.md) · [更新](docs/operator/updates.md) · [更新日志](CHANGELOG.md)

### 如何选择服务器

使用外部 RPC 的小型店铺可以从 **2 个 vCPU、2 GiB 内存和 10 GiB 可用磁盘空间**起步。请为数据库和备份的增长预留空间。自建区块链节点需要单独分配资源。

| 已启用的付款方式 | 内存 | 单核 CPU 使用率 | 2 分钟内 RPC 响应流量 |
| --- | ---: | ---: | ---: |
| 无项目 | 101 MiB | 4.4% | — |
| BSC · USDT 和 USDC | 103 MiB | 6.4% | 37 KiB |
| BSC · USDT、USDC 和 BNB | 106 MiB | 7.2% | 25.4 MiB |
| Ethereum · USDT、USDC 和 ETH | 103 MiB | 3.3% | 1.37 MiB |

测量对象为 Huetix 和 PostgreSQL，使用测试网络数据，没有实际销售。即使尚未创建第一张账单，**BNB 和 ETH 也需要读取完整区块**。请检查服务商的限额和流量用量。[测量条件](docs/operator/README.md#ресурсы-сервера)

## 接入店铺

先[检查访问权限](examples/merchant-v1/README.md)，无需创建账单。转账确认后，Huetix 会发送带签名的通知。请先保存处理结果再回复，并确保同一事件即使重复投递也只处理一次。

| 任务 | 指南 |
| :--- | :--- |
| 从店铺创建账单 | [Merchant API](docs/api/README.md) · [手动设置汇率的示例](examples/merchant-manual-fiat/README.md) |
| 接收控制台付款链接的通知 | [付款链接与 Webhook 签名](docs/api/paylink-v2.md) |
| 接入 SDK | [Python](sdk/python/README.md) · [JavaScript 和 TypeScript](sdk/typescript/README.md) · [Go](sdk/go/README.md) |
| 确认 API 支持的操作，或交由智能代理接入 | [操作、项目检查和错误处理](docs/api/sdk.md) |

<details>
<summary>仓库结构</summary>

- **安装** · [deploy](deploy/README.md) 提供服务器安装和配置说明。[docs/operator](docs/operator/README.md) 是管理员指南。
- **集成** · [docs/api](docs/api/README.md) 说明请求和通知。[sdk](sdk) 提供三种编程语言的客户端。[examples](examples) 提供店铺接入示例。
- **应用** · [backend](backend) 负责创建账单、监测链上转账和确认到账。[frontend](frontend) 提供控制台和付款页面。
- **测试和构建** · [tests](tests) 包含端到端测试场景。[tools/huetix-guide-site](tools/huetix-guide-site/README.md) 用于构建帮助网站。

</details>

---

**[smisla.net](https://smisla.net/)** · [GitHub 上的 Huetix](https://github.com/smisla-net/huetix) · Go、PostgreSQL、React、TypeScript 和 [COSS UI](frontend/vendor/UI-COMPONENTS-LICENSE)

## Huetix 的由来

Huetix 最初是在 [BEpusdt](https://github.com/v03413/BEpusdt) 的基础上开发的。感谢[原作者和项目贡献者](https://github.com/v03413/BEpusdt/graphs/contributors)提供的代码，为我们的工作打下了基础。

截至 2026 年 12 月 30 日，Huetix 私有分支共有 **6,074 次提交**，其中 668 次来自 [BEpusdt](https://github.com/v03413/BEpusdt/tree/4d88040fd4096e77e8fb9ad2650e775753a977b6)，另有 5,406 次是在分支建立后新增的。本仓库的提交历史从 0.0.1 测试版开始。

如今，Huetix 已发展为一款独立产品。我们重新开发了控制台和付款页面，调整了支付处理流程，并为 Go、Python 和 TypeScript 添加了 SDK。团队自行规划 Huetix 的发展方向，负责发布更新和提供支持。

[项目历史与致谢](ACKNOWLEDGMENTS.md) · [GNU GPL v3](LICENSE) · [网页模板许可证](frontend/LICENSE)
