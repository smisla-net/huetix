// Synthetic transport boundary, not a live browser, username, transaction or API proof.
import assert from 'node:assert/strict';
import test from 'node:test';
import { createOwner, orderFromHash, withCurrentCheckoutHref, copyCurrentCheckoutHref } from '../src/owner.ts';
import { languageKeys, languageNames, normalizeSupportedLocale, visitorLocale } from '../src/locale.ts';
import { changeOwnerLanguage, readOwnerAppearance, saveOwnerAppearance } from '../src/owner-appearance.ts';
import { labels } from '../src/i18n.ts';
import { loginLabels } from '../src/login-i18n.ts';
import { installationLabels } from '../src/installation-i18n.ts';

const origin='https://owner.example.org', checkout='https://pay.example.org';
const surface={href:origin+'/login#/orders',marker:'ordinary-owner-https-cookie-v1'};
const project=letter=>'prj_'+letter.repeat(32);
const A=project('a'), B=project('b');
const trade='order0000000000001';
const signal=()=>new AbortController().signal;
const telegramBotPath='/api/admin/telegram-bot';
const networkSourcesPath='/api/admin/network-sources';
const mainnetAddresses={
  bitcoin:'bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4',
  litecoin:'ltc1qw508d6qejxtdg4y5r3zarvary0c5xw7kgmn4n9',
};

function fixture(intercept=(path,init,fetcher)=>fetcher(path,init)){
  const csrf='0'.repeat(64);
  const calls=[];
  const state={loggedIn:false,items:[A,B],scope:A,hold:null,limited:false,
    now:Date.UTC(2026,11,12),expiresAt:'2026-12-12T10:15:00Z'};
  const active=()=>({state:'authenticated',csrf_token:csrf,expires_at:'2030-12-12T08:00:00Z',
    payment_capability:{kind:'ordinary-pg-owner-payment-v1',owner_origin:origin,checkout_origin:checkout}});
  const directory=()=>({items:state.items.map(project_id=>({project_id,name:'Twin',state:'active'}))});
  const fetcher=async(path,init)=>{
    calls.push(path);
    assert.equal(init.credentials,'same-origin');
    assert.equal(init.cache,'no-store');
    assert.equal(init.redirect,'error');
    assert.equal(init.mode,'same-origin');
    const automaticPath='/api/admin/projects/'+A+'/'+state.automatic?.rail+'-automatic';
    const bscPath='/api/admin/projects/'+A+'/bsc-settings';
    const networkPath=path.startsWith(networkSourcesPath+'/');
    const telegramBot=path===telegramBotPath||path===telegramBotPath+'/preview';
    const verb=telegramBot?(init.body?(path.endsWith('/preview')?'POST':'PUT'):'GET'):(path==='/api/admin/workspace/overview'||path==='/api/admin/workspace/demo')&&init.body?'POST':(path===automaticPath||path===bscPath)&&init.body?'PUT':networkPath?(path.endsWith('/check')?'POST':'PUT'):
      ['/api/auth/login','/api/auth/logout','/api/admin/projects/'+A+'/payments'].includes(path)?'POST':'GET';
    assert.equal(init.method,verb);
    assert.ok(!Object.hasOwn(init.headers,'Authorization'));
    const send=(value,status=200)=>{
      const response=new Response(JSON.stringify(value),{status,headers:{'Content-Type':'application/json','Cache-Control':state.cache??'no-store'}});
      return Object.defineProperties(response,{type:{value:'basic'},url:{value:origin+path}});
    };
    const ok=data=>send({code:200,data});
    if(path==='/runtime')return send({runtime_mode:'gateway',build_sha:'0'.repeat(40),source:{},payment_ready:false});
    if(path==='/api/auth/info')return state.loggedIn?ok(active()):send({code:403,error:{code:'auth.session_expired'}},403);
    if(path==='/api/auth/login'){
      if(state.limited)return send({code:429,error:{code:'auth.rate_limited'}},429);
      if(JSON.parse(init.body).password!=='synthetic')return send({code:403,error:{code:'auth.invalid_credentials'}},403);
      state.loggedIn=true;
      return ok(active());
    }
    assert.ok(state.loggedIn);
    assert.equal(init.headers['X-Huetix-CSRF'],csrf);
    if(telegramBot&&state.telegramBot){
      const {status,contentType,body}=state.telegramBot;
      const response=new Response(body,{status,headers:{'Content-Type':contentType}});
      return Object.defineProperties(response,{type:{value:'basic'},url:{value:origin+path}});
    }
    if(path==='/api/auth/logout'){state.loggedIn=false;return ok({state:'anonymous'})}
    if(path==='/api/admin/projects')return ok(directory());
    if(state.original&&path==='/api/admin/projects/'+A+'/original-currency-orders/'+trade)return ok(state.original);
    if(state.saved&&path==='/api/admin/projects/'+A+'/payments/v2?external_order_id=shop+%23%E5%BA%97'){
      assert.equal(init.body,undefined);
      return state.saved(ok);
    }
    if(path==='/api/admin/workspace/projects/'+A+'/rates'||path==='/api/admin/workspace/projects/'+A+'/rate-rules')return ok({loaded:true});
    if(path.startsWith('/api/admin/workspace/overview')&&state.report)return state.report({path,init,ok,send});
    if(path==='/api/admin/workspace/demo'&&state.demo){
      if(init.body){assert.deepEqual(JSON.parse(init.body),{revision:state.demo.revision,enabled:false});state.demo={...state.demo,revision:state.demo.revision+1,enabled:false};}
      return ok(state.demo);
    }
    if(state.networkSources&&(path===networkSourcesPath||networkPath)){
      const rows=state.networkSources;
      if(verb==='GET'){
        if(state.sourceExpired)return send({code:403,error:{code:'auth.session_expired'}},403);
        if(state.unexpectedSourceField)return ok({...rows,ton:{...rows.ton,secret:'sentinel'}});
        return ok(rows);
      }
      const network=path.split('/')[4],body=JSON.parse(init.body);
      assert.equal(init.headers['Content-Type'],'application/json');
      if(verb==='POST'){
        assert.deepEqual(body,{});
        rows[network]={...rows[network],state:rows[network].configured?'ready':'missing'};
        return ok({network,state:rows[network].state});
      }
      assert.deepEqual(Object.keys(body),['revision','value']);
      assert.equal(body.value,state.sourceDraft);
      if(body.revision!==rows[network].revision)return send({code:409,error:{code:'source_conflict'}},409);
      rows[network]={revision:body.revision+1,configured:true,state:'pending'};
      return ok({network,saved:true});
    }
    if(path===bscPath&&state.bsc){
      const current=state.bsc;
      if(verb==='GET')return ok(current.value);
      const body=JSON.parse(init.body);
      assert.deepEqual(body,current.expected);
      current.writes++;
      if(body.revision!==current.value.revision)return send({code:409,error:{code:'bsc_settings_conflict'}},409);
      if(!current.suppressWrite){
        current.value={...current.value,revision:body.revision+1};
        if(Object.hasOwn(body,'rpc_url'))current.value.configured=true;
        if(Object.hasOwn(body,'usdt_enabled'))current.value.usdt_enabled=body.usdt_enabled;
        if(Object.hasOwn(body,'bnb_enabled'))current.value.bnb_enabled=body.bnb_enabled;
      }
      return ok({project_id:A,saved:true});
    }
    const utxoWire=()=>{
      const href=checkout+'/pay/checkout/'+trade;
      return {project_id:A,external_order_id:'reference-1',trade_id:trade,payment_state:'waiting',delivery_state:'not_started',
        checkout_url:href,payment_url:href,created_at:'2026-12-12T10:01:00Z',...state.utxo};
    };
    if(path===automaticPath&&state.automatic){
      const current=state.automatic;
      if(verb==='PUT'){
        const body=JSON.parse(init.body);
        assert.deepEqual(body,current.expected);
        current.writes++;
        const saved={...current.value,...body,revision:current.value.revision+1};
        if(!current.suppressWrite)current.value=saved;
        return ok(saved);
      }
      return ok(current.value);
    }
    if(path==='/api/admin/projects/'+A+'/payments'){
      assert.ok(state.issue);
      assert.deepEqual(JSON.parse(init.body),{external_order_id:'reference-1',amount:'4.82',...state.issue.methodFields});
      state.issue.count++;
      if(state.issue.uncertain)return send({code:503,error:{code:'payment_unconfirmed'}},503);
      if(state.issue.notReady)return send({code:503,error:{code:'payment_not_ready'}},503);
      return send({code:201,data:state.issue.utxo?utxoWire():{trade_id:trade,checkout_url:checkout+'/pay/checkout/'+trade}},201);
    }
    if(path==='/api/admin/projects/'+A+'/order-evidence?external_order_id=reference-1'){
      if(!state.issue?.found)return send({code:404,error:{code:'order_evidence_not_found'}},404);
      if(state.issue.utxo)return ok(utxoWire());
      return ok({project_id:A,external_order_id:'reference-1',trade_id:trade,payment_state:'waiting',delivery_state:'not_started',...state.issue.evidenceMethod});
    }
    if(state.hold)await state.hold;
    const item={project_id:state.scope,external_order_id:'reference-1',trade_id:trade,
        money:'4.82',amount:'4.820000000000000001',address:'0x'+'d'.repeat(40),payment_state:state.savedBSC?'paid':'waiting',
        delivery_state:state.savedBSC?'retry':'not_started',created_at:'2026-12-12T10:01:00Z',checkout_url:checkout+'/pay/checkout/'+trade};
    if(path==='/api/admin/projects/'+A+'/orders?limit=6')return ok({orders:[item],next_cursor:null});
    if(path==='/api/admin/projects/'+B+'/orders?limit=6')return ok({orders:[],next_cursor:null});
    const detailPath='/api/admin/projects/'+A+'/orders/'+trade;
    if(path===detailPath)return ok({...item,...state.utxo,...state.issuedMethod,expires_at:state.expiresAt,tx_hash:state.savedBSC?.txHash??null,...state.detailFields});
    if(path===detailPath+'/diagnostics'&&state.diagnostics)return ok(state.diagnostics);
    if(state.delivery && (path===deliveryPath(invoice) || path===deliveryPath(payment))){
      assert.equal(init.headers.Accept,'application/json');
      assert.equal(init.body,undefined);
      return state.delivery({path,init,ok,send});
    }
    throw new Error('unexpected endpoint');
  };
  const ctx={...surface};
  const owner=createOwner({ownerOrigin:origin,fetcher:(path,init)=>intercept(path,init,fetcher),readSurface:()=>ctx,clock:()=>state.now});
  const enter=async()=>{
    await owner.restore();
    assert.equal(owner.getSnapshot().kind,'anonymous');
    await owner.login('owner','synthetic');
    await new Promise(resolve=>setImmediate(resolve));
    assert.equal(owner.getSnapshot().kind,'authenticated');
  };
  return {owner,state,calls,ctx,enter,fetcher};
}

