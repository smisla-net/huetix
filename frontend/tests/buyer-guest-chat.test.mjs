// Exact stock wire contract at an injected HTTP boundary. No checkout/payment writes.
import assert from 'node:assert/strict';
import test from 'node:test';
import {exactGuestChatSurface,guestChatIntent,guestChatMayRefresh,guestChatPage,guestChatReadGate,guestChatRefused,guestChatTransport} from '../src/checkout/guest-chat-wire.ts';

const origin='https://pay.example.org',trade='order0000000000001', other='order0000000000002';
const fake=(id=trade)=>({...new URL(origin+'/pay/checkout/'+id),href:origin+'/pay/checkout/'+id,origin,protocol:'https:',pathname:'/pay/checkout/'+id});
const abort=()=>new AbortController().signal;
const cryptoSource={getRandomValues:a=>(a.fill(3),a)};
const at='2026-12-16T05:00:00.123Z';
const row=(seq,text='actual text')=>({seq,author:'buyer',text,at});
const make=(path,status,value,extra={})=>{
 const headers={'Cache-Control':'no-store',...(value===undefined?{}:{'Content-Type':'application/json'}),...extra};
 const r=new Response(value===undefined?null:JSON.stringify(value)+'\n',{status,headers});
 return Object.defineProperties(r,{type:{value:'basic'},url:{value:origin+path}});
};
test('Guest support exact outer checkout and plain bounded text/page decoding',()=>{
 assert.equal(exactGuestChatSurface(fake(),trade),true);
 assert.equal(exactGuestChatSurface({...fake(),href:fake().href+'?extra=1'},trade),false);
 assert.equal(exactGuestChatSurface(fake(other),trade),false);
 assert.equal(guestChatIntent('  Welcome 🐱  ',cryptoSource).text,'Welcome 🐱');
 for(const text of ['\t', 'abc\tdef','abc\u202edef','a'.repeat(2001),'草'.repeat(667)])assert.equal(guestChatIntent(text,cryptoSource),undefined);
 assert.equal(guestChatPage({messages:[row(2)]},1)[0].seq,2);
 assert.throws(()=>guestChatPage({messages:[row(2),row(2)]},1));
 assert.throws(()=>guestChatPage({messages:[{...row(2),author:'owner'}]},1));
 assert.throws(()=>guestChatPage({messages:[row(65)]},1));
});
test('V3 once-admitted scoped conversation never resends a new key and closed cannot send',async()=>{
 let scope=fake(),life='open',lost=true;
 const seen=[],prefix=scope.pathname+'/support/';
 const c=guestChatTransport(trade,()=>scope,async(path,req)=>{
  seen.push([path,req.method,req.credentials,req.body]);
  assert.ok(path.startsWith(prefix));
  assert.equal(req.redirect,'error');assert.equal(req.cache,'no-store');
  if(path===prefix+'availability')return make(path,204,undefined,{'X-Huetix-Checkout-Support':'web-v1','X-Huetix-Checkout-Support-Lifecycle':'v3'});
  if(path===prefix+'open'){assert.equal(req.body,undefined);return make(path,201,{opened:true});}
  if(path===prefix+'lifecycle-v1')return make(path,200,{closed:life==='closed'});
  if(path===prefix+'messages'&&req.method==='POST'){
   if(lost){lost=false;throw Error('response lost after one dispatch');}
   return make(path,200,row(1,JSON.parse(req.body).text));
  }
  if(path===prefix+'messages?after=0')return make(path,200,{messages:[row(1)]});
  if(path===prefix+'messages?after=1')return make(path,404,{code:'support_not_found'});
  assert.fail('unexpected request');
 });
 assert.equal(c.prepare('actual text',cryptoSource),undefined);
 assert.equal(await c.available(abort()),'v3');
 assert.deepEqual(seen.map(x=>x.slice(0,3)),[[prefix+'availability','HEAD','omit']]);
 assert.equal(await c.open(abort()),true);
 assert.equal(c.prepare('actual text',cryptoSource),undefined,'not before V3 read');
 assert.equal(await c.lifecycle(abort()),'open');
 const intent=c.prepare('actual text',cryptoSource);
 await assert.rejects(c.submit({...intent},abort()));
 await assert.rejects(c.submit(intent,abort())); // first actual dispatch has no confirmed response
 await assert.rejects(c.submit(intent,abort())); // no fresh lifecycle admit
 assert.equal(await c.lifecycle(abort()),'open');
 assert.equal(await c.submit(intent,abort()),true); // explicit same-key retry
 assert.equal(c.consumeAcknowledged(intent),true);
 const bodies=seen.filter(x=>x[0]===prefix+'messages'&&x[1]==='POST').map(x=>x[3]);
 assert.equal(bodies.length,2);assert.equal(bodies[0],bodies[1]);
 life='closed';assert.equal(await c.lifecycle(abort()),'closed');
 assert.equal(c.prepare('new text',cryptoSource),undefined);
 assert.equal((await c.read(0,abort()))[0].seq,1); // closed still allows reading
 assert.equal(await c.read(1,abort()),guestChatRefused);
 scope=fake(other);await assert.rejects(c.read(1,abort()));
 assert.equal(seen.length,9);
});
test('Unknown availability or wrong-origin/no-store responses never enable support',async()=>{
 const c=guestChatTransport(trade,()=>fake(),async(path,req)=>{
  assert.equal(req.method,'HEAD');
  return make(path,204,undefined,{'X-Huetix-Checkout-Support':'web-v1','X-Huetix-Checkout-Support-Lifecycle':'unknown'});
 });
 assert.equal(await c.available(abort()),undefined);await assert.rejects(c.open(abort()));
 const v2=guestChatTransport(trade,()=>fake(),async(path,req)=>{
  assert.equal(req.method,'HEAD');
  return make(path,204,undefined,{'X-Huetix-Checkout-Support':'web-v1'});
 });
 assert.equal(await v2.available(abort()),'text');await assert.rejects(v2.lifecycle(abort()));
 const bad=guestChatTransport(trade,()=>fake(),async(path)=>make(path,204,undefined,{'Cache-Control':'public','X-Huetix-Checkout-Support':'web-v1'}));
 assert.equal(await bad.available(abort()),undefined);
 const wrong=guestChatTransport(trade,()=>fake(),async()=>make(fake(other).pathname+'/support/availability',204,undefined,{'X-Huetix-Checkout-Support':'web-v1'}));
 await assert.rejects(wrong.available(abort()));
});

