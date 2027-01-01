// Node 24+, no browser dependencies, remote requests or real trades.
import assert from 'node:assert/strict';
import test from 'node:test';
import {setImmediate as flush} from 'node:timers/promises';
import {readInvoice,paymentPayload} from '../invoice.ts';
import {checkoutID,startBuyer} from '../reader.ts';
import {createCopyDialogLifetime} from '../../copy-dialog-lifetime.ts';
import {invoicePresentation} from '../presentation.ts';
import {createHash} from 'node:crypto';
import {bnb,jetton,trx,trc,usdc as bscUsdc} from './rail-data.mjs';

const origin='https://checkout.invalid';
const id='BuyerTestFixture01';
const page=origin+'/pay/checkout/'+id;
const endpoint=origin+'/api/v1/pay/info';
const times=(at=Math.floor(Date.now()/1000)-30)=>({
  created_at:at,expired_at:at+1200,
  created_at_utc:new Date(at*1000).toISOString().replace('.000Z','Z'),
  expired_at_utc:new Date((at+1200)*1000).toISOString().replace('.000Z','Z'),
});
const ethereum={
  trade_id:id, status:1, mode:'fixed', reselect:false, trade_type:'ethereum.eth',
  network:'ethereum-mainnet',chain_id:1,crypto:'ETH',token_contract:null,decimals:18,
  fiat:'USD',money:'0.10',rate:'2000',rate_unit:'USD/ETH',quote_source:'kraken-spot-eth-usd-eth-v1',
  amount_policy:'ethereum-native-micro-allocation-v1',payment_contract:'ethereum-amount-v1',
  ethereum_native_payment_profile:'plain-direct-v1',memo_required:false,memo:null,
  address:'0x'+'1'.repeat(40),address_raw:'0x'+'1'.repeat(40),token:'0x'+'1'.repeat(40),
  amount:'0.000050',actual_amount:'0.000050',amount_raw:'50000000000000',actual_amount_raw:'50000000000000',
  ...times()
};
const bsc={
  trade_id:id, status:1, reselect:false, trade_type:'usdt.bep20',
  network:{name:'Bsc',network:'bsc',crypto:'USDT'}, fiat:'USD',money:'12.30',
  token:'0x'+'2'.repeat(40),actual_amount:'12.31',actual_amount_raw:'12310000000000000000',
  amount_policy:'m0-usdt-cent-allocation-v1',...times(),
};
const usdc={...ethereum,trade_type:'usdc.erc20',decimals:6,crypto:'USDC',rate:'1',rate_unit:'USD/USDC',
  quote_source:'kraken-spot-usdc-usd-eth-v1',token_contract:'0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48',
  amount_policy:'ethereum-token-cent-allocation-v1',amount:'0.10',actual_amount:'0.10',amount_raw:'100000',actual_amount_raw:'100000'};
delete usdc.ethereum_native_payment_profile;
const decode=data=>readInvoice({status_code:200,message:'success',request_id:'',data},id);

async function rig(initial,state={},trade=id) {
  const views=[],requests=[],timers=new Map();
  let reply=initial, settled=Promise.withResolvers();
  const browser=Object.assign(new EventTarget(),{
    document:Object.assign(new EventTarget(),{hidden:false}),
    history:{state,replaceState(s){this.state=s}},location:new URL(origin+'/pay/checkout/'+trade),
    setTimeout(cb,delay){timers.set(cb,delay);return cb},clearTimeout(handle){timers.delete(handle)},
    setInterval(cb,delay){timers.set(cb,delay);return cb},clearInterval(handle){timers.delete(handle)},
    async fetch(url,options){
      requests.push({url,options});
      return typeof reply==='function'?reply():reply;
    },
  });
  // Await the actual first publication, not an arbitrary turn of the event loop:
  // the expiry digest and some network checksum checks use WebCrypto.
  const session=startBuyer(browser,v=>{views.push(v);if(!v.pending)settled.resolve()});
  await settled.promise;
  return {browser,session,requests,timers,views,view:()=>views.at(-1),
    async send(value) {
      const count=requests.length;
      settled=Promise.withResolvers();
      reply=value;session.retry();
      if(requests.length>count && typeof value!=='function') await settled.promise;
      else await flush();
    },
    async fire(delay,value) {
      reply=value;
      const [cb]=[...timers].find(([,ms])=>ms===delay)??[];
      assert.ok(cb);timers.delete(cb);cb();await flush();
    }};
}
function response(data,changes={}) {
  return {url:endpoint,type:'basic',redirected:false,status:200,
    headers:new Headers({'Content-Type':'application/json; charset=utf-8','Cache-Control':'private, no-store'}),
    async json(){return {status_code:200,message:'success',data,request_id:''}},...changes};
}