test('owner enters after sequential runtime and cookie checks outlast the former shared deadline',async t=>{
  t.mock.timers.enable({apis:['setTimeout']});
  const login='/api/auth/login', info='/api/auth/info', runtime='/runtime';
  const requests=[];
  const {owner}=fixture(async (path,init,fetcher)=>{
    const sent=requests.push([init.method,path]);
    const delay=path===runtime?2_890:path===info&&sent>1?1_510:0;
    if(delay){
      await new Promise((resolve,reject)=>{
        const timer=setTimeout(resolve,delay);
        init.signal.addEventListener('abort',()=>{
          clearTimeout(timer);
          reject(init.signal.reason);
        },{once:true});
      });
    }
    return fetcher(path,init);
  });
  t.after(()=>owner.dispose());
  await owner.restore();
  assert.equal(owner.getSnapshot().kind,'anonymous');
  const attempt=owner.login('owner','synthetic');
  const settle=()=>new Promise(resolve=>setImmediate(resolve));
  await settle();
  await owner.login('owner','synthetic');
  t.mock.timers.tick(2_890);
  await settle();
  assert.equal(owner.getSnapshot().kind,'checking');
  assert.deepEqual(requests,[['GET',info],['POST',login],['GET',runtime],['GET',info]]);
  t.mock.timers.tick(1_110);
  await settle();
  t.mock.timers.tick(400);
  await attempt;
  await settle();
  assert.equal(owner.getSnapshot().kind,'authenticated');
  assert.equal(owner.getSnapshot().directory.kind,'ready');
  assert.deepEqual(requests,[['GET',info],['POST',login],['GET',runtime],['GET',info],['GET','/api/admin/projects']]);
});

test('timed-out owner qualification stays closed and can be checked with GETs only',async t=>{
  const login='/api/auth/login', info='/api/auth/info', runtime='/runtime';
  for(const blocked of [runtime,info]){
    await t.test(blocked,async t=>{
      t.mock.timers.enable({apis:['setTimeout']});
      let recover=false, posted=false, stalledSignal;
      const requests=[];
      const {owner,state}=fixture((path,init,fetcher)=>{
        requests.push([init.method,path]);
        if(path===login)posted=true;
        if(posted&&!recover&&path===blocked){
          stalledSignal=init.signal;
          return new Promise((_,reject)=>{
            stalledSignal.addEventListener('abort',()=>reject(stalledSignal.reason),{once:true});
          });
        }
        return fetcher(path,init);
      });
      t.after(()=>owner.dispose());
      await owner.restore();
      const attempt=owner.login('owner','synthetic');
      await new Promise(resolve=>setImmediate(resolve));
      assert.ok(stalledSignal);
      t.mock.timers.tick(9_999);
      assert.equal(stalledSignal.aborted,false);
      assert.equal(owner.getSnapshot().kind,'checking');
      t.mock.timers.tick(1);
      await attempt;
      assert.equal(stalledSignal.aborted,true);
      assert.equal(owner.getSnapshot().kind,'unavailable');
      assert.ok(!requests.some(([,path])=>path==='/api/admin/projects'));
      const before=requests.length;
      recover=true;
      if(blocked===runtime)state.loggedIn=false;
      await owner.restore();
      if(blocked===runtime){
        assert.equal(owner.getSnapshot().kind,'anonymous');
        assert.deepEqual(requests.slice(before),[['GET',info]]);
      }else{
        assert.equal(owner.getSnapshot().kind,'authenticated');
        assert.deepEqual(requests.slice(before),[['GET',info],['GET',runtime],['GET','/api/admin/projects']]);
      }
      assert.equal(requests.filter(([method])=>method==='POST').length,1);
    });
  }
});

test('owner qualification cannot admit a missing or changed cookie or revive a withdrawn attempt',async t=>{
  const info='/api/auth/info';
  for(const reason of ['cookie missing','CSRF changed','expiry changed','route left','attempt paused']){
    await t.test(reason,async t=>{
      const {owner,calls,ctx,state}=fixture(async (path,init,fetcher)=>{
        if(path!==info||!state.loggedIn)return fetcher(path,init);
        if(reason==='cookie missing')state.loggedIn=false;
        const response=await fetcher(path,init);
        if(reason==='route left')ctx.href=origin+'/login?outside=1';
        if(reason==='attempt paused'){
          owner.pause();
          assert.equal(init.signal.aborted,true);
        }
        if(reason!=='CSRF changed'&&reason!=='expiry changed')return response;
        const wire=await response.json();
        if(reason==='CSRF changed')wire.data.csrf_token='1'.repeat(64);
        if(reason==='expiry changed')wire.data.expires_at='2030-12-12T08:01:00Z';
        return Object.defineProperties(Response.json(wire),{type:{value:'basic'},url:{value:response.url}});
      });
      t.after(()=>owner.dispose());
      await owner.restore();
      await owner.login('owner','synthetic');
      assert.equal(owner.getSnapshot().kind,'unavailable');
      assert.deepEqual(calls,[info,'/api/auth/login','/runtime',info]);
    });
  }
});

test('owner qualification starts only after the required second factor succeeds',async t=>{
  const login='/api/auth/login', info='/api/auth/info';
  const requests=[];
  const factorStatuses=[403,429,200,403];
  const {owner,state}=fixture((path,init,fetcher)=>{
    requests.push([init.method,path]);
    if(path!==login)return fetcher(path,init);
    const body=JSON.parse(init.body);
    let reply;
    if(Object.hasOwn(body,'password')){
      assert.deepEqual(body,{username:'owner',password:'synthetic'});
      reply=Response.json({code:403},{status:403,headers:{'X-Huetix-Auth':'factor-required'}});
    }else{
      assert.deepEqual(body,{factor_code:'000000'});
      const status=factorStatuses.shift();
      if(status===200)state.loggedIn=true;
      reply=Response.json({code:status},{status,headers:factorStatuses.length?{}:{'X-Huetix-Auth':'factor-expired'}});
    }
    return Object.defineProperties(reply,{type:{value:'basic'},url:{value:origin+login}});
  });
  t.after(()=>owner.dispose());
  await owner.restore();
  await owner.login('owner','synthetic');
  assert.equal(owner.factorRequired(),true);
  assert.equal(owner.getSnapshot().kind,'anonymous');
  assert.deepEqual(requests,[['GET',info],['POST',login]]);
  assert.equal(await owner.finishFactor('000000',signal()),'invalid');
  assert.equal(owner.factorRequired(),true);
  assert.equal(await owner.finishFactor('000000',signal()),'limited');
  assert.equal(owner.factorRequired(),true);
  assert.equal(owner.getSnapshot().kind,'anonymous');
  assert.deepEqual(requests.slice(2),[['POST',login],['POST',login]]);
  assert.equal(await owner.finishFactor('000000',signal()),'complete');
  assert.equal(owner.factorRequired(),false);
  assert.equal(owner.getSnapshot().kind,'authenticated');
  assert.deepEqual(requests.slice(4),[['POST',login],['GET',info],['GET','/runtime'],['GET','/api/admin/projects']]);
  await owner.logout();
  await owner.login('owner','synthetic');
  assert.equal(await owner.finishFactor('000000',signal()),'expired');
  assert.equal(owner.factorRequired(),false);
  assert.equal(owner.getSnapshot().kind,'anonymous');
  assert.equal(requests.at(-1)[1],login);
});

