import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  OrderHistoryUnavailable, createOwnerOrders, nativeTONOrderMethod, normalizeOrderIntent,
  orderEvidenceMatchesIntent, OrderFailure, OrderDetailUnavailable, usdtTONOrderMethod, validOrderCursor,
  type OrderFailureKind, type OrderLease, type OrderRequest
} from "../src/gateway/orders.ts";

const origin = "https://pay.example.invalid";
const projectA = "prj_" + "a".repeat(32), projectB = "prj_" + "b".repeat(32);
const trade = "C2xZooPxP28M1BqGfY";
const href = origin + "/pay/checkout/" + trade;
const ref = "item=7&batch=2";
const signal = () => new AbortController().signal;
const wrong = (kind: OrderFailureKind) => (error: unknown) =>
  error instanceof OrderFailure && error.kind === kind;

// Reproduce compact encoding/json bytes, including literal HTML escapes.
function json(status: number, data: unknown, problem = false): Response {
  const body = problem ? { code: status, error: { code: data } } : { code: status, data };
  const wire = JSON.stringify(body).replace(/[<>&\u2028\u2029]/g,
    char => "\\u" + char.charCodeAt(0).toString(16).padStart(4, "0"));
  return raw(status, wire);
}

function raw(status: number, wire: BodyInit, responseType: ResponseType = "basic"): Response {
  const result = new Response(wire, { status, headers: { "Content-Type": "application/json; charset=utf-8" } });
  Object.defineProperty(result, "type", { value: responseType });
  return result;
}

function fixture(reply: (op: OrderRequest) => Response | Promise<Response>, projectID = projectA, checkoutOrigin = origin) {
  let active = true, sameSession = true;
  const sent: OrderRequest[] = [];
  const lease: OrderLease = {
    projectID, checkoutOrigin,
    current: () => active, confirm: async () => sameSession,
    async request(op) { sent.push(op); return reply(op); }
  };
  return { lease, sent, client: createOwnerOrders(lease),
    leave() { active = false; }, revoke() { sameSession = false; } };
}
const issueReply = { trade_id: trade, checkout_url: href };
const proof = (payment_state: string, delivery_state: string, project_id = projectA, external_order_id = ref) =>
  ({ project_id, external_order_id, trade_id: trade, payment_state, delivery_state });

test("exact positive USD and external IDs match the native gateway order contract", () => {
  for (const [given, amount] of [
    ["1", "1.00"], ["1.2", "1.20"], ["0.01", "0.01"], ["12.31", "12.31"],
    ["9007199254740993.01", "9007199254740993.01"], ["9".repeat(29), "9".repeat(29) + ".00"]
  ]) assert.deepEqual(normalizeOrderIntent({ externalOrderID: ref, amount: given }), { externalOrderID: ref, amount });
  for (const amount of ["0", "0.0", "0.00", ".01", "01", "1.", "1.001", "+1", "1e2", "1\n", "9".repeat(30)]) {
    assert.equal(normalizeOrderIntent({ externalOrderID: ref, amount }), undefined);
  }
  for (const externalOrderID of [" \t", " reference", "reference\n", "\uD800", "\uFFFD", "я".repeat(65)]) {
    assert.equal(normalizeOrderIntent({ externalOrderID, amount: "1" }), undefined);
  }
  assert.ok(normalizeOrderIntent({ externalOrderID: "я".repeat(64), amount: "1" }));
});

test("native 201 and 200 construct the same exact receipt; navigation rechecks its original lease", async () => {
  const f = fixture(() => json(f.sent.length === 1 ? 201 : 200, issueReply));
  const first = await f.client.create({ externalOrderID: ref, amount: "12.3" }, signal());
  const replay = await f.client.create({ externalOrderID: ref, amount: "12.30" }, signal());
  assert.deepEqual(first, { projectID: projectA, externalOrderID: ref, amount: "12.30",
    tradeID: trade, checkoutURL: href, created: true });
  assert.deepEqual(replay, { ...first, created: false });
  assert.deepEqual(f.sent, [1, 2].map(() => ({ kind: "create", intent: { externalOrderID: ref, amount: "12.30" } })));
  assert.equal(await f.client.checkoutHref(first, signal()), href);
  assert.equal(await f.client.checkoutHref({ ...first }, signal()), undefined, "no forged or persisted link");
  f.revoke();
  assert.equal(await f.client.checkoutHref(first, signal()), undefined, "another tab changed the cookie");
  const other = fixture(() => json(201, issueReply), projectB);
  assert.equal(await other.client.checkoutHref(first, signal()), undefined, "no checkout from another project");
});

