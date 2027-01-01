// Exercises the ordinary owner entry and the selected stock client over a
// synthetic fetch. It does not assert a mounted gateway, browser, or database.
import assert from "node:assert/strict";
import test from "node:test";
import { createOwner } from "../src/owner.ts";

const origin = "https://owner.example.org", checkout = "https://pay.example.org";
const project = "prj_" + "a".repeat(32), other = "prj_" + "b".repeat(32);
const csrf = "0".repeat(64), trade = "order0000000000001";
const signal = () => new AbortController().signal;
const root = "/api/admin/projects/" + project + "/checkout-support/";
const ticketHeader = "X-Huetix-Checkout-Support-Ticket";
const ticket = letter => ({trade_id:trade,ticket_id:letter.repeat(21)+"Q",
  opened_at:"2026-12-13T00:00:00Z",expires_at:"2026-12-20T00:00:00Z"});
const one = ticket("b"), two = ticket("a");
const messages = [1,2,3,4].map(seq => ({
  seq, author: seq % 2 ? "buyer" : "support", text:"Synthetic " + seq, at:"2026-12-14T00:00:00.000003Z",
}));
const stamp = (seq, read_at = "2026-12-14T00:00:00.000004Z") => ({seq,read_at});

async function session(t) {
  const state = {now:Date.UTC(2026,11,15), mode:"enabled", receipts:[stamp(1),stamp(4)], code:200,
    raw:undefined, hold:undefined, csrf, calls:[]};
  const fetcher = async (path, init) => {
    const response = (value,status=200,raw) => Object.defineProperties(
      new Response(raw ?? (JSON.stringify(value)+"\n"),{
        status, headers:{"Content-Type":"application/json","Cache-Control":"no-store"},
      }), {type:{value:"basic"},url:{value:origin+path}});
    const ok = data => response({code:200,data});
    if (path==="/runtime") return response({runtime_mode:"gateway",build_sha:"0".repeat(40),source:{},payment_ready:false});
    if (path==="/api/auth/info" && !state.loggedIn) return response({code:403,error:{code:"auth.session_expired"}},403);
    if (path==="/api/auth/login") state.loggedIn=true;
    if (path==="/api/auth/info" || path==="/api/auth/login") return ok({
      state:"authenticated", csrf_token:state.csrf, expires_at:"2030-12-12T08:00:00Z",
      payment_capability:{kind:"ordinary-pg-owner-payment-v1",owner_origin:origin,checkout_origin:checkout},
    });
    if (path==="/api/admin/projects") return ok({
      items:[project,other].map(project_id=>({project_id,name:"Twin",state:"active"})),
    });
    state.calls.push({path,init});
    if (path===root+"status") return response({checkout_web:state.mode, telegram_relay:"not_connected"});
    if (path===root+"inbox") return response({items:[one,two]});
    if (path===root+trade+"/transcript") return response({messages});
    if (path===root+trade+"/read") {
      if (state.hold) await state.hold();
      return response({receipts:state.receipts},state.code,state.raw);
    }
    throw Error("unexpected request");
  };
  const owner = createOwner({ownerOrigin:origin,fetcher,clock:()=>state.now,
    readSurface:()=>({href:origin+"/login#/orders",marker:"ordinary-owner-https-cookie-v1"})});
  t.after(()=>owner.dispose());
  await owner.restore();
  assert.equal(owner.getSnapshot().kind,"anonymous");
  await owner.login("owner","synthetic");
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(owner.getSnapshot().kind,"authenticated");
  owner.selectProject(project);
  return {owner,state};
}

async function open(owner) {
  const pane = await owner.supportConversations(project, signal());
  assert.equal(pane.kind,"enabled");
  const reader = pane.conversations, page = await reader.list(signal());
  const thread = reader.select(page.items[0]);
  const rows = await thread.transcript(signal());
  return {reader,page,thread,rows};
}

