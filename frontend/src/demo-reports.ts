import type {Owner} from './owner';
import type {InvoiceMethod} from './ordinary-invoice-wire';
import {parseNativeTotals,type FinancialReportLease,type NativeRow} from './financial-report-wire.ts';
import {checkoutAnalyticsRange,guestCheckoutAnalytics,methodLabels,type Analytics,type AnalyticsRange,type CheckoutAnalyticsMethod}
 from './gateway/checkout-analytics-report.ts';
import {closedWeeks,type Audience} from './gateway/audience.ts';
import {countryPath,type Publication} from './gateway/country-report.ts';
import type {OriginalCurrencyReport,OriginalCurrencyReportRead} from './gateway/original-currency-report';
import {decodeOriginalCurrencyOrder,originalCurrencyPageSize,originalCurrencyScale,type OriginalCurrencyOrder}
 from './owner-cookie/original-currency-history.ts';

export type DemoReportOrder={
 project:string;trade:string;external:string;method:InvoiceMethod;amount:string;money:string;original:string;currency:string;
 state:'waiting'|'paid'|'expired'|'cancelled';at:string;included?:string;expires?:string;
 delivery:'not_started'|'acknowledged'|'pending'|'retry'|'unavailable';merchant_hook:boolean;unread:number;
};

type Reports=Pick<Owner,'overviewReportLease'|'financialReportLease'|'checkoutAnalyticsReportLease'|
 'projectOverviewActivityRead'|'originalCurrencyOrdersLease'> & {
 overview(body:object,signal:AbortSignal):Promise<unknown>;
 receiptTotals(projectID:string,signal:AbortSignal):Promise<readonly NativeRow[]>;
};
type Project=Readonly<{id:string;name:string;domain:string}>;
type Invoice=Readonly<DemoReportOrder&{issuedDay:string;paidDay?:string}>;
type Totals={method:InvoiceMethod;invoiced:bigint;paid:bigint;invoiceCount:number;paymentCount:number};
type Daily={day:string;method:InvoiceMethod;payment_count:number;paid:bigint};
type OriginalRow=OriginalCurrencyReport['rows'][number];
type Counts={issued:number;booked:number;ack:number;noAck:number};
type AnalyticsRow=Counts & {day:string;method:CheckoutAnalyticsMethod};

const rails={
 'usdt.bep20':['bsc','USDT',18],
 'usdc.bep20':['bsc','USDC',18],
 'bsc.bnb':['bsc','BNB',18],
 'usdt.ton':['ton','USDT',6],
 'ton.gram':['ton','GRAM',9],
 'usdt.trc20':['tron','USDT',6],
 'tron.trx':['tron','TRX',6],
 'usdt.erc20':['ethereum','USDT',6],
 'usdc.erc20':['ethereum','USDC',6],
 'ethereum.eth':['ethereum','ETH',18],
 'bitcoin.btc':['btc','BTC',8],
 'litecoin.ltc':['ltc','LTC',8],
} as const satisfies Record<InvoiceMethod,readonly [NativeRow['network'],NativeRow['asset'],number]>;

const excludes=['legacy_installations','manual_marks_without_payment_effect','unmatched_transfers'] as const;
const coverage='simple_m0_linked_finalized_effects';
const midnight=(day:string)=>day+'T00:00:00Z';
const contains=(range:AnalyticsRange,day:string|undefined)=>day!==undefined&&range.from<=day&&day<range.to;
const lexical=(a:string,b:string)=>a<b?-1:a>b?1:0;
const unavailable=()=>new Error('demo_report_unavailable');
async function noExport():Promise<never>{throw unavailable()}

function utcDay(value:string|undefined) {
 if(!value||!/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(value)||value.startsWith('0000'))return;
 const ms=Date.parse(value);
 if(Number.isFinite(ms)&&new Date(ms).toISOString().slice(0,19)===value.slice(0,19))return value.slice(0,10);
}

function atomic(value:string,scale:number) {
 const parts=/^(0|[1-9]\d{0,95})(?:\.(\d{1,96}))?$/.exec(value);
 if(!parts)throw unavailable();
 const fraction=(parts[2]??'').replace(/0+$/,'');
 if(fraction.length>scale)throw unavailable();
 return BigInt(parts[1]+fraction.padEnd(scale,'0'));
}

function amount(value:bigint,scale:number,fixed=false) {
 if(!scale)return value.toString();
 const digits=value.toString().padStart(scale+1,'0');
 const suffix=digits.slice(-scale);
 const fraction=fixed?suffix:suffix.replace(/0+$/,'');
 return digits.slice(0,-scale)+(fraction?'.'+fraction:'');
}