test("malformed or unexpected checkout links are unconfirmed; invalid input never dispatches", async () => {
  for (const checkout_url of ["https://lookalike.invalid/pay/checkout/" + trade, href + "?x=1", "/pay/checkout/" + trade]) {
    const f = fixture(() => json(201, { ...issueReply, checkout_url }));
    await assert.rejects(f.client.create({ externalOrderID: ref, amount: "1" }, signal()), wrong("unconfirmed"));
    assert.equal(f.sent.length, 1);
  }
  const f = fixture(() => json(201, issueReply));
  await assert.rejects(f.client.create({ externalOrderID: "x", amount: "1.001" }, signal()), wrong("invalid"));
  assert.deepEqual(f.sent, []);
});

test("native order errors distinguish conflict, exhausted amounts, source not ready, unknown commit and expired session", async () => {
  const cases = [
    [400, "invalid_request", "invalid"], [409, "payment_conflict", "conflict"],
    [409, "amount_capacity_exhausted", "capacity"], [503, "payment_not_ready", "not-ready"],
    [503, "payment_unconfirmed", "unconfirmed"], [403, "auth.session_expired", "stale"]
  ] as const;
  for (const [status, code, result] of cases) {
    const f = fixture(() => json(status, code, true));
    await assert.rejects(f.client.create({ externalOrderID: ref, amount: "1" }, signal()), wrong(result));
    assert.equal(f.sent.length, 1, "unknown commits and errors are never automatically retried");
  }
  const f = fixture(() => { throw new Error("the server may already have committed"); });
  await assert.rejects(f.client.create({ externalOrderID: ref, amount: "1" }, signal()), wrong("unconfirmed"));
  assert.equal(f.sent.length, 1);
});

test("admitted owner request IDs survive errors, not stale or foreign response boundaries", async () => {
  const id = "0123456789abcdef".repeat(2);
  const withID = (response: Response, ...values: string[]) => {
    for (const value of values) response.headers.append("X-Request-ID", value);
    return response;
  };
  const failure = (kind: OrderFailureKind, expected: string | undefined) => (error: unknown) => {
    assert.ok(error instanceof OrderFailure);
    assert.equal(error.kind, kind);
    assert.equal(error.message, kind);
    assert.equal(error.requestID, expected);
    assert.equal(Object.keys(error).includes("requestID"), false);
    assert.equal(error.cause, undefined);
    return true;
  };
  const intent = { externalOrderID: ref, amount: "1" };
  const cases: ReadonlyArray<[() => Response, OrderFailureKind, string | undefined]> = [
    [() => withID(json(503, "payment_not_ready", true), id), "not-ready", id],
    [() => withID(raw(200, "{}"), id), "unconfirmed", id],
    [() => withID(json(403, "auth.session_expired", true), id), "stale", undefined],
    [() => withID(json(503, "payment_not_ready", true), id, id), "not-ready", undefined],
    [() => withID(json(503, "payment_not_ready", true), id.toUpperCase()), "not-ready", undefined],
    [() => withID(raw(503, "{}", "cors"), id), "unconfirmed", undefined],
    [() => Object.defineProperty(withID(raw(503, "{}"), id), "redirected", { value: true }), "unconfirmed", undefined],
    [() => { throw new Error("private transport detail"); }, "unconfirmed", undefined],
    [() => { throw new OrderFailure("not-ready", id); }, "not-ready", undefined],
  ];
  for (const [make, kind, expected] of cases) {
    const f = fixture(make);
    await assert.rejects(f.client.create(intent, signal()), failure(kind, expected));
    assert.equal(f.sent.length, 1);
  }

  const badBody = fixture(() => withID(raw(200, new ReadableStream<Uint8Array>({
    start(controller) { controller.error(new Error("private response detail")); }
  })), id));
  await assert.rejects(badBody.client.create(intent, signal()), failure("unconfirmed", id));
  assert.equal(badBody.sent.length, 1);

  const readFailure = fixture(() => withID(json(503, "order_evidence_unavailable", true), id));
  await assert.rejects(readFailure.client.evidence(ref, signal()), failure("unavailable", id));

  let stream!: ReadableStreamDefaultController<Uint8Array>;
  const oldProject = fixture(() => withID(raw(200, new ReadableStream<Uint8Array>({
    start(controller) { stream = controller; }
  })), id));
  const pending = oldProject.client.create(intent, signal());
  await Promise.resolve(); // headers admitted; body has not resolved
  oldProject.leave();
  stream.error(new Error("retired scope"));
  await assert.rejects(pending, failure("stale", undefined));
  assert.equal(oldProject.sent.length, 1);
});

