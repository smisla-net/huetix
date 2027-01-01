import assert from 'node:assert/strict';
import test from 'node:test';
import {checkedInvoice,enterGuest,GuestError,type GuestInvoice} from '../src/demo-transport.ts';
import {demoCatalog,guestOrder,orderIndex} from '../src/demo-catalog.ts';
import {guestWorkspace} from '../src/demo-workspace.ts';

const origin='https://pay.example.org';
const id='ExampleInvoice0001';
const invoice:GuestInvoice={
 id,method:'ethereum.eth',recipient:'Store',recipient_ref:'prj_'+'a'.repeat(32),amount_usd:'7.50',amount:'0.0025',
 address:'0x'+'1'.repeat(40),created_at:'2026-05-17T03:45:00Z',expires_at:'2026-05-17T04:05:00Z',
 checkout_url:origin+'/pay/checkout/'+id,status:'pending',
};
const paid:GuestInvoice={...invoice,status:'paid',tx_hash:'0x'+'5'.repeat(64),included_at:'2026-05-17T03:49:47Z'};
const wallet=(...invoices:GuestInvoice[])=>({
 recipient:invoice.recipient,recipient_ref:invoice.recipient_ref,checkout_origin:origin,methods:[{method:'ethereum.eth',min_usd:'1.00',max_usd:'10.00'}],invoices,
});
const signal=()=>new AbortController().signal;
const json=(data:unknown,status=200)=>new Response(JSON.stringify(data),{status});
const session={active:true,csrf:'3'.repeat(64)};
const showcase={projects:[{id:'atlas',name:'Atlas',domain:'atlas.example'}],orders:[{
 id:'EX-001',trade:'HX0123456789ABCDEF',project:'atlas',created_at:'2026-05-16T00:02:00Z',
 expires_at:'2026-05-16T00:22:00Z',method:'bitcoin.btc',crypto_amount:'0.01',amount_usd:'10.00',
 currency:'USD',amount:'10.00',status:'paid',webhook:'delivered',
}]};

test('guest references are canonical, positive and specific to a network and status',()=>{
 assert.equal(checkedInvoice(paid,origin),paid);
 for(const change of [
  {id:'wrong'},{checkout_url:invoice.checkout_url+'?via=other'},{checkout_url:'https://other.example.org/pay/checkout/'+id},
  {recipient_ref:'private'},{recipient_ref:'prj_'+'0'.repeat(31)+'1'},{recipient:''},{method:'unknown'},{method:'ton.gram'},{method:'bitcoin.btc'},{method:'litecoin.ltc',last_eligible_height:-2},
  {tx_hash:paid.tx_hash},{included_at:paid.included_at},{amount:'0'},{amount_usd:'1.239'},
  {...paid,tx_hash:'invalid'},{...paid,included_at:'2025-05-17T03:47:00Z'},
 ])assert.throws(()=>checkedInvoice({...invoice,...change} as GuestInvoice,origin));
 for(const row of [{...invoice,method:'usdt.ton',memo:'12345'},{...invoice,method:'bitcoin.btc',last_eligible_height:222}])
  assert.equal(checkedInvoice(row as GuestInvoice,origin),row);
});

test('a failed guest refresh drops only the live estimate and the next read restores it',async t=>{
 let failures=0,changes=0;
 t.mock.method(globalThis,'fetch',async(path:string)=>{
  if(path==='/api/demo/session')return json(session);
  if(path==='/api/demo/showcase')return json(showcase);
  assert.equal(path,'/api/demo/invoices');
  if(failures>0){failures--;throw new Error('offline')}
  return json({...wallet(paid),usdt_rate:'0.98'});
 });
 const guest=await enterGuest(signal(),()=>assert.fail('unexpected session loss'),()=>{changes++});
 const estimate=()=>demoCatalog(guest,()=> 'en').timeline().find(row=>row.trade===invoice.id)?.estimate;
 assert.equal(estimate(),'7.65');
 failures=2;
 await assert.rejects(guest.refresh(signal()));
 assert.equal(estimate(),undefined);
 assert.deepEqual(guest.wallet.invoices,[paid]);
 await assert.rejects(guest.refresh(signal()));
 assert.equal(changes,1);
 await guest.refresh(signal());
 assert.equal(estimate(),'7.65');
 assert.equal(changes,2);
});