function native(projectInvoices:readonly Invoice[],range?:AnalyticsRange) {
 const totals=new Map<InvoiceMethod,Totals>();
 const days=new Map<string,Daily>();
 for(const invoice of projectInvoices){
  const {method,issuedDay,paidDay}=invoice;
  const issued=!range||contains(range,issuedDay),paid=paidDay!==undefined&&(!range||contains(range,paidDay));
  if(!issued&&!paid)continue;
  const counted=atomic(invoice.amount,rails[method][2]);
  if(counted===0n)throw unavailable();
  const row=totals.get(method)??{method,invoiced:0n,paid:0n,invoiceCount:0,paymentCount:0};
  if(issued){row.invoiced+=counted;row.invoiceCount++}
  if(paid){
   row.paid+=counted;row.paymentCount++;
   const key=paidDay+'/'+method;
   const day=days.get(key)??{day:paidDay,method,payment_count:0,paid:0n};
   day.payment_count++;day.paid+=counted;
   days.set(key,day);
  }
  totals.set(method,row);
 }
 const rows=[...totals.values()].sort((a,b)=>lexical(a.method,b.method)).map(row=>{
  const [network,asset,decimals]=rails[row.method];
  return {method:row.method,network,asset,decimals,invoice_count:row.invoiceCount,payment_count:row.paymentCount,
   invoiced_atomic:row.invoiced.toString(),invoiced_amount:amount(row.invoiced,decimals),
   paid_atomic:row.paid.toString(),paid_amount:amount(row.paid,decimals)};
 });
 return {totals:parseNativeTotals(rows,true),days};
}

function original(invoices:readonly Invoice[],range:AnalyticsRange,asOf:string):OriginalCurrencyReportRead {
 type Bucket={currency:string;scale:number;invoiced:bigint;booked:bigint;bookedCount:number;statuses:Record<keyof OriginalRow['statuses'],number>};
 const currencyTotals=new Map<string,Bucket>();
 let entries=0;
 for(const invoice of invoices){
  const scale=originalCurrencyScale(invoice.currency);
  if(scale===undefined)continue;
  const issued=contains(range,invoice.issuedDay),booked=contains(range,invoice.paidDay);
  if(!issued&&!booked)continue;
  entries+=Number(issued)+Number(booked);
  if(entries>2048)return {kind:'window-too-large'};
  const value=atomic(invoice.original,scale);
  if(value===0n)throw unavailable();
  const bucket=currencyTotals.get(invoice.currency)??{currency:invoice.currency,scale,invoiced:0n,booked:0n,bookedCount:0,
   statuses:{waiting:0,expired:0,cancelled:0,booked_verified:0,paid_without_verified_effect:0}};
  if(issued){
   bucket.invoiced+=value;
   const status=invoice.state==='paid'?(invoice.paidDay?'booked_verified':'paid_without_verified_effect'):invoice.state;
   bucket.statuses[status]++;
  }
  if(booked){bucket.booked+=value;bucket.bookedCount++}
  currencyTotals.set(invoice.currency,bucket);
 }
 const rows=[...currencyTotals.values()].sort((a,b)=>lexical(a.currency,b.currency)).map(row=>({
  currency:row.currency,
  invoiced:{count:Object.values(row.statuses).reduce((count,value)=>count+value,0),amount:amount(row.invoiced,row.scale,true)},
  booked:{count:row.bookedCount,amount:amount(row.booked,row.scale,true)},
  statuses:row.statuses,
 }));
 return {kind:'ready',report:{asOf,rows}};
}

function analytics(invoices:readonly Invoice[],range:AnalyticsRange,asOf:string):Analytics {
 const count:Counts={issued:0,booked:0,ack:0,noAck:0};
 const rows=new Map<string,AnalyticsRow>();
 for(const invoice of invoices){
  if(!contains(range,invoice.issuedDay)||!Object.hasOwn(methodLabels,invoice.method))continue;
  const method=invoice.method as CheckoutAnalyticsMethod;
  const key=invoice.issuedDay+'/'+method;
  const booked=invoice.paidDay!==undefined,ack=booked&&invoice.merchant_hook&&invoice.delivery==='acknowledged';
  const row=rows.get(key)??{day:invoice.issuedDay,method,issued:0,booked:0,ack:0,noAck:0};
  for(const totals of [count,row]){
   totals.issued++;
   if(booked)totals.booked++;
   if(ack)totals.ack++;
   if(booked&&!ack)totals.noAck++;
  }
  rows.set(key,row);
 }
 return guestCheckoutAnalytics(Object.freeze({asOf,count:Object.freeze(count),
  ready:Object.freeze({state:'not_instrumented',count:null}),
  rows:Object.freeze([...rows.entries()].sort((a,b)=>lexical(a[0],b[0])).map(([,row])=>Object.freeze(row))),
 }));
}

