import assert from 'node:assert/strict';
import test from 'node:test';
import {createOwner,orderReviewHash,overviewHash,projectCasesHash,projectHomeHash} from '../src/owner.ts';
import {baseUnits,normalizeTransferHash,readOriginalTONInvoice} from '../src/workspace-order-evidence.ts';
import {decodeReviewList} from '../src/owner-cookie/owner-payment-review.ts';
import {originalCurrencyReportSuffix} from '../src/gateway/original-currency-report.ts';
import {nativeReportSuffix} from '../src/financial-report-wire.ts';
import {projectOverviewActivityLease} from '../src/project-overview-activity.ts';

const trade='A12345678901234567', hash='a'.repeat(64);
const tonRow={trade_id:trade,method:'usdt.ton',disposition:'underpayment',tx_hash:hash,
 received_at:'2026-12-10T10:00:00Z',expected_raw:'123456701',observed_raw:'123456700',asset_decimals:6};
const tonList={coverage:'saved_order_linked_ton_review',limit:50,has_more:false,items:[tonRow]};

test('case lists reuse exact receipt decoding and reject duplicate links and corrupt money',()=>{
 const [row]=decodeReviewList(tonList,'ton').items;
 assert.equal(row.tradeID,trade);
 assert.equal(row.amountDifference,'0.000001');
 assert.equal(decodeReviewList({...tonList,items:[tonRow,tonRow]},'ton'),undefined);
 assert.equal(decodeReviewList({...tonList,items:[{...tonRow,observed_raw:'123456702'}]},'ton'),undefined);
 const bsc={trade_id:trade,method:'usdt.bep20',disposition:'already_paid',tx_hash:'0x'+hash,
  receipt_log_ordinal:3,received_at:tonRow.received_at,expected_raw:'1234560000000000001',observed_raw:'1234560000000000001',asset_decimals:18};
 const bscList={coverage:'saved_first_use_bsc_usdt_review',limit:50,has_more:false,items:[bsc,{...bsc,tx_hash:'0x'+'b'.repeat(64)}]};
 assert.deepEqual(decodeReviewList(bscList,'bsc_linked').items.map(row=>row.observed),['1.234560000000000001','1.234560000000000001']);
 assert.equal(decodeReviewList({...bscList,items:[bsc,bsc]},'bsc_linked'),undefined);
});

test('saved evidence keeps exact units and an original TON link must match the requested invoice',()=>{
 assert.equal(baseUnits('1.000000000000000001',18),'1000000000000000001');
 assert.equal(baseUnits('0.00000001',8),'1');
 assert.equal(readOriginalTONInvoice({trade_id:trade},trade),trade);
 assert.equal(readOriginalTONInvoice({trade_id:''},trade),undefined);
 assert.throws(()=>readOriginalTONInvoice({trade_id:'B12345678901234567'},trade));
 assert.equal(normalizeTransferHash(' '+hash.toUpperCase()+' ','bitcoin.btc'),hash);
});

