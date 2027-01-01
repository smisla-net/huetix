// Reference timings: static/checkout/official/tests/ton-expiry-polling.fixture.mjs.
// Use the normal reader and DTO validators, no network, wall-time sleeps or payment APIs.
import assert from 'node:assert/strict';
import test from 'node:test';
import {paymentPayload} from '../invoice.ts';
import {startBuyer} from '../reader.ts';
import {id,gram,jetton,trx,trc,bnb} from './rail-data.mjs';

const origin='https://checkout.invalid';
const fallback=()=>{throw Error('unexpected timer')};

async function scenario(row,age,run,status=1) {
  const before=Date.now;
  const expires=row.expires_at_ms??row.expired_at*1000;
  const start=expires+age;
  const timers=new Map(),calls=[],views=[];
  let next=1,elapsed=0,shift=0;
  let wire={...row,status},busy=null,gate=null;
  const now=()=>start+elapsed+shift;
  function add(callback,ms,period=0) {
    assert.ok(typeof callback==='function' && ms>0);
    const key=next++;
    timers.set(key,{callback,period,at:elapsed+ms});
    return key;
  }
  function clear(key){timers.delete(key)}
  async function settle(){
    if(busy&&!gate)await busy.promise;
  }
  async function advance(ms,skip=false) {
    const target=elapsed+ms;
    for(;;){
      const [key,task]=[...timers].sort(([,a],[,b])=>a.at-b.at)[0]??[];
      if(!task || task.at>target) break;
      elapsed=skip?target:task.at;
      if(task.period) task.at+=task.period*(1+Math.floor((elapsed-task.at)/task.period));
      else timers.delete(key);
      task.callback();
      await settle();
    }
    elapsed=target;
  }
  const browser=Object.assign(new EventTarget(),{
    document:Object.assign(new EventTarget(),{hidden:false}),
    location:new URL(origin+'/pay/checkout/'+id),history:{state:{},replaceState(s){this.state=s}},
    setTimeout:(fn,t)=>add(fn,t),setInterval:(fn,t)=>add(fn,t,t),clearTimeout:clear,clearInterval:clear,
    async fetch(url,init) {
      assert.equal(busy,null,'no overlap');
      assert.equal(url,origin+'/api/v1/pay/info');
      assert.equal(init.method,'POST');assert.equal(init.mode,'same-origin');
      assert.equal(init.body,JSON.stringify({trade_id:id}));
      assert.equal(init.redirect,'error');assert.equal(init.cache,'no-store');
      calls.push(now()-expires);busy=Promise.withResolvers();
      const reply=wire;
      if(gate)await gate.promise;
      return {url,type:'basic',redirected:false,status:200,
        headers:new Headers({'Content-Type':'application/json','Cache-Control':'no-store'}),
        async json(){return {status_code:200,data:reply}}};
    }
  });
  Date.now=now;
  const tab=startBuyer(browser,v=>{
    views.push(v);
    const done=busy;busy=null;done?.resolve();
  });
  try {
    await settle();
    assert.equal(views[0].state,status===3?'expired':'waiting');
    assert.equal(views[0].cutoffPassed,status===3||age>=0?true:undefined);
    assert.deepEqual(calls,[age]);
    const view=()=>views.at(-1);
    function locked(){
      assert.equal(paymentPayload(view(),now()),null);
      assert.equal(tab.canCopy(view().terms),false);
    }
    await run({tab,view,views,locked,advance,browser,settle,expires,now,
      reads:()=>calls.slice(1),reply:patch=>{wire={...row,...patch}},
      callbacks:()=>[...timers.values()].map(t=>t.callback??fallback),
      count:()=>timers.size,
      resetClock:()=>{shift=-age-elapsed},
      pause:()=>{gate=Promise.withResolvers()},
      release:async()=>{const g=gate;gate=null;g.resolve();await settle()}});
    for(const v of views.slice(age<0&&status===1?1:0)) {
      assert.ok(v.state!=='waiting'||v.cutoffPassed===true,'a still-Waiting wire response cannot reopen a cutoff');
      assert.equal(paymentPayload(v,expires-1),null,'no payment even if wall clock moves back');
    }
  } finally {
    tab.close();
    Date.now=before;
    assert.equal(timers.size,0);
  }
}

test('TON and TRON keep the original 30s cadence, never issue a request at cutoff; BSC stays unchanged',async()=>{
  for(const row of [gram,jetton,trx,trc,bnb]) await scenario(row,-2000,async c=>{
    await c.advance(1999);
    assert.equal(c.view().state,'waiting');
    assert.ok(c.tab.canCopy(c.view().terms));
    assert.ok(paymentPayload(c.view(),c.now()));
    await c.advance(1);
    assert.equal(c.view().state,'waiting');assert.equal(c.view().cutoffPassed,true);c.locked();
    assert.deepEqual(c.reads(),[]);
    await c.advance(150000);
    assert.deepEqual(c.reads(),row===gram||row===jetton?
      [5000,10000,15000,20000,25000,30000,60000,90000,120000,150000]:
      row===bnb?[30000,60000,90000,120000,150000]:
      [15000,30000,45000,60000,75000,90000,105000,120000,150000]);
    c.locked();
  });
});

