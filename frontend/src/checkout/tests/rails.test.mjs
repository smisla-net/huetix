// node --test src/checkout/tests/*.test.mjs (Node 24+). No network or wallet.
import assert from 'node:assert/strict';
import {createHash} from 'node:crypto';
import test from 'node:test';
import {readBuyerInfo} from '../additional-rails.ts';
import {paymentPayload} from '../invoice.ts';
import {startBuyer} from '../reader.ts';
import {invoicePresentation} from '../presentation.ts';
import {id,usdc,bnb,gram,jetton,master,trx,trc,rails} from './rail-data.mjs';

const envelope=data=>({status_code:200,message:'success',data,request_id:''});
const decode=data=>readBuyerInfo(envelope(data),id);
const now=Date.now();
async function refused(data,variants) {
  for (const patch of variants)
    assert.equal(await decode({...data,...patch}),null,data.trade_type+' / '+Object.keys(patch).join(','));
}

test('six exact buyer DTOs: no fabricated price, late payment actions or generic QR fallback',async()=>{
  const exact=[
    'ethereum:'+usdc.token_contract+'@56/transfer?address='+usdc.token+'&uint256='+usdc.actual_amount_raw,
    'ethereum:'+bnb.token+'@56?value='+bnb.actual_amount_raw,
    gram.payment_uri,jetton.payment_uri,trx.token,trc.token,
  ];
  for (const [i,data] of rails.entries()) {
    const v=await decode(data);
    assert.equal(v.state,'waiting');
    assert.equal(v.terms.method,data.trade_type);
    assert.equal(v.terms.amount,data.actual_amount);
    assert.equal(v.terms.address,data.token);
    assert.equal(v.terms.invoice,'12.30 USD');
    assert.equal(v.terms.deadline,data.expires_at_ms??data.expired_at*1000);
    assert.equal(paymentPayload(v,v.terms.deadline-1),exact[i]);
    assert.equal(paymentPayload(v,v.terms.deadline),null);
    for (const status of [2,3,4]) {
      const closed=await decode({...data,status});
      assert.equal(closed.state,[null,null,'paid','expired','cancelled'][status]);
      assert.equal(paymentPayload(closed,now),null);
    }
    await refused(data,[{status:0},{status:'1'},{reselect:true},{fiat:'RUB'},{trade_id:id.slice(0,-1)+'2'},
      {actual_amount_raw:'0'+data.actual_amount_raw},{actual_amount_raw:Number(data.actual_amount_raw)},
      {actual_amount:'0.00'},{money:12.3},{decimals:data.decimals-1},{chain_id:1},
      {expired_at:data.expired_at+1},{amount_policy:'other'},{ethereum_observation_held:false},
      {ready:false},{confirmation_state:'network_confirmed'},{status:2,confirmation_state:'confirming'}]);
  }
});

test('BSC: ERC-681 bound to exact chain, saved USDC cent quantum or native BNB quantum and recipient',async()=>{
  for(const d of [usdc,bnb]) {
    await refused(d,[{token:'0x'+'0'.repeat(40)},{token:usdc.token_contract},{token:'0x'+'A'.repeat(40)},
      {network:{...d.network,network:'ethereum'}},{network:{...d.network,crypto:'ETH'}},
      {payment_uri:'other'},{decimals:6},{actual_amount:'1.000000000000000001',actual_amount_raw:'1000000000000000001'},
      {confirmation_state:'unverified'}]);
    for(const status of [1,3]) {
      const hint=await decode({...d,status,confirmation_state:'confirming'});
      assert.equal(hint.state,'confirming');
      assert.equal(paymentPayload(hint,now),null);
    }
  }
  await refused(bnb,[{token_contract:usdc.token_contract},{token:'0x'+'0'.repeat(39)+'1'},
    {token:'0xbb4cdb9cbd36b01bd1cbaebf2de08d9173bc095c'},{token:'0xfffffffffffffffffffffffffffffffffffffffe'},
    {token:'0x0000f90827f1c53a10cb7a02335b175320002935'}]);
  await refused(usdc,[{token_contract:null},{actual_amount:'9'.repeat(60),actual_amount_raw:'9'.repeat(60)+'0'.repeat(18)}]);
});