test('uncertain guest issue reuses only the saved request, and reads cannot undo the commit',async t=>{
 const oldWindow=Object.getOwnPropertyDescriptor(globalThis,'window');
 Object.defineProperty(globalThis,'window',{value:new EventTarget(),configurable:true});
 t.after(()=>{if(oldWindow)Object.defineProperty(globalThis,'window',oldWindow);else Reflect.deleteProperty(globalThis,'window')});
 const requests:string[]=[];
 let stale:((next:Response)=>void)|undefined,reads=0,changes=0,expired=false;
 t.mock.method(globalThis,'fetch',async(path:string,init:RequestInit)=>{
  assert.equal(init.credentials,'same-origin');assert.equal(init.redirect,'error');
  if(path==='/api/demo/session')return json(session);
  assert.equal((init.headers as Headers).get('X-Demo-CSRF'),session.csrf);
  if(path==='/api/demo/showcase')return json(showcase);
  assert.equal(path,'/api/demo/invoices');
  if(init.method==='POST'){
   requests.push(String(init.body));
   if(requests.length===1)throw new Error('response lost');
   return json(invoice);
  }
  switch(++reads){
   case 1:return json({...wallet(),usdt_rate:'0.98'});
   case 2:return new Promise<Response>(resolve=>{stale=resolve});
   case 3:return json(wallet(paid));
   case 4:return json({...wallet(paid),checkout_origin:'https://other.example.org'});
   default:return json({},401);
  }
 });
 const guest=await enterGuest(signal(),()=>{expired=true},()=>{changes++});
 const first=guest.refresh(signal());
 await assert.rejects(guest.issue(invoice.method,invoice.amount_usd,signal()));
 assert.ok(guest.draft);
 await assert.rejects(guest.issue(invoice.method,'6.00',signal()));
 assert.deepEqual(await guest.issue(invoice.method,invoice.amount_usd,signal()),invoice);
 assert.equal(guest.draft,undefined);
 assert.equal(requests.length,2);
 assert.equal(requests[1],requests[0]);
 assert.deepEqual(Object.keys(JSON.parse(requests[0])).sort(),['amount_usd','idempotency_key','method','recipient_ref']);
 assert.ok(stale);
 stale(json(wallet()));
 await assert.rejects(first);
 assert.deepEqual(guest.wallet.invoices,[invoice]);
 const issued=demoCatalog(guest,()=> 'en').timeline().find(row=>row.trade===invoice.id);
 assert.equal(issued?.estimate,'7.65');
 assert.equal(issued?.amount,invoice.amount);
 await guest.refresh(signal());
 assert.equal(changes,2);
 assert.deepEqual(guest.wallet.invoices,[paid]);
 await assert.rejects(guest.refresh(signal()));
 assert.deepEqual(guest.wallet.invoices,[paid]);
 const catalog=demoCatalog(guest,()=> 'en');
 const newer=Array.from({length:9},(_,i)=>({...showcase.orders[0],trade:'HX'+String(i).padStart(16,'0'),
  created_at:'2026-05-17T03:46:00Z',included_at:'2026-05-17T03:47:00Z'}));
 const activity=demoCatalog({...guest,showcase:{...guest.showcase,orders:newer as typeof guest.showcase.orders},
  wallet:{...wallet(paid),recipient:'Store renamed'}},()=> 'en').activity();
 assert.equal(activity.recent.length,8);
 assert(!activity.recent.some(row=>row.trade===paid.id));
 assert.equal(activity.last_paid?.trade,paid.id);
 assert.equal(activity.last_paid?.at,paid.included_at);
 assert.equal(activity.last_paid?.name,'Store renamed');
 assert(!('invoice' in activity.last_paid!));
 assert.equal(demoCatalog({...guest,wallet:wallet(invoice)},()=> 'en').activity().last_paid,null);
 assert.equal(JSON.parse(requests[0]).recipient_ref,invoice.recipient_ref);
 assert.equal(orderIndex(catalog.rows(),{delivery:'not_started'}).orders[0].trade,paid.id);
 const renamed={...paid,id:'987654321098765432',recipient:'Old store',recipient_ref:'prj_'+'b'.repeat(32)};
 const other={...paid,id:'987654321098765433',recipient_ref:'prj_'+'c'.repeat(32)};
 const grouped=demoCatalog({...guest,wallet:wallet(paid,renamed,other)},()=> 'en');
 assert.equal(grouped.liveProjects.size,3);
 assert.equal(grouped.project.id,paid.recipient_ref);
 for(const saved of [paid,renamed,other]){
  const [row]=orderIndex(grouped.rows(),{project:saved.recipient_ref}).orders;
  assert.equal(row.trade,saved.id);
  assert.equal(grouped.projects.find(p=>p.id===row.project)?.name,saved.recipient);
  assert.equal(grouped.detail(row).projectID,saved.recipient_ref);
 }
 const list=catalog.rows(),[booked,example]=list;
 assert.equal(booked.trade,invoice.id);
 assert.equal(booked.merchant_hook,false);
 assert.notEqual(booked.delivery,'acknowledged');
 assert.equal(booked.included,paid.included_at);
 assert.equal(guestOrder(catalog.detail(booked))?.method,invoice.method);
 assert.equal(catalog.detail(booked).txHash,paid.tx_hash);
 assert.equal(catalog.detail(example).checkoutURL,null);
 assert.equal(example.included,undefined);
 assert.equal(orderIndex(list,{delivery:'acknowledged'}).total,1);
 assert.equal(orderIndex(list,{query:paid.tx_hash}).orders[0].trade,invoice.id);
 assert.equal(orderIndex(list,{methods:['bitcoin.btc']}).orders[0].trade,example.trade);
 await assert.rejects(guest.refresh(signal()));
 assert.equal(expired,true);
});


