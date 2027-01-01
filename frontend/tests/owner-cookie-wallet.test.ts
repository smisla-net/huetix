import { test } from "node:test";
import assert from "node:assert/strict";
import { OwnerCookieSession } from "../src/owner-cookie/session.ts";
import type { OwnerSessionTransport } from "../src/owner-cookie/transport.ts";

const origin = "https://owner.fixture.example", checkout = "https://checkout.fixture.example";
const a = "prj_" + "a".repeat(32), b = "prj_" + "b".repeat(32);
const csrf = "c".repeat(64);
const addr = (s: string) => "0x" + s.repeat(40);
const api = (p: string, cursor = "") => "/api/admin/projects/" + p + "/wallets" + (cursor ? "?after=" + cursor : "");
const fresh = (p: string) => ({ code:200,data:{project_id:p,items:[{address:addr(p===a?"1":"B"),
  label:p===a?"Only A":"Only B",network:"bsc",state:p===a?"active":"retired"}]} });
function res(out: unknown, path: string, status = 200) {
  const r = Response.json(out, { status });
  Object.defineProperties(r,{url:{value:origin+path},type:{value:"basic"}});
  return r;
}
async function fixture() {
  let probes = 0;
  const transport: OwnerSessionTransport = {
    async info() { probes++; return {csrf,expiresAt:10_000_000,paymentCapability:{kind:"ordinary-pg-owner-payment-v1",ownerOrigin:origin,checkoutOrigin:checkout}}; },
    async login() { throw new Error("not used"); },
    async logout() {},
    async projects() { return [{id:a,name:"A"},{id:b,name:"B"}]; }
  };
  const app = new OwnerCookieSession(transport,()=>{},()=>true,()=>1_000_000);
  await app.probe();
  await new Promise<void>(resolve=>setImmediate(resolve));
  return { app, probes:()=>probes };
}

test("wallet is an exact same-session per-project read and immutable BSC-only page, without secrets or balance", async () => {
  const {app,probes}=await fixture();
  try {
    assert.equal(app.walletInventoryLease(),undefined);
    const signal=new AbortController().signal;
    let calls=0;
    for (const project of [a,b]) {
      app.selectProject(project);
      const lease=app.walletInventoryLease()!;
      const page=await lease.read("",signal,async(path,init)=>{
        calls++;
        assert.equal(path,api(project));
        assert.equal(init?.method,"GET");
        assert.equal(init?.body,undefined);
        assert.equal(init?.credentials,"same-origin");
        assert.equal(init?.cache,"no-store");
        const h=new Headers(init?.headers);
        assert.equal(h.get("X-Huetix-CSRF"),csrf);
        assert.equal(h.get("Authorization"),null);
        return res(fresh(project),api(project));
      });
      assert.deepEqual(page,{items:fresh(project).data.items});
      assert.ok(Object.isFrozen(page)&&Object.isFrozen(page.items[0]));
    }
    assert.equal(calls,2);
    assert.equal(probes(),1);
    app.selectProject(a);
    const lease=app.walletInventoryLease()!;
    const rows=Array.from({length:50},(_,i)=>({...fresh(a).data.items[0],address:"0x"+(i+1).toString(16).padStart(40,"0")}));
    const next=rows[49].address;
    const full=await lease.read("",signal,async()=>res({code:200,data:{project_id:a,items:rows,next_cursor:next}},api(a)));
    assert.equal(full.nextCursor,next);
    assert.deepEqual(await lease.read(next,signal,async p=>{
      assert.equal(p,api(a,next));
      return res({code:200,data:{project_id:a,items:[]}},api(a,next));
    }),{items:[]});
    for(const malformed of [
      fresh(b), {code:200,data:{...fresh(a).data,next_cursor:addr("1")}},
      {code:200,data:{...fresh(a).data,items:[{...fresh(a).data.items[0],balance:"10"}]}},
      {code:200,data:{...fresh(a).data,items:[{...fresh(a).data.items[0],network:"eth"}]}},
      {code:200,data:{...fresh(a).data,items:[fresh(a).data.items[0],fresh(a).data.items[0]]}},
    ]) await assert.rejects(lease.read("",signal,async()=>res(malformed,api(a))));
    await assert.rejects(lease.read(addr("A"),signal,async()=>{throw new Error("must not fetch");}));
  } finally { app.pause(true); }
});

test("pending wallets from A cannot appear after switching to B or logging out",async()=>{
  const {app,probes}=await fixture();
  const start=(p:string)=>{
    app.selectProject(p);
    const lease=app.walletInventoryLease()!;
    let finish!:()=>void;
    const job=lease.read("",new AbortController().signal,async()=>await new Promise<Response>(resolve=>{
      finish=()=>resolve(res(fresh(p),api(p)));
    }));
    return {lease,job,finish};
  };
  try {
    const old=start(a); app.selectProject(b); old.finish();
    await assert.rejects(old.job);
    assert.equal(old.lease.current(),false);
    const close=start(b); await app.logout(); close.finish();
    await assert.rejects(close.job);
    assert.equal(probes(),1);
    assert.equal(app.walletInventoryLease(),undefined);
  } finally { app.pause(true); }
});