test('only a bare HTTPS checkout on the same origin can make an info request',async()=>{
  assert.equal(checkoutID(new URL(page)),id);
  for (const href of [page+'?',page+'#',page+'?payState=paid',page+'#paid',page+'/',page.slice(0,-1),
    page.replace('https:','http:'),page.replace('://','://someone@'),page.replace('Buyer','%42uyer')])
    assert.equal(checkoutID(new URL(href)),null);
  const r=await rig(response(ethereum));
  assert.equal(r.requests.length,1);
  const {url,options}=r.requests[0];
  assert.equal(url,endpoint);assert.equal(options.redirect,'error');assert.equal(options.method,'POST');
  assert.equal(options.cache,'no-store');assert.equal(options.mode,'same-origin');
  assert.equal(options.credentials,'same-origin');assert.equal(options.referrerPolicy,'no-referrer');
  assert.deepEqual(options.headers,{'Content-Type':'application/json'});
  assert.equal(options.body,JSON.stringify({trade_id:id}));
  assert.equal(r.view().state,'waiting');
  assert.ok(r.session.canCopy(r.view().terms));
  r.browser.location=new URL(page.replace(/1$/,'2'));r.browser.dispatchEvent(new Event('popstate'));
  assert.equal(r.view().terms,undefined);r.session.retry();assert.equal(r.requests.length,1);
  r.session.close();
});

test('saved exact units and price; no fallback to another asset, chain, memo, or profile',()=>{
  const eth=decode(ethereum);
  assert.equal(eth.terms.amount,'0.000050');assert.equal(eth.terms.invoice,'0.10 USD');
  assert.equal(paymentPayload(eth,Date.now()),ethereum.address);
  assert.equal(paymentPayload(eth,eth.terms.deadline),null);
  const legacy=decode({...bsc,actual_amount:'12.31000000000000000100',actual_amount_raw:'12310000000000000001',amount_policy:'legacy-half-up18'});
  assert.equal(paymentPayload(legacy,Date.now()),'ethereum:0x55d398326f99059ff775485246999027b3197955@56/transfer?address='+bsc.token+'&uint256=12310000000000000001');
  for(const patch of [{trade_id:id.toLowerCase()},{chain_id:56},{status:5},{reselect:true},{memo:'text'},
    {ethereum_native_payment_profile:null},{quote_source:'unknown'},{address_raw:'0x'+'3'.repeat(40)},
    {decimals:6},{amount:'0.00005'},{amount_raw:'50000000000001'},{actual_amount:0.00005},
    {confirmation_state:'network_confirmed'},{expired_at:ethereum.expired_at-1},{expired_at_utc:'yesterday'},
    {payment_uri:'invalid'},{status:2,confirmation_state:'confirming'}]) assert.equal(decode({...ethereum,...patch}),null);
  for (const patch of [{amount_policy:'unknown'},{network:{...bsc.network,network:'eth'}},
    {trade_type:'usdc.bep20'},{token_contract:usdc.token_contract},{actual_amount_raw:'12310000000000000001'}])
    assert.equal(decode({...bsc,...patch}),null);
});

test('manual originals preserve zero, two and three decimals, never infer fiat from USD',()=>{
  for(const [fiat,money,fiat_scale,fiat_minor] of [['JPY','2459',0,'2459'],['RUB','12.30',2,'1230'],['KWD','0.036',3,'36']]){
    const data={...bsc,fiat,money,fiat_scale,fiat_minor,fiat_schema:'huetix-bsc-usdt-checkout-v3',
      rate:'1.000',rate_unit:fiat+'/USDT',amount_policy:'bsc-usdt-manual-fiat-cent-half-up-v2',
      chain_id:56,decimals:18,token_contract:'0x55d398326f99059ff775485246999027b3197955'};
    assert.equal(decode(data).terms.invoice,money+' '+fiat);
    for(const patch of [{fiat_minor:'0'},{rate_unit:'USD/USDT'},{chain_id:1},{fiat_scale:1}])
      assert.equal(decode({...data,...patch}),null);
  }
});

