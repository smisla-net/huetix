import assert from "node:assert/strict";
import test from "node:test";
import { decodeReview, parseReviewLookup, reviewSuffix } from "../src/owner-cookie/owner-payment-review.ts";
import { projectSetupLease } from "../src/owner-cookie/project-api.ts";

const hash = "0x" + "ab".repeat(32);
const trade = "HuetixOlderTON0001";
const bsc = parseReviewLookup("bsc", hash)!;
const bscUSDC = parseReviewLookup("bsc_usdc", hash)!;
const ton = parseReviewLookup("ton", trade)!;
const tronTx = "12ab".repeat(16);
const tron = parseReviewLookup("tron", tronTx)!;
const included = "2026-12-11T09:00:00.123Z";
const tronUSDT = { method: "usdt.trc20", disposition: "unmatched", tx_id: tronTx, event_kind: "trc20_log",
  event_index: 7, received_at: included, observed_raw: "12345678901234567890123456789", asset_decimals: 6 };
const tronTRX = { ...tronUSDT, method: "tron.trx", disposition: "ambiguous", event_kind: "native_transfer",
  event_index: 0, observed_raw: "9223372036854775807" };
const tronWire = { coverage: "saved_tron_unassigned_by_tx", limit: 50, has_more: false, items: [tronUSDT] };
const received = "2026-12-11T09:00:00.123456789Z";
const pos = { method: "usdt.bep20", disposition: "unmatched", tx_id: hash,
  receipt_log_ordinal: 7, received_at: received, observed_raw: "90071992547409937999999999999999999", asset_decimals: 18 };
const linked = { trade_id: trade, method: "usdt.ton", disposition: "overpayment",
  tx_hash: "ab".repeat(32), received_at: received, expected_raw: "123456789", observed_raw: "123456791", asset_decimals: 6 };
const bscWire = { coverage: "saved_bsc_usdt_unassigned_by_tx", limit: 50, has_more: false, items: [pos] };
const usdcPos = { ...pos, method: "usdc.bep20", disposition: "ambiguous", received_at: "2026-12-11T09:00:00Z" };
const usdcLater = { ...usdcPos, disposition: "unmatched", receipt_log_ordinal: 9, observed_raw: "1" };
const bscUSDCWire = { coverage: "saved_bsc_usdc_unassigned_by_tx", limit: 50, has_more: false, items: [usdcPos, usdcLater] };
const tonWire = { coverage: "saved_order_linked_ton_review", limit: 50, has_more: false, items: [linked] };

test("payment review builds only the fixed exact canonical queries", () => {
  assert.deepEqual(parseReviewLookup("bsc", "  " + hash.toUpperCase() + " "), bsc);
  assert.equal(parseReviewLookup("bsc", "0x" + "0".repeat(64)), undefined);
  for (const bad of [trade.toLowerCase() + "x", trade + "&trade_id=other", "%41" + trade.slice(1), "Ａ" + trade.slice(1)])
    assert.equal(parseReviewLookup("ton", bad), undefined);
  assert.equal(ton.id, trade);
  assert.equal(reviewSuffix(ton), "/payment-review?trade_id=" + trade);
  assert.equal(reviewSuffix(bsc), "/payment-review/bsc-usdt-unassigned?tx_id=" + hash);
  assert.deepEqual(parseReviewLookup("bsc_usdc", "  " + hash.toUpperCase() + " "), bscUSDC);
  assert.equal(parseReviewLookup("bsc_usdc", "0x" + "0".repeat(64)), undefined);
  assert.equal(reviewSuffix(bscUSDC), "/payment-review/bsc-usdc?tx_id=" + hash);
  assert.deepEqual(parseReviewLookup("tron", "  " + tronTx.toUpperCase() + " "), tron);
  assert.equal(reviewSuffix(tron), "/payment-review/tron?tx_id=" + tronTx);
  for (const bad of ["0x" + tronTx, tronTx.slice(1), tronTx + "&tx_id=" + tronTx, "%31" + tronTx.slice(1),
    "１" + tronTx.slice(1), tronTx.slice(0, 2) + "\n" + tronTx.slice(3)])
    assert.equal(parseReviewLookup("tron", bad), undefined);
});