test("only a current stock order-detail outage is eligible for operator request-ID handoff", async () => {
  const id = "af0123456789abcd".repeat(2);
  const statusReply = (status = 503, code = "order_history_unavailable", originType = "basic" as ResponseType,
                       headers: Record<string, string> = {}) => {
    const response = raw(status, JSON.stringify({code:status,error:{code}}), originType);
    response.headers.set("Cache-Control", "no-store");
    response.headers.set("X-Content-Type-Options", "nosniff");
    response.headers.set("X-Request-ID", id);
    for (const [key, value] of Object.entries(headers)) response.headers.set(key, value);
    return response;
  };
  const admitted = fixture(() => statusReply());
  await assert.rejects(admitted.client.detail(trade, signal()), error => {
    assert.ok(error instanceof OrderDetailUnavailable);
    assert.equal(error.kind, "unavailable");
    assert.equal(error.requestID, id);
    assert.equal(Object.keys(error).includes("requestID"), false);
    return true;
  });
  assert.deepEqual(admitted.sent, [{kind:"detail",tradeID:trade}]);
  const proxied = fixture(() => statusReply(503, "order_history_unavailable", "basic", {"Cache-Control":"private, no-store"}));
  await assert.rejects(proxied.client.detail(trade, signal()), error =>
    error instanceof OrderDetailUnavailable && error.kind === "unavailable" && error.requestID === id);

  for (const response of [
    statusReply(503, "order_evidence_unavailable"),
    statusReply(500),
    statusReply(503, "order_history_unavailable", "cors"),
    statusReply(503, "order_history_unavailable", "basic", {"Cache-Control":"public, no-store"}),
    statusReply(503, "order_history_unavailable", "basic", {"Cache-Control":"public, max-age=1"}),
    statusReply(503, "order_history_unavailable", "basic", {"X-Content-Type-Options":"unknown"}),
    statusReply(503, "order_history_unavailable", "basic", {"X-Request-ID":id+", "+id}),
    Object.defineProperty(statusReply(), "redirected", {value:true}),
    raw(503, JSON.stringify({code:503,error:{code:"order_history_unavailable"},request_id:id})),
  ]) {
    const f = fixture(() => response);
    await assert.rejects(f.client.detail(trade, signal()), error =>
      error instanceof OrderFailure && error.kind === "unavailable" &&
      !(error instanceof OrderDetailUnavailable));
    assert.equal(f.sent.length, 1);
  }

  const missing = fixture(() => statusReply(404,"order_not_found"));
  assert.equal(await missing.client.detail(trade, signal()), null);
  const expired = fixture(() => statusReply(403,"auth.session_expired"));
  await assert.rejects(expired.client.detail(trade, signal()), wrong("stale"));

  let complete!: (value: Response) => void;
  const retired = fixture(() => new Promise(resolve => {complete=resolve;}));
  const pending = retired.client.detail(trade, signal());
  retired.leave();
  complete(statusReply());
  await assert.rejects(pending, error => error instanceof OrderFailure &&
    error.kind === "stale" && error.requestID === undefined);
});

test("exact order evidence distinguishes all four live states and separate callback outcome", async () => {
  for (const [payment, delivery] of [
    ["waiting", "not_started"], ["paid", "pending"], ["paid", "retry"],
    ["paid", "acknowledged"], ["paid", "stopped"], ["paid", "unavailable"],
    ["expired", "not_started"], ["cancelled", "not_started"]
  ]) {
    const f = fixture(() => json(200, proof(payment, delivery)));
    assert.deepEqual(await f.client.evidence(ref, signal()),
      { projectID: projectA, externalOrderID: ref, tradeID: trade, payment, delivery });
    assert.deepEqual(f.sent, [{ kind: "evidence", externalOrderID: ref }]);
  }
  const missing = fixture(() => json(404, "order_evidence_not_found", true));
  assert.equal(await missing.client.evidence(ref, signal()), null);
});