test('elapsed ETH remains readable without inventing Expired; late network confirmation is not Paid',async()=>{
  const d={...ethereum,...times(Math.floor(Date.now()/1000)-1500),ethereum_native_payment_profile:'eip7702-direct-v1'};
  const r=await rig(response(d));
  assert.equal(r.view().state,'waiting');assert.equal(r.view().cutoffPassed,true);const first=r.view().terms;
  assert.equal(paymentPayload(r.view(),Date.now()),null);assert.equal(r.session.canCopy(first),false);
  await r.fire(30000,response({...d,status:3,confirmation_state:'network_confirmed'}));
  assert.equal(r.view().state,'confirming');assert.equal(r.view().finalized,true);
  assert.equal(paymentPayload(r.view(),Date.now()),null);
  await r.fire(5000,response({...d,status:2}));
  assert.equal(r.view().state,'paid');assert.equal(r.view().terms,first);assert.equal(r.timers.size,0);
  assert.equal(paymentPayload(r.view(),Date.now()),null);
  await r.send(response(ethereum));assert.equal(r.view().state,'paid');assert.equal(r.requests.length,3);
  r.session.close();
});

const languages=['ru','en','zh-Hans'];
const cards=(r,now=Date.now())=>languages.map(lang=>invoicePresentation(r.view(),lang,now));
const titles=rows=>rows.map(card=>card.statusTitle);
const hints=rows=>rows.map(card=>card.statusHint);
const found=['Нашли перевод','Transfer found','已找到转账'];
const confirmed=['Оплата подтверждена','Payment confirmed','付款已确认'];

test('the same BSC invoice in all languages follows the buyer POST, including late Paid',async()=>{
  const r=await rig(response(bsc));
  const q=r.view().terms;
  assert.deepEqual(titles(cards(r)),['Ожидаем оплату','Awaiting payment','等待付款']);
  assert.ok(cards(r).every(c=>c.canPay && c.qr && c.showCountdown && !c.statusHint));
  await r.send(response({...bsc,confirmation_state:'confirming'}));
  assert.deepEqual(titles(cards(r)),found);
  assert.deepEqual(hints(cards(r)),['Ждём подтверждения сети','Awaiting network confirmation','等待网络确认']);
  await r.send(response({...bsc,status:3}));
  assert.deepEqual(titles(cards(r)),['Срок оплаты истёк','Payment expired','付款已过期']);
  await r.send(response({...bsc,status:2}));
  assert.deepEqual(titles(cards(r)),confirmed);
  assert.ok(cards(r).every(c=>!c.statusHint && !c.nextRead));
  for (const v of r.views.filter(v=>v.terms && v.state!=='waiting')) {
    const c=invoicePresentation(v,'ru',Date.now());
    assert.equal(v.terms,q);
    assert.ok(!c.canPay && c.qr===null && !c.showCountdown);
  }
  assert.equal(r.timers.size,0);
  r.session.close();
});

test('local time and Already sent do not announce detection or expiry',async()=>{
  const r=await rig(response(jetton));
  const q=r.view().terms;
  r.session.setSent(q,true);
  assert.ok(cards(r).every(c=>c.toggleSent && c.suppressed && !c.canPay));
  const closed=cards(r,q.deadline);
  assert.deepEqual(titles(closed),['Проверяем статус платежа','Checking payment status','正在检查付款状态']);
  assert.deepEqual(hints(closed),['Не отправляйте перевод','Do not send a transfer','请勿转账']);
  assert.ok(closed.every(c=>c.state==='waiting' && c.nextRead && c.suppressed &&
    !c.toggleSent && !c.showCountdown && !c.qr && !c.canPay));
  assert.equal(r.requests.length,1);
  await r.send(response({...jetton,status:2}));
  assert.deepEqual(titles(cards(r)),confirmed);
  r.session.close();
});