test("payment review preserves exact amounts and rejects foreign or partial projections", () => {
  assert.deepEqual(decodeReview(bscWire, bsc), { items: [{ asset: "USDT", disposition: "unmatched", receivedAt: received,
    hash, ordinal: 7, observed: "90071992547409937.999999999999999999" }], hasMore: false });
  assert.deepEqual(decodeReview(tonWire, ton), { items: [{ asset: "USDT", disposition: "overpayment", receivedAt: received,
    hash: linked.tx_hash, expected: "123.456789", observed: "123.456791", amountDifference: "0.000002" }], hasMore: false });
  const gram = { ...linked, method: "ton.gram", disposition: "underpayment", asset_decimals: 9,
    expected_raw: "9007199254740993000", observed_raw: "9007199254740992999" };
  assert.equal(decodeReview({ ...tonWire, items: [gram] }, ton)?.items[0]?.amountDifference, "0.000000001");
  const late = decodeReview({ ...tonWire, items: [{ ...gram, disposition: "late" }] }, ton);
  assert.equal(late?.items[0]?.disposition, "late");
  assert.equal(late?.items[0]?.amountDifference, undefined);
  for (const bad of [{ ...linked, disposition: "underpayment" }, { ...gram, disposition: "overpayment" },
    { ...linked, observed_raw: linked.expected_raw }]) {
    assert.equal(decodeReview({ ...tonWire, items: [bad] }, ton), undefined);
  }
  assert.deepEqual(decodeReview({ ...bscWire, items: [] }, bsc), { items: [], hasMore: false });
  for (const bad of [
    { ...bscWire, has_more: true }, { ...bscWire, items: [pos, pos] }, { ...bscWire, coverage: tonWire.coverage },
    { ...bscWire, items: [{ ...pos, tx_id: "0x" + "a".repeat(64) }] },
    { ...bscWire, items: [{ ...pos, observed_raw: "1\n" }] },
    { ...bscWire, items: [{ ...pos, receipt_log_ordinal: 4_294_967_296 }] },
    { ...bscWire, items: [{ ...pos, received_at: "2026-02-30T09:00:00Z" }] },
    { ...bscWire, items: [{ ...pos, wallet: "must not reach the UI" }] },
  ]) assert.equal(decodeReview(bad, bsc), undefined);
  assert.equal(decodeReview({ ...tonWire, items: [{ ...linked, trade_id: trade.toUpperCase() }] }, ton), undefined);
  assert.equal(decodeReview({ ...tonWire, items: [{ ...linked, asset_decimals: 18 }] }, ton), undefined);
});

test("BSC USDC uses only saved USDC receipt positions and exact 18-place amounts", () => {
  assert.deepEqual(decodeReview(bscUSDCWire, bscUSDC), {
    items: [
      { asset: "USDC", disposition: "ambiguous", receivedAt: usdcPos.received_at, hash, ordinal: 7,
        observed: "90071992547409937.999999999999999999" },
      { asset: "USDC", disposition: "unmatched", receivedAt: usdcPos.received_at, hash, ordinal: 9,
        observed: "0.000000000000000001" },
    ],
    hasMore: false,
  });
  assert.deepEqual(decodeReview({ ...bscUSDCWire, items: [] }, bscUSDC), { items: [], hasMore: false });
  assert.equal(decodeReview(bscUSDCWire, bsc), undefined);
  assert.equal(decodeReview(bscWire, bscUSDC), undefined);
  for (const items of [
    [usdcLater, usdcPos], [usdcPos, usdcPos],
    [{ ...usdcPos, method: "usdt.bep20" }], [{ ...usdcPos, asset_decimals: 6 }],
    [{ ...usdcPos, received_at: received }], [{ ...usdcPos, tx_id: "0x" + "e".repeat(64) }],
    [{ ...usdcPos, disposition: "already_paid" }], [{ ...usdcPos, trade_id: trade }],
  ]) assert.equal(decodeReview({ ...bscUSDCWire, items }, bscUSDC), undefined);
});