test('an uncertain final factor outcome requires a GET-only sign-in check',async t=>{
  const login='/api/auth/login', info='/api/auth/info';
  for(const failure of ['lost POST reply','unavailable info']){
    await t.test(failure,async t=>{
      const requests=[];
      let recover=false;
      const {owner,state}=fixture((path,init,fetcher)=>{
        requests.push([init.method,path]);
        let reply;
        if(path===login){
          if(Object.hasOwn(JSON.parse(init.body),'password')){
            reply=Response.json({code:403},{status:403,headers:{'X-Huetix-Auth':'factor-required'}});
          }else{
            state.loggedIn=true;
            if(failure==='lost POST reply')throw new TypeError('synthetic lost reply');
            reply=Response.json({code:200});
          }
        }else if(path===info&&state.loggedIn&&!recover&&failure==='unavailable info'){
          reply=Response.json({code:503},{status:503});
        }else return fetcher(path,init);
        return Object.defineProperties(reply,{type:{value:'basic'},url:{value:origin+path}});
      });
      t.after(()=>owner.dispose());
      await owner.restore();
      await owner.login('owner','synthetic');
      assert.equal(owner.factorRequired(),true);
      assert.equal(await owner.finishFactor('000000',signal()),'unavailable');
      assert.equal(owner.getSnapshot().kind,'unavailable');
      assert.equal(owner.factorRequired(),false);
      const before=requests.length;
      assert.equal(await owner.finishFactor('000000',signal()),'expired');
      await owner.login('owner','synthetic');
      assert.equal(requests.length,before);
      recover=true;
      await owner.restore();
      assert.equal(owner.getSnapshot().kind,'authenticated');
      assert.deepEqual(requests.slice(before),[['GET',info],['GET','/runtime'],['GET','/api/admin/projects']]);
    });
  }
});

test('shared Telegram bot treats only the stock gateway GET 404 as absent',async t=>{
  const {owner,state,enter,ctx,calls}=fixture();
  t.after(()=>owner.dispose());
  await enter();
  ctx.href=origin+'/login#/settings';
  const status={revision:'0',username:'',mode:'off',state:'off'};
  state.telegramBot={status:200,contentType:'application/json',body:JSON.stringify({code:200,data:status})};
  assert.deepEqual(await owner.telegramBot(signal()),status);
  const absent={status:404,contentType:'text/plain',body:'404 page not found'};
  state.telegramBot=absent;
  assert.equal(await owner.telegramBot(signal()),null);
  await assert.rejects(owner.telegramBot(signal(),{revision:'0',mode:'polling',token:''}));
  assert.equal(calls.at(-1),telegramBotPath+'/preview');
  await assert.rejects(owner.telegramBot(signal(),{revision:'0',mode:'off',token:'',approval:'fixture'}));
  assert.equal(calls.at(-1),telegramBotPath);
  for(const reply of [
    {...absent,status:403},
    {...absent,status:503},
    {...absent,contentType:'text/html'},
    {...absent,body:'wrong route'},
    {status:404,contentType:'application/json',body:JSON.stringify({code:404,error:{code:'bot_unavailable'}})},
    {status:200,contentType:'application/json',body:JSON.stringify({code:200,data:null})},
  ]){
    state.telegramBot=reply;
    await assert.rejects(owner.telegramBot(signal()));
  }
  ctx.href=origin+'/login#/projects';
  state.telegramBot=absent;
  const count=calls.length;
  await assert.rejects(owner.telegramBot(signal()));
  assert.equal(calls.length,count);
});

async function originalFixture(t){
  const {owner,state,enter,calls,ctx}=fixture();
  t.after(()=>owner.dispose());
  await enter();owner.selectProject(A);
  const order=state.original={
    fiat:'KWD',fiat_minor:'5',fiat_scale:3,money:'0.005',actual_amount:'0.02',actual_amount_raw:'20000000000000000',
    external_order_id:'shop #店',trade_id:trade,trade_type:'usdt.bep20',status:'waiting',delivery_state:'not_started',
    created_at:'2026-12-12T00:00:00Z',expires_at:'2026-12-12T00:20:00Z'
  };
  const saved={
    trade_id:trade,external_order_id:order.external_order_id,schema:'huetix-bsc-usdt-checkout-v3',callback_profile:'huetix-paid-v3',
    recipient:'0x'+'1'.repeat(40),token_contract:'0x55d398326f99059ff775485246999027b3197955',chain_id:56,
    asset:'USDT',asset_decimals:18,trade_type:order.trade_type,rate:'0.32',rate_unit:'KWD/USDT',
    fiat:order.fiat,minor:order.fiat_minor,scale:order.fiat_scale,money:order.money,actual_amount:order.actual_amount,
    actual_amount_raw:order.actual_amount_raw,status:order.status,created_at_utc:order.created_at,expired_at_utc:order.expires_at,
    payment_url:checkout+'/pay/checkout/'+trade
  };
  state.saved=ok=>ok(saved);
  const lease=owner.originalCurrencyOrdersLease(A);
  const item=await lease.detail(trade,signal());
  return {order,saved,state,owner,ctx,calls,lease,item,access:lease.checkoutForDetail(item)};
}

test('Original currency checkout needs both owner reads, the same saved terms, scope and deadline',async t=>{
  const {order,saved,state,owner,calls,lease,item,access}=await originalFixture(t);
  assert.equal(lease.checkoutForDetail({...item}),undefined);
  assert.equal(owner.originalCurrencyOrdersLease(A).checkoutForDetail(item),undefined);
  assert.equal(owner.originalCurrencyOrdersLease(B),undefined);
  assert.equal(await access.read(signal()),saved.payment_url);
  for(const change of [{status:'paid'},{trade_id:trade.toUpperCase()},{external_order_id:'different'},
    {payment_url:origin+'/pay/checkout/'+trade},{payment_url:saved.payment_url+'?next=1'},
    {payment_url:undefined},{chain_id:1},{asset:'USDC'},{asset_decimals:6},{trade_type:'usdc.bep20'},
    {token_contract:saved.recipient},{recipient:saved.token_contract},{recipient:'0x'+'0'.repeat(40)},
    {recipient:'0x'+'2'.repeat(40)},{rate:'0.33'},{rate:'0'},{rate_unit:'USD/USDT'},
    {schema:'huetix-fixed-checkout-v2',callback_profile:'huetix-paid-v2'},{callback_profile:'huetix-paid-v2'},
    {fiat:'USD'},{money:'0.006'},{minor:'005'},{scale:2},{actual_amount:'0.03'},
    {actual_amount_raw:'20000000000000001'},{created_at_utc:order.expires_at},{expired_at_utc:order.created_at},
    {extra:true}]){
    state.saved=ok=>ok({...saved,...change});
    assert.equal(await access.read(signal()),undefined,JSON.stringify(change));
  }
  state.saved=ok=>ok(saved);
  assert.equal(await access.read(signal()),saved.payment_url);
  const before=calls.length;
  state.now=Date.parse(order.expires_at);
  assert.equal(access.current(),false);
  state.now--;
  assert.equal(await access.read(signal()),undefined);
  assert.equal(calls.length,before);
});

test('Original-currency receipt requires paid history, delivery evidence and fresh project authority',async t=>{
  const {order,saved,state,owner,lease,access}=await originalFixture(t);
  order.status=saved.status='paid';
  order.delivery_state='unavailable';
  const detail=async()=>lease.checkoutForDetail(await lease.detail(trade,signal()));
  assert.equal(await detail(),undefined);
  order.delivery_state='pending';
  assert.equal(await access.read(signal()),undefined);
  const receipt=await detail();
  state.now=Date.parse(order.expires_at)+1;
  assert.equal(await receipt.read(signal()),saved.payment_url);
  order.delivery_state='acknowledged';
  assert.equal(await receipt.read(signal()),saved.payment_url);
  order.delivery_state='unavailable';
  assert.equal(await receipt.read(signal()),undefined);
  order.delivery_state='retry';
  state.saved=ok=>{owner.selectProject(B);return ok(saved)};
  assert.equal(await receipt.read(signal()),undefined);
  owner.selectProject(A);
  assert.equal(receipt.current(),false);
});

test('Order detail addresses keep reads scoped to the selected project and invoice',async t=>{
  const {owner,ctx,enter,calls}=fixture();
  t.after(()=>owner.dispose());
  const hash='#/orders/'+A+'/'+trade;
  assert.deepEqual(orderFromHash(hash),{projectID:A,tradeID:trade});
  for(const invalid of ['#/orders','#/orders/create','#/orders/review',hash+'/',hash+'?next=1',hash+'#',hash.slice(0,-1),hash.toUpperCase()]){
    assert.equal(orderFromHash(invalid),undefined);
  }
  await enter();owner.selectProject(A);
  ctx.href=origin+'/login'+hash;
  const project='projects/'+A+'/';
  for(const path of ['rate-rules','rates']){
    assert.deepEqual(await owner.workspace(project+path,signal()),{loaded:true});
    const before=calls.length;
    await assert.rejects(owner.workspace(project+path,signal(),{}));
    await assert.rejects(owner.workspace('projects/'+B+'/'+path,signal()));
    assert.equal(calls.length,before);
  }
  const before=calls.length;
  for(const path of ['order-facts','quote-fact','order-review']){
    await assert.rejects(owner.workspace(project+path,signal(),{trade:'Z'.repeat(18)}));
  }
  ctx.href=origin+'/login#/orders/'+B+'/'+trade;
  await assert.rejects(owner.workspace(project+'rates',signal()));
  assert.equal(calls.length,before);
});