test('the block deadline, TRON instructions, detection and network finality are distinct',async()=>{
  for (const row of [trx,trc,{...ethereum,ethereum_native_payment_profile:'eip7702-direct-v1'}]) {
    const delegated=row.trade_type==='ethereum.eth';
    const r=await rig(response({...row,status:3}));
    assert.deepEqual(titles(cards(r)),['Срок оплаты истёк','Payment deadline passed','入块期限已过']);
    assert.ok(cards(r).every(c=>c.nextRead && !c.canPay));
    if (!delegated) assert.deepEqual(hints(cards(r)),[
      'Перевод может подтвердиться, если попал в блок вовремя. Не платите повторно. Передайте продавцу ID транзакции.',
      'Transfers included on time can still confirm. Do not pay again. Share the transaction ID with the seller.',
      '按时打包的转账仍可确认。请勿重复付款，将交易 ID 告知商家。'
    ]);
    await r.send(response({...row,status:3,confirmation_state:delegated?'network_confirmed':'confirming'}));
    assert.deepEqual(titles(cards(r)),delegated?
      ['Ethereum подтвердил перевод','Ethereum confirmed the transfer','以太坊已确认转账']:found);
    assert.ok(cards(r).every(c=>c.state==='confirming' && c.nextRead && !c.canPay && !c.qr));
    await r.send(response({...row,status:2}));
    assert.deepEqual(titles(cards(r)),confirmed);
    assert.ok(cards(r).every(c=>!c.nextRead && !c.canPay));
    r.session.close();
  }
});

test('neither an unverified TRON hint nor a failed refresh is a transfer',async()=>{
  const r=await rig(response({...trx,confirmation_state:'unverified'}));
  assert.deepEqual(titles(cards(r)),['Текущий статус недоступен','Current status unavailable','当前状态不可用']);
  await r.send(response(trx,{status:503}));
  assert.deepEqual(titles(cards(r)),['Текущий статус недоступен','Current status unavailable','当前状态不可用']);
  await r.send(response(trx));
  assert.ok(cards(r).every(c=>c.state==='unknown' && !c.canPay));
  await r.send(response({...trx,confirmation_state:'confirming'}));
  assert.deepEqual(titles(cards(r)),found);
  assert.ok(r.views.every(v=>paymentPayload(v,Date.now())===null));
  r.session.close();
});

test('terminal BSC preserves verified details without ever emitting a payable QR or polling',async()=>{
  for(const status of [2,4]){
    const r=await rig(response({...bsc,status}));
    assert.equal(r.view().terms.amount,'12.31');assert.equal(r.view().terms.address,bsc.token);
    assert.equal(paymentPayload(r.view(),Date.now()),null);assert.equal(r.session.canCopy(r.view().terms),false);
    assert.equal(r.timers.size,0);r.session.close();
  }
});

test('lost confirmation survives reload as a no-pay guard; neither history nor a stale hold proves payment',async()=>{
  const r=await rig(response({...ethereum,confirmation_state:'confirming'}));
  assert.equal(r.view().state,'confirming');
  const reload=await rig(response(ethereum),r.browser.history.state);
  assert.equal(reload.view().state,'unknown');assert.equal(reload.session.canCopy(reload.view().terms),false);
  assert.equal(paymentPayload(reload.view(),Date.now()),null);reload.session.close();r.session.close();
  const h=await rig(response({...usdc,ethereum_observation_held:true}));
  assert.equal(h.view().state,'held');assert.equal(paymentPayload(h.view(),Date.now()),null);
  await h.send(response(usdc));assert.equal(h.view().state,'held');
  await h.send(response({...usdc,ethereum_observation_held:false}));assert.equal(h.view().state,'waiting');
  h.session.close();
});

test('initial 503 references must be bound; retry same order only, no stale/double updates',async()=>{
  const ref='7a'.repeat(16);
  const failure={status:503,headers:new Headers({'X-Request-ID':ref,'Cache-Control':'private, no-store','Content-Type':'application/json'})};
  for(const extra of [{redirected:true},{url:endpoint+'?x'},{type:'cors'},{status:500}]){
    const f=await rig(response(null,{...failure,...extra}));
    assert.equal(f.view().requestID,undefined);f.session.close();
  }
  const r=await rig(response(null,failure));
  assert.equal(r.view().requestID,ref);assert.equal(r.view().terms,undefined);
  await r.send(response(ethereum));const first=r.view().terms;assert.ok(r.session.canCopy(first));
  let finish;
  await r.send(()=>new Promise(resolve=>{finish=resolve}));
  r.session.retry();assert.equal(r.requests.length,3);
  r.browser.dispatchEvent(new Event('pagehide'));
  finish(response({...ethereum,status:2}));await flush();
  assert.equal(r.view().state,'lost');assert.equal(r.session.canCopy(first),false);
  await r.send(response(ethereum));assert.ok(r.session.canCopy(first));
  await r.send(response({...ethereum,ethereum_native_payment_profile:'eip7702-direct-v1'}));
  assert.equal(r.view().state,'lost');assert.equal(r.view().terms,first);
  await r.send(response(ethereum));assert.equal(r.session.canCopy(first),false);
  r.session.close();assert.equal(r.timers.size,0);
});

