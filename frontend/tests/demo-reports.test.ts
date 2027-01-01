import assert from 'node:assert/strict';
import test from 'node:test';
import {decodeWorkspaceReport,receiptDecimal} from '../src/financial-report-wire.ts';
import {demoReports,type DemoReportOrder} from '../src/demo-reports.ts';
import {
 checkoutAnalyticsMethodView,checkoutAnalyticsRowsCSV,checkoutAnalyticsSnapshotCSV,comparisonCSV,
} from '../src/gateway/checkout-analytics-report.ts';

const a='prj_'+'a'.repeat(32),b='prj_'+'b'.repeat(32);
const projects=[{id:a,name:'First store',domain:'a.example.invalid'},{id:b,name:'Second store',domain:'b.example.invalid'}];
const range={from:'2026-08-04',to:'2026-08-06'};
const signal=new AbortController().signal;
const trade=(index:number)=>'Demo'+String(index).padStart(14,'0');
function invoice(index:number,overrides:Partial<DemoReportOrder>={}):DemoReportOrder {
 return {project:a,trade:trade(index),external:'ORDER-'+index,method:'usdt.bep20',currency:'USD',
  amount:'1.25',money:'1.24',original:'1.24',state:'waiting',at:'2026-08-04T07:00:00Z',
  expires:'2026-08-04T07:20:00Z',delivery:'not_started',merchant_hook:true,unread:0,...overrides};
}

test('guest reports use immutable issue dates and explicit settlement evidence with exact native and fiat units',async()=>{
 const orders=[
  invoice(1,{state:'paid',at:'2026-08-03T23:55:00Z',included:'2026-08-04T00:01:00Z',amount:'1.234567890123456789',
   currency:'KWD',original:'0.379',delivery:'acknowledged'}),
  invoice(2,{state:'paid',at:'2026-08-04T10:00:00Z',included:'2026-08-06T00:00:00Z',amount:'3.25',original:'3.24',delivery:'pending'}),
  invoice(3,{state:'paid',included:undefined,amount:'1.25',original:'1.24',delivery:'pending'}),
  invoice(4,{state:'waiting',included:'2026-08-04T01:00:00Z',method:'tron.trx',amount:'0.000001',currency:'JPY',original:'1'}),
  invoice(5,{project:b,state:'paid',at:'2026-08-04T09:59:00Z',included:'2026-08-04T10:00:00Z',
   amount:'9007199254740993.000000000000000001',delivery:'acknowledged'}),
  invoice(6,{project:'unknown',state:'paid',included:'2026-08-04T00:02:00Z'}),
  invoice(7,{state:'paid',at:'2026-08-04T08:59:00Z',included:'2026-08-04T09:00:00Z',
   method:'bitcoin.btc',amount:'0.00000001',original:'0.01',delivery:'pending'}),
 ];
 const reports=demoReports(projects,()=>orders,()=>true);
 const full=await reports.overview(range,signal) as {
  projects:{project_id:string;totals:{method:string;invoice_count:number;paid_amount:string;paid_atomic:string}[]}[];
  days:{day:string;method:string;payment_count:number;paid_atomic:string}[];
 };
 assert.deepEqual(full.days,[
  {day:'2026-08-04',method:'bitcoin.btc',payment_count:1,paid_atomic:'1'},
  {day:'2026-08-04',method:'usdt.bep20',payment_count:2,paid_atomic:'9007199254740994234567890123456790'},
 ]);
 assert.equal(full.projects[0].totals.find(r=>r.method==='usdt.bep20')?.paid_amount,'1.234567890123456789');
 assert.equal(full.projects[0].totals.find(r=>r.method==='usdt.bep20')?.invoice_count,2);
 assert.equal(full.projects[1].totals[0].paid_amount,'9007199254740993.000000000000000001');
 const scope=[{projectID:a,name:projects[0].name}];
 const scoped=await reports.overview({...range,project:a},signal) as typeof full;
 const daily=decodeWorkspaceReport(scoped,range,scope);
 assert.equal(daily.projects.length,1);
 assert.deepEqual(daily.days,[full.days[0],{day:'2026-08-04',method:'usdt.bep20',payment_count:1,paid_atomic:'1234567890123456789'}]);
 assert.equal(receiptDecimal(BigInt(daily.days[1].paid_atomic),18),'1.234567890123456789');
 assert.throws(()=>decodeWorkspaceReport(full,range,scope));
 assert.throws(()=>decodeWorkspaceReport({...scoped,days:[]},range,scope));
 assert.throws(()=>decodeWorkspaceReport({...scoped,days:[...scoped.days,scoped.days[0]]},range,scope));
 assert.throws(()=>decodeWorkspaceReport(scoped,range,[{projectID:b,name:projects[1].name}]));
 await assert.rejects(reports.overview({...range,project:'unknown'},signal),/demo_report_unavailable/);
 assert.equal(reports.financialReportLease('unknown'),undefined);
 const financial=reports.financialReportLease(a)!;
 assert.equal((await financial.native(range,signal)).totals.find(r=>r.method==='bitcoin.btc')?.paid_atomic,'1');
 const original=await financial.original(range,signal);
 assert.equal(original.kind,'ready');
 if(original.kind!=='ready')assert.fail('report unavailable');
 assert.deepEqual(original.report.rows.map(row=>[row.currency,row.invoiced,row.booked]),[
  ['JPY',{count:1,amount:'1'},{count:0,amount:'0'}],
  ['KWD',{count:0,amount:'0.000'},{count:1,amount:'0.379'}],
  ['USD',{count:3,amount:'4.49'},{count:1,amount:'0.01'}],
 ]);
 assert.equal(original.report.rows[2].statuses.booked_verified,2);
 assert.equal(original.report.rows[2].statuses.paid_without_verified_effect,1);
 assert.equal(await financial.confirmExport(signal),false);
 await assert.rejects(financial.nativeCSV(range,signal),/demo_report_unavailable/);
 await assert.rejects(financial.originalCSV(range,signal),/demo_report_unavailable/);
 await assert.rejects(reports.overview({from:range.to,to:range.from},signal),/demo_report_unavailable/);
});