function originalInvoice(invoice:Invoice):OriginalCurrencyOrder|undefined {
 const scale=originalCurrencyScale(invoice.currency);
 if(invoice.method!=='usdt.bep20'||scale===undefined||!utcDay(invoice.expires))return;
 try{
  const oldAmount=amount(atomic(invoice.amount,2),2,true);
  const minor=atomic(invoice.original,scale);
  return decodeOriginalCurrencyOrder({
   fiat:invoice.currency,fiat_scale:scale,fiat_minor:minor.toString(),money:amount(minor,scale,true),
   actual_amount:oldAmount,actual_amount_raw:atomic(invoice.amount,18).toString(),
   trade_id:invoice.trade,external_order_id:invoice.external,trade_type:invoice.method,status:invoice.state,
   delivery_state:invoice.delivery,created_at:invoice.at.replace(/\.0+Z$/,'Z'),expires_at:invoice.expires?.replace(/\.0+Z$/,'Z'),
  },invoice.trade);
 }catch{return}
}

export function demoReports(projects:readonly Project[],orders:()=>readonly DemoReportOrder[],current:()=>boolean):Reports {
 const catalogue=new Map(projects.map(({id,name})=>[id,name]));
 function requireCurrent(signal:AbortSignal) {
  if(!current()||signal.aborted)throw unavailable();
 }
 async function read<T>(signal:AbortSignal,projectID:string|undefined,project:(items:readonly Invoice[],asOf:string)=>T):Promise<T> {
  requireCurrent(signal);
  await Promise.resolve();
  requireCurrent(signal);
  const now=Date.now(),asOf=new Date(now).toISOString();
  const items:Invoice[]=[];
  const seen=new Set<string>();
  for(const invoice of orders()){
   if(!catalogue.has(invoice.project)||projectID!==undefined&&invoice.project!==projectID)continue;
   const issuedDay=utcDay(invoice.at);
   if(!issuedDay||Date.parse(invoice.at)>now||!Object.hasOwn(rails,invoice.method))continue;
   const key=invoice.project+'/'+invoice.trade;
   if(seen.has(key))throw unavailable();
   seen.add(key);
   const paidDay=invoice.state==='paid'&&invoice.included&&Date.parse(invoice.included)<=now?utcDay(invoice.included):undefined;
   items.push({...invoice,issuedDay,paidDay});
  }
  const result=project(items,asOf);
  requireCurrent(signal);
  return result;
 }
 function windowFor(range:AnalyticsRange,asOf:string) {
  const valid=checkoutAnalyticsRange(range.from,range.to);
  if(!valid||valid.to>asOf.slice(0,10))throw unavailable();
  return valid;
 }
 const admitted=(projectID:string)=>current()&&catalogue.has(projectID);
 const access=(projectID:string)=>{
  const active=()=>admitted(projectID);
  return {
   current:active,
   native:(range:AnalyticsRange,signal:AbortSignal)=>read(signal,projectID,(items,asOf)=>{
    const frame=windowFor(range,asOf);
    return {from:midnight(frame.from),to:midnight(frame.to),
     invoice_time_basis:'created_at',payment_time_basis:'verified_block_inclusion',coverage,excludes,
     delegated_ethereum_evidence:false,totals:native(items,frame).totals} as const;
   }),
   original:(range:AnalyticsRange,signal:AbortSignal)=>read(signal,projectID,(items,asOf)=>original(items,windowFor(range,asOf),asOf)),
  };
 };
 return {
  receiptTotals(projectID,signal){
   return read(signal,projectID,items=>native(items).totals.filter(row=>row.payment_count>0));
  },
  overview(body,signal){
   const query=body as {from?:unknown;to?:unknown;live?:unknown;project?:unknown};
   const project=query.project;
   if(project!==undefined&&(typeof project!=='string'||!admitted(project)))return Promise.reject(unavailable());
   return read(signal,project,(items,asOf)=>{
    const range=checkoutAnalyticsRange(query.from,query.to);
    const today=asOf.slice(0,10);
    const tomorrow=new Date(Date.parse(today)+86_400_000).toISOString().slice(0,10);
    if(!range||(query.live===true?range.to!==tomorrow:range.to>today))throw unavailable();
    const selected=new Map<string,Invoice[]>();
    for(const item of items){
     const entries=selected.get(item.project)??[];
     entries.push(item);
     selected.set(item.project,entries);
    }
    const daily=new Map<string,Daily>();
    const reports=[...catalogue].filter(([id])=>project===undefined||id===project).map(([project_id,name])=>{
     const {totals,days}=native(selected.get(project_id)??[],range);
     for(const [key,day] of days){
      const prior=daily.get(key);
      daily.set(key,prior?{...day,payment_count:day.payment_count+prior.payment_count,paid:day.paid+prior.paid}:day);
     }
     return {project_id,name,totals};
    });
    const days=[...daily.entries()].sort((a,b)=>lexical(a[0],b[0])).map(([,row])=>({
     day:row.day,method:row.method,payment_count:row.payment_count,paid_atomic:row.paid.toString(),
    }));
    return {...range,as_of:asOf,coverage,utxo_evidence:true,projects:reports,days};
   });
  },
  overviewReportLease(projectID){
   if(!admitted(projectID))return;
   const {current,native}=access(projectID);
   return {projectID,current,native};
  },
  financialReportLease(projectID):FinancialReportLease|undefined{
   if(!admitted(projectID))return;
   return {projectID,...access(projectID),confirmExport:async()=>false,nativeCSV:noExport,originalCSV:noExport};
  },
  projectOverviewActivityRead(projectID){
   if(!admitted(projectID))return;
   const {current,original}=access(projectID);
   return {current,original};
  },
  checkoutAnalyticsReportLease(projectID){
   if(!admitted(projectID))return;
   const {current}=access(projectID);
   return {
    current,confirm:async()=>false,csv:noExport,
    analytics:(range,signal)=>read(signal,projectID,(items,asOf)=>analytics(items,windowFor(range,asOf),asOf)),
    audience:(week,signal)=>read<Audience>(signal,projectID,()=>{
     if(!closedWeeks().includes(week))throw unavailable();
     return {week,mode:'device',state:'unpublished',countries:[],devices:[]};
    }),
    read:(selection,signal)=>read<Publication>(signal,projectID,()=>{
     countryPath(selection);
     return {asset:selection.asset,state:'off',cells:[]};
    }),
   };
  },
  originalCurrencyOrdersLease(projectID){
   if(!admitted(projectID))return;
   const {current}=access(projectID);
   const pageKey=({createdAt,tradeID}:OriginalCurrencyOrder)=>createdAt+'|'+tradeID;
   return {
    current,
    checkoutForDetail:()=>undefined,
    page:(cursor,signal)=>read(signal,projectID,items=>{
     const prefix=projectID+'|';
     if(cursor!==undefined&&(!cursor.startsWith(prefix)||
      !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ\|[A-Za-z0-9]{18}$/.test(cursor.slice(prefix.length))))throw unavailable();
     const listed=items.map(originalInvoice).filter((invoice):invoice is OriginalCurrencyOrder=>invoice!==undefined);
     const before=cursor?.slice(prefix.length);
     const page=listed.filter(item=>before===undefined||pageKey(item)<before).sort((a,b)=>lexical(pageKey(b),pageKey(a)));
     const rows=page.slice(0,originalCurrencyPageSize);
     return {rows,next:page.length>rows.length?prefix+pageKey(rows[rows.length-1]):null};
    }),
    detail:(tradeID,signal)=>read(signal,projectID,items=>{
     const invoice=items.find(item=>item.trade===tradeID);
     const detail=invoice&&originalInvoice(invoice);
     if(!detail)throw unavailable();
     return detail;
    }),
   };
  },
 };
}