test('untrusted wire or switched identity withholds all actions, including after a stale reply',async()=>{
  for(const overrides of [{url:'https://another.invalid/api/v1/pay/info'},{redirected:true},
    {headers:new Headers({'Cache-Control':'public, no-store','Content-Type':'application/json'})},
    {headers:new Headers({'Cache-Control':'private','Content-Type':'application/json'})},
    {headers:new Headers({'Cache-Control':'no-store','Content-Type':'text/html'})},
    {json:async()=>({status_code:503,data:bsc})},{json:async()=>({status_code:200,data:{...bsc,trade_id:id.toUpperCase()}})}]){
    const r=await rig(response(bsc,overrides));
    assert.equal(r.view().state,'unavailable');assert.equal(r.view().terms,undefined);r.session.close();
  }
});

const expiryKey='huetixCheckoutExpiredTerms';
const scopeFor=q=>createHash('sha256').update('huetix-checkout-expired-v1\x00'+
  JSON.stringify(q,Object.keys(q).sort())).digest('hex');

test('status 3 with a fresh hint retains server expiry when the hint disappears, even ahead of the local clock',async()=>{
  for (const row of [bnb,bscUsdc,trx,trc,ethereum,usdc,{...ethereum,ethereum_native_payment_profile:'eip7702-direct-v1'}]) {
    const delegated=row.ethereum_native_payment_profile==='eip7702-direct-v1';
    const hint=delegated?'network_confirmed':'confirming';
    const r=await rig(response({...row,status:3,confirmation_state:hint}));
    const q=r.view().terms;
    assert.ok(q.deadline>Date.now());
    assert.equal(r.view().state,'confirming');
    assert.equal(r.view().finalized,delegated);
    assert.equal(r.session.canCopy(q),false);
    await r.send(response(row));
    assert.equal(r.view().state,'expired',row.trade_type);
    assert.equal(r.view().cutoffPassed,true);
    assert.equal(r.browser.history.state[expiryKey],scopeFor(q));
    await r.send(response({...row,status:2}));
    assert.equal(r.view().state,'paid');
    assert.equal(r.view().terms,q);
    assert.equal(r.timers.size,0);
    assert.ok(r.views.every(v=>paymentPayload(v,Date.now())===null));
    r.session.close();
  }
});

test('USDC on Ethereum: a past pause cannot conceal fresh post-expiry evidence',async()=>{
  const r=await rig(response({...usdc,ethereum_observation_held:true}));
  assert.equal(r.view().state,'held');
  // The server omits the watch flag on Expired, even when a new hint is present.
  await r.send(response({...usdc,status:3,confirmation_state:'confirming'}));
  assert.equal(r.view().state,'confirming');
  assert.equal(r.view().cutoffPassed,true);
  await r.send(response({...usdc,status:3}));
  assert.equal(r.view().state,'expired');
  assert.ok(r.views.every(v=>paymentPayload(v,Date.now())===null));
  r.session.close();
});

