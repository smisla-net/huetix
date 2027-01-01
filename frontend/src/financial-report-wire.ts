import { hasOwnerNoStore } from "./owner-no-store.ts";
import {knownReportDay} from './financial-day-range.ts';
import { checkoutAnalyticsRange, type AnalyticsRange } from './gateway/checkout-analytics-report.ts';
import type { OriginalCurrencyReportRead, OriginalCurrencyCSVRead } from './gateway/original-currency-report.ts';
import { readGatewayWire } from './gateway/orders.ts';

const rails={
 'usdt.bep20':['bsc','USDT',18],
 'usdc.bep20':['bsc','USDC',18],
 'bsc.bnb':['bsc','BNB',18],
 'ton.gram':['ton','GRAM',9],
 'usdt.ton':['ton','USDT',6],
 'usdt.trc20':['tron','USDT',6],
 'tron.trx':['tron','TRX',6],
 'usdt.erc20':['ethereum','USDT',6],
 'usdc.erc20':['ethereum','USDC',6],
 'ethereum.eth':['ethereum','ETH',18],
 'bitcoin.btc':['btc','BTC',8],
 'litecoin.ltc':['ltc','LTC',8],
} as const;
const rowKeys=['method','network','asset','decimals','invoice_count','invoiced_atomic','invoiced_amount','payment_count','paid_atomic','paid_amount'] as const;
const reportKeys=['from','to','invoice_time_basis','payment_time_basis','coverage','excludes','delegated_ethereum_evidence','totals'] as const;
const excluded=['legacy_installations','manual_marks_without_payment_effect','unmatched_transfers'] as const;
const header=['row_kind','from_utc','to_utc','invoice_time_basis','payment_time_basis','coverage','excludes','delegated_ethereum_evidence',...rowKeys].join(',');
const failure=()=>new Error('financial_report_unavailable');
export const nativeReportCSVName='huetix-project-report.csv';
const midnight=(day:string)=>day+'T00:00:00Z';
type Method=keyof typeof rails;
export type NativeRow=Readonly<{method:Method;network:typeof rails[Method][0];asset:typeof rails[Method][1];decimals:number;
 invoice_count:number;invoiced_atomic:string;invoiced_amount:string;payment_count:number;paid_atomic:string;paid_amount:string}>;
type NativeReport=Readonly<{from:string;to:string;invoice_time_basis:'created_at';payment_time_basis:'verified_block_inclusion';
 coverage:'simple_m0_linked_finalized_effects';excludes:typeof excluded;delegated_ethereum_evidence:boolean;totals:readonly NativeRow[]}>;

export type FinancialReportLease=Readonly<{
 projectID:string;
 current():boolean;
 confirmExport(signal:AbortSignal):Promise<boolean>;
 original(range:AnalyticsRange,signal:AbortSignal):Promise<OriginalCurrencyReportRead>;
 originalCSV(range:AnalyticsRange,signal:AbortSignal):Promise<OriginalCurrencyCSVRead>;
 native(range:AnalyticsRange,signal:AbortSignal):Promise<NativeReport>;
 nativeCSV(range:AnalyticsRange,signal:AbortSignal):Promise<string>;
}>;

