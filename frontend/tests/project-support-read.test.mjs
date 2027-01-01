// Contract-only: actual entry logic over a synthetic already-authenticated
// owner source. Mounted browser, PostgreSQL, and live support remain separate.
import assert from "node:assert/strict";
import test from "node:test";
import { currentProjectSupportVisit, enterProjectSupport, leaveProjectSupport, readProjectSupport, readProjectSupportVisit } from "../src/project-support-read.ts";
import { SupportError } from "../src/owner-cookie/checkout-support-inbox.ts";
const A="prj_"+"a".repeat(32),B="prj_"+"b".repeat(32);
const signal=()=>new AbortController().signal;
const user=(selected=A,state="active")=>Object.freeze({
  kind:"authenticated",
  directory:{kind:"ready",selected,items:[{id:A,name:"Same name",state},{id:B,name:"Same name",state:"active"}]},
});

function fixture(){
  let snapshot=user(), readerLive=true, mode="enabled", page={items:Object.freeze([])}, beforeList=()=>{}, failure;
  const calls=[];
  const reader={projectID:A,current:()=>readerLive,async list(){
    calls.push("list"); await beforeList(); if(failure)throw failure; return page;
  }};
  const owner={getSnapshot:()=>snapshot,async supportConversations(project){
    calls.push(project); return mode==="enabled"?{kind:"enabled",conversations:reader}:{kind:mode};
  }};
  const read=async(section="inbox",at=snapshot)=>readProjectSupport(owner,at,section,signal());
  return {owner,reader,calls,read,set(next){snapshot=next},mode(next){mode=next},
    page(next){page=next},revoke(){readerLive=false},beforeList(f){beforeList=f},failure(f){failure=f}};
}

test("only the selected owner reaches read; OFF/denied/unavailable never query a conversation",async()=>{
  const f=fixture();
  assert.equal((await f.read("inbox",user(B))).kind,"stale");
  f.set(user(A,"archived"));
  assert.equal((await f.read()).kind,"stale");
  f.set(user(null));
  assert.equal((await f.read()).kind,"stale");
  assert.deepEqual(f.calls,[]);
  f.set(user());
  for(const mode of ["installation_off","project_off","refused","unavailable"]){
    f.mode(mode); assert.deepEqual(await f.read(),{kind:mode});
  }
  assert.deepEqual(f.calls,[A,A,A,A]);
});

test("N35 reads policy only and N06 can show empty only for successful empty page",async()=>{
  const f=fixture();
  const status=await f.read("support");
  assert.equal(status.kind,"enabled");
  assert.deepEqual(f.calls,[A]);
  const empty=await f.read();
  assert.equal(empty.kind,"empty");
  assert.equal(empty.current(),true);
  assert.deepEqual(f.calls,[A,A,"list"]);
  const nonempty={items:[Object.freeze({trade_id:"order0000000000001",ticket_id:"a".repeat(21)+"Q"})]};
  f.page(nonempty);
  const later=await f.read();
  assert.equal(later.kind,"populated");
  assert.equal(later.page,nonempty);
  assert.equal(later.reader,f.reader);
  f.failure(new SupportError("refused"));
  assert.deepEqual(await f.read(),{kind:"refused"});
  f.failure(new Error("temporary"));
  assert.deepEqual(await f.read(),{kind:"unavailable"});
  f.failure(undefined);
  f.page({items:[]});
  assert.equal((await f.read()).kind,"empty");
  f.revoke();
  assert.equal(empty.current(),false);
  assert.equal(later.current(),false);
  assert.equal(status.current(),false);
});

test("a late page after A→B→A or owner revocation does not produce an empty state",async()=>{
  const f=fixture();
  f.beforeList(async()=>{f.set(user(B));f.set(user(A))});
  assert.equal((await f.read()).kind,"stale");
  f.beforeList(async()=>f.revoke());
  assert.equal((await f.read()).kind,"stale");
  assert.deepEqual(f.calls,[A,"list",A,"list"]);
});

test("an explicitly opened project visit never refreshes for another project or revives on return",async()=>{
  const f=fixture(), ctl=new AbortController();
  assert.equal(enterProjectSupport(f.owner,B,"inbox"),undefined);
  const visit=enterProjectSupport(f.owner,A,"inbox");
  assert.equal(currentProjectSupportVisit(f.owner,visit)?.id,A);
  assert.equal((await readProjectSupportVisit(f.owner,{...visit},signal())).kind,"stale");
  let letList;
  const wait=new Promise(resolve=>{letList=resolve});
  f.beforeList(()=>wait);
  const pending=readProjectSupportVisit(f.owner,visit,ctl.signal);
  await new Promise(resolve=>setImmediate(resolve));
  assert.deepEqual(f.calls,[A,"list"]);
  f.set(user(B));
  assert.equal((await readProjectSupportVisit(f.owner,visit,signal())).kind,"stale");
  f.set(user(A));
  ctl.abort();
  letList();
  assert.equal((await pending).kind,"stale");
  assert.equal((await readProjectSupportVisit(f.owner,visit,signal())).kind,"stale");
  assert.deepEqual(f.calls,[A,"list"]);
  const fresh=enterProjectSupport(f.owner,A,"support");
  assert.equal((await readProjectSupportVisit(f.owner,fresh,signal())).kind,"enabled");
  leaveProjectSupport(f.owner,visit);
  assert.equal(currentProjectSupportVisit(f.owner,fresh)?.id,A);
  leaveProjectSupport(f.owner,fresh);
  assert.equal((await readProjectSupportVisit(f.owner,fresh,signal())).kind,"stale");
  assert.deepEqual(f.calls,[A,"list",A]);
});
