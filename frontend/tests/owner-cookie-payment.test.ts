import test from "node:test";
import assert from "node:assert/strict";
import { admitPaymentCapability, exactPaymentIntent, OwnerPaymentFailure, postOwnerPayment } from "../src/owner-cookie/payment-wire.ts";
import { OwnerPaymentFlow, type OwnerPaymentLease, type OwnerPaymentView } from "../src/owner-cookie/payment-flow.ts";
import { ownerTransport, type OwnerSession, type OwnerSessionTransport } from "../src/owner-cookie/transport.ts";
import { OwnerCookieSession, type OwnerView } from "../src/owner-cookie/session.ts";

const checkoutOrigin = "https://checkout.fixture.example";
const ownerOrigin = "https://owner.fixture.example";
const projectID = "prj_" + "0a".repeat(16);
const tradeID = "Abc123Def456Ghi789";
const checkout = { tradeID, href: checkoutOrigin + "/pay/checkout/" + tradeID };
const session = { csrf: "c1".repeat(32), expiresAt: Date.parse("2026-12-01T10:30:00Z") };
const clock = () => Date.parse("2026-12-01T10:00:00Z");
const intent = exactPaymentIntent("demo-fixture", "1.00")!;
const valid = (status = 201, url = checkout.href) => Response.json({ code: status, data: { trade_id: tradeID, checkout_url: url } }, { status });
const denial = (status: number, code: string) => Response.json({ code: status, error: { code } }, { status });

const kind = "ordinary-pg-owner-payment-v1";
const capabilityWire = { kind, owner_origin: ownerOrigin, checkout_origin: checkoutOrigin };
const admitted = admitPaymentCapability(capabilityWire, ownerOrigin)!;

test("boot capability requires a strict current HTTPS owner and distinct signed checkout origin", () => {
  assert.deepEqual(admitted, { kind, ownerOrigin, checkoutOrigin });
  for (const candidate of [
    undefined, false, true, kind, { ...capabilityWire, enable: true },
    { kind, checkoutOrigin }, { ...capabilityWire, owner_origin: "https://another.fixture.example" },
    { ...capabilityWire, checkout_origin: ownerOrigin }, { ...capabilityWire, checkout_origin: ownerOrigin + ":444" },
    { ...capabilityWire, checkout_origin: checkoutOrigin + "/" },
    { ...capabilityWire, checkout_origin: "http://checkout.fixture.example" },
    { ...capabilityWire, checkout_origin: "https://127.0.0.1" },
    { ...capabilityWire, checkout_origin: "https://checkout.fixture.example/?next=bad" }
  ]) assert.equal(admitPaymentCapability(candidate, ownerOrigin), undefined);
  assert.equal(admitPaymentCapability({ ...capabilityWire, owner_origin: ownerOrigin + ":444" }, ownerOrigin + ":444"), undefined);
});

function authWire(cap?: unknown) {
  return { code: 200, data: { state: "authenticated", csrf_token: session.csrf,
    expires_at: "2026-12-01T10:30:00Z", ...(cap === undefined ? {} : { payment_capability: cap }) } };
}
function authResponse(body: unknown, url: string, type: ResponseType, redirected = false): Response {
  const response = Response.json(body);
  Object.defineProperties(response, { url: { value: url }, type: { value: type }, redirected: { value: redirected } });
  return response;
}

test("only the exact native same-origin authenticated login/info reply activates; legacy remains read-only", async () => {
  const signal = new AbortController().signal;
  const info = ownerOrigin + "/api/auth/info";
  const login = ownerOrigin + "/api/auth/login";
  const seen: string[] = [];
  const transport = ownerTransport(async (path, init) => {
    seen.push(String(path));
    assert.equal(init?.mode, "same-origin");
    assert.equal(init?.credentials, "same-origin");
    assert.equal(init?.redirect, "error");
    return authResponse(authWire(capabilityWire), path === "/api/auth/info" ? info : login, "basic");
  }, clock, ownerOrigin);
  assert.deepEqual((await transport.info(signal))?.paymentCapability, admitted);
  assert.deepEqual((await transport.login("synthetic", "not-a-real-password", signal)).paymentCapability, admitted);
  assert.deepEqual(seen, ["/api/auth/info", "/api/auth/login"]);
  const legacy = ownerTransport(async () => authResponse(authWire(), info, "basic"), clock, ownerOrigin);
  assert.deepEqual(await legacy.info(signal), session);
  for (const forged of [
    authResponse(authWire(capabilityWire), "https://other.fixture.example/api/auth/info", "basic"),
    authResponse(authWire(capabilityWire), login, "basic"),
    authResponse(authWire(capabilityWire), info + "?fallback=1", "basic"),
    authResponse(authWire(capabilityWire), info, "cors"),
    authResponse(authWire(capabilityWire), info, "basic", true),
    authResponse(authWire({ ...capabilityWire, owner_origin: "https://other.fixture.example" }), info, "basic"),
    authResponse(authWire(null), info, "basic")
  ]) {
    const forgedAPI = ownerTransport(async () => forged, clock, ownerOrigin);
    await assert.rejects(forgedAPI.info(signal), { kind: "unavailable" });
  }
  const notBound = ownerTransport(async () => authResponse(authWire(capabilityWire), info, "basic"), clock);
  await assert.rejects(notBound.info(signal), { kind: "unavailable" });
});