test("TRON payment review preserves exact eligible money and absolute event identity", () => {
  assert.deepEqual(decodeReview(tronWire, tron), { items: [{ asset: "USDT", disposition: "unmatched",
    hash: tronTx, receivedAt: included, observed: "12345678901234567890123.456789", ordinal: 7, eventKind: "trc20_log" }],
    hasMore: false });
  assert.deepEqual(decodeReview({ ...tronWire, items: [tronTRX] }, tron), { items: [{ asset: "TRX", disposition: "ambiguous",
    hash: tronTx, receivedAt: included, observed: "9223372036854.775807", ordinal: 0, eventKind: "native_transfer" }],
    hasMore: false });
  assert.deepEqual(decodeReview({ ...tronWire, items: [] }, tron), { items: [], hasMore: false });
  const another = { ...tronUSDT, event_index: 0, observed_raw: "1" };
  assert.equal(decodeReview({ ...tronWire, items: [tronTRX, another, tronUSDT] }, tron)?.items[1]?.observed, "0.000001");
  for (const rows of [
    [tronUSDT, tronUSDT], [tronUSDT, another], [another, tronTRX], [{ ...tronUSDT, tx_id: "ad".repeat(32) }],
    [{ ...tronUSDT, disposition: "already_paid" }], [{ ...tronUSDT, event_kind: "native_transfer" }],
    [{ ...tronTRX, event_index: 1 }], [{ ...tronTRX, observed_raw: "9223372036854775808" }],
    [{ ...tronUSDT, event_index: 2147483648 }], [{ ...tronUSDT, asset_decimals: 18 }],
    [{ ...tronUSDT, observed_raw: 1 }], [{ ...tronUSDT, observed_raw: "0" }],
    [{ ...tronUSDT, received_at: received }], [{ ...tronUSDT, trade_id: "not part of this projection" }],
  ]) assert.equal(decodeReview({ ...tronWire, items: rows }, tron), undefined);
  assert.equal(decodeReview({ ...tronWire, has_more: true }, tron), undefined);
  assert.equal(decodeReview(tonWire, tron), undefined);
});

const ethTx = "0x" + "a3".repeat(32);
const ethNative = parseReviewLookup("ethereum_native", ethTx)!;
const ethTokens = parseReviewLookup("ethereum_tokens", ethTx)!;
const ethAllocation = {
  tx_id: ethTx, disposition: "unmatched", received_at: "2026-12-07T11:05:12Z", observed_raw: "1",
};
const ethTransfer = { ...ethAllocation, method: "ethereum.eth", event_kind: "native_transfer", asset_decimals: 18 };
const ethUSDT = { ...ethAllocation, method: "usdt.erc20", event_kind: "erc20_log", event_index: 3, asset_decimals: 6 };
const ethUSDC = { ...ethUSDT, method: "usdc.erc20", event_index: 7, disposition: "ambiguous", observed_raw: "9007199254740993000001" };
const ethNativeWire = { coverage: "saved_ethereum_native_unassigned_by_tx", limit: 1, has_more: false, items: [ethTransfer] };
const ethTokensWire = { coverage: "saved_ethereum_token_unassigned_by_tx", limit: 50, has_more: false, items: [ethUSDT, ethUSDC] };

test("Ethereum owner review separates exact native money from ordered USDT and USDC receipt evidence", () => {
  assert.deepEqual(parseReviewLookup("ethereum_native", "  " + ethTx.toUpperCase() + "  "), ethNative);
  assert.equal(reviewSuffix(ethNative), "/payment-review/ethereum-native?tx_id=" + ethTx);
  assert.equal(reviewSuffix(ethTokens), "/payment-review/ethereum-tokens?tx_id=" + ethTx);
  for (const rail of ["ethereum_native", "ethereum_tokens"]) {
    for (const bad of [ethTx.slice(2), ethTx.slice(0, -1), ethTx + "&extra=1", ethTx + "%00"])
      assert.equal(parseReviewLookup(rail, bad), undefined);
  }
  assert.deepEqual(decodeReview(ethNativeWire, ethNative), { items: [{
    asset: "ETH", disposition: "unmatched", receivedAt: ethAllocation.received_at, hash: ethTx,
    eventKind: "native_transfer", observed: "0.000000000000000001",
  }], hasMore: false });
  assert.deepEqual(decodeReview(ethTokensWire, ethTokens)?.items.map(row => [row.asset, row.ordinal, row.observed]),
    [["USDT", 3, "0.000001"], ["USDC", 7, "9007199254740993.000001"]]);
  assert.equal(decodeReview({ ...ethNativeWire, items: [] }, ethNative)?.items.length, 0);
  assert.equal(decodeReview({ ...ethTokensWire, items: [] }, ethTokens)?.items.length, 0);
  for (const bad of [
    ethTokensWire, { ...ethNativeWire, has_more: true }, { ...ethNativeWire, items: [ethTransfer, ethTransfer] },
    { ...ethNativeWire, items: [{ ...ethTransfer, event_index: 0 }] },
    { ...ethNativeWire, items: [{ ...ethTransfer, method: "ethereum.erc20" }] },
    { ...ethNativeWire, items: [{ ...ethTransfer, event_kind: "delegated_transfer" }] },
  ]) assert.equal(decodeReview(bad, ethNative), undefined);
  for (const bad of [
    ethNativeWire, { ...ethTokensWire, has_more: true }, { ...ethTokensWire, items: [ethUSDT, ethUSDT] },
    { ...ethTokensWire, items: [ethUSDC, ethUSDT] }, { ...ethTokensWire, items: [{ ...ethUSDT, event_index: -1 }] },
    { ...ethTokensWire, items: [{ ...ethUSDT, tx_id: "0x" + "b".repeat(64) }] },
    { ...ethTokensWire, items: [{ ...ethUSDT, method: "usdc.bep20" }] },
    { ...ethTokensWire, items: [{ ...ethUSDT, asset_decimals: 18 }] },
    { ...ethTokensWire, items: [{ ...ethUSDT, observed_raw: 1 }] },
    { ...ethTokensWire, items: [{ ...ethUSDT, disposition: "already_paid" }] },
    { ...ethTokensWire, items: [{ ...ethUSDT, project_id: "foreign" }] },
  ]) assert.equal(decodeReview(bad, ethTokens), undefined);
});