export function demoProjectIndex(orders:readonly DemoReportOrder[],scope:readonly Project[],query:{projects?:string[];from?:string;to?:string}){
 const {projects,from,to}=query;
 if(!Array.isArray(projects)||!from||!to||projects.some(id=>!scope.some(p=>p.id===id)))throw unavailable();
 return {projects:projects.map((project)=>{
  const all=orders.filter(order=>order.project===project);
  const period=all.filter(row=>{const day=utcDay(row.at);return day&&day>=from&&day<=to});
  const counts={waiting:0,paid:0,expired:0,cancelled:0};
  const days=new Map<string,{day:string;method:InvoiceMethod;payments:number;usd:bigint;units:bigint}>();
  let paidUSD=0n;
  for(const row of period){
   counts[row.state]++;
   if(row.state!=='paid')continue;
   const day=utcDay(row.at)!,method=row.method,key=day+'/'+method;
   const group=days.get(key)??{day,method,usd:0n,units:0n,payments:0};
   const usd=atomic(row.money,2);
   group.payments++;group.usd+=usd;paidUSD+=usd;
   group.units+=atomic(row.amount,rails[method][2]);
   days.set(key,group);
  }
  return {project,...counts,total:period.length,paid_usd:amount(paidUSD,2,true),
   methods:[...new Set(all.map(row=>row.method))],unread:all.reduce((n,row)=>n+row.unread,0),
   recent:period.slice(0,6).map(({trade,external,method,amount,state,at})=>({trade,external,method,amount,state,at})),
   days:[...days.values()].map(({day,method,payments,usd,units})=>({day,method,payments,
    paid_usd:amount(usd,2,true),paid_amount:amount(units,rails[method][2])})),
  };
 })};
}