function days(range:AnalyticsRange){
 const valid=checkoutAnalyticsRange(range.from,range.to);
 if(!valid)throw failure();
 return {from:midnight(valid.from),to:midnight(valid.to)};
}
export function nativeReportSuffix(range:AnalyticsRange){
 return '/report?'+new URLSearchParams(days(range));
}
function exact(raw:unknown,keys:readonly string[]):raw is Record<string,unknown>{
 return raw!==null&&typeof raw==='object'&&!Array.isArray(raw)&&Object.keys(raw).length===keys.length&&keys.every(k=>Object.hasOwn(raw,k));
}
function count(raw:unknown):raw is number{
 return typeof raw==='number'&&Number.isSafeInteger(raw)&&raw>=0;
}
function isMethod(m:unknown):m is Method{
 return typeof m==='string'&&Object.hasOwn(rails,m);
}
function exactAmount(atoms:unknown,amount:unknown,decimals:number):atoms is string{
 if(typeof atoms!=='string'||!/^(?:0|[1-9][0-9]{0,95})$/.test(atoms))return false;
 const padded=atoms.padStart(decimals+1,'0');
 const cents=padded.slice(-decimals).replace(/0+$/,'');
 return amount===padded.slice(0,-decimals)+(cents?'.'+cents:'');
}
export function parseNativeTotals(raw:unknown,includeUTXO=false):readonly NativeRow[]{
 if(!Array.isArray(raw)||raw.length>Object.keys(rails).length)throw failure();
 const seen=new Set<Method>();
 const totals=raw.map((row:unknown):NativeRow=>{
  if(!exact(row,rowKeys)||!isMethod(row.method)||seen.has(row.method))throw failure();
  if(!includeUTXO&&(row.method==='bitcoin.btc'||row.method==='litecoin.ltc'))throw failure();
  const [network,asset,decimals]=rails[row.method];
  if(row.network!==network||row.asset!==asset||row.decimals!==decimals||
    !count(row.invoice_count)||!count(row.payment_count)||
    !exactAmount(row.invoiced_atomic,row.invoiced_amount,decimals)||!exactAmount(row.paid_atomic,row.paid_amount,decimals))throw failure();
  seen.add(row.method);
  return Object.freeze({method:row.method,network,asset,decimals,invoice_count:row.invoice_count,invoiced_atomic:row.invoiced_atomic,
   invoiced_amount:row.invoiced_amount as string,payment_count:row.payment_count,paid_atomic:row.paid_atomic,paid_amount:row.paid_amount as string});
 });
 return Object.freeze(totals);
}
function parseNative(raw:unknown,range:AnalyticsRange):NativeReport{
 const expected=days(range);
 if(!exact(raw,reportKeys)||raw.from!==expected.from||raw.to!==expected.to||
    raw.invoice_time_basis!=='created_at'||raw.payment_time_basis!=='verified_block_inclusion'||
    raw.coverage!=='simple_m0_linked_finalized_effects'||!Array.isArray(raw.excludes)||
    raw.excludes.length!==excluded.length||!excluded.every((x,i)=>Array.isArray(raw.excludes)&&raw.excludes[i]===x)||
    typeof raw.delegated_ethereum_evidence!=='boolean')throw failure();
 const totals=parseNativeTotals(raw.totals);
 return Object.freeze({...expected,invoice_time_basis:'created_at',payment_time_basis:'verified_block_inclusion',
  coverage:'simple_m0_linked_finalized_effects',excludes:excluded,delegated_ethereum_evidence:raw.delegated_ethereum_evidence,totals});
}
function responseOK(reply:Response,media:string){
 const vary=reply.headers.get('vary')?.split(',').some(x=>x.trim().toLowerCase()==='accept');
 return reply.status===200&&reply.type==='basic'&&!reply.redirected&&hasOwnerNoStore(reply.headers.get('cache-control'))&&
  vary&&reply.headers.get('content-type')?.split(';')[0]?.trim().toLowerCase()===media;
}
export async function readNativeReport(reply:Response,range:AnalyticsRange,signal:AbortSignal){
 if(!responseOK(reply,'application/json'))throw failure();
 const raw=await readGatewayWire(reply,signal,16_384);
 if(!exact(raw,['code','data'])||raw.code!==200)throw failure();
 return parseNative(raw.data,range);
}
async function readCSVText(reply:Response,signal:AbortSignal){
 const reader=reply.body?.getReader();
 if(!reader)throw failure();
 const decoder=new TextDecoder('utf-8',{fatal:true,ignoreBOM:true});
 let size=0,csv='',stopped=signal.aborted;
 const stop=()=>{stopped=true;void reader.cancel().catch(()=>undefined)};
 signal.addEventListener('abort',stop,{once:true});
 const timer=setTimeout(stop,5_000);
 try{
  for(;;){
   if(stopped)throw failure();
   const part=await reader.read();
   if(stopped)throw failure();
   if(part.done)break;
   size+=part.value.byteLength;
   if(size>16_384)throw failure();
   csv+=decoder.decode(part.value,{stream:true});
  }
  return csv+decoder.decode();
 }finally{
  clearTimeout(timer);
  signal.removeEventListener('abort',stop);
  void reader.cancel().catch(()=>undefined);
  reader.releaseLock();
 }
}
export async function readNativeReportCSV(reply:Response,range:AnalyticsRange,signal:AbortSignal){
 if(!responseOK(reply,'text/csv')||reply.headers.get('content-type')!=='text/csv; charset=utf-8'||
    reply.headers.get('content-disposition')!=='attachment; filename="'+nativeReportCSVName+'"')throw failure();
 const csv=await readCSVText(reply,signal), lines=csv.split('\r\n');
 if(lines.length<3||lines.length>12||lines.pop()!==''||lines.shift()!==header)throw failure();
 const parseCount=(v:string)=>/^(?:0|[1-9]\d{0,15})$/.test(v)?Number(v):NaN;
 const totals:unknown[]=[];
 let facts:string[]|undefined;
 for(const line of lines){
  const fields=line.split(',');
  if(fields.length!==18||fields.some(v=>v!==''&&!/^[A-Za-z0-9][A-Za-z0-9_.:;-]*$/.test(v)))throw failure();
  if(!facts)facts=fields.slice(1,8);
  else if(facts.some((x,i)=>fields[i+1]!==x))throw failure();
  if(fields[0]==='empty'&&lines.length===1&&fields.slice(8).every(v=>v===''))continue;
  if(fields[0]!=='total')throw failure();
  const [method,network,asset,rawDec,ic,ia,im,pc,pa,pm]=fields.slice(8);
  totals.push({method,network,asset,decimals:parseCount(rawDec),invoice_count:parseCount(ic),invoiced_atomic:ia,
   invoiced_amount:im,payment_count:parseCount(pc),paid_atomic:pa,paid_amount:pm});
 }
 if(!facts||(facts[6]!=='true'&&facts[6]!=='false'))throw failure();
 const [from,to,invoice_time_basis,payment_time_basis,coverage,omit,delegated]=facts;
 parseNative({from,to,invoice_time_basis,payment_time_basis,coverage,excludes:omit.split(';'),delegated_ethereum_evidence:delegated==='true',totals},range);
 return csv;
}