test('same history entry: elapsed -> reload with stale Waiting -> authoritative Expired -> late Paid; B isolated',async()=>{
  const before=Date.now;
  try {
    for (const row of [jetton,trx,ethereum,bsc]) {
      const cutoff=row.expires_at_ms??row.expired_at*1000;
      Date.now=()=>cutoff-1000;
      const initial=await rig(response(row),{unrelated:'keep'});
      const quote=initial.view().terms;
      assert.ok(paymentPayload(initial.view(),Date.now()));
      assert.equal(initial.session.canCopy(quote),true);
      Date.now=()=>cutoff;
      await initial.fire(1000);
      assert.equal(initial.view().state,'waiting');
      assert.equal(initial.view().cutoffPassed,true);
      assert.equal(initial.session.canCopy(quote),false);
      const history=structuredClone(initial.browser.history.state);
      initial.session.close();

      Date.now=()=>cutoff-60000;
      const reload=await rig(response(row),structuredClone(history));
      assert.equal(reload.view().state,'waiting','the stale wire has not proved Expired');
      assert.equal(reload.view().cutoffPassed,true,'clock rollback cannot restore payable actions after reload');
      assert.ok(reload.views.every(v=>paymentPayload(v,Date.now())===null),'no payable first frame');
      assert.equal(reload.session.canCopy(reload.view().terms),false);
      assert.deepEqual(history,{unrelated:'keep',[expiryKey]:scopeFor(quote)});
      await reload.send(response({...row,status:3}));
      assert.equal(reload.view().state,'expired','an exact wire Expired is visible');
      assert.equal(paymentPayload(reload.view(),Date.now()),null);
      await reload.send(response(row));
      assert.equal(reload.view().state,'expired','a later stale Waiting cannot undo an authoritative Expired in this document');
      await reload.send(response({...row,status:2}));
      assert.equal(reload.view().state,'paid');
      assert.equal(paymentPayload(reload.view(),Date.now()),null);
      assert.equal(reload.requests.length,4);
      assert.equal(reload.timers.size,0);reload.session.close();

      const other=id.slice(0,-1)+'2';
      const b=await rig(response({...row,trade_id:other}),structuredClone(history),other);
      assert.equal(b.view().state,'waiting');
      assert.ok(paymentPayload(b.view(),Date.now()));
      assert.equal(b.session.canCopy(b.view().terms),true);
      assert.deepEqual(b.browser.history.state,history);
      b.session.close();
    }
  } finally { Date.now=before; }
});

test('expiry only hides exact terms: status 3 before cutoff, foreign markers and independent held/sent flags',async()=>{
  const sentKey='huetixCheckoutAlreadySentTONUSDT', heldKey='huetixCheckoutUsdcObservationHeld';
  const r=await rig(response(jetton));
  r.session.setSent(r.view().terms,true);
  const sent=r.browser.history.state[sentKey];
  assert.ok(sent);
  await r.send(response({...jetton,status:3}));
  const quote=r.view().terms;
  assert.equal(r.view().state,'expired');
  assert.deepEqual(r.browser.history.state,{[sentKey]:sent,[expiryKey]:scopeFor(quote)});
  r.session.close();
  const stale=await rig(response(jetton),{[expiryKey]:scopeFor(quote)});
  assert.equal(stale.view().state,'waiting');assert.equal(stale.view().cutoffPassed,true);
  stale.session.setSent(stale.view().terms,false);
  assert.equal(stale.session.canCopy(stale.view().terms),false);
  stale.session.close();

  const h=await rig(response({...usdc,ethereum_observation_held:true}));
  const q=h.view().terms;
  await h.send(response({...usdc,status:3}));
  assert.deepEqual(h.browser.history.state,{[heldKey]:id,[expiryKey]:scopeFor(q)});
  h.session.close();
  const cleared=await rig(response({...usdc,ethereum_observation_held:false}),h.browser.history.state);
  assert.equal(cleared.view().state,'waiting');assert.equal(cleared.view().cutoffPassed,true);
  assert.deepEqual(cleared.browser.history.state,{[expiryKey]:scopeFor(q)});
  cleared.session.close();
  for(const marker of [scopeFor(quote),scopeFor({...q,rate:'2'}),true,id,{expired:true}]) {
    const fresh=await rig(response(usdc),{[expiryKey]:marker});
    assert.equal(fresh.view().state,'waiting');
    assert.equal(fresh.session.canCopy(fresh.view().terms),true);
    fresh.session.close();
  }
});