test('Installation network sources work before the first project and are write-only with revision control',async t=>{
  const {owner,state,calls,ctx,enter}=fixture();
  t.after(()=>owner.dispose());
  state.items=[];
  state.networkSources=Object.fromEntries(['bsc','ethereum','tron','ton'].map(network=>
    [network,{revision:0,configured:false,state:'missing'}]));
  await enter();
  assert.equal(owner.getSnapshot().directory.selected,null);
  assert.equal(owner.networkSettings(),undefined);
  ctx.href=origin+'/login#/settings';
  const lease=owner.networkSettings();
  assert.ok(lease);
  assert.deepEqual(await lease.networkSources(signal()),state.networkSources);
  for(const cache of ['private','no-store,public','private, no-store, max-age=0','no-store,no-store']){
    state.cache=cache;
    await assert.rejects(lease.networkSources(signal()),{kind:'unavailable'});
  }
  state.cache='private, no-store';
  assert.deepEqual(await lease.networkSources(signal()),state.networkSources);
  const before=calls.length;
  await assert.rejects(lease.saveNetworkSource('ethereum',0,'https://127.0.0.1/synthetic',signal()),{kind:'invalid'});
  await assert.rejects(lease.saveNetworkSource('ton',0,'contains spaces synthetic',signal()),{kind:'invalid'});
  assert.equal(calls.length,before);
  state.sourceDraft='synthetic-source-key-0001';
  await lease.saveNetworkSource('ton',0,state.sourceDraft,signal());
  await assert.rejects(lease.saveNetworkSource('ton',0,state.sourceDraft,signal()),{kind:'conflict'});
  assert.deepEqual((await lease.networkSources(signal())).ton,{revision:1,configured:true,state:'pending'});
  assert.equal(await lease.checkNetworkSource('ton',signal()),'ready');
  assert.deepEqual((await lease.networkSources(signal())).ton,{revision:1,configured:true,state:'ready'});
  state.sourceExpired=true;
  await assert.rejects(lease.networkSources(signal()),{kind:'denied'});
  state.sourceExpired=false;
  state.unexpectedSourceField=true;
  await assert.rejects(lease.networkSources(signal()),{kind:'unavailable'});
  ctx.href=origin+'/login#/orders';
  assert.equal(lease.current(),false);
  ctx.href=origin+'/login#/settings';
  await assert.rejects(lease.networkSources(signal()),{kind:'denied'});
});

test('Demo settings require the owner marker and settings route, but no selected project',async t=>{
  const {owner,state,calls,ctx,enter}=fixture();
  const previous=globalThis.document;
  let demoMarker=false;
  globalThis.document={querySelector(selector){assert.equal(selector,'meta[name="huetix-demo"][content="owner"]');return demoMarker?{}:null;}};
  t.after(()=>{owner.dispose();if(previous===undefined)delete globalThis.document;else globalThis.document=previous;});
  state.items=[];
  state.demo={origin:'https://demo.example.org',revision:2,project:'',enabled:true,methods:[],projects:[]};
  await enter();
  ctx.href=origin+'/login#/settings';
  const before=calls.length;
  await assert.rejects(owner.workspace('demo',signal()),{kind:'unavailable'});
  demoMarker=true;
  ctx.href=origin+'/login#/orders';
  await assert.rejects(owner.workspace('demo',signal()),{kind:'unavailable'});
  assert.equal(calls.length,before);
  ctx.href=origin+'/login#/settings';
  assert.deepEqual(await owner.workspace('demo',signal()),state.demo);
  assert.deepEqual(await owner.workspace('demo',signal(),{revision:2,enabled:false}),{...state.demo,revision:3,enabled:false});
});

test('Ordinary cookie login, explicit tenant, precision-safe history/detail, logout',async t=>{
  const {owner,state,calls,enter}=fixture();
  t.after(()=>owner.dispose());
  await owner.restore();
  await owner.login('owner','wrong');
  assert.equal(owner.getSnapshot().problem,'invalid');
  await enter();
  assert.equal(owner.getSnapshot().directory.selected,null);
  assert.equal(owner.getSnapshot().directory.items.length,2);
  assert.equal(calls.some(s=>s.includes('/orders')),false);
  await assert.rejects(owner.list(A,undefined,signal()));
  owner.selectProject(A);
  const page=await owner.list(A,undefined,signal());
  assert.equal(page.orders[0].amount,'4.820000000000000001');
  assert.equal(page.orders[0].tradeID,trade);
  assert.equal(page.orders[0].delivery,'not_started');
  assert.equal(page.nextCursor,null);
  const detail=await owner.detail(A,trade,signal());
  assert.equal(detail.expiresAt,'2026-12-12T10:15:00Z');
  assert.equal(detail.projectID,A);
  owner.selectProject(B);
  await assert.rejects(owner.detail(A,trade,signal()));
  assert.equal((await owner.list(B,undefined,signal())).orders.length,0);
  await owner.logout();
  assert.equal(owner.getSnapshot().kind,'anonymous');
  assert.equal(state.loggedIn,false);
  assert.equal(calls.at(-1),'/api/auth/logout');
});

test('Stale body, cross-project payload/cursor and unsupported route stay closed',async t=>{
  const {owner,state,calls,ctx,enter}=fixture();
  t.after(()=>owner.dispose());
  await enter(); owner.selectProject(A);
  state.scope=B;
  await assert.rejects(owner.list(A,undefined,signal()));
  state.scope=A;
  let release;
  state.hold=new Promise(done=>{release=done});
  const stale=owner.list(A,undefined,signal());
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(calls.at(-1),'/api/admin/projects/'+A+'/orders?limit=6');
  owner.selectProject(B);
  release();
  await assert.rejects(stale);
  const cursor=Buffer.from(A+'|2026-12-12T10:01:00Z|'+trade).toString('base64url');
  const count=calls.length;
  await assert.rejects(owner.list(B,cursor,signal()));
  ctx.href=origin+'/login?screen=orders';
  await assert.rejects(owner.list(B,undefined,signal()));
  ctx.href=surface.href;
  await assert.rejects(owner.list(B,undefined,signal()));
  assert.equal(calls.length,count);
});

test('The complete 1000 project directory is available to the owner picker',async t=>{
  const {owner,state,enter}=fixture();
  t.after(()=>owner.dispose());
  state.items=Array.from({length:1000},(_,i)=>'prj_'+i.toString(16).padStart(32,'0'));
  await enter();
  const {directory}=owner.getSnapshot();
  assert.equal(directory.kind,'ready');
  assert.equal(directory.items.length,1000);
  assert.equal(directory.items.at(-1).id,state.items.at(-1));
});

test('Oversized catalogue and 429 never create an empty order result',async t=>{
  const {owner,state,calls,enter}=fixture();
  t.after(()=>owner.dispose());
  state.items=Array.from({length:1001},(_,i)=>'prj_'+i.toString(16).padStart(32,'0'));
  await enter();
  assert.equal(owner.getSnapshot().directory.kind,'unavailable');
  assert.equal(calls.some(s=>s.includes('/orders')),false);
  await owner.logout();
  state.limited=true;
  await owner.login('owner','synthetic');
  assert.equal(owner.getSnapshot().kind,'unavailable');
  assert.equal(owner.limited(),true);
});

const invoice='invoice.created', payment='payment.confirmed';
const deliveryPath=event=>'/api/admin/projects/'+A+'/telegram-delivery/'+trade+'/'+event;
const counts=(event,states={})=>({
  event,captured:0,intent_only:0,pending:0,leased:0,sending:0,retry:0,unknown:0,
  provider_acknowledged:0,failed:0,revoked:0,expired_leases:0,...states,
});

async function opened(t){
  const f=fixture();
  t.after(()=>f.owner.dispose());
  await f.enter();
  f.owner.selectProject(A);
  const detail=await f.owner.detail(A,trade,signal());
  return {...f,detail};
}

test('Telegram history uses only the validated detail, selected event and scoped GET',async t=>{
  const {owner,detail,state,calls}=await opened(t);
  const start=calls.length;
  await assert.rejects(owner.telegramForDetail({...detail},invoice,signal()));
  await assert.rejects(owner.telegramForDetail(detail,'other',signal()));
  await assert.rejects(owner.telegramForDetail(detail,invoice,AbortSignal.abort()));
  assert.equal(calls.length,start);
  const evidence=counts(invoice,{captured:9,intent_only:1,pending:1,leased:1,sending:1,retry:1,
    unknown:1,provider_acknowledged:1,failed:1,revoked:1,expired_leases:2});
  state.delivery=({ok,path})=>ok(path===deliveryPath(invoice)?evidence:counts(payment));
  const {event,...expected}=evidence;
  const value=await owner.telegramForDetail(detail,invoice,signal());
  assert.deepEqual(value,expected);
  assert.ok(Object.isFrozen(value));
  assert.equal((await owner.telegramForDetail(detail,payment,signal())).captured,0);
  const confirm=['/api/auth/info','/runtime'];
  const read=kind=>[...confirm,deliveryPath(kind),...confirm,...confirm];
  assert.deepEqual(calls.slice(start),[...read(invoice),...read(payment)]);
  assert.equal(detail.delivery,'not_started');
  assert.ok(owner.checkoutForDetail(detail).current());
});

