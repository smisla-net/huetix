// Saved owner evidence. These are fixed review queries, never payment actions.
export type ReviewRail = "bsc" | "bsc_linked" | "bsc_usdc" | "ton" | "tron" | "ethereum_native" | "ethereum_tokens";
export type ReviewLookup = Readonly<{ rail: ReviewRail; id: string }>;
export type ReviewListRail = "bsc_linked" | "ton";
const bscStates = ["unmatched", "ambiguous"] as const;
const tonStates = ["legacy_boundary", "late", "underpayment", "overpayment", "cancelled", "already_paid"] as const;
export type ReviewDisposition = typeof bscStates[number] | typeof tonStates[number];
export type ReviewEntry = Readonly<{
  asset: "USDT" | "USDC" | "GRAM" | "TRX" | "ETH";
  disposition: ReviewDisposition;
  receivedAt: string;
  hash: string;
  observed: string;
  expected?: string;
  amountDifference?: string;
  ordinal?: number;
  tradeID?: string;
  eventKind?: "native_transfer" | "trc20_log" | "erc20_log";
}>;
export type ReviewResult = Readonly<{ items: readonly ReviewEntry[]; hasMore: boolean }>;

const linkedBSCEntries = new WeakSet<ReviewEntry>();
export function verifiedLinkedBSCTradeID(entry: ReviewEntry): string | undefined {
  return linkedBSCEntries.has(entry) ? entry.tradeID : undefined;
}

const limit = 50;
const uint256Max = 115792089237316195423570985008687907853269984665640564039457584007913129639935n;
const int64Max = 9223372036854775807n;
const evmHash = /^0[xX][0-9A-Fa-f]{64}$/;
const tonTrade = /^[0-9A-Za-z]{18}$/;
const tonHash = /^[0-9a-f]{64}$/;
const exactUTC = /^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,9})?Z$/;

export function parseReviewLookup(rail: unknown, input: unknown): ReviewLookup | undefined {
  if (typeof input !== "string" || input.length > 80) return;
  const id = input.trim();
  if ((rail === "bsc" || rail === "bsc_linked" || rail === "bsc_usdc") && evmHash.exec(id)?.[0] === id && !/^0[xX]0{64}$/.test(id))
    return { rail, id: id.toLowerCase() };
  if (rail === "ton" && tonTrade.exec(id)?.[0] === id) return { rail, id };
  if (rail === "tron" && /^[0-9A-Fa-f]{64}$/.exec(id)?.[0] === id)
    return { rail, id: id.toLowerCase() };
  if ((rail === "ethereum_native" || rail === "ethereum_tokens") && evmHash.exec(id)?.[0] === id)
    return { rail, id: id.toLowerCase() };
}

export function reviewSuffix(lookup: ReviewLookup): string {
  switch (lookup.rail) {
    case "bsc": return "/payment-review/bsc-usdt-unassigned?tx_id=" + lookup.id;
    case "bsc_linked": return "/payment-review/bsc-usdt?tx_id=" + lookup.id;
    case "bsc_usdc": return "/payment-review/bsc-usdc?tx_id=" + lookup.id;
    case "ton": return "/payment-review?trade_id=" + lookup.id;
    case "tron": return "/payment-review/tron?tx_id=" + lookup.id;
    case "ethereum_native": return "/payment-review/ethereum-native?tx_id=" + lookup.id;
    case "ethereum_tokens": return "/payment-review/ethereum-tokens?tx_id=" + lookup.id;
  }
}

export function reviewListSuffix(rail: ReviewListRail): string {
  return rail === "ton" ? "/payment-review" : "/payment-review/bsc-usdt";
}

function fields(value: unknown, ...keys: string[]): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value) &&
    Object.keys(value).length === keys.length && keys.every(key => Object.hasOwn(value, key));
}

function time(value: unknown): value is string {
  if (typeof value !== "string" || exactUTC.exec(value)?.[0] !== value || value.startsWith("0000")) return false;
  const whole = value.slice(0, 19);
  const at = new Date(whole + "Z");
  return Number.isFinite(at.getTime()) && at.toISOString().slice(0, 19) === whole;
}