test("stock owner lease uses the same TLS project/check, never a write, and discards late/revoked results", async () => {
  const projectID = "prj_" + "a".repeat(32);
  const other = "prj_" + "b".repeat(32);
  const origin = "https://owner.example.org";
  const csrf = "a".repeat(64);
  let checks = 0, calls = 0, revoked = false, privateResponse = true, unavailable = false, breakAfterRead = false;
  const signal = new AbortController().signal;
  let wanted = bsc, wire: unknown = bscWire;
  const fetcher: typeof fetch = async (path, init) => {
    calls++;
    assert.equal(path, "/api/admin/projects/" + projectID + reviewSuffix(wanted));
    assert.equal(init?.method, "GET");
    assert.equal(init?.body, undefined);
    assert.equal(init?.redirect, "error");
    assert.equal(init?.cache, "no-store");
    assert.equal(init?.credentials, "same-origin");
    assert.equal(new Headers(init?.headers).get("X-Huetix-CSRF"), csrf);
    const response = new Response(JSON.stringify(unavailable
      ? { code: 503, error: { code: "owner_unavailable" } } : { code: 200, data: wire }), {
      status: unavailable ? 503 : 200, headers: { "Content-Type": "application/json",
        "Cache-Control": privateResponse ? "no-store" : "public" },
    });
    Object.defineProperties(response, { type: { value: "basic" }, url: { value: origin + path } });
    if (breakAfterRead) revoked = true;
    return response;
  };
  const lease = projectSetupLease({ origin, csrf, projectID, current: () => !revoked,
    confirm: async () => { checks++; return !revoked; } }, fetcher);
  const read = lease.readPaymentReview!;
  assert.equal((await read(projectID, "bsc", hash, signal)).items.length, 1);
  assert.equal(checks, 2);
  await assert.rejects(read(other, "bsc", hash, signal), { kind: "denied" });
  await assert.rejects(read(projectID, "bsc", hash + "&extra=1", signal), { kind: "invalid" });
  assert.equal(calls, 1);
  wanted = tron;
  wire = tronWire;
  assert.equal((await read(projectID, "tron", tronTx.toUpperCase(), signal)).items[0]?.eventKind, "trc20_log");
  await assert.rejects(read(other, "tron", tronTx, signal), { kind: "denied" });
  assert.equal(calls, 2);
  wanted = ethNative;
  wire = ethNativeWire;
  assert.equal((await read(projectID, "ethereum_native", ethTx, signal)).items[0]?.asset, "ETH");
  wanted = ethTokens;
  wire = ethTokensWire;
  assert.equal((await read(projectID, "ethereum_tokens", ethTx, signal)).items[1]?.asset, "USDC");
  await assert.rejects(read(other, "ethereum_native", ethTx, signal), { kind: "denied" });
  await assert.rejects(read(other, "ethereum_tokens", ethTx, signal), { kind: "denied" });
  assert.equal(calls, 4);
  wanted = bscUSDC;
  wire = bscUSDCWire;
  assert.equal((await read(projectID, "bsc_usdc", hash, signal)).items[1]?.asset, "USDC");
  await assert.rejects(read(other, "bsc_usdc", hash, signal), { kind: "denied" });
  assert.equal(calls, 5);
  wanted = ethTokens;
  wire = ethTokensWire;
  privateResponse = false;
  await assert.rejects(read(projectID, "ethereum_tokens", ethTx, signal), { kind: "unavailable" });
  privateResponse = true;
  unavailable = true;
  await assert.rejects(read(projectID, "ethereum_tokens", ethTx, signal), { kind: "unavailable" });
  unavailable = false;
  breakAfterRead = true;
  await assert.rejects(read(projectID, "ethereum_tokens", ethTx, signal), { kind: "unavailable" });
  assert.equal(lease.current(), false);
});
