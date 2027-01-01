import assert from 'node:assert/strict';
import test from 'node:test';
import {invoiceDraftScope,keepInvoiceDraft,readInvoiceDraft,retireInvoiceDraft,saveInvoiceDraft} from '../src/demo-invoice-draft.ts';

const key='huetix.demo.request';
const draft={method:'usdt.bep20',amount_usd:'5.00',idempotency_key:'00000000-0000-4000-8000-000000000001'};

function memoryStore(){
 const entries=new Map<string,string>();
 return {getItem:(name:string)=>entries.get(name)??null,setItem:(name:string,value:string)=>{entries.set(name,value)},removeItem:(name:string)=>{entries.delete(name)}};
}

test('only current active guest scope can restore the exact immutable draft',async()=>{
 const store=memoryStore(), first='fixture-csrf-A', second='fixture-csrf-B';
 const original={scope:await invoiceDraftScope(first),request:draft};
 saveInvoiceDraft(original,store);
 assert.match(original.scope,/^[a-f0-9]{64}$/);
 assert.equal(store.getItem(key)?.includes(first),false);
 const sameScope=await invoiceDraftScope(first);
 keepInvoiceDraft(sameScope,store);
 assert.deepEqual(readInvoiceDraft(sameScope,store),original);
 const newScope=await invoiceDraftScope(second);
 assert.notEqual(newScope,sameScope);
 assert.equal(readInvoiceDraft(newScope,store),undefined);
 keepInvoiceDraft(newScope,store);
 assert.equal(store.getItem(key),null);
 store.setItem(key,JSON.stringify(draft));
 keepInvoiceDraft(newScope,store);
 assert.equal(store.getItem(key),null);
});

test('retiring a delayed attempt preserves another scope or a newer UUID',()=>{
 const store=memoryStore();
 const stale={scope:'scope-A',request:draft};
 const current={scope:'scope-B',request:draft};
 saveInvoiceDraft(current,store);
 retireInvoiceDraft(stale,store);
 assert.deepEqual(readInvoiceDraft(current.scope,store),current);
 const renewed={...current,request:{...draft,idempotency_key:'different'}};
 saveInvoiceDraft(renewed,store);
 retireInvoiceDraft(current,store);
 assert.deepEqual(readInvoiceDraft(current.scope,store),renewed);
 retireInvoiceDraft(renewed,store);
 assert.equal(store.getItem(key),null);
});

test('retries preserve the issued recipient reference and reject malformed bindings',()=>{
 const store=memoryStore(),scope='scope-A';
 const pinned={scope,request:{...draft,recipient_ref:'prj_'+'c'.repeat(32)}};
 saveInvoiceDraft(pinned,store);
 assert.deepEqual(readInvoiceDraft(scope,store),pinned);
 saveInvoiceDraft({...pinned,request:{...pinned.request,recipient_ref:'wrong'}},store);
 assert.equal(readInvoiceDraft(scope,store),undefined);
});