function exactAmount(raw: unknown, scale: 6 | 9 | 18): string | undefined {
  if (typeof raw !== "string" || /^[1-9][0-9]{0,77}$/.exec(raw)?.[0] !== raw || BigInt(raw) > uint256Max) return;
  const places = raw.padStart(scale + 1, "0");
  const fraction = places.slice(-scale).replace(/0+$/, "");
  return places.slice(0, -scale) + (fraction === "" ? "" : "." + fraction);
}

// Decode only the selected query's wire. Extra fields, wrong asset/hash/id,
// partial evidence and unexpected values are failures, not empty results.
export function decodeReview(wire: unknown, lookup: ReviewLookup): ReviewResult | undefined {
  const coverage = {
    bsc: "saved_bsc_usdt_unassigned_by_tx",
    bsc_linked: "saved_first_use_bsc_usdt_review",
    bsc_usdc: "saved_bsc_usdc_unassigned_by_tx",
    ton: "saved_order_linked_ton_review",
    tron: "saved_tron_unassigned_by_tx",
    ethereum_native: "saved_ethereum_native_unassigned_by_tx",
    ethereum_tokens: "saved_ethereum_token_unassigned_by_tx",
  }[lookup.rail];
  const resultLimit = lookup.rail === "ethereum_native" ? 1 : limit;
  if (!fields(wire, "coverage", "limit", "has_more", "items") || wire.coverage !== coverage ||
      wire.limit !== resultLimit || typeof wire.has_more !== "boolean" || !Array.isArray(wire.items) ||
      wire.items.length > resultLimit ||
      (wire.has_more && (lookup.rail === "ethereum_native" || wire.items.length !== resultLimit))) return;
  const items: ReviewEntry[] = [];
  const seen = new Set<string>();
  let tronOrder: readonly [kind: number, index: number] | undefined;
  let previousEthereumTokenIndex = -1;
  let previousBSCUSDCOrdinal = -1;
  const bscUSDC = lookup.rail === "bsc_usdc";
  for (const row of wire.items as unknown[]) {
    if (lookup.rail === "bsc_linked") {
      if (!fields(row, "trade_id", "method", "disposition", "tx_hash", "receipt_log_ordinal", "received_at",
                  "expected_raw", "observed_raw", "asset_decimals") ||
          typeof row.trade_id !== "string" || tonTrade.exec(row.trade_id)?.[0] !== row.trade_id ||
          row.method !== "usdt.bep20" || row.tx_hash !== lookup.id || !time(row.received_at) ||
          row.received_at.length !== 20 || row.asset_decimals !== 18 ||
          (row.disposition !== "cancelled_order" && row.disposition !== "already_paid") ||
          typeof row.receipt_log_ordinal !== "number" || !Number.isInteger(row.receipt_log_ordinal) ||
          row.receipt_log_ordinal < 0 || row.receipt_log_ordinal > 4_294_967_295 ||
          row.expected_raw !== row.observed_raw) return;
      const observed = exactAmount(row.observed_raw, 18), key = String(row.receipt_log_ordinal);
      if (observed === undefined || seen.has(key)) return;
      seen.add(key);
      const linked: ReviewEntry = Object.freeze({ asset: "USDT",
        disposition: row.disposition === "already_paid" ? "already_paid" : "cancelled",
        receivedAt: row.received_at, hash: lookup.id, ordinal: row.receipt_log_ordinal,
        tradeID: row.trade_id, observed, expected: observed });
      linkedBSCEntries.add(linked);
      items.push(linked);
    } else if (lookup.rail === "bsc" || bscUSDC) {
      if (!fields(row, "method", "disposition", "tx_id", "receipt_log_ordinal", "received_at", "observed_raw", "asset_decimals") ||
          row.method !== (bscUSDC ? "usdc.bep20" : "usdt.bep20") || row.tx_id !== lookup.id ||
          !time(row.received_at) || row.asset_decimals !== 18 ||
          (row.disposition !== "unmatched" && row.disposition !== "ambiguous") ||
          typeof row.receipt_log_ordinal !== "number" || !Number.isInteger(row.receipt_log_ordinal) ||
          row.receipt_log_ordinal < 0 || row.receipt_log_ordinal > 4_294_967_295 ||
          (bscUSDC && (row.received_at.length !== 20 || row.receipt_log_ordinal <= previousBSCUSDCOrdinal))) return;
      const observed = exactAmount(row.observed_raw, 18), key = String(row.receipt_log_ordinal);
      if (observed === undefined || seen.has(key)) return;
      seen.add(key);
      if (bscUSDC) previousBSCUSDCOrdinal = row.receipt_log_ordinal;
      items.push(Object.freeze({ asset: bscUSDC ? "USDC" : "USDT", disposition: row.disposition, receivedAt: row.received_at,
        hash: lookup.id, ordinal: row.receipt_log_ordinal, observed }));
    } else if (lookup.rail === "tron") {
      if (!fields(row, "method", "disposition", "tx_id", "event_kind", "event_index", "received_at", "observed_raw", "asset_decimals") ||
          row.tx_id !== lookup.id || !time(row.received_at) || row.received_at.length > 24 || row.asset_decimals !== 6 ||
          (row.disposition !== "unmatched" && row.disposition !== "ambiguous") ||
          typeof row.event_index !== "number" || !Number.isInteger(row.event_index) ||
          row.event_index < 0 || row.event_index > 2_147_483_647 || typeof row.observed_raw !== "string") return;
      const native = row.method === "tron.trx" && row.event_kind === "native_transfer" && row.event_index === 0;
      if (!native && (row.method !== "usdt.trc20" || row.event_kind !== "trc20_log")) return;
      const observed = exactAmount(row.observed_raw, 6);
      if (observed === undefined || (native && BigInt(row.observed_raw) > int64Max)) return;
      // Use the persisted order by (kind, absolute index), not a relative log
      // position after filtering or a tx-ID-only key.
      const kind = native ? 0 : 1;
      if (tronOrder && (kind < tronOrder[0] || (kind === tronOrder[0] && row.event_index <= tronOrder[1]))) return;
      tronOrder = [kind, row.event_index];
      items.push(Object.freeze({ asset: native ? "TRX" : "USDT", disposition: row.disposition, receivedAt: row.received_at,
        hash: lookup.id, ordinal: row.event_index, eventKind: native ? "native_transfer" : "trc20_log", observed }));
    } else if (lookup.rail === "ethereum_native") {
      if (!fields(row, "method", "disposition", "tx_id", "event_kind", "received_at", "observed_raw", "asset_decimals") ||
          row.method !== "ethereum.eth" || row.event_kind !== "native_transfer" ||
          row.tx_id !== lookup.id || !time(row.received_at) || row.received_at.length !== 20 || row.asset_decimals !== 18 ||
          (row.disposition !== "unmatched" && row.disposition !== "ambiguous")) return;
      const observed = exactAmount(row.observed_raw, 18);
      if (observed === undefined) return;
      items.push(Object.freeze({ asset: "ETH", disposition: row.disposition, receivedAt: row.received_at,
        hash: lookup.id, eventKind: "native_transfer", observed }));
    } else if (lookup.rail === "ethereum_tokens") {
      if (!fields(row, "method", "disposition", "tx_id", "event_kind", "event_index", "received_at", "observed_raw", "asset_decimals") ||
          row.tx_id !== lookup.id || row.event_kind !== "erc20_log" || !time(row.received_at) ||
          row.received_at.length !== 20 || row.asset_decimals !== 6 ||
          (row.disposition !== "unmatched" && row.disposition !== "ambiguous") ||
          (row.method !== "usdt.erc20" && row.method !== "usdc.erc20") ||
          typeof row.event_index !== "number" || !Number.isInteger(row.event_index) ||
          row.event_index <= previousEthereumTokenIndex || row.event_index > 2_147_483_647) return;
      const observed = exactAmount(row.observed_raw, 6);
      if (observed === undefined) return;
      // The existing reader returns the saved receipt ordinal in strict
      // order, not a relative position after filtering by the selected token.
      previousEthereumTokenIndex = row.event_index;
      items.push(Object.freeze({ asset: row.method === "usdt.erc20" ? "USDT" : "USDC",
        disposition: row.disposition, receivedAt: row.received_at, hash: lookup.id,
        ordinal: row.event_index, eventKind: "erc20_log", observed }));
    } else {
      if (!fields(row, "trade_id", "method", "disposition", "tx_hash", "received_at", "expected_raw", "observed_raw", "asset_decimals") ||
          row.trade_id !== lookup.id || !time(row.received_at) ||
          typeof row.tx_hash !== "string" || tonHash.exec(row.tx_hash)?.[0] !== row.tx_hash ||
          typeof row.disposition !== "string" || !tonStates.some(x => x === row.disposition)) return;
      const scale = row.method === "usdt.ton" ? 6 : row.method === "ton.gram" ? 9 : undefined;
      if (scale === undefined || row.asset_decimals !== scale || seen.has(row.tx_hash) ||
          typeof row.observed_raw !== "string" || typeof row.expected_raw !== "string") return;
      const observed = exactAmount(row.observed_raw, scale), expected = exactAmount(row.expected_raw, scale);
      if (observed === undefined || expected === undefined) return;
      // This is the magnitude of one verified invoice-linked mismatch only.
      // Never treat late, cancelled or unassigned money as a top-up/refund.
      let amountDifference: string | undefined;
      if (row.disposition === "underpayment" || row.disposition === "overpayment") {
        const delta = BigInt(row.observed_raw) - BigInt(row.expected_raw);
        if (row.disposition === "underpayment" ? delta >= 0n : delta <= 0n) return;
        amountDifference = exactAmount((delta < 0n ? -delta : delta).toString(), scale);
        if (amountDifference === undefined) return;
      }
      seen.add(row.tx_hash);
      items.push(Object.freeze({ asset: scale === 6 ? "USDT" : "GRAM", disposition: row.disposition as ReviewDisposition,
        receivedAt: row.received_at, hash: row.tx_hash, observed, expected,
        ...(amountDifference === undefined ? {} : { amountDifference }) }));
    }
  }
  return Object.freeze({ items: Object.freeze(items), hasMore: wire.has_more });
}

