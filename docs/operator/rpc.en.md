# Choosing an RPC endpoint for Huetix

[Русский](rpc.md) · **English** · [简体中文](rpc.zh-CN.md)

For a first test of **USDT on BNB Smart Chain**, try `https://bsc.blockrazor.xyz`. This public endpoint returned events more than a day old on two machines. For a live store, prepare a second, independent provider and test it from the Huetix host. Access and quotas vary by provider and location.

## First five minutes

1. Open **Settings → Networks → BNB Smart Chain**. Paste the address above into **RPC URL** and select **Save and check**. A fresh installation starts with a blank field. One active endpoint serves USDT, USDC and BNB **across all projects**. No restart is required.
2. A failed check can leave the URL saved. Use **Check connection** to check it again. Look for a recent finalized block on BSC mainnet (chain ID `56`). A successful connection check does not test historical queries.
3. Create a project. Go to **Accept payments → BNB Smart Chain → Add address**, enter the receiving address, check the network and address, tick the confirmation box and select **Save**. You can add a webhook later for manually created payment links. USDT is enabled by default in new projects. Enable USDC and BNB separately.
4. Reopen the network card. Under **Observation**, note **Last processed block** and **Network height**. Reopen the card after a minute and compare. Take several readings. As the chain grows, the processed height should advance. After downtime, the gap should shrink. A small gap between readings is normal.
5. The two heights track the USDT scanner. For USDC and BNB, check each method in the project. Also check that new invoices are allowed and the exchange rate is current. A `200` from `/readyz` checks database access. It cannot confirm RPC availability or settlement.

When you first add a USDT address, scanning starts at the current finalized block. Earlier transfers will not be imported. You do not need funds, a private key or a seed phrase to test an endpoint.

## BSC measurements

On 30 December 2026 and 1 January 2027, we tried public endpoints from a workstation and an installation server while preparing 0.0.1. These samples cannot predict performance on a different server or plan.

| Provider | What we observed | Next step |
| --- | --- | --- |
| BlockRazor | Both machines read USDT and USDC events over 25 hours old and verified receipts. Ranges of 64 and 32 blocks were rejected. A 16-block range worked. Full-block and code checks for BNB also passed. | Try this first. Huetix can reduce the range. Check whether scanning keeps pace. |
| Sentio (`https://bsc.rpc.sentio.xyz`) | Queries by block hash worked. Numeric ranges over a day old exceeded 12 seconds on the server for both tokens. One longer USDT request returned `-32002` after about 30 seconds. | Test catch-up queries even if the latest block is available. |
| thirdweb | Workstation samples passed. Server runs stopped with HTTP 429 on requests 20 and 30. | Check the quota from your actual outbound IP. |
| Triport, NodeFlare, PublicNode | Triport returned events but rejected two BNB calls. NodeFlare returned 403 on request 21. PublicNode required a token for historical data. | Check which methods your plan allows. Token support alone does not establish support for the native coin. |

**Direct RPC query speed.** We queried both tokens on BlockRazor with two synthetic recipient addresses. These filters returned no matching transfers. The table counts blocks. New blocks arrived as we read each range.

| Host and range | Blocks read | New blocks | Blocks read − new blocks | Time |
| --- | ---: | ---: | ---: | ---: |
| Server, historical | 48 | 18 | 30 | 6.214 s |
| Workstation, historical | 48 | 28 | 20 | 10.546 s |
| Server, recent | 32 | 14 | 18 | 4.226 s |
| Workstation, recent | 32 | 21 | 11 | 7.195 s |

After switching the demo endpoint, the USDT and BNB scanners each advanced 402 blocks in 180 seconds. The USDC block timestamp advanced 181 seconds. All three progressed in each of 12 intervals between 13 readings. We observed an earlier beta build without sending funds. A short sample cannot establish a recovery time for a full day.

## Testing an alternative

- From the same server, check HTTPS with a public hostname on port 443, `eth_chainId` and `eth_getBlockByNumber("finalized", false)`. Expect `0x38` on BSC. The block timestamp should be close to the system clock.
- Find a known `Transfer` event over 24 hours old in a block explorer. Query `eth_getLogs` using **numeric** hex `fromBlock` and `toBlock` values, the token contract and two recipients in one filter. Include the known recipient in the filter. Start with 16 blocks and confirm the receipt has `status` set to `0x1`. Match the block hash, transaction hash and log index to the receipt. Repeat for each token. An empty result without a known event cannot establish completeness. [BNB Chain documents eth_getLogs restrictions](https://docs.bnbchain.org/bnb-smart-chain/developers/json_rpc/json-rpc-endpoint/).
- BNB requires full blocks with transactions. Compare the transaction count with `eth_getBlockTransactionCountByHash`. Test `eth_getCode` for the receiving address with `{"blockHash":"0x…","requireCanonical":true}`. Supply the full finalized block hash. Receiving BNB requires a result of `0x` (no code).
- Check daily quotas and request rates across all installations sharing an IP. In a two-project sample over two minutes, scanners received 367.8 KiB of responses with USDT alone and 2,970 KiB with USDT, USDC and BNB together. Start with the currencies you need.

## Other networks

| Network | Where to start |
| --- | --- |
| Ethereum | Use a mainnet HTTPS RPC, chain ID `1`. Test finalized events for USDT and USDC and full blocks for ETH. |
| TRON | Enter a [TronGrid](https://www.trongrid.io/) application key without the HTTP header name. |
| TON | Enter the mainnet [TON Center](https://toncenter.com/) key without a URL or quotes. |
| Bitcoin and Litecoin | Start in automatic mode. BTC uses Blockstream and mempool.space. LTC uses ccnodes and RpcNode. A disagreement can pause new invoices. For your own Core node, use an HTTPS URL without a query string and enter credentials separately. Keep the public sources reachable for cross-checks. |

## If the gap grows

For 403, check credentials and allowed methods. For 429, check quotas and the provider’s retry interval. For timeouts, compare the same query on recent and historical blocks. Avoid repeatedly saving the same settings.

Keep the current URL in a secure place before switching. The dashboard hides the saved secret. Test the alternative in advance. Switching BSC providers is manual and can briefly pause checks. Verify saved blocks and scanner progress afterwards. If the save result is uncertain, read the current state before acting again. Preserve the history. If a buyer has already paid, keep the transaction hash and investigate the original invoice. Never ask them to pay again.