export type ReceiptDayTotal={day:string;method:NativeRow['method'];payment_count:number;paid_atomic:string};
export function decodeWorkspaceReport(value:unknown,range:{from:string;to:string},scope:readonly {projectID:string;name:string}[]){
 const failure=new Error('workspace_report_unavailable');
 if(!exact(value,['from','to','as_of','coverage','utxo_evidence','projects','days'])||value.from!==range.from||value.to!==range.to||
  typeof value.as_of!=='string'||!/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(value.as_of)||!Number.isFinite(Date.parse(value.as_of))||
  value.coverage!=='simple_m0_linked_finalized_effects'||typeof value.utxo_evidence!=='boolean'||
  !Array.isArray(value.projects)||value.projects.length!==scope.length||scope.length>1000)throw failure;
 const names=new Map(scope.map(project=>[project.projectID,project.name]));
 const utxo=value.utxo_evidence;
 const projects=value.projects.map(raw=>{
  if(!exact(raw,['project_id','name','totals'])||typeof raw.project_id!=='string'||typeof raw.name!=='string'||names.get(raw.project_id)!==raw.name)throw failure;
  names.delete(raw.project_id);
  return {id:raw.project_id,name:raw.name,totals:parseNativeTotals(raw.totals,utxo)};
 });
 const methods=new Set(projects.flatMap(project=>project.totals.map(row=>row.method)));
 if(!Array.isArray(value.days)||value.days.length>31*12)throw failure;
 const days:ReceiptDayTotal[]=[];
 const seen=new Set<string>();
 for(const row of value.days){
  if(!exact(row,['day','method','payment_count','paid_atomic'])||typeof row.day!=='string'||!knownReportDay(row.day)||
   row.day<range.from||row.day>=range.to||typeof row.method!=='string'||!methods.has(row.method as NativeRow['method'])||
   typeof row.payment_count!=='number'||!Number.isSafeInteger(row.payment_count)||row.payment_count<1||
   typeof row.paid_atomic!=='string'||!(/^[1-9]\d{0,95}$/.test(row.paid_atomic)))throw failure;
  const key=row.day+'/'+row.method;
  if(seen.has(key))throw failure;
  seen.add(key);
  days.push({day:row.day,method:row.method as NativeRow['method'],payment_count:row.payment_count,paid_atomic:row.paid_atomic});
 }
 // Totals and daily values are one snapshot. Reject partial or mixed rows.
 const all=projects.flatMap(project=>project.totals);
 for(const method of methods){
  const totals=all.filter(row=>row.method===method),daily=days.filter(row=>row.method===method);
  if(totals.reduce((n,row)=>n+BigInt(row.paid_atomic),0n)!==daily.reduce((n,row)=>n+BigInt(row.paid_atomic),0n)||
   totals.reduce((n,row)=>n+BigInt(row.payment_count),0n)!==daily.reduce((n,row)=>n+BigInt(row.payment_count),0n))throw failure;
 }
 return {projects,days};
}
export function receiptDecimal(raw:bigint,precision:number){
 if(precision===0)return raw.toString();
 const whole=raw.toString().padStart(precision+1,'0'),fraction=whole.slice(-precision).replace(/0+$/,'');
 return whole.slice(0,-precision)+(fraction?'.'+fraction:'');
}