// The owner list contains records for multiple transactions/orders in one
// project. Reuse the same exact event decoder on each saved identity.
export function decodeReviewList(wire: unknown, rail: ReviewListRail): ReviewResult | undefined {
  const coverage = rail === "ton" ? "saved_order_linked_ton_review" : "saved_first_use_bsc_usdt_review";
  if (!fields(wire, "coverage", "limit", "has_more", "items") || wire.coverage !== coverage ||
      wire.limit !== limit || typeof wire.has_more !== "boolean" || !Array.isArray(wire.items) ||
      wire.items.length > limit || (wire.has_more && wire.items.length !== limit)) return;
  const items: ReviewEntry[] = [];
  const seen = new Set<string>();
  for (const row of wire.items) {
    const id = rail === "ton" ? row?.trade_id : row?.tx_hash;
    const lookup = parseReviewLookup(rail, id);
    if (!lookup || lookup.id !== id) return;
    const decoded = decodeReview({ coverage, limit, has_more: false, items: [row] }, lookup)?.items[0];
    if (!decoded) return;
    const key = rail === "ton" ? lookup.id + ":" + decoded.hash : decoded.hash + ":" + decoded.ordinal;
    if (seen.has(key)) return;
    seen.add(key);
    items.push(rail === "ton" ? Object.freeze({ ...decoded, tradeID: lookup.id }) : decoded);
  }
  return Object.freeze({ items: Object.freeze(items), hasMore: wire.has_more });
}