test('guest analytics accepts only the guest profile and cannot acquire CSV or comparison authority',async()=>{
 let profile='owner',active=true;
 const ownDocument=Object.getOwnPropertyDescriptor(globalThis,'document');
 Object.defineProperty(globalThis,'document',{configurable:true,value:{
  querySelector:(selector:string)=>selector==='meta[name="huetix-demo"]'?{getAttribute:()=>profile}:null,
 }});
 try{
  const reports=demoReports(projects,()=>[
   invoice(1,{state:'paid',included:'2026-08-06T00:00:00Z',delivery:'acknowledged'}),
   invoice(2,{state:'paid',included:undefined,delivery:'acknowledged'}),
   invoice(3,{state:'paid',included:'2026-08-05T04:00:00Z',delivery:'acknowledged',merchant_hook:false}),
   invoice(4,{state:'paid',included:'2026-08-05T04:00:00Z',method:'bitcoin.btc',amount:'0.00120000'}),
   invoice(5,{project:b}),
  ],()=>active);
  const lease=reports.checkoutAnalyticsReportLease(a,'project')!;
  await assert.rejects(lease.analytics(range,signal),/checkout_analytics_unavailable/);
  profile='guest';
  const snapshot=await lease.analytics(range,signal);
  assert.deepEqual(checkoutAnalyticsMethodView(snapshot,'usdt.bep20')?.count,{issued:3,booked:2,ack:1,noAck:1});
  assert.equal(checkoutAnalyticsMethodView(snapshot,'')?.ready.state,'not_instrumented');
  assert.equal(checkoutAnalyticsMethodView({...snapshot},''),undefined);
  for(const carried of [snapshot,structuredClone(snapshot)]){
   assert.throws(()=>checkoutAnalyticsSnapshotCSV(carried,'',a),/checkout_analytics_unavailable/);
   assert.throws(()=>checkoutAnalyticsRowsCSV(carried,'',a,'',false),/checkout_analytics_unavailable/);
   assert.throws(()=>comparisonCSV(carried,carried,a,''),/checkout_analytics_unavailable/);
  }
  assert.equal(await lease.confirm(signal),false);
  await assert.rejects(lease.csv(range,signal),/demo_report_unavailable/);
  profile='owner';
  assert.equal(checkoutAnalyticsMethodView(snapshot,''),undefined);
  profile='guest';
  const ctl=new AbortController(),aborted=lease.analytics(range,ctl.signal);
  ctl.abort();
  await assert.rejects(aborted,/demo_report_unavailable/);
  const revoked=lease.analytics(range,signal);
  active=false;
  await assert.rejects(revoked,/demo_report_unavailable/);
  assert.equal(lease.current(),false);
 }finally{
  if(ownDocument)Object.defineProperty(globalThis,'document',ownDocument);
  else Reflect.deleteProperty(globalThis,'document');
 }
});

test('original currency history scopes cursors and uses only the saved expiry',async()=>{
 const orders=Array.from({length:21},(_,index)=>invoice(index));
 orders.push(invoice(21,{expires:undefined}),invoice(22,{project:b}));
 const reports=demoReports(projects,()=>orders,()=>true);
 const list=reports.originalCurrencyOrdersLease(a)!;
 const first=await list.page(undefined,signal);
 assert.equal(first.rows.length,20);
 assert.equal(first.rows[0].tradeID,trade(20));
 assert.equal(first.rows[0].expiresAt,orders[20].expires);
 assert.ok(first.next);
 const last=await list.page(first.next,signal);
 assert.deepEqual(last.rows.map(row=>row.tradeID),[trade(0)]);
 assert.equal(last.next,null);
 await assert.rejects(reports.originalCurrencyOrdersLease(b)!.page(first.next,signal),/demo_report_unavailable/);
 await assert.rejects(list.detail(trade(21),signal),/demo_report_unavailable/);
 await assert.rejects(list.detail(trade(22),signal),/demo_report_unavailable/);
});