test("an ambiguous TON Create can be resolved only by exact scoped typed evidence, without another POST", async () => {
  const intent = { externalOrderID: ref, amount: "1.00", method: usdtTONOrderMethod };
  const expected = { projectID: projectA, ...intent };
  const options = proof("waiting", "not_started");
  let reply: unknown = options;
  const f = fixture(op => {
    if (op.kind === "create") return json(503, "payment_unconfirmed", true);
    assert.deepEqual(op, { kind: "evidence", externalOrderID: ref });
    return json(200, reply);
  });

  await assert.rejects(f.client.create(intent, signal()), wrong("unconfirmed"));
  const legacy = await f.client.evidence(ref, signal());
  assert.ok(legacy);
  assert.equal(legacy.method, undefined, "untyped legacy order evidence is not inferred");
  assert.equal(orderEvidenceMatchesIntent(legacy, expected), false);

  reply = { ...options, trade_type: nativeTONOrderMethod };
  const otherRail = await f.client.evidence(ref, signal());
  assert.ok(otherRail);
  assert.equal(otherRail.method, nativeTONOrderMethod);
  assert.equal(orderEvidenceMatchesIntent(otherRail, expected), false);
  assert.equal(orderEvidenceMatchesIntent(otherRail, { ...expected, method: nativeTONOrderMethod }), true);

  reply = { ...options, trade_type: usdtTONOrderMethod };
  const found = await f.client.evidence(ref, signal());
  assert.ok(found);
  assert.equal(orderEvidenceMatchesIntent(found, expected), true);
  assert.equal(orderEvidenceMatchesIntent(found, { ...expected, externalOrderID: "different" }), false);
  assert.equal(orderEvidenceMatchesIntent(found, { ...expected, projectID: projectB }), false);
  assert.equal(Object.hasOwn(found, "checkoutURL"), false, "Find does not authorize opening payment");

  reply = { ...options, project_id: projectB, trade_type: usdtTONOrderMethod };
  await assert.rejects(f.client.evidence(ref, signal()), wrong("unavailable"));
  f.leave();
  await assert.rejects(f.client.evidence(ref, signal()), wrong("stale"));
  assert.deepEqual(f.sent.map(op => op.kind), ["create", "evidence", "evidence", "evidence", "evidence"]);
});

test("evidence rejects cross-project and wrong reference, inconsistent status, duplicate names and non-basic responses", async () => {
  for (const make of [
    () => json(200, proof("paid", "acknowledged", projectB)),
    () => json(200, proof("paid", "acknowledged", projectA, "different")),
    () => json(200, proof("paid", "not_started")),
    () => json(200, proof("waiting", "acknowledged")),
    () => json(200, { ...proof("paid", "acknowledged"), checkout_url: href }),
    () => raw(200, '{"code":200,"code":200,"data":{}}'),
    () => raw(200, "x".repeat(4097)),
    () => raw(200, "{}", "cors")
  ]) await assert.rejects(fixture(make).client.evidence(ref, signal()), wrong("unavailable"));
});

test("late response and delayed response body cannot cross the original project/session scope", async () => {
  let finish!: (response: Response) => void;
  const first = fixture(() => new Promise(resolve => { finish = resolve; }));
  const creating = first.client.create({ externalOrderID: ref, amount: "1" }, signal());
  first.leave();
  finish(json(201, issueReply));
  await assert.rejects(creating, wrong("stale"));
  assert.equal(first.sent.length, 1);

  const data = await json(200, proof("paid", "acknowledged")).text();
  let body!: ReadableStreamDefaultController<Uint8Array>;
  const second = fixture(() => raw(200, new ReadableStream<Uint8Array>({ start(controller) { body = controller; } })));
  const evidence = second.client.evidence(ref, signal());
  await Promise.resolve(); // after fetch headers, while the decoder is waiting on body
  second.leave();
  body.enqueue(new TextEncoder().encode(data));
  body.close();
  await assert.rejects(evidence, wrong("stale"));
});