test('Telegram missing route, empty result, failure and inconsistent event stay distinct',async t=>{
  const {owner,detail,state}=await opened(t);
  const read=()=>owner.telegramForDetail(detail,invoice,signal());
  state.delivery=({path})=>Object.defineProperties(new Response('Not Found',{status:404}),
    {type:{value:'basic'},url:{value:origin+path}});
  assert.equal(await read(),null);
  state.delivery=({ok})=>ok(counts(invoice));
  assert.equal((await read()).captured,0);
  for(const status of [403,429,503]){
    state.delivery=({send})=>send({code:status},status);
    await assert.rejects(read());
  }
  for(const data of [counts(payment),counts(invoice,{captured:1}),counts(invoice,{expired_leases:1}),
    counts(invoice,{captured:17,sending:17}),counts(invoice,{extra:1})]){
    state.delivery=({ok})=>ok(data);
    await assert.rejects(read());
  }
  state.delivery=({ok})=>ok(counts(invoice,{captured:1,unknown:1}));
  assert.equal((await read()).unknown,1);
});

test('Telegram results cannot survive abort, project A/B/A or logout',async t=>{
  for(const action of ['cancel','switch','logout']){
    const {owner,detail,state,calls}=await opened(t);
    const controller=new AbortController();
    const started=Promise.withResolvers(),release=Promise.withResolvers();
    state.delivery=async({ok,init})=>{
      started.resolve(init.signal);
      await release.promise;
      return ok(counts(invoice,{captured:1,retry:1}));
    };
    const pending=owner.telegramForDetail(detail,invoice,controller.signal);
    const rejected=assert.rejects(pending);
    const inFlight=await started.promise;
    if(action==='cancel'){
      controller.abort();
      assert.equal(inFlight.aborted,true);
    }else if(action==='switch'){
      owner.selectProject(B);
      owner.selectProject(A);
    }else await owner.logout();
    release.resolve();
    await rejected;
    if(action!=='cancel'){
      const before=calls.length;
      await assert.rejects(owner.telegramForDetail(detail,payment,signal()));
      assert.equal(calls.length,before);
    }
  }
});

test('A05: an open Waiting detail loses checkout actions but not its saved status at the UTC deadline',async t=>{
  t.mock.timers.enable({apis:['setTimeout']});
  const {owner,state,calls,enter}=fixture();
  t.after(()=>owner.dispose());
  state.expiresAt='2026-12-12T10:15:00.123456Z';
  state.now=Date.parse('2026-12-12T10:15:00.122Z');
  await enter();owner.selectProject(A);
  const detail=await owner.detail(A,trade,signal()),access=owner.checkoutForDetail(detail);
  const turn=new AbortController(),prev=new AbortController();
  let withdrawn=0;
  access.watchDeadline(prev.signal,()=>assert.fail('unmounted turn'));
  prev.abort();
  access.watchDeadline(turn.signal,()=>{withdrawn++;turn.abort()});
  state.now++;t.mock.timers.tick(1);
  assert.equal(withdrawn,0);
  assert.equal(await access.read(turn.signal),checkout+'/pay/checkout/'+trade);

  // Deadline passes during the session confirmation. Even if a suspended tab's
  // timer has not fired, neither a late response nor a new gesture may act.
  const outputs=[],selected=()=>true;
  const previous=calls.length;
  const open=withCurrentCheckoutHref(access,turn.signal,selected,href=>outputs.push(href));
  assert.deepEqual(calls.slice(previous),['/api/auth/info']);
  state.now++;
  assert.equal(await open,false);
  assert.equal(await copyCurrentCheckoutHref(access,turn.signal,selected,
    {writeText:async text=>outputs.push(text)},undefined),false);
  t.mock.timers.tick(1);
  assert.equal(withdrawn,1);
  assert.ok(turn.signal.aborted);
  assert.deepEqual(outputs,[]);
  assert.equal(detail.payment,'waiting');
  assert.equal(detail.expiresAt,state.expiresAt);
  state.now-=1000;
  assert.equal(await owner.checkoutForDetail(detail).read(signal()),undefined);
  // The in-flight order read confirms its scope before and after the GET,
  // then the share action confirms again. A late gesture sends no new GET.
  const probe=['/api/auth/info','/runtime'];
  assert.deepEqual(calls.slice(previous),[...probe,'/api/admin/projects/'+A+'/orders/'+trade,...probe,...probe]);
});

const bnbHistoryWire={trade_type:'bsc.bnb',network:'bsc',crypto:'BNB',chain_id:56,token_contract:null,
  decimals:18,amount:'0.01',amount_raw:'10000000000000000'};
const bnbHistoryPath='/api/admin/projects/'+A+'/orders/'+trade;
const bnbCheckoutHref=checkout+'/pay/checkout/'+trade;

test('A05: BNB history permits only exact waiting terms after every fresh authenticated read',async t=>{
  const {owner,state,calls,ctx,enter}=fixture();
  t.after(()=>owner.dispose());
  await enter();owner.selectProject(A);
  ctx.href=origin+'/login#/orders/'+A+'/'+trade;
  state.issuedMethod=bnbHistoryWire;
  const original=await owner.detail(A,trade,signal()), access=owner.checkoutForDetail(original);
  assert.equal(owner.checkoutForDetail({...original}),undefined);
  assert.equal(owner.checkoutForInvoiceDetail(original),undefined);
  const writes=[];
  const start=calls.length;
  assert.equal(await access.read(signal()),bnbCheckoutHref);
  assert.equal(await withCurrentCheckoutHref(access,signal(),()=>true,href=>writes.push(href)),true);
  assert.equal(await copyCurrentCheckoutHref(access,signal(),()=>true,{writeText:async href=>writes.push(href)},undefined),true);
  assert.deepEqual(writes,[bnbCheckoutHref,bnbCheckoutHref]);
  assert.deepEqual(calls.slice(start).filter(path=>path.includes('/orders/')),[bnbHistoryPath,bnbHistoryPath,bnbHistoryPath]);
  assert.ok(!calls.some(path=>path.endsWith('/payments')));

  for(const changed of [
    {project_id:B}, {trade_id:'order0000000000002'}, {external_order_id:'other-reference'},
    {checkout_url:null}, {checkout_url:'https://elsewhere.example.org/pay/checkout/'+trade},
    {money:'4.83'}, {amount:'0.02',amount_raw:'20000000000000000'},
    {address:'0x'+'b'.repeat(40)}, {created_at:'2026-12-12T10:02:00Z'}, {expires_at:'2026-12-12T10:25:00Z'},
    {payment_state:'expired'}, {payment_state:'paid',delivery_state:'pending',tx_hash:'0x'+'f'.repeat(64)},
  ]){
    state.detailFields=undefined;
    const freshAccess=owner.checkoutForDetail(await owner.detail(A,trade,signal()));
    state.detailFields=changed;
    assert.equal(await freshAccess.read(signal()),undefined,JSON.stringify(changed));
    if(changed.payment_state==='paid'){
      state.detailFields=undefined;
      assert.equal(await freshAccess.read(signal()),undefined,'waiting cannot re-enable a withdrawn proof');
    }
  }
  state.detailFields={address:'0xbb4cdb9cbd36b01bd1cbaebf2de08d9173bc095c'};
  assert.equal(owner.checkoutForDetail(await owner.detail(A,trade,signal())),undefined);
  state.detailFields={checkout_url:null};
  assert.equal(owner.checkoutForDetail(await owner.detail(A,trade,signal())),undefined);
});

test('A05: late BNB reads cannot survive project change, logout, abort, route change, or deadline',async t=>{
  for(const action of ['project','logout','abort','route','deadline']){
    const {owner,state,calls,ctx,enter}=fixture();
    t.after(()=>owner.dispose());
    await enter();owner.selectProject(A);
    state.issuedMethod=bnbHistoryWire;
    const access=owner.checkoutForDetail(await owner.detail(A,trade,signal()));
    const turn=new AbortController();
    let release;
    state.hold=new Promise(resolve=>{release=resolve});
    const opened=[],start=calls.length;
    const pending=withCurrentCheckoutHref(access,turn.signal,()=>true,href=>opened.push(href));
    for(let i=0;i<20&&!calls.slice(start).includes(bnbHistoryPath);i++)await new Promise(resolve=>setImmediate(resolve));
    assert.ok(calls.slice(start).includes(bnbHistoryPath),action);
    if(action==='project'){owner.selectProject(B);owner.selectProject(A)}
    if(action==='logout')await owner.logout();
    if(action==='abort')turn.abort();
    if(action==='route')ctx.href=origin+'/login#/overview';
    if(action==='deadline')state.now=Date.parse(state.expiresAt);
    release();
    assert.equal(await pending,false,action);
    assert.deepEqual(opened,[]);
  }
});