test('Exact ACK can finish while hidden, is consumed once, and the next send is usable',async()=>{
 let surface=fake(),visible=true;
 const prefix=surface.pathname+'/support/';
 let sent=0,complete,started;
 const began=new Promise(resolve=>{started=resolve;});
 const c=guestChatTransport(trade,()=>surface,async(path,req)=>{
  if(path.endsWith('/availability'))return make(path,204,undefined,{'X-Huetix-Checkout-Support':'web-v1'});
  if(path.endsWith('/open'))return make(path,201,{opened:true});
  if(path===prefix+'messages'&&req.method==='POST'){
   const text=JSON.parse(req.body).text;sent++;
   if(sent===1){started();await new Promise(resolve=>{complete=resolve;});}
   return make(path,200,row(sent,text));
  }
  assert.fail('unexpected request');
 });
 assert.equal(await c.available(abort()),'text');assert.equal(await c.open(abort()),true);
 const first=c.prepare('first',cryptoSource),result=c.submit(first,abort());
 await began;visible=false;complete();
 assert.equal(await result,true);assert.equal(visible,false);
 assert.equal(await c.submit(first,abort()),true,'same verified identity recovers without sending again');
 assert.equal(sent,1);
 surface=fake(other);assert.equal(c.consumeAcknowledged(first),false);
 surface=fake();assert.equal(c.consumeAcknowledged(first),true);
 assert.equal(c.consumeAcknowledged(first),false);await assert.rejects(c.submit(first,abort()));
 visible=true;
 const second=c.prepare('next',cryptoSource);
 assert.equal(await c.submit(second,abort()),true);assert.equal(c.consumeAcknowledged(second),true);
 assert.equal(sent,2);assert.equal(visible,true);
});

test('Visibility and modal re-open invalidate old transcript authority before a fresh read',()=>{
 const gate=guestChatReadGate();
 const beforeHide=gate.capture();
 assert.equal(gate.current(beforeHide),true);
 gate.revoke(); // hidden or modal closed
 const opened=gate.capture();
 assert.equal(gate.current(beforeHide),false,'late response cannot repaint old private messages');
 assert.equal(gate.current(opened),true,'fresh same-visit request may finish');
 gate.revoke(); // eligibility/auth error
 assert.equal(gate.current(opened),false,'error or denial cannot repaint prior rows');
});

test('Reopened pending view offers explicit read-only refresh after obsolete flight releases',()=>{
 assert.equal(guestChatMayRefresh(false,false,'loading'),false);
 assert.equal(guestChatMayRefresh(true,true,'loading'),false);
 assert.equal(guestChatMayRefresh(true,false,'loading'),true);
 assert.equal(guestChatMayRefresh(true,false,'error'),true);
 assert.equal(guestChatMayRefresh(true,false,'refused'),false);
 assert.equal(guestChatMayRefresh(true,false,'ready'),false);
});