test('USDC history cannot suppress a TRON confirmation on the same trade ID',async()=>{
  const heldKey='huetixCheckoutUsdcObservationHeld';
  const own=await rig(response({...usdc,ethereum_observation_held:true}));
  const state=structuredClone(own.browser.history.state);
  assert.deepEqual(state,{[heldKey]:id});
  assert.equal(own.view().state,'held');
  assert.equal(paymentPayload(own.view(),Date.now()),null);
  assert.equal(own.session.canCopy(own.view().terms),false);
  await own.send(response(usdc));
  assert.equal(own.view().state,'held');
  own.session.close();

  const r=await rig(response({...trx,confirmation_state:'confirming'}),state);
  assert.equal(r.view().state,'confirming');
  assert.equal(r.browser.history.state[heldKey],id);
  await r.send(response(trx));
  assert.equal(r.view().state,'unknown');
  assert.ok(r.views.every(v=>paymentPayload(v,Date.now())===null));
  assert.equal(r.session.canCopy(r.view().terms),false);
  await r.send(response({...trx,status:2}));
  assert.equal(r.view().state,'paid');
  r.session.close();
});

test('terminal order cannot offer a second payment after reload on a stale Waiting',async()=>{
  for (const [row,status] of [[bsc,2],[jetton,4],[trx,2],[ethereum,4]]) {
    const first=await rig(response({...row,status}),{unrelated:'keep'});
    assert.equal(first.view().state,status===2?'paid':'cancelled');
    const history=structuredClone(first.browser.history.state);
    first.session.close();

    const reload=await rig(response(row),structuredClone(history));
    assert.equal(reload.session.canCopy(reload.view().terms),false,'copy cannot return on the first stale paint');
    assert.equal(reload.view().state,'unknown','history is not fresh payment evidence');
    assert.ok(cards(reload).every(c=>!c.canPay&&!c.qr&&!c.toggleSent&&!c.showCountdown));
    if (row!==jetton) {
      await reload.send(response({...row,confirmation_state:'confirming'}));
      assert.equal(reload.view().state,'unknown','contradictory status cannot announce a fresh transfer');
    }
    await reload.send(response(row,{status:503}));
    assert.equal(reload.view().state,'lost');
    await reload.send(response(row));
    assert.equal(reload.view().state,'unknown');
    await reload.send(response({...row,status}));
    assert.equal(reload.view().state,status===2?'paid':'cancelled');
    assert.equal(reload.timers.size,0);
    assert.ok(reload.views.every(v=>paymentPayload(v,Date.now())===null));
    reload.session.close();

    const key='huetixCheckoutTerminalTrade';
    const digest=createHash('sha256').update('huetix-checkout-terminal-v1\x00'+id).digest('hex');
    assert.deepEqual(history,{unrelated:'keep',[key]:digest});
    const other=id.slice(0,-1)+'2';
    const b=await rig(response({...row,trade_id:other}),structuredClone(history),other);
    assert.equal(b.view().state,'waiting');
    assert.ok(b.session.canCopy(b.view().terms));
    assert.ok(paymentPayload(b.view(),Date.now()));
    assert.deepEqual(b.browser.history.state,history);
    b.session.close();
  }
});

test('a later authoritative terminal read binds the trade, not mutable input or the last response',async()=>{
  const initial=await rig(response(bsc));
  const before=structuredClone(initial.browser.history.state);
  await initial.send(response({...bsc,status:2,trade_id:id.slice(0,-1)+'2'}));
  assert.equal(initial.view().state,'lost');
  await initial.send(response({...bsc,status:2,token:'0x'+'3'.repeat(40)}));
  assert.equal(initial.view().state,'lost');
  assert.deepEqual(initial.browser.history.state,before);
  await initial.send(response({...bsc,status:2}));
  assert.equal(initial.view().state,'paid');
  const marker=structuredClone(initial.browser.history.state);
  initial.session.close();
  const stale=await rig(response({...bsc,token:'0x'+'3'.repeat(40)}),marker);
  assert.equal(stale.view().state,'unknown');
  assert.equal(stale.session.canCopy(stale.view().terms),false);
  assert.equal(paymentPayload(stale.view(),Date.now()),null);
  stale.session.close();
});

test('blocked history writes cannot turn a terminal wire result back into Waiting',async()=>{
  const r=await rig(response(bsc));
  r.browser.history.replaceState=()=>{throw Error('unavailable')};
  await r.send(response({...bsc,status:2}));
  await r.send(response(bsc));
  assert.equal(r.view().state,'paid');
  assert.equal(r.session.canCopy(r.view().terms),false);
  assert.equal(r.requests.length,2);
  assert.equal(r.timers.size,0);
  r.session.close();
});