test('TON: no backfill past the saved window or before a future server-expired deadline; bounded clock drift',async()=>{
  for(const age of [29000,35000,-60000])
    await scenario(jetton,age,async c=>{
      await c.advance(29999);assert.deepEqual(c.reads(),[]);
      await c.advance(1);assert.deepEqual(c.reads(),[age+30000]);c.locked();
    },age<0?3:1);
  await scenario(gram,0,async c=>{
    for(let n=0;n<7;n++){await c.advance(5000);c.resetClock()}
    assert.equal(c.reads().length,6);c.locked();
  });
  await scenario(gram,0,async c=>{
    await c.advance(35000,true);assert.deepEqual(c.reads(),[35000]);c.locked();
  });
  await scenario(jetton,13000,async c=>{
    await c.advance(30000);assert.deepEqual(c.reads(),[18000,23000,28000,43000]);
  });
});

test('TRON: slow clock, late open and adjacent base slots stay bound to the millisecond deadline',async()=>{
  await scenario(trx,-5000,async c=>{
    await c.advance(125000);
    assert.deepEqual(c.reads(),[25000,45000,55000,75000,85000,105000,115000]);c.locked();
  },3);
  await scenario(trx,64000,async c=>{
    await c.advance(90000);assert.deepEqual(c.reads(),[75000,94000,105000,124000,154000]);
  });
  await scenario(trc,15000,async c=>{
    await c.advance(120000);assert.deepEqual(c.reads(),[45000,75000,105000,135000]);
  });
});

test('TRON: long suspension, just before a slot, just before the base read',async()=>{
  await scenario(trx,0,async c=>{
    await c.advance(70000,true);await c.advance(5000);
    assert.deepEqual(c.reads(),[70000,75000]);
  });
  await scenario(trx,0,async c=>{
    await c.advance(74999,true);await c.advance(1);
    assert.deepEqual(c.reads(),[74999]);
  });
  await scenario(trc,16000,async c=>{
    await c.advance(29999,true);await c.advance(1);
    assert.deepEqual(c.reads(),[46000]);
    await c.advance(90000);
    assert.deepEqual(c.reads(),[46000,75000,76000,105000,106000,136000]);
  });
});

test('late Paid or Cancelled: stop all reads, including queued callbacks, retries and session restore',async()=>{
  for(const row of [gram,jetton,trx,trc]) for(const status of [2,4]) await scenario(row,0,async c=>{
    const first=row===gram||row===jetton?5000:15000;
    const stale=c.callbacks();
    c.reply({status});await c.advance(first);
    assert.equal(c.view().state,status===2?'paid':'cancelled');
    assert.equal(c.count(),0);
    stale.forEach(cb=>cb());
    c.tab.retry();c.browser.dispatchEvent(Object.assign(new Event('pageshow'),{persisted:true}));
    await c.advance(180000);c.locked();
    assert.deepEqual(c.reads(),[first]);
  });
});

test('no parallel reads, replay or route escape during recovery',async()=>{
  await scenario(jetton,0,async c=>{
    c.pause();await c.advance(11000);c.tab.retry();assert.deepEqual(c.reads(),[5000]);
    await c.release();await c.advance(19000);
    assert.deepEqual(c.reads(),[5000,15000,20000,25000,30000]);
    c.locked();
  });
  await scenario(trx,0,async c=>{
    const stale=c.callbacks();
    c.browser.document.hidden=true;
    c.browser.document.dispatchEvent(new Event('visibilitychange'));
    await c.advance(70000);stale.forEach(cb=>cb());assert.deepEqual(c.reads(),[]);
    c.browser.document.hidden=false;
    c.browser.document.dispatchEvent(new Event('visibilitychange'));await c.settle();
    assert.deepEqual(c.reads(),[70000]);c.locked();
    c.browser.location=new URL('https://elsewhere.invalid/pay/checkout/'+id);
    await c.advance(60000);assert.deepEqual(c.reads(),[70000]);assert.equal(c.count(),0);
  });
});

test('a late TRON transfer hint does not settle the invoice or re-arm payment',async()=>{
  await scenario(trc,0,async c=>{
    const stale=c.callbacks();
    c.reply({status:3,confirmation_state:'confirming'});await c.advance(15000);
    assert.equal(c.view().state,'confirming');c.locked();
    stale.forEach(cb=>cb());
    c.reply({status:2});await c.advance(5000);
    assert.equal(c.view().state,'paid');c.locked();
    assert.deepEqual(c.reads(),[15000,20000]);assert.equal(c.count(),0);
  });
});
