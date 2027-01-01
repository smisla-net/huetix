import test from "node:test";
import assert from "node:assert/strict";
import { OwnerCookieSession } from "../src/owner-cookie/session.ts";
import type { OwnerSession, OwnerSessionTransport } from "../src/owner-cookie/transport.ts";

const ORIGIN = "https://owner.fixture.example";
const BUYER = "https://checkout.fixture.example";
const a = "prj_" + "a".repeat(32);
const b = "prj_" + "b".repeat(32);
const ref = "demo-42";
const clock = () => 10000;
const original = { csrf: "a".repeat(64), expiresAt: clock()+3_600_000,
  paymentCapability: { kind: "ordinary-pg-owner-payment-v1", ownerOrigin: ORIGIN, checkoutOrigin: BUYER } } as const;
function url(p: string, r = ref) {
  return "/api/admin/projects/" + p + "/order-evidence?" + new URLSearchParams({ external_order_id: r }).toString();
}
function data(p: string, r = ref) {
  return { code: 200, data: { project_id: p, external_order_id: r, trade_id: (p === a ? "A" : "B").repeat(18),
    payment_state: p === a ? "paid" : "waiting", delivery_state: p === a ? "acknowledged" : "not_started" } };
}
function packet(body: unknown, path: string, status = 200, type = "basic", responseOrigin = ORIGIN) {
  const raw = JSON.stringify(body).replace(/[<>&\u2028\u2029]/gu,
    ch => "\\u" + ch.charCodeAt(0).toString(16).padStart(4, "0"));
  const response = new Response(raw + "\n", { status, headers: { "Content-Type": "application/json; charset=utf-8" } });
  Object.defineProperties(response, { type: { value: type }, url: { value: responseOrigin + path } });
  return response;
}
async function fixture() {
  let active: OwnerSession | null = original;
  let infos = 0;
  const port: OwnerSessionTransport = {
    async info() { infos++; return active; },
    async login() { throw new Error("not used in fixture"); },
    async logout() {},
    async projects() { return [{ id: a, name: "A" }, { id: b, name: "B" }]; }
  };
  const controller = new OwnerCookieSession(port, () => {}, () => true, clock);
  await controller.probe();
  await new Promise<void>(resolve => setImmediate(resolve));
  return { controller, infos: () => infos, replace: (x: OwnerSession | null) => { active = x; } };
}

test("same external reference is one exact scoped GET with only original cookie proof and separate statuses", async () => {
  const f = await fixture();
  assert.equal(f.controller.orderEvidenceLease(), undefined);
  try {
    let calls = 0;
    for (const project of [a,b]) {
      f.controller.selectProject(project);
      const lease = f.controller.orderEvidenceLease();
      assert.ok(lease);
      const found = await lease.read(ref,new AbortController().signal, async (path, init) => {
        calls++;
        assert.equal(path,url(project));
        assert.equal(init?.method,"GET");
        assert.equal(init?.body,undefined);
        assert.equal(init?.credentials,"same-origin");
        assert.equal(init?.mode,"same-origin");
        assert.equal(init?.redirect,"error");
        assert.equal(init?.cache,"no-store");
        const h = new Headers(init?.headers);
        assert.equal(h.get("X-Huetix-CSRF"),original.csrf);
        assert.equal(h.get("Authorization"),null);
        return packet(data(project),url(project));
      });
      assert.deepEqual(found, { projectID: project, reference: ref, tradeID:(project===a?"A":"B").repeat(18),
        payment: project===a?"paid":"waiting", delivery: project===a?"acknowledged":"not_started" });
      assert.doesNotMatch(JSON.stringify(found),/https:|csrf/);
    }
    assert.equal(calls,2); assert.equal(f.infos(),1);
    f.controller.selectProject(a);
    const lease = f.controller.orderEvidenceLease()!;
    const weird = "three < two\u2028safe";
    assert.equal((await lease.read(weird, new AbortController().signal,
      async path => packet(data(a,weird),String(path))))?.reference,weird);
    assert.equal(await lease.read(ref,new AbortController().signal,async () =>
      packet({code:404,error:{code:"order_evidence_not_found"}},url(a),404)),null);
    for (const invalid of [
      packet(data(b),url(a)), packet(data(a,"demo-43"),url(a)),
      packet({ code:200,data:{...data(a).data,checkout_url:BUYER} },url(a)),
      packet({ code:200,data:{...data(b).data,project_id:a,delivery_state:"acknowledged"} },url(a)),
      packet(data(a),url(a),200,"cors"), packet(data(a),url(a),200,"basic",BUYER),
      packet({code:403,error:{code:"auth.session_expired"}},url(a),403)
    ]) await assert.rejects(lease.read(ref,new AbortController().signal,async()=>invalid));
  } finally { f.controller.pause(true); }
});

test("exact expired and cancelled invoices remain visible without callback or checkout claims", async () => {
  const f = await fixture();
  try {
    f.controller.selectProject(a);
    const lease = f.controller.orderEvidenceLease();
    assert.ok(lease);
    for (const payment of ["expired", "cancelled"] as const) {
      const invoice = { code: 200, data: { ...data(a).data, payment_state: payment, delivery_state: "not_started" } };
      assert.deepEqual(await lease.read(ref, new AbortController().signal,
        async path => packet(invoice, String(path))), {
        projectID: a, reference: ref, tradeID: "A".repeat(18), payment, delivery: "not_started",
      });
      for (const delivery of ["pending", "retry", "acknowledged"]) {
        await assert.rejects(lease.read(ref, new AbortController().signal,
          async path => packet({ ...invoice, data: { ...invoice.data, delivery_state: delivery } }, String(path))));
      }
    }
    assert.equal(f.infos(), 1);
  } finally { f.controller.pause(true); }
});

test("stale A response cannot follow project switch or logout and never silently adopts a replacement proof", async () => {
  const f = await fixture();
  const query = (project: string) => {
    f.controller.selectProject(project);
    const lease = f.controller.orderEvidenceLease()!;
    let supply!: () => void;
    const promise = lease.read(ref,new AbortController().signal,
      async () => await new Promise(resolve => { supply=()=>resolve(packet(data(project),url(project))); }));
    return { lease,promise,supply };
  };
  try {
    const q = query(a);
    f.controller.selectProject(b);
    q.supply();
    await assert.rejects(q.promise);
    let calls=0;
    await assert.rejects(q.lease.read(ref,new AbortController().signal,async()=> {
      calls++; return packet(data(a),url(a));
    }));
    assert.equal(calls,0);
    const logout = query(b);
    f.replace({ ...original,csrf:"b".repeat(64) });
    await f.controller.logout();
    logout.supply();
    await assert.rejects(logout.promise);
    assert.equal(f.controller.orderEvidenceLease(),undefined);
    assert.equal(f.infos(),1);
  } finally { f.controller.pause(true); }
});