test("payment view hides authority, lease exists only after exact boot and never opens with dropped/replaced capability", async () => {
  const active = { ...session, paymentCapability: admitted };
  let next: OwnerSession = session;
  const checked: OwnerView[] = [];
  const port: OwnerSessionTransport = {
    async info() { return next; },
    async login() { throw new Error("not used"); },
    async logout() { throw new Error("not used"); },
    async projects() { return [{ id: projectID, name: "Checked fixture directory" }]; }
  };
  const m = new OwnerCookieSession(port, s => checked.push(s), () => true, clock);
  const signal = new AbortController().signal;
  try {
    await m.probe();
    await new Promise(r => setImmediate(r));
    m.selectProject(projectID);
    assert.equal(m.paymentLease(), undefined);
    next = active;
    await m.probe();
    await new Promise(r => setImmediate(r));
    m.selectProject(projectID);
    assert.ok(checked.some(s => s.kind === "authenticated" && s.canCreatePayment));
    assert.doesNotMatch(JSON.stringify(checked), /checkoutOrigin|ownerOrigin|csrf/);
    const lease = m.paymentLease();
    assert.ok(lease);
    assert.equal(await lease.confirm(signal), true);
    next = session;
    assert.equal(await lease.confirm(signal), false);
    next = { ...active, paymentCapability: { ...admitted, checkoutOrigin: "https://other-buyer.fixture.example" } };
    assert.equal(await lease.confirm(signal), false);
    assert.equal(lease.current(), true); // Readback never substituted the new proof.
  } finally { m.pause(true); }
});

test("only exact positive cents and safe UTF-8 reference qualify; no amount/reference normalization", () => {
  for (const invalid of ["0.00", "1", "1.0", "01.00", "-1.00", "1e2", "1,00", "1.000", " 1.00", "1.00\n", "1".repeat(30) + ".00"]) {
    assert.equal(exactPaymentIntent("fixture", invalid), undefined);
  }
  for (const reference of ["", " leading", "trailing\u0085", "a&b", "a=b", "a\uFFFD", "x\uD800", "x\u0000", "😺".repeat(33)]) {
    assert.equal(exactPaymentIntent(reference, "1.00"), undefined);
  }
  assert.deepEqual(exactPaymentIntent("😺".repeat(32), "0.01"), { reference: "😺".repeat(32), amount: "0.01" });
  assert.deepEqual(exactPaymentIntent("Ref 7", "1".repeat(29) + ".00"), { reference: "Ref 7", amount: "1".repeat(29) + ".00" });
});

test("a single POST carries only the immutable exact project, reference, amount and captured CSRF; 201 and proven 200", async () => {
  for (const status of [201, 200]) {
    let calls = 0;
    const fetcher: typeof fetch = async (url, req) => {
      calls++;
      assert.equal(url, "/api/admin/projects/" + projectID + "/payments");
      assert.equal(req?.method, "POST");
      assert.equal(req?.mode, "same-origin");
      assert.equal(req?.credentials, "same-origin");
      assert.equal(req?.redirect, "error");
      assert.equal(req?.cache, "no-store");
      const headers = new Headers(req?.headers);
      assert.equal(headers.get("x-huetix-csrf"), session.csrf);
      assert.equal(headers.has("authorization"), false);
      assert.deepEqual(JSON.parse(String(req?.body)), { external_order_id: intent.reference, amount: intent.amount });
      return valid(status);
    };
    assert.deepEqual(await postOwnerPayment(projectID, session, intent, checkoutOrigin, new AbortController().signal, fetcher, clock), checkout);
    assert.equal(calls, 1);
  }
});