test('only the guest invoice POST recognizes method readiness and retry restores the exact draft',async t=>{
 const oldWindow=Object.getOwnPropertyDescriptor(globalThis,'window');
 const oldStorage=Object.getOwnPropertyDescriptor(globalThis,'sessionStorage');
 const values=new Map<string,string>();
 Object.defineProperty(globalThis,'window',{value:new EventTarget(),configurable:true});
 Object.defineProperty(globalThis,'sessionStorage',{configurable:true,value:{
  getItem:(key:string)=>values.get(key)??null,
  setItem:(key:string,value:string)=>values.set(key,value),
  removeItem:(key:string)=>values.delete(key),
 }});
 t.after(()=>{
  if(oldWindow)Object.defineProperty(globalThis,'window',oldWindow);else Reflect.deleteProperty(globalThis,'window');
  if(oldStorage)Object.defineProperty(globalThis,'sessionStorage',oldStorage);else Reflect.deleteProperty(globalThis,'sessionStorage');
 });
 const code='payment_not_ready';
 const jsonError=(data:unknown,status=503)=>new Response(JSON.stringify(data),{
  status,headers:{'Content-Type':'application/json; charset=utf-8'},
 });
 const replies=[
  jsonError({error:code}),
  jsonError({error:'temporarily_unavailable'}),
  jsonError({error:code,message:'provider detail'}),
  jsonError({error:{code}}),
  jsonError(null),
  new Response('{"error":',{status:503,headers:{'Content-Type':'application/json'}}),
  json({error:code},503),
  jsonError({error:code},502),
 ];
 const requests:string[]=[];
 t.mock.method(globalThis,'fetch',async(path:string,init:RequestInit)=>{
  assert.equal(init.mode,'same-origin');
  assert.equal(init.redirect,'error');
  switch(path){
   case '/api/demo/session':return json(session);
   case '/api/demo/showcase':return json(showcase);
   case '/api/demo/invoice-price':return jsonError({error:code});
   case '/api/demo/invoices':
    if(init.method==='GET')return json(wallet());
    requests.push(String(init.body));
    return replies.shift()??json(invoice,201);
   default:throw new Error('Unexpected guest request');
  }
 });
 const connect=()=>enterGuest(signal(),()=>{},()=>{});
 const issue=(guest:Awaited<ReturnType<typeof connect>>)=>guest.issue(invoice.method,invoice.amount_usd,signal());
 const first=await connect();
 await assert.rejects(first.price(invoice.method,'EUR','6.00',signal()),(error:unknown)=>
  error instanceof GuestError&&error.status===503&&error.code===undefined);
 await assert.rejects(issue(first),{status:503,code});
 assert.ok(first.draft);
 const restored=await connect();
 assert.deepEqual(restored.draft,first.draft);
 assert.equal(requests.length,1);
 for(const status of [503,503,503,503,503,503,502]){
  await assert.rejects(issue(restored),(error:unknown)=>
   error instanceof GuestError&&error.status===status&&error.code===undefined);
  assert.deepEqual(restored.draft,first.draft);
 }
 assert.deepEqual(await issue(restored),invoice);
 assert.equal(requests.length,9);
 assert.ok(requests.every(request=>request===requests[0]));
 assert.equal(restored.draft,undefined);
 assert.equal(values.size,0);
});