test('A05: BTC and LTC links defer to the fresh detail even after the local deadline',async t=>{
  for(const [rail,asset,address] of [
    ['bitcoin','BTC','bcrt1qw508d6qejxtdg4y5r3zarvary0c5xw7kygt080'],
    ['litecoin','LTC','rltc1qw508d6qejxtdg4y5r3zarvary0c5xw7k693xs3']
  ]){
    const {owner,state,calls,enter}=fixture();
    t.after(()=>owner.dispose());
    const href=checkout+'/pay/checkout/'+trade;
    state.utxo={trade_type:rail+'.'+asset.toLowerCase(),payment_contract:rail+'-v1',
      network:rail+':regtest',crypto:asset,decimals:8,fiat:'USD',money:'1.00',rate:'100000',
      amount:'0.00001001',amount_raw:'1001',address,address_raw:'0014751e76e8199196d454941c45d1b3a323f1433bd6',
      payment_url:href,confirmations:0,required_confirmations:2,issue:''};
    await enter();owner.selectProject(A);
    const detail=await owner.detail(A,trade,signal()),access=owner.checkoutForDetail(detail);
    assert.equal(detail[rail].network,rail+':regtest');
    state.now=Date.parse(state.expiresAt)+1;
    const turn=new AbortController();
    access.watchDeadline(turn.signal,()=>assert.fail('local UTXO cutoff'));
    const start=calls.length,opened=[];
    assert.equal(await access.read(turn.signal),href);
    state.utxo.confirmations=1;
    assert.equal(await withCurrentCheckoutHref(access,turn.signal,()=>true,url=>opened.push(url)),false);
    const path='/api/admin/projects/'+A+'/orders/'+trade;
    assert.deepEqual(calls.slice(start).filter(p=>p.includes('/orders')),[path,path]);
    assert.deepEqual(opened,[]);
    turn.abort();
  }
});

test('A05: a paid receipt rereads the same authenticated details and never admits substitute terms',async t=>{
  const {owner,state,calls,enter}=fixture();
  t.after(()=>owner.dispose());
  state.savedBSC={txHash:'0x'+'b'.repeat(64)};
  await enter();owner.selectProject(A);
  const path='/api/admin/projects/'+A+'/orders/'+trade;
  const href=checkout+'/pay/checkout/'+trade;
  const detail=await owner.detail(A,trade,signal()),receipt=owner.checkoutForDetail(detail);
  assert.ok(receipt);
  assert.equal(owner.checkoutForDetail({...detail}),undefined);
  assert.equal(owner.checkoutForInvoiceDetail(detail),undefined);
  state.now=Date.parse(state.expiresAt)+10_000;
  const first=calls.length;
  assert.equal(await receipt.read(signal()),href);
  assert.deepEqual(calls.slice(first).filter(p=>p.includes('/orders')),[path]);
  for(const changed of [
    {project_id:B}, {trade_id:'order0000000000002'},
    {checkout_url:'https://other.example.org/pay/checkout/'+trade}, {checkout_url:null},
    {external_order_id:'another-reference'}, {money:'4.83'}, {amount:'4.82'}, {address:'0x'+'c'.repeat(40)},
    {tx_hash:'0x'+'a'.repeat(64)}, {tx_hash:null}, {expires_at:'2026-12-12T10:16:00Z'},
    {payment_state:'waiting',delivery_state:'not_started',tx_hash:null},
    {payment_state:'expired',delivery_state:'not_started',tx_hash:null},
    {payment_state:'cancelled',delivery_state:'not_started',tx_hash:null},
  ]){
    state.detailFields=changed;
    assert.equal(await receipt.read(signal()),undefined,JSON.stringify(changed));
  }
  state.detailFields={delivery_state:'acknowledged'};
  assert.equal(await receipt.read(signal()),href);
  state.detailFields={tx_hash:null};
  assert.equal(owner.checkoutForDetail(await owner.detail(A,trade,signal())),undefined);
  const released=Promise.withResolvers();
  state.hold=released.promise;
  state.detailFields=undefined;
  const pending=receipt.read(signal());
  await new Promise(resolve=>setImmediate(resolve));
  owner.selectProject(B);
  owner.selectProject(A);
  released.resolve();
  assert.equal(await pending,undefined);
  assert.equal(owner.checkoutForDetail(detail),undefined);
});

test('A05: BTC and LTC receipts require a booked effect and verified depth on both reads',async t=>{
  for(const [rail,asset,address] of [
    ['bitcoin','BTC','bcrt1qw508d6qejxtdg4y5r3zarvary0c5xw7kygt080'],
    ['litecoin','LTC','rltc1qw508d6qejxtdg4y5r3zarvary0c5xw7k693xs3']
  ]){
    const {owner,state,enter}=fixture();
    t.after(()=>owner.dispose());
    const href=checkout+'/pay/checkout/'+trade;
    state.utxo={trade_type:rail+'.'+asset.toLowerCase(),payment_contract:rail+'-v1',
      network:rail+':regtest',crypto:asset,decimals:8,fiat:'USD',money:'1.00',rate:'100000',
      amount:'0.00001001',amount_raw:'1001',address,address_raw:'0014751e76e8199196d454941c45d1b3a323f1433bd6',
      payment_url:href,confirmations:2,required_confirmations:2,issue:''};
    state.detailFields={payment_state:'paid',delivery_state:'retry',tx_hash:'b'.repeat(64)};
    await enter();owner.selectProject(A);
    const detail=await owner.detail(A,trade,signal()),receipt=owner.checkoutForDetail(detail);
    assert.ok(receipt);
    assert.equal(detail.checkoutURL,null);
    assert.equal(await receipt.read(signal()),href);
    state.utxo.confirmations=3;
    assert.equal(await receipt.read(signal()),href);
    state.utxo.rate='100001';
    assert.equal(await receipt.read(signal()),undefined);
    state.utxo.rate='100000';
    state.utxo.issue='reorg';
    assert.equal(await receipt.read(signal()),undefined);
    assert.equal(owner.checkoutForDetail(await owner.detail(A,trade,signal())),undefined);
    state.utxo.issue='';
    state.utxo.confirmations=1;
    assert.equal(await receipt.read(signal()),undefined);
  }
});

test('A05: retry time is disclosed only for the same paid order and authorized diagnostics',async t=>{
  const {owner,state,calls,enter}=fixture();
  t.after(()=>owner.dispose());
  state.savedBSC={txHash:'0x'+'b'.repeat(64)};
  const retry='2026-12-12T10:12:00.123456Z';
  state.diagnostics={trade_id:trade,method:'usdt.bep20',payment_state:'paid',issued_at:'2026-12-12T10:01:00Z',
    expires_at:state.expiresAt,booking_state:'recorded',inclusion:{state:'recorded',included_at:'2026-12-12T10:02:00Z'},
    callback:{event_id:'a'.repeat(64),state:'retry',claim_count:1,last_recorded_failure:'transport_error',scheduled_retry_at:retry}};
  await enter();owner.selectProject(A);
  const detail=await owner.detail(A,trade,signal());
  assert.equal(await owner.webhookRetryForDetail(detail,signal()),retry);
  assert.ok(calls.includes('/api/admin/projects/'+A+'/orders/'+trade+'/diagnostics'));
  assert.equal(await owner.webhookRetryForDetail({...detail},signal()),undefined);
  state.diagnostics.trade_id='order0000000000002';
  assert.equal(await owner.webhookRetryForDetail(detail,signal()),undefined);
  owner.selectProject(B);
  const before=calls.length;
  assert.equal(await owner.webhookRetryForDetail(detail,signal()),undefined);
  assert.equal(calls.length,before);
});

test('Owner locale follows ordinary login, scoped order and Settings choice across a same-tab reload',async t=>{
  const {owner,calls,ctx,enter}=fixture();
  t.after(()=>owner.dispose());
  const tab=new Map(), key='huetix.owner.appearance.v1';
  const storage=()=>({
    getItem:name=>tab.get(name)??null,
    setItem:(name,value)=>{assert.equal(name,key);tab.set(name,value)},
  });
  assert.deepEqual(languageKeys,['ru','en','zh-Hans']);
  assert.deepEqual(languageKeys.map(lang=>languageNames[lang]),['Русский','English','简体中文']);
  assert.equal(normalizeSupportedLocale('zh-CN'),'zh-Hans');
  assert.equal(normalizeSupportedLocale('zh-Hans-SG'),'zh-Hans');
  for(const alias of ['zh-TW','zh-HK','zh-Hant','zh','ja-JP',null])assert.equal(normalizeSupportedLocale(alias),undefined);
  assert.deepEqual(readOwnerAppearance(()=>{throw new Error('blocked')}),{lang:visitorLocale(),dark:true});

  // Existing appearance schema, with a stock-compatible persisted locale alias.
  tab.set(key,'{"lang":"en-US","theme":"light"}');
  let appearance=readOwnerAppearance(storage);
  assert.deepEqual(appearance,{lang:'en',dark:false});
  await owner.restore();
  await owner.login('owner','wrong');
  assert.equal(owner.getSnapshot().problem,'invalid');
  appearance=changeOwnerLanguage(appearance,'zh-CN');
  assert.equal(loginLabels[appearance.lang].invalid,'用户名或密码错误');
  saveOwnerAppearance(appearance,storage);
  assert.equal(tab.get(key),'{"lang":"zh-Hans","theme":"light"}');
  await enter();
  owner.selectProject(A);
  const order=await owner.detail(A,trade,signal());
  assert.equal(order.amount,'4.820000000000000001');
  assert.deepEqual(readOwnerAppearance(storage),appearance);
  const authority=owner.getSnapshot(), callCount=calls.length;
  ctx.href=origin+'/login#/settings';
  for(const [lang,orders,settings,rateLimited] of [
    ['ru','Заказы','Настройки Huetix','Слишком много попыток. Повторите позже.'],
    ['en','Orders','Huetix settings','Too many attempts. Try again later.'],
    ['zh-Hans','订单','Huetix 设置','尝试次数过多，请稍后再试。'],
  ]){
    appearance=changeOwnerLanguage(appearance,lang);
    saveOwnerAppearance(appearance,storage);
    assert.deepEqual(readOwnerAppearance(storage),{lang,dark:false});
    assert.equal(labels[lang].orders,orders);
    assert.equal(installationLabels[lang].title,settings);
    assert.equal(loginLabels[lang].limited,rateLimited);
    for(const catalog of [labels,installationLabels,loginLabels])
      assert.deepEqual(Object.keys(catalog[lang]).sort(),Object.keys(catalog.en).sort());
  }
  assert.equal(changeOwnerLanguage(appearance,'zh-TW'),appearance);
  assert.equal(calls.length,callCount);
  assert.equal(owner.getSnapshot(),authority);
  ctx.href=origin+'/login#/orders';
  assert.deepEqual(await owner.detail(A,trade,signal()),order);
});