test("failure/ambiguous/lost or malicious response never verifies another checkout or resends", async () => {
  const ctrl = new AbortController();
  const cases: [Response, string][] = [
    [denial(400, "invalid_request"), "invalid"],
    [denial(409, "payment_conflict"), "conflict"],
    [denial(403, "auth.session_expired"), "unconfirmed"],
    [denial(404, "payment_not_available"), "unconfirmed"],
    [denial(503, "payment_outcome_unconfirmed"), "unconfirmed"],
    [valid(201, "https://not-approved.fixture.example/pay/checkout/" + tradeID), "unconfirmed"],
    [valid(201, checkout.href + "?x=1"), "unconfirmed"],
    [Response.json({ code: 200, data: { trade_id: tradeID, checkout_url: checkout.href } }, { status: 201 }), "unconfirmed"],
    [Response.json({ code: 201, data: { trade_id: tradeID, checkout_url: checkout.href, token: "bad" } }, { status: 201 }), "unconfirmed"],
    [new Response('{"code":200,"code":201,"data":{"trade_id":"' + tradeID + '","checkout_url":"' + checkout.href + '"}}', {
      status: 201, headers: { "content-type": "application/json" }
    }), "unconfirmed"]
  ];
  for (const [reply, kind] of cases) {
    let calls = 0;
    await assert.rejects(postOwnerPayment(projectID, session, intent, checkoutOrigin, ctrl.signal, async () => { calls++; return reply; }, clock), { kind });
    assert.equal(calls, 1);
  }
  let requests = 0;
  ctrl.abort();
  await assert.rejects(postOwnerPayment(projectID, session, intent, checkoutOrigin, ctrl.signal, async () => { requests++; return valid(); }, clock), { kind: "unconfirmed" });
  assert.equal(requests, 0);
});

test("pending old A turn cannot supply B or a stale checkout, and unresolved submit blocks further POSTs", async () => {
  const seen: OwnerPaymentView[] = [];
  let aCurrent = true;
  let captured: OwnerPaymentLease;
  let finishes = () => {};
  let lateSignal: AbortSignal | undefined;
  let calls = 0;
  const a: OwnerPaymentLease = {
    current: () => aCurrent,
    async confirm() { return true; },
    async send(payload, signal) {
      calls++;
      lateSignal = signal;
      assert.deepEqual(payload, intent);
      await new Promise<void>(resolve => { finishes = resolve; });
      return checkout;
    }
  };
  const b: OwnerPaymentLease = { current: () => !aCurrent, async confirm() { return true; }, async send() { calls++; return checkout; } };
  captured = a;
  const flow = new OwnerPaymentFlow(() => captured, state => seen.push(state));
  const pending = flow.submit(intent.reference, intent.amount);
  await flow.submit(intent.reference, intent.amount);
  assert.equal(calls, 1);
  aCurrent = false;
  captured = b;
  flow.scopeChanged();
  assert.equal(lateSignal?.aborted, true);
  finishes();
  await pending;
  await flow.submit("other", "2.00");
  assert.equal(calls, 1);
  assert.equal(seen.at(-1)?.kind, "unconfirmed");
  assert.equal(seen.some(s => s.kind === "verified"), false);
});

test("only a proven invalid refusal permits another deliberate submit; open requires original session proof", async () => {
  const seen: OwnerPaymentView[] = [];
  let calls = 0;
  let probes = 0;
  let current = true;
  let original = true;
  const lease: OwnerPaymentLease = {
    current: () => current,
    async confirm() { probes++; return original; },
    async send() {
      if (++calls === 1) throw new OwnerPaymentFailure("invalid");
      return checkout;
    }
  };
  const flow = new OwnerPaymentFlow(() => lease, s => seen.push(s));
  await flow.submit("initial", "1.00");
  assert.equal(seen.at(-1)?.kind, "invalid");
  assert.equal(calls, 1);
  await flow.submit("corrected", "1.00");
  assert.equal(seen.at(-1)?.kind, "verified");
  assert.equal(calls, 2);
  assert.equal(probes, 0);
  original = false; // Actual cookie changed while the old browser view remained.
  assert.equal(await flow.verifyOpen(checkout), false);
  assert.equal(calls, 2);
  original = true;
  assert.equal(await flow.verifyOpen(checkout), true);
  current = false;
  flow.scopeChanged();
  assert.equal(flow.canOpen(checkout), false);
  assert.deepEqual(seen.at(-1), { kind: "idle" });
});