test('loaded invoice: trusted 503 is a status refusal, not a disconnected or payable invoice',async t=>{
  const r=await rig(response(ethereum));
  t.after(()=>r.session.close());
  const terms=r.view().terms,ref='7a'.repeat(16);
  const refuse=(cache)=>response(null,{status:503,headers:new Headers({
    'Cache-Control':cache,'Content-Type':'application/json','X-Request-ID':ref,
  }),async json(){assert.fail('refusal body is not invoice evidence')}});
  assert.ok(r.session.canCopy(terms));
  await r.send(refuse('private'));
  assert.equal(r.view().requestID,undefined);
  assert.deepEqual(titles(cards(r)),['Связь потеряна','Connection lost','连接已断开']);
  await r.send(refuse('private, no-store'));
  assert.equal(r.view().terms,terms);
  assert.equal(r.view().requestID,ref);
  assert.deepEqual(titles(cards(r)),['Текущий статус недоступен','Current status unavailable','当前状态不可用']);
  assert.ok(cards(r).every(c=>c.state==='unknown'&&!c.disconnected&&c.nextRead&&!c.canPay&&c.qr===null));
  assert.equal(r.session.canCopy(terms),false);
  await r.send(response({...ethereum,confirmation_state:'confirming'}));
  assert.equal(r.view().state,'confirming');
  assert.equal(r.view().requestID,undefined);
  await r.send(response({...ethereum,status:2}));
  assert.equal(r.view().state,'paid');
  assert.equal(r.view().requestID,undefined);
  assert.ok(cards(r).every(c=>!c.canPay&&c.qr===null));
});

test('browser offline immediately withdraws requisites and requires a fresh read on reconnect',async()=>{
  const r=await rig(response(bsc));
  try {
    const terms=r.view().terms;
    const present=()=>invoicePresentation(r.view(),'en',Date.now());
    assert.equal(present().canPay,true);
    const clipboard=Promise.withResolvers(), feedback=[];
    const gesture1=r.session.beginCopy(terms);
    assert.equal(gesture1(),true);
    const gesture2=r.session.beginCopy(terms);
    assert.equal(gesture1(),false);assert.equal(gesture2(),true);
    const complete=clipboard.promise.then(()=>{if(gesture2()) feedback.push('copied')});
    const stale=Promise.withResolvers();
    await r.send(()=>stale.promise);
    r.browser.dispatchEvent(new Event('offline'));
    assert.equal(r.requests[1].options.signal.aborted,true);
    assert.equal(present().qr,null);
    assert.equal(r.session.canCopy(terms),false);
    r.session.retry();
    assert.equal(r.requests.length,2);
    stale.resolve(response(bsc));
    await flush();
    assert.equal(present().canPay,false);
    const fresh=Promise.withResolvers();
    await r.send(()=>fresh.promise); // update the fixture reply; offline retry cannot dispatch
    r.browser.dispatchEvent(new Event('online'));
    assert.equal(r.requests.length,3);
    assert.equal(present().canPay,false);
    fresh.resolve(response(bsc));
    await flush();
    assert.equal(present().canPay,true);
    clipboard.resolve();
    await complete;
    assert.deepEqual(feedback,[]);
    const dialog=createCopyDialogLifetime();
    const nativeCopy=Promise.withResolvers();
    assert.equal(dialog.isOpen(),false);
    dialog.changed(true);
    const sameInvoiceLease=r.session.beginCopy(terms), oldOpening=dialog.guard(sameInvoiceLease);
    assert.equal(oldOpening(),true);
    const completeDialog=nativeCopy.promise.then(()=>{if(oldOpening())feedback.push('dialog-copied')});
    dialog.changed(false);
    assert.equal(oldOpening(),false);
    dialog.changed(true);
    assert.equal(sameInvoiceLease(),true); // No invoice or gesture supersession to mask the dialog guard.
    assert.equal(oldOpening(),false); // Also the predicate used to suppress display.
    nativeCopy.resolve();
    await completeDialog;
    assert.deepEqual(feedback,[]);
    assert.equal(dialog.guard(r.session.beginCopy(terms))(),true);
    await r.send(response({...bsc,status:3}));
    assert.equal(r.view().state,'expired');
    assert.equal(present().qr,null);
    assert.equal(r.session.canCopy(terms),false);
  } finally {r.session.close();}
});