test('guest settings expose archive reads and isolate live and historical recipients from fixture capabilities',async t=>{
 const previous={...paid,id:'ExampleInvoice0002',checkout_url:origin+'/pay/checkout/ExampleInvoice0002',
  method:'bsc.bnb',recipient:'Previous store',recipient_ref:'prj_'+'b'.repeat(32)};
 const guestWallet=wallet(paid,previous);
 const requests:string[]=[];
 t.mock.method(globalThis,'fetch',async(path:string)=>{
  requests.push(path);
  switch(path){
   case '/api/demo/session':return json(session);
   case '/api/demo/showcase':return json(showcase);
   case '/api/demo/invoices':return json(guestWallet);
   default:throw new Error('Unexpected guest request');
  }
 });
 const guest=await enterGuest(signal(),()=>{},()=>{});
 const {owner}=guestWorkspace(guest,()=> 'en',()=>true,()=>{});
 const [current,historical,fixture]=demoCatalog(guest,()=> 'en').projects.map(project=>project.id);
 const read=(path:string,body?:Record<string,unknown>)=>owner.workspace(path,signal(),body);

 for(const [project,methods] of [[current,['ethereum.eth']],[historical,[]]] as const){
  const setup=owner.projectSettings(project)!;
  const path='projects/'+project+'/';
  assert.equal(await setup.callback(signal()),null);
  assert.deepEqual(await setup.credentials(signal()),[]);
  assert.equal(await setup.bscSettings?.(signal()),null);
  assert.deepEqual(await read(path+'sdk-check'),{items:[],signing_version:0,checkout_origin:origin});
  assert.deepEqual(await read(path+'links'),{methods,host:new URL(origin).hostname});
  assert.deepEqual((await read(path+'rates') as {market:unknown}).market,{});
  assert.deepEqual((await read(path+'balances') as {wallets:unknown}).wallets,[]);
  assert.deepEqual(await read(path+'wallets'),[]);
  await assert.rejects(read(path+'recipient-history',{network:'ethereum',offset:0}));
  assert.equal((await read(path+'about') as {checkout_origin:string}).checkout_origin,origin);
 }
 const index=await read('project-index',{projects:[current,historical,fixture],from:'2026-05-16',to:'2026-05-18'}) as {
  projects:{methods:string[];paid:number}[];
 };
 assert.deepEqual(index.projects.map(item=>item.methods),[['ethereum.eth'],[],['bitcoin.btc']]);
 assert.equal(index.projects[1].paid,1); // A historical payment remains visible without advertising issuance.

 const illustrated=owner.projectSettings(fixture)!;
 assert.ok(await illustrated.callback(signal()));
 assert.ok((await illustrated.credentials(signal()))?.length);
 assert.deepEqual(await read('projects/'+fixture+'/recipient-history',{network:'bsc',offset:0}),{network:'bsc',items:[],total:0});
 assert.ok(Object.keys((await read('projects/'+fixture+'/rates') as {market:object}).market).length);
 assert.deepEqual(await read('archive-preview',{action:'batches',before:''}),{batches:[],next:''});
 assert.deepEqual(await read('archive-preview',{action:'history',before:''}),{history:[],next:''});
 assert.equal((await read('maintenance') as {status:string}).status,'empty');
 for(const [path,body] of [
  ['archive-preview',{action:'inspect',projection:'{}'}],['archive-preview',{action:'commit',before:''}],
  ['archive-preview',{action:'history',before:'invalid'}],['maintenance',{action:'backup'}],
  ['backup',{action:'restore'}],['sessions',{end:['another']}],
 ] as const)await assert.rejects(read(path,body));
 assert.deepEqual(requests,['/api/demo/session','/api/demo/showcase','/api/demo/invoices']);
});