test('TON: CRC16, raw owner, master, signed network ID, required memo, exact amount and complete URI',async()=>{
  for(const d of [gram,jetton]) {
    const withMemo=memo=>({memo,payment_uri:d.payment_uri.replace(d.memo,memo)});
    const short=withMemo('48273160');
    const invoice=await decode({...d,...short});
    assert.equal(invoice.terms.memo,short.memo);
    assert.equal(paymentPayload(invoice,now),short.payment_uri);
    await refused(d,[{memo:short.memo},{...short,memo:'48273161'},
      ...['1234567','01234567','48273160\n',' 48273160','482731600','4827316a'].map(withMemo)]);
    const bad=d.token.slice(0,-1)+'1';
    await refused(d,[{token:bad,payment_uri:d.payment_uri.replace(d.token,bad)},
      {address_raw:'0:'+'52'.repeat(32)},{network_global_id:-3},{memo_required:false},
      {memo:null},withMemo('HX-'+'b'.repeat(32)),{payment_uri:d.payment_uri.replace('&text=','&memo=')},
      {payment_uri:d.payment_uri+'&extra=1'},{payment_uri:undefined},{confirmation_state:'confirming'},
      {payment_contract:'other'},{matching_policy:'other'},{network:{...d.network,crypto:'TON'}},
      {actual_amount:d.actual_amount+'1'}]);
  }
  const overflow=(1n<<120n).toString();
  await refused(gram,[{token_contract:master},{actual_amount:overflow.slice(0,-9)+'.'+overflow.slice(-9),
    actual_amount_raw:overflow,payment_uri:gram.payment_uri.replace('2123456789',overflow)}]);
  await refused(jetton,[{token_contract:null},{payment_uri:jetton.payment_uri.replace('jetton='+master+'&','')}]);
  assert.equal((await decode(gram)).terms.coin,'GRAM');
});

test('TRON: double SHA-256 Base58Check, exact amount allocation, immutable chain and millisecond cutoff',async()=>{
  for(const d of [trx,trc]) {
    const bad=d.token.slice(0,-1)+'p';
    await refused(d,[{address:bad,token:bad},{address_raw:'41'+'32'.repeat(20)},
      {token:d.token.slice(0,-1)+'0'},{network:'tron-testnet'},{tron_chain_id:'0x2b6653dd'},
      {token_contract:d===trx?trc.token_contract:null},{mode:'picker'},{amount:'7.01'},{amount_raw:'010000'},
      {adjustment_amount:'1.01'},{base_amount:'1.01'},{rate_unit:'USD/ETH'},{rate:'0'},{quote_source:' '},
      {quote_observed_at:'not a timestamp'},{expires_at_ms:d.expires_at_ms-1},{created_at_ms:d.created_at_ms-1},
      {payment_uri:d.token},{memo_required:true},{status:3,confirmation_state:'unverified'}]);
    for(const hint of ['confirming','unverified']) {
      const state=await decode({...d,confirmation_state:hint});
      assert.equal(state.state,hint==='unverified'?'unknown':'confirming');
      assert.equal(paymentPayload(state,now),null);
    }
  }
});

// Exercise the actual status reader and asynchronous checks, not a standalone adapter.
function session(initial,state={}) {
  const origin='https://checkout.invalid';
  let data=initial,settled=Promise.withResolvers();
  const requests=[],views=[];
  const browser=Object.assign(new EventTarget(),{
    document:Object.assign(new EventTarget(),{hidden:false}),
    history:{state,replaceState(s){this.state=s}},location:new URL(origin+'/pay/checkout/'+initial.trade_id),
    setTimeout(){return 1},clearTimeout(){},
    async fetch(url,init) {
      requests.push({url,init});
      return {url,type:'basic',redirected:false,status:200,
        headers:new Headers({'Content-Type':'application/json','Cache-Control':'no-store'}),
        async json(){return envelope(data)}};
    },
  });
  const client=startBuyer(browser,v=>{views.push(v);if(!v.pending)settled.resolve(v)});
  return {client,requests,views,history:browser.history,first:settled.promise,
    async update(next) {
      data=next;settled=Promise.withResolvers();client.retry();return settled.promise;
    }};
}