test('Saved project-scoped paid BSC USDT references admit a linked effect only',async t=>{
  const {owner,state,calls,enter}=fixture();
  t.after(()=>owner.dispose());
  await enter();
  owner.selectProject(A);
  const txHash='0x'+'7'.repeat(64);
  state.savedBSC={txHash};
  const page=await owner.list(A,undefined,signal());
  const tradeID=page.orders[0].tradeID;
  const detail=await owner.detail(A,tradeID,signal());
  const ref=owner.paidBSCReferenceForDetail(A,tradeID,detail);
  assert.deepEqual([ref.address,ref.amount,ref.txHash],['0x'+'d'.repeat(40),'4.820000000000000001',txHash]);
  assert.equal(ref.current(),true);
  const opened=[],open=(...args)=>opened.push(args);
  assert.equal(ref.openExplorer('address',open),true);
  assert.equal(ref.openExplorer('transaction',open),true);
  assert.equal(ref.openExplorer('anything-else',open),false);
  assert.deepEqual(opened,[
    ['https://bscscan.com/address/0x'+'d'.repeat(40),'_blank','noopener,noreferrer'],
    ['https://bscscan.com/tx/'+txHash,'_blank','noopener,noreferrer']
  ]);
  assert.equal(owner.paidBSCReferenceForDetail(B,tradeID,detail),undefined);
  assert.equal(owner.paidBSCReferenceForDetail(A,'order000000000002',detail),undefined);
  assert.equal(owner.paidBSCReferenceForDetail(A,tradeID,{...detail}),undefined);
  for(const hash of [null,'0x'+'0'.repeat(64),'https://example.invalid/tx/invalid']){
    state.savedBSC={txHash:hash};
    const shown=await owner.detail(A,tradeID,signal()).catch(()=>undefined);
    assert.equal(shown&&owner.paidBSCReferenceForDetail(A,tradeID,shown),undefined);
  }
  delete state.savedBSC;
  assert.equal(owner.paidBSCReferenceForDetail(A,tradeID,await owner.detail(A,tradeID,signal())),undefined);
  // An already retained action is inert even before React removes either link.
  owner.selectProject(B);
  assert.equal(ref.current(),false);
  assert.equal(ref.openExplorer('transaction',open),false);
  owner.selectProject(A);
  assert.equal(ref.current(),false);
  assert.equal(ref.openExplorer('address',open),false);
  await owner.logout();
  assert.equal(ref.current(),false);
  assert.equal(ref.openExplorer('transaction',open),false);
  assert.equal(opened.length,2);
  assert.equal(calls.filter(path=>path==='/api/auth/login').length,1);
  assert.equal(calls.filter(path=>path==='/api/auth/logout').length,1);
});

test('A06: latest ordinary saved receipt permits only a fresh same-project checkout copy',async t=>{
  const {owner,state,calls,ctx,enter}=fixture();
  t.after(()=>owner.dispose());
  await enter();owner.selectProject(A);ctx.href=origin+'/login#/orders/create';
  state.issue={count:0};
  const lease=owner.ordinaryInvoice(A);
  assert.equal((await lease.issue('reference-1','4.821',signal())).kind,'invalid');
  assert.equal(state.issue.count,0);
  const saved=await lease.issue('reference-1','4,82',signal());
  assert.equal(saved.kind,'saved');
  const detail='/api/admin/projects/'+A+'/orders/'+trade;
  const target=checkout+'/pay/checkout/'+trade, copies=[];
  const copy=(access,select=()=>true)=>copyCurrentCheckoutHref(access,signal(),select,
    {writeText:async value=>copies.push(value)},undefined);
  const before=calls.length;
  assert.equal(await copy(owner.checkoutForInvoiceDetail(saved.detail)),true);
  assert.deepEqual(calls.slice(before).filter(s=>s.includes('/orders/')),[detail]);
  assert.deepEqual(copies,[target]);
  assert.equal((await lease.issue('reference-1','4.82',signal())).kind,'unconfirmed');
  assert.equal(state.issue.count,1);

  const access=owner.checkoutForInvoiceDetail(saved.detail);
  let unblock;
  state.hold=new Promise(resolve=>{unblock=resolve});
  const revoke=copy(access);
  for(let turns=0;turns<20&&calls.filter(s=>s===detail).length<3;turns++)await new Promise(resolve=>setImmediate(resolve));
  assert.equal(calls.filter(s=>s===detail).length,3,'fresh detail must be in flight');
  owner.selectProject(B);unblock();
  assert.equal(await revoke,false);
  assert.deepEqual(copies,[target]);
  assert.equal(state.issue.count,1);
});

test('A06: uncertain Create is reconciled by reference without resend; expired receipt cannot be copied',async t=>{
  const {owner,state,calls,ctx,enter}=fixture();
  t.after(()=>owner.dispose());
  await enter();owner.selectProject(A);ctx.href=origin+'/login#/orders/create';
  state.issue={count:0,uncertain:true,found:false};
  const lease=owner.ordinaryInvoice(A);
  assert.equal((await lease.issue('reference-1','4.82',signal())).kind,'unconfirmed');
  assert.equal((await lease.reconcile('reference-1','4.82',signal())).kind,'unconfirmed');
  assert.equal((await lease.issue('reference-1','4.82',signal())).kind,'unconfirmed');
  state.issue.found=true;
  const saved=await lease.reconcile('reference-1','4.82',signal());
  assert.equal(saved.kind,'saved');
  assert.equal(saved.detail.projectID,A);
  assert.equal(calls.filter(s=>s.endsWith('/order-evidence?external_order_id=reference-1')).length,2);
  assert.equal(state.issue.count,1);
  const access=owner.checkoutForInvoiceDetail(saved.detail);
  state.now=Date.parse(state.expiresAt);
  assert.equal(await copyCurrentCheckoutHref(access,signal(),()=>true,
    {writeText:async()=>assert.fail('expired link was written')},undefined),false);
  assert.equal(state.issue.count,1);
});

test('A06: a definite unavailable method allows another choice; only same-method readback enables checkout',async t=>{
  const {owner,state,ctx,enter}=fixture();
  t.after(()=>owner.dispose());
  await enter();owner.selectProject(A);ctx.href=origin+'/login#/orders/create';
  state.issue={count:0,notReady:true,methodFields:{trade_type:'usdt.trc20',payment_contract:'tron-amount-v1'}};
  const lease=owner.ordinaryInvoice(A);
  assert.equal((await lease.issue('reference-1','4.82',signal(),'usdt.trc20')).kind,'not-ready');
  assert.equal(state.issue.count,1);

  state.issue.notReady=false;
  state.issue.methodFields={trade_type:'bsc.bnb'};
  state.issuedMethod={trade_type:'bsc.bnb',network:'bsc',crypto:'BNB',chain_id:56,token_contract:null,
    decimals:18,amount:'0.01',amount_raw:'10000000000000000'};
  const saved=await lease.issue('reference-1','4.82',signal(),'bsc.bnb');
  assert.equal(saved.kind,'saved');
  const access=owner.checkoutForInvoiceDetail(saved.detail);
  assert.equal(await access.read(signal()),checkout+'/pay/checkout/'+trade);
  state.issue.found=true;
  state.issue.evidenceMethod={trade_type:'bsc.bnb'};
  const reconciled=await lease.reconcile('reference-1','4.82',signal(),'bsc.bnb');
  assert.equal(reconciled.kind,'saved');
  assert.equal(owner.checkoutForInvoiceDetail(reconciled.detail),undefined);
  assert.equal(owner.checkoutForDetail(reconciled.detail),undefined);
  const history=await owner.detail(A,trade,signal());
  assert.equal(owner.checkoutForInvoiceDetail(history),undefined);
  assert.equal(owner.checkoutForDetail(history),undefined);
  state.issuedMethod=undefined;
  assert.equal(await access.read(signal()),undefined);
  assert.equal(state.issue.count,2);
});

