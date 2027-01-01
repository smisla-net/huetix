import {useEffect,useState} from 'react';
import {MessagesSquare} from 'lucide-react';
import {Badge} from './registry/ui/badge';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {displayCurrency,formatDate} from './owner-time';
import {translate} from './project-config';
import {isInvoiceMethod,type InvoiceMethod} from './ordinary-invoice-wire';
import {convertRate,freshMarket,type RateMarket} from './rate-rule-model';
import {knownReportDay,type DayRange} from './financial-day-range';
export const projectNetworks=[
 {short:'BSC',name:'BNB Smart Chain',coin:'BNB'},{short:'TON',name:'TON',coin:'TON'},
 {short:'TRON',name:'TRON',coin:'TRX'},{short:'Ethereum',name:'Ethereum',coin:'ETH'},
 {short:'Bitcoin',name:'Bitcoin',coin:'BTC'},{short:'Litecoin',name:'Litecoin',coin:'LTC'},
] as const;
export type ProjectBrand={accent:''|'blue'|'green'|'purple'|'orange';logo:string};
export function projectBrand(raw:unknown):ProjectBrand|undefined{
 if(!raw||typeof raw!=='object')return undefined;
 const {accent,logo}=raw as Partial<ProjectBrand>;
 const validAccent=accent===''||accent==='blue'||accent==='green'||accent==='purple'||accent==='orange';
 const validLogo=typeof logo==='string'&&(logo===''||logo.length<=131072&&logo.length%4===0&&/^\/9j\/[A-Za-z0-9+/]*={0,2}$/.test(logo));
 return {accent:validAccent?accent:'',logo:validLogo?logo:''};
}
export type ProjectFigures={
 project:string;total:number;paid:number;waiting:number;expired:number;cancelled:number;
 unread:number;paid_usd:string;methods:InvoiceMethod[];brand?:ProjectBrand;
 recent:{trade:string;external?:string;method:InvoiceMethod;amount:string;state:'paid'|'expired'|'waiting'|'cancelled';at:string}[];
 days:{day:string;method:InvoiceMethod;payments:number;paid_usd:string;paid_amount:string}[];
};
type Results={key:string;data?:Map<string,ProjectFigures>;error?:boolean};
export function projectFigures(raw:unknown,ids:string[],dates:DayRange){
 const rows=(raw as {projects?:ProjectFigures[]})?.projects;
 const count=(n:number)=>Number.isSafeInteger(n)&&n>=0;
 const decimal=(s:string)=>typeof s==='string'&&/^(0|[1-9][0-9]{0,42})(\.\d{1,18})?$/.test(s);
 const result=new Map<string,ProjectFigures>();
 if(!Array.isArray(rows)||rows.length!==ids.length)throw Error('project_index');
 for(const row of rows){
  if(!row||!ids.includes(row.project)||result.has(row.project)||
    ![row.total,row.waiting,row.expired,row.cancelled,row.paid,row.unread].every(count)||
    row.total!==row.waiting+row.expired+row.cancelled+row.paid||!decimal(row.paid_usd)||
    !Array.isArray(row.methods)||!row.methods.every(isInvoiceMethod)||
    !Array.isArray(row.days)||!row.days.every(d=>knownReportDay(d.day)&&d.day>=dates.from&&d.day<=dates.to&&decimal(d.paid_usd)&&
     isInvoiceMethod(d.method)&&decimal(d.paid_amount)&&count(d.payments)&&d.payments>0)||
    !Array.isArray(row.recent)||!row.recent.every(r=>typeof r.trade==='string'&&(!r.external||typeof r.external==='string')&&
     isInvoiceMethod(r.method)&&decimal(r.amount)&&['paid','expired','waiting','cancelled'].includes(r.state)&&Number.isFinite(Date.parse(r.at))))throw Error('project_index');
  if(new Set(row.days.map(d=>d.day+'/'+d.method)).size!==row.days.length||
    row.days.reduce((n,d)=>n+d.payments,0)!==row.paid)throw Error('project_days');
  result.set(row.project,{...row,brand:projectBrand(row.brand)});
 }
 return result;
}
// Tie the read to the requested directory page and UTC window. Never show
// the prior selection's totals while the next page is loading.
export function useProjectIndex(owner:Owner,projects:readonly {id:string}[],dates:DayRange){
 const [result,setResult]=useState<Results>(),[market,setMarket]=useState<RateMarket>({});
 const [attempt,next]=useState(0);
 const ids=projects.map(p=>p.id).join(','),key=[ids,dates.from,dates.to,attempt].join('|');
 useEffect(()=>{
  if(!ids)return;
  const ctl=new AbortController(),scope=ids.split(',');
  void owner.workspace('project-index',ctl.signal,{projects:scope,...dates})
   .then(raw=>projectFigures(raw,scope,dates))
   .then(data=>{if(!ctl.signal.aborted)setResult({key,data})})
   .catch(()=>{if(!ctl.signal.aborted)setResult({key,error:true})});
  return ()=>ctl.abort();
 },[ids,key,owner,dates.from,dates.to]);
 useEffect(()=>{
  const ctl=new AbortController();
  void owner.workspace('rates',ctl.signal).then(data=>{
   if(!ctl.signal.aborted)setMarket((data as {market?:RateMarket})?.market??{});
  }).catch(()=>{});
  return ()=>ctl.abort();
 },[owner,attempt]);
 return {data:result?.key===key?result.data:undefined,error:result?.key===key&&result.error,retry:()=>next(v=>v+1),market};
}
export function projectTotal(figures:Pick<ProjectFigures,'paid_usd'>,market:RateMarket){
 const rate=displayCurrency()==='USDT'?freshMarket(market['usdt.bep20']):undefined;
 const quote=convertRate(rate?.rate,figures.paid_usd,2);
 const amount=quote??figures.paid_usd,[whole,decimal='']=amount.split('.');
 const formatted=whole.replace(/\B(?=(\d{3})+(?!\d))/g,'\u2009')+'.'+decimal.padEnd(2,'0');
 return {value:(quote?'≈ ':'')+formatted,currency:quote?'USDT':'USD',amount};
}
export function ProjectBadge({count,lang}:{count?:number;lang:Lang}){
 if(!count)return null;
 const title=translate(lang)('Непрочитанные обращения','Unread tickets','未读工单')+' · '+count;
 return <Badge size="sm" className="inbox-unread-count" aria-label={title} title={title} data-unread-count={count}>
  <MessagesSquare size={12} aria-hidden="true"/>{count>99?'99+':count}
 </Badge>;
}
export function InvoiceChart({buckets,lang,currency}:{buckets:{from:string;to:string;value:number}[];lang:Lang;currency:string}){
 const t={chart:translate(lang)('Оплаченные счета по дате создания','Paid invoices by creation date','按创建日期统计已支付账单')}, [hover,setHover]=useState<number|null>(null);
 const format=(amount:number)=>amount.toFixed(2);
 const max=Math.max(0,...buckets.map(b=>b.value)),scale=max||1;
 const chosen=hover===null?null:buckets[hover]??null;
 const date=(b:{from:string;to:string})=>formatDate(b.from,lang,b.from.slice(0,4)!==new Date().toISOString().slice(0,4))+(b.from===b.to?'':' – '+formatDate(b.to,lang,b.to.slice(0,4)!==new Date().toISOString().slice(0,4)));
 const width=320,height=90,top=5,baseline=85;
 const x=(i:number)=>width*(i+.5)/Math.max(1,buckets.length);
 const y=(v:number)=>baseline-(baseline-top)*v/scale;
 const line=buckets.map((b,i)=>(i?'L':'M')+x(i)+','+y(b.value)).join(' ');
 const area=buckets.length>1?line+' L'+x(buckets.length-1)+','+baseline+' L'+x(0)+','+baseline+' Z':'';
 return <div className="project-invoice-chart" data-project-chart aria-label={t.chart} onPointerLeave={()=>setHover(null)}>
 <div className="project-chart-head"><h4>{t.chart}</h4><span>{currency}</span></div>
 <div className="project-chart-value" aria-live="polite">{chosen?<span>{date(chosen)} · {format(chosen.value)} {currency}</span>:<span aria-hidden="true">{format(max)}</span>}</div>
 <div className="project-chart-plot">
 <svg className="project-area-chart" viewBox={'0 0 '+width+' '+height} preserveAspectRatio="none" aria-hidden="true">
 {[top,(top+baseline)/2,baseline].map(v=><line key={v} x1={0} x2={width} y1={v} y2={v} className="chart-grid" vectorEffect="non-scaling-stroke"/>)}
 {area&&<path data-project-area d={area} className="chart-area"/>}
 {line&&<path d={line} className="chart-line" fill="none" vectorEffect="non-scaling-stroke"/>}
 {chosen&&hover!==null&&<line x1={x(hover)} x2={x(hover)} y1={top} y2={baseline} className="chart-crosshair" vectorEffect="non-scaling-stroke"/>}
 </svg>
 {(chosen||buckets.length===1)&&<span className="chart-point project-area-point" aria-hidden="true" style={{left:(x(hover??0)/width*100)+'%',top:(y((chosen??buckets[0]).value)/height*100)+'%'}}/>}
 <div className="project-chart-targets" style={{'--bar-count':buckets.length||1} as React.CSSProperties}>
 {buckets.map((b,i)=><button key={b.from} type="button" className="project-chart-target" data-project-chart-value={b.value} data-project-chart-from={b.from} data-project-chart-to={b.to} aria-label={date(b)+': '+format(b.value)+' '+currency} title={date(b)+' · '+format(b.value)+' '+currency} onMouseEnter={()=>setHover(i)} onFocus={()=>setHover(i)} onBlur={()=>setHover(null)} onClick={()=>setHover(i)}/>)}
 </div>
 </div>
 <div className="project-chart-foot"><span>{buckets.length?formatDate(buckets[0].from,lang,false):'—'}</span><span>{buckets.length>1?formatDate(buckets[buckets.length-1].to,lang,false):''}</span></div>
 </div>
}