test('USDT/TON Already sent: digest only, same tab reload before first payable paint, no new calls',async()=>{
  const key='huetixCheckoutAlreadySentTONUSDT';
  const expected=createHash('sha256').update('huetix-checkout-ton-usdt-sent-v1\x00/pay/checkout/'+id).digest('hex');
  const original=session(jetton,{other:'retained'});
  const v=await original.first;
  assert.equal(original.client.canCopy(v.terms),true);
  original.client.setSent(v.terms,true);
  assert.equal(paymentPayload(original.views.at(-1),now),null);
  assert.equal(original.client.canCopy(v.terms),false);
  assert.deepEqual(original.history.state,{other:'retained',[key]:expected});
  assert.equal(original.requests.length,1);
  original.client.close();
  const reload=session(jetton,original.history.state);
  const hidden=await reload.first;
  assert.equal(hidden.sent,true);
  assert.ok(reload.views.every(p=>paymentPayload(p,now)===null));
  reload.client.setSent(hidden.terms,false);
  assert.equal(paymentPayload(reload.views.at(-1),now),jetton.payment_uri);
  assert.deepEqual(reload.history.state,{other:'retained'});
  const paid=await reload.update({...jetton,status:2});
  reload.client.setSent(hidden.terms,true);
  assert.equal(reload.views.at(-1),paid);
  assert.equal(reload.requests.length,2);
  reload.client.close();
  const other=session({...jetton,trade_id:id.slice(0,-1)+'2'},original.history.state);
  assert.equal((await other.first).sent,false);
  other.client.close();
  const native=session(gram,original.history.state);
  const n=await native.first;native.client.setSent(n.terms,true);
  assert.equal(paymentPayload(native.views.at(-1),now),gram.payment_uri);
  native.client.close();
});

test('TRON unverified cannot regress to payable; changed quotes or TON memos cannot silently replace terms',async()=>{
  const r=session({...trx,confirmation_state:'unverified'});
  const first=await r.first;
  assert.equal(first.state,'unknown');
  assert.equal(r.client.canCopy(first.terms),false);
  assert.equal((await r.update(trx)).state,'unknown');
  assert.equal((await r.update({...trx,status:2})).state,'paid');
  assert.equal(r.requests.length,3);
  for(const {url,init} of r.requests) {
    assert.equal(url,'https://checkout.invalid/api/v1/pay/info');
    assert.equal(init.method,'POST');
    assert.equal(init.body,JSON.stringify({trade_id:id}));
    assert.equal(init.redirect,'error');
  }
  r.client.close();
  const memo='35291608';
  for (const [saved,changed] of [[trc,{...trc,quote_source:'other'}],
      [jetton,{...jetton,memo,payment_uri:jetton.payment_uri.replace(jetton.memo,memo)}]]) {
    const tab=session(saved);
    assert.equal((await tab.first).state,'waiting');
    assert.equal((await tab.update(changed)).state,'lost');
    assert.equal((await tab.update(saved)).state,'lost');
    tab.client.close();
  }
});

const bitcoinAddress='bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4';
const litecoinAddress='ltc1qqqgjyv6y24n80zye42aueh0wluqpzg3nfcsa0q';
const createdAt=1735689600, estimate=createdAt+3600;
const bitcoin=Object.freeze({
  trade_id:id,trade_type:'bitcoin.btc',payment_contract:'bitcoin-v1',network:'bitcoin:main',
  crypto:'BTC',fiat:'USD',decimals:8,money:'12.3',rate:'82000',rate_unit:'USD/BTC',
  amount:'0.00015001',actual_amount:'0.00015001',amount_raw:'15001',actual_amount_raw:'15001',
  address:bitcoinAddress,token:bitcoinAddress,address_raw:'0014751e76e8199196d454941c45d1b3a323f1433bd6',
  required_confirmations:3,confirmations:0,issue:'',last_eligible_height:980079,checked_height:980076,
  chain_id:null,token_contract:null,memo:null,memo_required:false,status:1,mode:'fixed',reselect:false,
  created_at:createdAt,expired_at:estimate,created_at_ms:createdAt*1000+123,expires_at_ms:estimate*1000+123,
  created_at_utc:'2025-01-01T00:00:00.123Z',expired_at_utc:'2025-01-01T01:00:00.123Z',
});
const litecoin=Object.freeze({
  ...bitcoin,trade_type:'litecoin.ltc',payment_contract:'litecoin-v1',network:'litecoin:main',
  crypto:'LTC',money:'1',rate:'80',rate_unit:'USD/LTC',
  amount:'0.01250001',actual_amount:'0.01250001',amount_raw:'1250001',actual_amount_raw:'1250001',
  address:litecoinAddress,token:litecoinAddress,address_raw:'001400112233445566778899aabbccddeeff00112233',
  last_eligible_height:3000024,checked_height:3000000,
});