test("aborting after headers cancels body decoding without opening a receipt", async () => {
  let cancelled = false;
  const f = fixture(() => raw(201, new ReadableStream<Uint8Array>({ cancel() { cancelled = true; } })));
  const controller = new AbortController();
  const created = f.client.create({ externalOrderID: ref, amount: "1" }, controller.signal);
  await Promise.resolve();
  controller.abort();
  await assert.rejects(created, wrong("stale"));
  assert.equal(cancelled, true);
});

// Native encoding/json bytes generated from the exact Go history type and
// TestOwnerOrderHistoryContract vectors at 39383c171 (not synthesized orders).
const nativeList = "{\"code\":200,\"data\":{\"next_cursor\":null,\"orders\":[{\"project_id\":\"prj_0123456789abcdef0123456789abcdef\",\"external_order_id\":\"demo-42\",\"trade_id\":\"OrderTradeTest0001\",\"money\":\"12.30\",\"amount\":\"12.309999999999999999\",\"address\":\"0x1111111111111111111111111111111111111111\",\"payment_state\":\"waiting\",\"delivery_state\":\"not_started\",\"created_at\":\"2026-12-03T12:13:20.000123Z\",\"checkout_url\":\"https://buyer.example.com/pay/checkout/OrderTradeTest0001\"}]}}";
const nativeDetail = "{\"code\":200,\"data\":{\"project_id\":\"prj_0123456789abcdef0123456789abcdef\",\"external_order_id\":\"demo-42\",\"trade_id\":\"OrderTradeTest0001\",\"money\":\"12.30\",\"amount\":\"12.309999999999999999\",\"address\":\"0x1111111111111111111111111111111111111111\",\"payment_state\":\"waiting\",\"delivery_state\":\"not_started\",\"created_at\":\"2026-12-03T12:13:20.000123Z\",\"checkout_url\":\"https://buyer.example.com/pay/checkout/OrderTradeTest0001\",\"expires_at\":\"2026-12-03T12:33:20.000123Z\",\"tx_hash\":null}}";
const nativeCursor = "cHJqXzAxMjM0NTY3ODlhYmNkZWYwMTIzNDU2Nzg5YWJjZGVmfDIwMjYtMTItMDNUMTI6MTM6MjAuMDAwMTIzWnxPcmRlclRyYWRlVGVzdDAwMDE";

const nativeRow = JSON.parse(nativeList).data.orders[0];
const nativeOrigin = "https://buyer.example.com";
const nativeProject = "prj_0123456789abcdef0123456789abcdef";
const nativeTrade = "OrderTradeTest0001";
const nativeCheckout = nativeOrigin + "/pay/checkout/" + nativeTrade;
const historyFixture = (reply: (op: OrderRequest) => Response | Promise<Response>) =>
  fixture(reply, nativeProject, nativeOrigin);
const tx = "0x" + "a".repeat(64);

test("consumes exact Go-encoded order history and detail without losing the eighteenth decimal", async () => {
  const f = historyFixture(op => raw(200, (op.kind === "list" ? nativeList : nativeDetail) + "\n"));
  const page = await f.client.list({ limit: 1 }, signal());
  assert.equal(page.nextCursor, null);
  assert.deepEqual(page.orders, [{
    projectID: nativeProject, externalOrderID: "demo-42", tradeID: nativeTrade,
    money: "12.30", amount: "12.309999999999999999", address: "0x" + "1".repeat(40),
    payment: "waiting", delivery: "not_started", createdAt: "2026-12-03T12:13:20.000123Z",
    checkoutURL: nativeCheckout
  }]);
  const row = await f.client.detail(nativeTrade, signal());
  assert.deepEqual(row, { ...page.orders[0], expiresAt: "2026-12-03T12:33:20.000123Z", txHash: null });
  assert.equal(await f.client.checkoutHrefFromDetail(row!, signal()), nativeCheckout);
  assert.deepEqual(f.sent, [{ kind: "list", limit: 1 }, { kind: "detail", tradeID: nativeTrade },
    { kind: "detail", tradeID: nativeTrade }]);
});