test('Huetix BSC settings keep the shared RPC write-only and require project-scoped revision readback',async t=>{
  const {owner,state,ctx,enter}=fixture();
  t.after(()=>owner.dispose());
  await enter();
  owner.selectProject(A);
  ctx.href=origin+'/login#/projects';
  const lease=owner.projectSettings(A);
  state.bsc={writes:0,value:{project_id:A,revision:0,configured:false,
    usdt_enabled:true,bnb_enabled:false,bnb_available:true,bnb_ready:false}};
  const defaults=await lease.bscSettings(signal());
  assert.equal(defaults.configured,false);
  assert.equal(defaults.usdtEnabled,true);
  for(const rpc_url of ['http://rpc.example.org','https://127.0.0.1/key','https://[::1]/api','https://rpc.internal/key']){
    await assert.rejects(()=>lease.setBSCSettings({revision:0,rpc_url},signal()),{kind:'invalid'});
  }
  await assert.rejects(()=>lease.setBSCSettings({revision:0,usdt_enabled:false,bnb_enabled:true},signal()),{kind:'invalid'});
  assert.equal(state.bsc.writes,0);

  const change={revision:0,rpc_url:'https://rpc.example.org/synthetic-token'};
  state.bsc.expected=change;
  state.bsc.suppressWrite=true;
  await assert.rejects(()=>lease.setBSCSettings(change,signal()),{kind:'uncertain'});
  state.bsc.suppressWrite=false;
  const saved=await lease.setBSCSettings(change,signal());
  assert.equal(saved.configured,true);
  assert.equal(saved.revision,1);
  assert.ok(!JSON.stringify(saved).includes('synthetic-token'));
  await assert.rejects(()=>lease.setBSCSettings(change,signal()),{kind:'conflict'});

  state.bsc.expected={revision:1,usdt_enabled:false};
  assert.equal((await lease.setBSCSettings(state.bsc.expected,signal())).usdtEnabled,false);
  state.bsc.expected={revision:2,bnb_enabled:true};
  const enabled=await lease.setBSCSettings(state.bsc.expected,signal());
  assert.equal(enabled.bnbEnabled,true);
  assert.equal(enabled.bnbReady,false);

  state.bsc.value.rpc_url=change.rpc_url;
  await assert.rejects(()=>lease.bscSettings(signal()),{kind:'unavailable'});
  delete state.bsc.value.rpc_url;
  owner.selectProject(B);
  await assert.rejects(()=>lease.bscSettings(signal()),{kind:'denied'});
});

test('Huetix automatic receiver uses the exact rail, flags and limits under the selected project',async t=>{
  const {owner,state,ctx,enter}=fixture();
  t.after(()=>owner.dispose());
  await enter();
  owner.selectProject(A);
  ctx.href=origin+'/login#/projects';
  const lease=owner.projectSettings(A);
  for(const rail of ['bitcoin','litecoin']){
    const address=mainnetAddresses[rail], maximum=rail==='bitcoin'?'2100000000000000':'8400000000000000';
    const confirmations=rail==='bitcoin'?3:6;
    state.automatic={rail,writes:0,value:{project_id:A,network:rail+':main',address:'',callback_version:1,
      enabled:false,minimum:'294',maximum,confirmations,rate_usd:'',observed_at:'',watching:false,ready:false,revision:0}};
    const defaults=await lease.automaticReceiver(rail,signal());
    const input={address,callbackVersion:1,enabled:true,minimum:'500',maximum:'1000000',confirmations,revision:0};
    state.automatic.expected={address,callback_version:1,enabled:true,minimum:'500',maximum:'1000000',confirmations,revision:0};
    assert.equal(defaults.network,rail+':main');
    await assert.rejects(()=>lease.setAutomaticReceiver(rail,{...input,minimum:'1e3'},signal()),{kind:'invalid'});
    assert.equal(state.automatic.writes,0);
    state.automatic.suppressWrite=true;
    await assert.rejects(()=>lease.setAutomaticReceiver(rail,input,signal()),{kind:'uncertain'});
    state.automatic.suppressWrite=false;
    const saved=await lease.setAutomaticReceiver(rail,input,signal());
    assert.equal(saved.address,address);
    assert.equal(saved.enabled,true);
    assert.equal(saved.revision,1);
    assert.equal(saved.ready,false);
  }
  owner.selectProject(B);
  await assert.rejects(()=>lease.automaticReceiver('bitcoin',signal()),{kind:'denied'});
});

test('Huetix BTC and LTC invoices use exact method contracts and share only while the chain permits payment',async t=>{
  for(const [rail,asset] of [['bitcoin','BTC'],['litecoin','LTC']]){
    const {owner,state,ctx,enter}=fixture();
    t.after(()=>owner.dispose());
    await enter();
    owner.selectProject(A);
    ctx.href=origin+'/login#/orders/create';
    const method=rail+'.'+asset.toLowerCase();
    const payment_contract=rail+'-v1';
    const href=checkout+'/pay/checkout/'+trade;
    state.utxo={trade_type:method,payment_contract,network:rail+':main',crypto:asset,decimals:8,fiat:'USD',
      money:'4.82',rate:'48000',amount:'0.00010042',amount_raw:'10042',address:mainnetAddresses[rail],
      address_raw:'0014751e76e8199196d454941c45d1b3a323f1433bd6',payment_url:href,confirmations:0,required_confirmations:3,issue:''};
    state.issue={count:0,utxo:true,found:true,methodFields:{trade_type:method,payment_contract}};
    const lease=owner.ordinaryInvoice(A);
    const saved=await lease.issue('reference-1','4.82',signal(),method);
    assert.equal(saved.kind,'saved');
    const access=owner.checkoutForInvoiceDetail(saved.detail);
    state.now=Date.parse(state.expiresAt)+1;
    assert.equal(await access.read(signal()),href);
    assert.equal((await lease.reconcile('reference-1','4.82',signal(),method)).kind,'saved');
    state.utxo.confirmations=1;
    assert.equal(await access.read(signal()),undefined);
    assert.equal(state.issue.count,1);
  }
});

test('first visit follows the primary browser locale without broadening the stored preference schema',()=>{
  for(const tag of ['ru','ru-RU','be-BY','en-KZ','hy-AM','az-Latn-AZ','ky','ro-MD','uz-Cyrl-UZ','tg-TJ','tk-TM'])
    assert.equal(visitorLocale([tag,'en']),'ru',tag);
  for(const tag of ['zh','zh-CN','zh-Hant','zh-TW','zh-Hans-SG','en-CN'])
    assert.equal(visitorLocale([tag]),'zh-Hans',tag);
  for(const tag of ['de-DE','en-US','ja-JP','fr-CA','ko','pt-BR'])
    assert.equal(visitorLocale([tag,'ru','zh-CN'],'UTC'),'en',tag);
  assert.equal(visitorLocale(['bad value','zh-CN']),'zh-Hans');
  assert.equal(visitorLocale([],'UTC'),'en');
});

test('unconfigured visitors with a generic locale can use a local time zone without a location request',()=>{
  for(const zone of ['Europe/Moscow','Asia/Almaty','Asia/Bishkek','Asia/Tashkent','Asia/Yerevan','Europe/Chisinau'])
    assert.equal(visitorLocale(['en-US'],zone),'ru');
  for(const zone of ['Asia/Shanghai','Asia/Urumqi'])assert.equal(visitorLocale(['en'],zone),'zh-Hans');
  assert.equal(visitorLocale(['en-US'],'America/New_York'),'en');
  assert.equal(visitorLocale(['ru-RU'],'Asia/Shanghai'),'ru');
  assert.equal(visitorLocale(['zh-Hans'],'Europe/Moscow'),'zh-Hans');
});

test('one tab serializes reports and never dispatches a queued read after losing its project',async t=>{
  const {owner,state,ctx,enter}=fixture();
  t.after(()=>owner.dispose());
  await enter();
  ctx.href=origin+'/login#/overview';
  const range={from:'2026-11-02',to:'2026-11-03'};
  let release;
  const hold=()=>new Promise(resolve=>{release=resolve});
  let blocked=hold(),active=0;
  const dispatched=[];
  state.report=async({path,init,ok})=>{
    dispatched.push(path);
    assert.equal(++active,1);
    await blocked;
    active--;
    return ok(init.body?JSON.parse(init.body):{waiting:'0'});
  };
  const first=owner.workspace('overview',signal(),range),second=owner.workspace('overview-activity',signal());
  assert.deepEqual(dispatched,['/api/admin/workspace/overview']);
  release();
  assert.deepEqual(await first,range);
  assert.deepEqual(await second,{waiting:'0'});
  assert.equal(dispatched.length,2);
  ctx.href=origin+'/login#/projects/report';
  owner.selectProject(A);
  await assert.rejects(owner.workspace('overview',signal(),range));
  await assert.rejects(owner.workspace('overview',signal(),{...range,project:B}));
  assert.equal(dispatched.length,2);
  blocked=hold();
  const selected={...range,project:A};
  const started=owner.workspace('overview',signal(),selected);
  const waiting=owner.workspace('overview',signal(),selected);
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(dispatched.length,3);
  owner.selectProject(B);
  release();
  await Promise.all([assert.rejects(started),assert.rejects(waiting)]);
  assert.equal(dispatched.length,3);
  const next={...range,project:B};
  assert.deepEqual(await owner.workspace('overview',signal(),next),next);
});