test('BTC and LTC: exact saved terms and address-only QR, with no wall-clock countdown',async()=>{
  for (const d of [bitcoin,litecoin]) {
    const waiting=await decode(d);
    const afterEstimate=d.expires_at_ms+1;
    assert.equal(waiting.state,'waiting');
    assert.equal(waiting.terms.amount,d.amount);
    assert.equal(waiting.terms.coin,d.crypto);
    assert.equal(waiting.terms.lastEligibleHeight,d.last_eligible_height);
    assert.equal(paymentPayload(waiting,afterEstimate),d.address);
    for (const lang of ['ru','en','zh-Hans']) {
      const page=invoicePresentation(waiting,lang,afterEstimate);
      assert.equal(page.canPay,true);
      assert.equal(page.showCountdown,false);
    }
    await refused(d,[
      {network:d.network.replace(':main',':regtest')},{crypto:'ETH'},
      {address_raw:'0014'+'aa'.repeat(20)},{memo_required:true},{payment_uri:d.token},
      {amount_raw:'0'+d.amount_raw},{checked_height:1.25},{last_eligible_height:-1},{required_confirmations:1},
      {rate:'0'},{rate:'1'},{expires_at_ms:d.expires_at_ms+1},{status:2},{status:3},{issue:'invented'},
    ]);
  }
  await refused(bitcoin,[{address:litecoinAddress,token:litecoinAddress,address_raw:litecoin.address_raw}]);
  await refused(litecoin,[{address:bitcoinAddress,token:bitcoinAddress,address_raw:bitcoin.address_raw}]);
});

test('BTC and LTC: scanner pauses, block cutoff and confirmation fence apply to QR and copying',async()=>{
  for (const d of [bitcoin,litecoin]) {
    const tab=session({...d,issue:'source_unavailable'});
    const paused=await tab.first;
    assert.equal(paused.state,'held');
    assert.equal(paymentPayload(paused,now),null);
    const waiting=await tab.update(d);
    assert.equal(tab.client.canCopy(waiting.terms),true);
    const copied=tab.client.beginCopy(waiting.terms);
    const expired=await tab.update({...d,status:3,issue:'source_unavailable',checked_height:d.last_eligible_height});
    assert.equal(expired.state,'expired');
    assert.equal(tab.client.canCopy(waiting.terms),false);
    assert.equal(copied(),false);
    assert.equal(paymentPayload(await tab.update(d),now),null);
    const reload=session(d,tab.history.state);
    assert.equal((await reload.first).state,'expired');
    assert.equal(paymentPayload(reload.views.at(-1),now),null);
    reload.client.close();
    const confirming=await tab.update({...d,confirmations:1,checked_height:d.last_eligible_height+1});
    assert.equal(confirming.state,'confirming');
    assert.match(invoicePresentation(confirming,'en',now).statusHint,/1\/3/);
    assert.equal(paymentPayload(confirming,now),null);
    assert.equal((await tab.update({...d,status:2,confirmations:3})).state,'paid');
    tab.client.close();

    const orphaned=session({...d,issue:'orphaned'});
    const uncertain=await orphaned.first;
    assert.equal(uncertain.state,'unknown');
    assert.equal((await orphaned.update(d)).state,'unknown');
    assert.equal(orphaned.client.canCopy(uncertain.terms),false);
    orphaned.client.close();

    const changed=session(d);
    assert.equal((await changed.first).state,'waiting');
    assert.equal((await changed.update({...d,last_eligible_height:d.last_eligible_height+1})).state,'lost');
    assert.equal((await changed.update(d)).state,'lost');
    changed.client.close();
  }
});