test("canonical history cursor stays bound to the exact last row and selected project", async () => {
  const f = historyFixture(op => {
    if (op.kind !== "list") throw new Error("unrelated operation");
    return op.cursor ? json(200, { orders: [], next_cursor: null }) :
      json(200, { orders: [nativeRow], next_cursor: nativeCursor });
  });
  const first = await f.client.list({ limit: 1 }, signal());
  assert.equal(first.nextCursor, nativeCursor);
  assert.ok(validOrderCursor(nativeProject, nativeCursor));
  assert.equal(validOrderCursor(projectA, nativeCursor), false);
  assert.equal(validOrderCursor(nativeProject, nativeCursor + "="), false);
  assert.deepEqual(await f.client.list({ limit: 1, cursor: nativeCursor }, signal()), { orders: [], nextCursor: null });
  assert.equal(f.sent.length, 2);
  for (const query of [{ limit: 0 }, { limit: 101 }, { limit: 1.2 }, { cursor: nativeCursor + "=" }]) {
    await assert.rejects(f.client.list(query, signal()), wrong("invalid"));
  }
  const wrongProject = fixture(() => json(200, { orders: [], next_cursor: null }));
  await assert.rejects(wrongProject.client.list({ cursor: nativeCursor }, signal()), wrong("invalid"));
  assert.deepEqual(wrongProject.sent, []);
  await assert.rejects(f.client.list({ limit: 2 }, signal()), wrong("unavailable"), "provider cannot claim a cursor on an incomplete page");
  const repeat = historyFixture(() => json(200, { orders: [nativeRow], next_cursor: nativeCursor }));
  await assert.rejects(repeat.client.list({ limit: 1, cursor: nativeCursor }, signal()), wrong("unavailable"));
  const wrongBoundary = historyFixture(() => json(200, {
    orders: [{ ...nativeRow, created_at: "2026-12-03T12:13:20.001Z" }], next_cursor: nativeCursor
  }));
  await assert.rejects(wrongBoundary.client.list({ limit: 1 }, signal()), wrong("unavailable"));
});

test("history retains PostgreSQL decimal scale and safe null links without rewriting them", async () => {
  const f = historyFixture(() => json(200, { orders: [{ ...nativeRow,
    money: "12.3000", amount: "12.30999999999999999900", checkout_url: null }],
  next_cursor: null }));
  const { orders } = await f.client.list({}, signal());
  assert.equal(orders[0].money, "12.3000");
  assert.equal(orders[0].amount, "12.30999999999999999900");
  assert.equal(orders[0].checkoutURL, null);
});

test("large native pages above the single-receipt byte limit remain bounded and complete", async () => {
  const orders = Array.from({ length: 100 }, (_, index) => {
    const trade_id = "H" + String(index).padStart(17, "0");
    return { ...nativeRow, external_order_id: "&".repeat(125) + String(index).padStart(3, "0"), trade_id,
      checkout_url: nativeOrigin + "/pay/checkout/" + trade_id };
  });
  const f = historyFixture(() => json(200, { orders, next_cursor: null }));
  assert.equal((await f.client.list({ limit: 100 }, signal())).orders.length, 100);
  const oversized = historyFixture(() => raw(200, "x".repeat(192 * 1024 + 1)));
  await assert.rejects(oversized.client.list({ limit: 100 }, signal()), wrong("unavailable"));
});

test("history never labels a failed/cross-project/malformed page as an empty order ledger", async () => {
  const cases = [
    () => json(404, "order_history_not_found", true),
    () => json(200, { orders: [{ ...nativeRow, project_id: projectB }], next_cursor: null }),
    () => json(200, { orders: [nativeRow, nativeRow], next_cursor: null }),
    () => json(200, { orders: [{ ...nativeRow, checkout_url: "https://wrong.invalid/" }], next_cursor: null }),
    () => json(200, { orders: [{ ...nativeRow, created_at: "2026-02-31T12:13:20Z" }], next_cursor: null }),
    () => json(200, { orders: [{ ...nativeRow, amount: "12.30999999999999999901" }], next_cursor: null }),
    () => json(200, { orders: [{ ...nativeRow, money: 12.30 }], next_cursor: null })
  ];
  for (const response of cases) await assert.rejects(historyFixture(response).client.list({}, signal()), wrong("unavailable"));
});