test('reviews, cases and overview stay in their owner route and project across a pending read',async t=>{
 const origin='https://cabinet.example.org',checkout='https://pay.example.org',csrf='0'.repeat(64);
 const a='prj_'+'a'.repeat(32),b='prj_'+'b'.repeat(32),root='/api/admin/projects/'+a;
 const range={from:'2026-12-01',to:'2026-12-09'},native=root+nativeReportSuffix(range);
 const original=root+originalCurrencyReportSuffix(range);
 let page=orderReviewHash,hold,started,accessible=[a,b];
 const auth={state:'authenticated',csrf_token:csrf,expires_at:'2030-12-12T08:00:00Z',
  payment_capability:{kind:'ordinary-pg-owner-payment-v1',owner_origin:origin,checkout_origin:checkout}};
 const reads=[];
 const fetcher=async(path,init)=>{
  assert.equal(init.method,'GET');assert.equal(init.mode,'same-origin');assert.equal(init.credentials,'same-origin');
  assert.equal(init.redirect,'error');assert.equal(init.cache,'no-store');
  const send=(data,headers)=>{
   const reply=new Response(JSON.stringify(data).replaceAll('&','\\u0026'),{headers:{'Content-Type':'application/json','Cache-Control':'no-store',...headers}});
   return Object.defineProperties(reply,{type:{value:'basic'},url:{value:origin+path}});
  };
  const ok=(data,headers)=>send({code:200,data},headers);
  if(path==='/runtime')return send({runtime_mode:'gateway',build_sha:'0'.repeat(40),source:{},payment_ready:false});
  if(path==='/api/auth/info')return ok(auth);
  assert.equal(init.headers['X-Huetix-CSRF'],csrf);
  if(path==='/api/admin/projects')return ok({items:accessible.map(project_id=>({project_id,name:'Shop',state:'active'}))});
  reads.push(path);
  if(path===root+'/payment-review?trade_id='+trade||path===root+'/payment-review'){
   if(hold){started();await hold}
   return ok(tonList);
  }
  if(path===root+'/order-evidence?external_order_id=order%26merchant'){
   return ok({project_id:a,external_order_id:'order&merchant',trade_id:trade,payment_state:'waiting',delivery_state:'not_started'});
  }
  if(path===native){
   assert.equal(init.headers.Accept,'application/json');
   return ok({from:range.from+'T00:00:00Z',to:range.to+'T00:00:00Z',invoice_time_basis:'created_at',
    payment_time_basis:'verified_block_inclusion', coverage:'simple_m0_linked_finalized_effects',
    excludes:['legacy_installations','manual_marks_without_payment_effect','unmatched_transfers'],delegated_ethereum_evidence:false,
    totals:[{method:'usdt.bep20',network:'bsc',asset:'USDT',decimals:18,invoice_count:1,invoiced_atomic:'1',invoiced_amount:'0.000000000000000001',
     payment_count:1,paid_atomic:'1',paid_amount:'0.000000000000000001'}]},{Vary:'Accept'});
  }
  if(path===original){
   assert.equal(init.headers.Accept,'application/json');
   return ok({view:'original_currency_v3',from:range.from+'T00:00:00Z',to:range.to+'T00:00:00Z',as_of:'2026-12-10T12:00:00Z',
    coverage:'saved_usd_and_manual_original_currency', invoice_time_basis:'created_at',booking_time_basis:'verified_block_inclusion',
    status_time_basis:'current_at_snapshot',currency_totals:[]},{Vary:'Accept'});
  }
  throw new Error('Unexpected review path');
 };
 const owner=createOwner({ownerOrigin:origin,fetcher,readSurface:()=>({href:origin+'/login'+page,marker:'ordinary-owner-https-cookie-v1'}),
  clock:()=>Date.parse('2026-12-10T12:00:00Z')});
 t.after(()=>owner.dispose());
 await owner.restore();await new Promise(setImmediate);
 owner.selectProject(a);
 const signal=new AbortController().signal;
 assert.equal(owner.transferReviewLease(b),undefined);
 assert.equal(owner.paymentCasesLease(a),undefined);
 const review=owner.transferReviewLease(a);
 await assert.rejects(review.transfer('ton','bad',signal));
 assert.equal(reads.length,0);
 assert.equal((await review.transfer('ton',trade,signal)).items[0].observed,'123.4567');
 assert.equal((await review.order('order&merchant',signal)).tradeID,trade);
 assert.equal((await owner.paymentCasesLease(a,true).read('ton',signal)).items[0].tradeID,trade);
 page=projectCasesHash;
 assert.equal(review.current(),false);
 assert.equal(owner.transferReviewLease(a),undefined);
 const cases=owner.paymentCasesLease(a);
 let finish;
 hold=new Promise(done=>{finish=done});
 const entered=new Promise(done=>{started=done});
 const pending=cases.read('ton',signal);
 await entered;
 owner.selectProject(b);
 finish();
 await assert.rejects(pending);
 assert.equal(cases.current(),false);
 owner.selectProject(a);
 page=orderReviewHash;
 await assert.rejects(review.order('order&merchant',signal));
 assert.equal(reads.length,4);
 assert.equal(owner.overviewReportLease(a),undefined);
 for(const home of ['',overviewHash]){
  page=home;
  assert.equal(owner.financialReportLease(a),undefined);
  assert.equal(owner.overviewReportLease(b),undefined);
  const overview=owner.overviewReportLease(a);
  assert.deepEqual(Object.keys(overview).sort(),['current','native','projectID']);
  assert.equal((await overview.native(range,signal)).totals[0].paid_amount,'0.000000000000000001');
  page='#/orders';
  assert.equal(overview.current(),false);
  page=home;
  await assert.rejects(overview.native(range,signal));
 }
 assert.deepEqual(reads.slice(4),[native,native]);
 page=projectHomeHash;
 const settings=owner.projectSettings(a);
 assert.equal(await settings.confirmAnalyticsExport(signal),true);
 accessible=[b];
 assert.equal(await settings.confirmAnalyticsExport(signal),false);
 accessible=[a,b];
 assert.equal(owner.financialReportLease(a),undefined);
 assert.equal(projectOverviewActivityLease(owner,b),undefined);
 const activity=projectOverviewActivityLease(owner,a),dates={from:range.from,to:'2026-12-08'};
 assert.equal((await activity.read(dates,signal)).counts.total,0);
 page='#/orders';
 assert.equal(activity.current(),false);
 page=projectHomeHash;
 assert.deepEqual(await activity.read(dates,signal),{kind:'unavailable',reason:'scope'});
 assert.deepEqual(reads.slice(6),[original]);
});