test("v2 owner reads sparse outgoing evidence only, without marking messages or probing on load", async t=>{
  const {owner,state} = await session(t);
  await assert.rejects(owner.supportConversations(other,signal()));
  assert.equal(state.calls.length,0);
  for (const mode of ["installation_off","project_off"]) {
    state.mode=mode;
    assert.deepEqual(await owner.supportConversations(project,signal()),{kind:mode});
  }
  state.mode="enabled";
  const {reader,page,thread,rows}=await open(owner);
  assert.deepEqual(state.calls.map(x=>x.path),[root+"status",root+"status",root+"status",root+"inbox",root+trade+"/transcript"]);
  assert.equal(reader.select({...page.items[0]}),undefined);
  await assert.rejects(thread.receipts([...rows],signal()));
  const view=await thread.receipts(rows,signal());
  assert.deepEqual(rows.map(view.delivery),[undefined,"sent",undefined,"read"]);
  assert.equal(view.delivery({...rows[3]}),undefined);
  assert.equal(state.calls.length,6);
  for (const {path,init} of state.calls) {
    assert.equal(init.method,path.endsWith("/inbox")||path.endsWith("/transcript") ? "POST":"GET");
    assert.equal(init.body,undefined);
    assert.equal(init.redirect,"error");
    assert.equal(init.credentials,"same-origin");
    assert.equal(init.mode,"same-origin");
    assert.equal(init.cache,"no-store");
    assert.equal(init.headers["X-Huetix-CSRF"],csrf);
  }
  assert.deepEqual(state.calls.at(-1).init.headers,{
    "Accept":"application/json","X-Huetix-CSRF":csrf,[ticketHeader]:one.ticket_id,
  });
  const next=reader.select(page.items[1]);
  assert.equal(view.delivery(rows[3]),undefined);
  const otherRows=await next.transcript(signal());
  await assert.rejects(next.receipts(rows,signal()));
  state.receipts=[];
  const blank=await next.receipts(otherRows,signal());
  assert.equal(blank.delivery(otherRows[3]),"sent");
  assert.equal(blank.delivery(rows[3]),undefined);
  assert.equal(state.calls.at(-1).init.headers[ticketHeader],two.ticket_id);
  owner.selectProject(other);
  owner.selectProject(project);
  assert.equal(blank.current(),false);
  await assert.rejects(next.receipts(otherRows,signal()));
});

test("malformed, unavailable, newer or regressed receipts are never an empty result",async t=>{
  const {owner,state}=await session(t);
  const {thread,rows}=await open(owner);
  const first=await thread.receipts(rows,signal());
  for (const sequence of [[],[stamp(4)],[stamp(4),stamp(1)],[stamp(1),stamp(4),stamp(4)],
      [stamp(1),stamp(4),stamp(5)],[stamp(1),stamp(4,"2026-12-14T00:00:00.000002Z")],
      [stamp(1),stamp(4,one.expires_at)],[stamp(1),stamp(4,"2026-12-14T00:00:00.000005Z")]]) {
    state.receipts=sequence;
    await assert.rejects(thread.receipts(rows,signal()));
    assert.equal(first.current(),false);
  }
  state.receipts=[stamp(1),stamp(4)];
  for (const raw of ['{"receipts":[],"receipts":[]}\n','{"receipts":[],"closed":false}\n'," ".repeat(4097)]) {
    state.raw=raw;
    await assert.rejects(thread.receipts(rows,signal()));
  }
  state.raw=undefined;
  for (const code of [404,429,503]) {
    state.code=code;
    await assert.rejects(thread.receipts(rows,signal()));
  }
  state.code=200;
  const current=await thread.receipts(rows,signal());
  assert.equal(current.delivery(rows[3]),"read");
  await thread.transcript(signal());
  assert.equal(current.current(),false);
  await assert.rejects(thread.receipts(rows,signal()));
});

test("late results cannot cross two tickets on one invoice, owner session or expiry",async t=>{
  const {owner,state}=await session(t);
  const {reader,page,thread,rows}=await open(owner);
  state.hold=async()=>reader.select(page.items[1]);
  await assert.rejects(thread.receipts(rows,signal()));
  const next=await open(owner);
  state.hold=async()=>{state.csrf="1".repeat(64)};
  await assert.rejects(next.thread.receipts(next.rows,signal()));
  state.hold=undefined;
  state.csrf=csrf;
  const clean=await open(owner);
  const view=await clean.thread.receipts(clean.rows,signal());
  state.now=Date.parse(one.expires_at);
  assert.equal(view.delivery(clean.rows[3]),undefined);
  state.now--;
  assert.equal(view.current(),false);
});