test("detail validates trade/state/effect hash and only a current waiting receipt can reopen a stored checkout", async () => {
  const original = JSON.parse(nativeDetail).data;
  const f = historyFixture(() => json(200, { ...original, payment_state: "paid", delivery_state: "acknowledged", tx_hash: tx }));
  const paid = await f.client.detail(nativeTrade, signal());
  assert.equal(paid?.txHash, tx);
  assert.equal(paid?.payment, "paid");
  assert.equal(await f.client.checkoutHrefFromDetail(paid!, signal()), undefined);
  const missing = historyFixture(() => json(404, "order_not_found", true));
  assert.equal(await missing.client.detail(nativeTrade, signal()), null);
  const noCheckout = historyFixture(() => json(200, { ...original, checkout_url: null }));
  const currentWithoutURL = await noCheckout.client.detail(nativeTrade, signal());
  assert.equal(currentWithoutURL?.checkoutURL, null);
  assert.equal(await noCheckout.client.checkoutHrefFromDetail(currentWithoutURL!, signal()), undefined);
  const g = historyFixture(() => raw(200, nativeDetail));
  const waiting = await g.client.detail(nativeTrade, signal());
  assert.equal(await g.client.checkoutHrefFromDetail(waiting!, signal()), nativeCheckout);
  assert.equal(await g.client.checkoutHrefFromDetail({ ...waiting! }, signal()), undefined);
  g.revoke();
  assert.equal(await g.client.checkoutHrefFromDetail(waiting!, signal()), undefined);

  for (const fields of [
    { tx_hash: tx }, { tx_hash: "untrusted content", payment_state: "paid", delivery_state: "pending" },
    { expires_at: original.created_at }, { trade_id: trade, checkout_url: nativeOrigin + "/pay/checkout/" + trade }
  ]) {
    await assert.rejects(historyFixture(() => json(200, { ...original, ...fields })).client.detail(nativeTrade, signal()),
      wrong("unavailable"));
  }
});

test("sharing an open waiting invoice requires a fresh same-project order and unchanged terms", async () => {
  const original = JSON.parse(nativeDetail).data;
  let reply = () => raw(200, nativeDetail);
  const f = historyFixture(() => reply());
  const item = (await f.client.detail(nativeTrade, signal()))!;
  reply = () => json(404, "order_not_found", true);
  assert.equal(await f.client.checkoutHrefFromDetail(item, signal()), undefined);
  for (const change of [{ checkout_url: null }, { address: "0x" + "2".repeat(40) },
    { amount: "12.31" }, { external_order_id: "another" }, { expires_at: "2026-12-03T12:34:20Z" }]) {
    reply = () => json(200, { ...original, ...change });
    assert.equal(await f.client.checkoutHrefFromDetail(item, signal()), undefined);
  }
  reply = () => raw(200, nativeDetail);
  assert.equal(await f.client.checkoutHrefFromDetail(item, signal()), nativeCheckout);
  reply = () => json(200, { ...original, payment_state: "paid", delivery_state: "pending", tx_hash: tx });
  assert.equal(await f.client.checkoutHrefFromDetail(item, signal()), undefined);
  reply = () => raw(200, nativeDetail);
  assert.equal(await f.client.checkoutHrefFromDetail(item, signal()), undefined);
});

test("old-project list/detail and a pending checkout confirmation are dropped after a project switch", async () => {
  let finish!: (response: Response) => void;
  const f = historyFixture(() => new Promise(resolve => { finish = resolve; }));
  const list = f.client.list({}, signal());
  f.leave();
  finish(raw(200, nativeList));
  await assert.rejects(list, wrong("stale"));
  const g = historyFixture(() => new Promise(resolve => { finish = resolve; }));
  const detail = g.client.detail(nativeTrade, signal());
  g.leave();
  finish(raw(200, nativeDetail));
  await assert.rejects(detail, wrong("stale"));

  const baseLease = historyFixture(() => raw(200, nativeDetail));
  let confirm!: (allowed: boolean) => void;
  let admitted!: () => void;
  const pending = new Promise<void>(resolve => { admitted = resolve; });
  const client = createOwnerOrders({ ...baseLease.lease, confirm: () => new Promise(resolve => { confirm = resolve; admitted(); }) });
  const row = await client.detail(nativeTrade, signal());
  const hrefPending = client.checkoutHrefFromDetail(row!, signal());
  await pending;
  baseLease.leave();
  confirm(true);
  assert.equal(await hrefPending, undefined);
});