test('illustrated receipts reuse exact paid history and never include pinned, live or unconfirmed invoices',async t=>{
 const order={...showcase.orders[0],included_at:'2026-05-16T00:03:00Z'};
 const small={...order,method:'usdt.bep20',crypto_amount:'0.000000000000000002'};
 const catalog={...showcase,orders:[order,{...small,trade:'HX0000000000000001'},
  {...small,trade:'HX0000000000000002',crypto_amount:'9007199.999999999999999999'},
  {...small,trade:'HX0000000000000003',status:'pending'},
  {...small,trade:'HX0000000000000004',included_at:undefined}],
  pinned_orders:[{...order,trade:'HX0000000000000005'}]};
 const requests:string[]=[];
 t.mock.method(globalThis,'fetch',async(path:string)=>{
  requests.push(path);
  switch(path){
   case '/api/demo/session':return json(session);
   case '/api/demo/showcase':return json(catalog);
   case '/api/demo/invoices':return json(wallet(paid));
   default:throw new Error('Unexpected guest request');
  }
 });
 const guest=await enterGuest(signal(),()=>{},()=>{});
 const {owner}=guestWorkspace(guest,()=> 'en',()=>true,()=>{});
 const [live,fixture]=demoCatalog(guest,()=> 'en').projects.map(project=>project.id);
 const path='projects/'+fixture+'/wallets';
 assert.deepEqual(await owner.workspace('projects/'+live+'/wallets',signal()),[]);
 assert.deepEqual(await owner.workspace(path,signal()),[
  {method:'bitcoin.btc',atomic:'1000000',count:1,address:''},
  {method:'usdt.bep20',atomic:'9007200000000000000000001',count:2,address:'0x4b26…C09a'},
 ]);
 await assert.rejects(owner.workspace(path,signal(),{read:true}));
 assert.deepEqual(requests,['/api/demo/session','/api/demo/showcase','/api/demo/invoices']);
});

test('guest workspace keeps the session after logout refusal and retires it only after acknowledgement',async t=>{
 let logoutAttempts=0,active=true,leaves=0;
 t.mock.method(globalThis,'fetch',async(path:string,init:RequestInit)=>{
  switch(path){
   case '/api/demo/session':return json(session);
   case '/api/demo/showcase':return json(showcase);
   case '/api/demo/invoices':return json(wallet());
   case '/api/demo/logout':
    assert.equal(init.method,'POST');
    assert.equal((init.headers as Headers).get('X-Demo-CSRF'),session.csrf);
    assert.deepEqual(JSON.parse(String(init.body)),{});
    return json({},++logoutAttempts===1?403:200);
   default:throw new Error('Unexpected guest request');
  }
 });
 const guest=await enterGuest(signal(),()=>{},()=>{});
 const {owner}=guestWorkspace(guest,()=> 'en',()=>active,()=>{active=false;leaves++});
 await assert.rejects(owner.logout(),{status:403});
 assert.equal(leaves,0);
 assert.equal(owner.getSnapshot().kind,'authenticated');
 await owner.logout();
 assert.equal(leaves,1);
 await assert.rejects(owner.logout());
 assert.equal(logoutAttempts,2);
});

test('guest sign-out resolves a lost acknowledgement without entering or deleting a replacement session',async t=>{
 let current:unknown=session,reads=0,writes=0;
 t.mock.method(globalThis,'fetch',async(path:string,init:RequestInit)=>{
  switch(path){
   case '/api/demo/session':
    assert.equal(init.method,'GET');
    reads++;
    return json(current);
   case '/api/demo/showcase':return json(showcase);
   case '/api/demo/invoices':return json(wallet());
   case '/api/demo/logout':
    assert.equal((init.headers as Headers).get('X-Demo-CSRF'),session.csrf);
    writes++;
    if(writes===1)throw new TypeError('response lost');
    return json({},403);
   default:throw new Error('Unexpected guest request');
  }
 });
 for(const [active,confirmed] of [[false,true],[true,true],[true,false]] as const){
  current=session;
  let leaves=0;
  const guest=await enterGuest(signal(),()=>{},()=>{});
  const {owner}=guestWorkspace(guest,()=> 'en',()=>!leaves,()=>{leaves++});
  current={active,csrf:confirmed?'e'.repeat(64):''};
  if(confirmed)await owner.logout();
  else await assert.rejects(owner.logout());
  assert.equal(leaves,confirmed?1:0);
 }
 assert.equal(reads,6);
 assert.equal(writes,3);
});