test("owner native GRAM receipt stays bound to the exact intent and checkout origin", async () => {
  const wire = JSON.parse(readFileSync(new URL("../../tests/ton-pilot/wire/native-gram-v1.json", import.meta.url), "utf8"));
  const merchant = wire.merchant_get_response.data;
  const syntheticOrigin = new URL(merchant.payment_url).origin;
  const nativeReply = { ...merchant, created_at: wire.buyer_info_response.data.created_at, checkout_url: merchant.payment_url };
  const request = { externalOrderID: merchant.external_order_id, amount: "10.00", method: "ton.gram" } as const;
  const f = fixture(() => json(201, nativeReply), projectA, syntheticOrigin);
  const receipt = await f.client.create(request, signal());
  assert.equal(receipt.ton?.memo, merchant.memo);
  assert.equal(await f.client.checkoutHref(receipt, signal()), merchant.payment_url);
  assert.deepEqual(f.sent, [{ kind: "create", intent: request }]);
  for (const patch of [{ network: "testnet" }, { external_order_id: "other" }, { money: "11" },
    { payment_contract: "invalid" }, { checkout_url: "https://untrusted.example/pay/checkout/" + merchant.trade_id }]) {
    const bad = fixture(() => json(201, { ...nativeReply, ...patch }), projectA, syntheticOrigin);
    await assert.rejects(bad.client.create(request, signal()), wrong("unconfirmed"));
  }
});

test("mixed order history retains native memo, precision and receiving transaction hash", async () => {
  const wire = JSON.parse(readFileSync(new URL("../../tests/ton-pilot/wire/native-gram-v1.json", import.meta.url), "utf8"));
  const m = wire.merchant_get_response.data;
  const current = { ...JSON.parse(nativeDetail).data, project_id: projectA, checkout_url: href, trade_id: trade };
  const ton = { project_id: projectA, external_order_id: m.external_order_id, trade_id: m.trade_id, money: m.money,
    amount: m.amount, address: m.address, payment_state: "paid", delivery_state: "acknowledged", created_at: "2035-01-01T00:00:00Z",
    checkout_url: origin + "/pay/checkout/" + m.trade_id, trade_type: m.trade_type, network: m.network, crypto: m.crypto,
    decimals: m.decimals, address_raw: m.address_raw, amount_raw: m.amount_raw, memo: m.memo, payment_contract: m.payment_contract };
  const { expires_at, tx_hash, ...bsc } = current;
  const f = fixture(op => op.kind === "list" ? json(200, { orders: [ton, bsc], next_cursor: null }) :
    json(200, { ...ton, expires_at: "2035-01-01T00:20:00Z", tx_hash: wire.callback.body.block_transaction_id }));
  const { orders: rows } = await f.client.list({ limit: 2 }, signal());
  assert.equal(rows[0].ton?.memo, m.memo);
  assert.equal(rows[0].amount, "3.333333334");
  assert.equal(rows[1].ton, undefined);
  assert.equal(rows[1].amount, "12.309999999999999999");
  const full = await f.client.detail(m.trade_id, signal());
  assert.equal(full?.txHash, wire.callback.body.block_transaction_id);
  for (const patch of [{ network: "ton-testnet" }, { amount_raw: "3333333333" }, { project_id: projectB }]) {
    const bad = fixture(() => json(200, { orders: [{ ...ton, ...patch }], next_cursor: null }));
    await assert.rejects(bad.client.list({}, signal()), wrong("unavailable"));
  }
});

test("only the stock temporary history error can resume a review after access revalidation", async () => {
  for (const [status, code, retryable] of [
    [503, "order_history_unavailable", true], [503, "payment_not_available", false],
    [404, "order_history_not_found", false], [403, "auth.session_expired", false],
  ] as const) {
    const f = historyFixture(() => json(status, code, true));
    await assert.rejects(f.client.list({}, signal()), error =>
      error instanceof OrderFailure && (error instanceof OrderHistoryUnavailable) === retryable);
  }
});
