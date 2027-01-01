import {useEffect,useState} from 'react';
import {Download} from 'lucide-react';
import {FinancialDays,closedReportRange,defaultFinancialDays,type DayRange} from './financial-days';
import {knownReportDay,shiftReportDay} from './financial-day-range';
import {Button} from './registry/ui/button';
import {Box} from './operator-read-box';
import {translate} from './project-config';
import type {Owner} from './owner';
import type {Lang} from './i18n';

type Counts={enabled:boolean;rows:{day:string;requests:bigint}[]};
function fields(raw:unknown,keys:readonly string[]):raw is Record<string,unknown>{
 return raw!==null&&typeof raw==='object'&&!Array.isArray(raw)&&Object.keys(raw).length===keys.length&&keys.every(key=>Object.hasOwn(raw,key));
}
function parseCounts(raw:unknown,projectID:string,range:DayRange):Counts{
 const failure=new Error('checkout_request_report_unavailable');
 if(!fields(raw,['project_id','enabled','from','to','days'])||raw.project_id!==projectID||
  typeof raw.enabled!=='boolean'||raw.from!==range.from||raw.to!==range.to||
  !Array.isArray(raw.days)||raw.days.length>31||(!raw.enabled&&raw.days.length>0))throw failure;
 let previous='';
 const rows=raw.days.map((row:unknown)=>{
  if(!fields(row,['day','requests'])||typeof row.day!=='string'||!knownReportDay(row.day)||
   row.day<range.from||row.day>=range.to||row.day<=previous||typeof row.requests!=='string'||
   !/^[1-9]\d{0,18}$/.test(row.requests))throw failure;
  previous=row.day;
  return {day:row.day,requests:BigInt(row.requests)};
 });
 return {enabled:raw.enabled,rows};
}

export function CheckoutRequestReport({owner,projectID,lang}:{owner:Owner;projectID:string;lang:Lang}){
 const t=translate(lang),today=new Date().toISOString().slice(0,10),fmt=new Intl.NumberFormat(lang);
 const [dates,setDates]=useState<DayRange>(()=>defaultFinancialDays(today));
 const [retry,setRetry]=useState(0);
 const [loaded,setLoaded]=useState<{dates:DayRange;session:ReturnType<Owner['getSnapshot']>;value:Counts|'error'}>();
 useEffect(()=>{
  const ctl=new AbortController(),{signal}=ctl,session=owner.getSnapshot(),range=closedReportRange(dates,today);
  const commit=(value:Counts|'error')=>{
   if(!signal.aborted&&owner.getSnapshot()===session)setLoaded({dates,session,value});
  };
  const timeout=setTimeout(()=>{commit('error');ctl.abort()},12000);
  setLoaded(undefined);
  if(range)void owner.workspace('projects/'+projectID+'/audience',signal,range)
   .then(raw=>parseCounts(raw,projectID,range)).then(commit,()=>commit('error')).finally(()=>clearTimeout(timeout));
  else commit('error');
  return ()=>{ctl.abort();clearTimeout(timeout)};
 },[owner,projectID,dates,today,retry]);
 const value=loaded?.dates===dates&&loaded.session===owner.getSnapshot()?loaded.value:undefined;
 const help=t('Запросы оформления из checkout · UTC. Повторные открытия учитываются.','Checkout page requests · UTC. Repeat opens are counted.','付款页面请求 · UTC。重复打开也计数。');
 const countRows=value&&value!=='error'&&value.enabled?value.rows:undefined;
 const counts=new Map(countRows?.map(row=>[row.day,row.requests]));
 const filled:{day:string;requests:bigint}[]=[];
 if(countRows?.length)for(let day=dates.from;day<=dates.to&&filled.length<31;day=shiftReportDay(day,1)){
  filled.push({day,requests:counts.get(day)??0n});
 }
 const total=filled.reduce((sum,row)=>sum+row.requests,0n);
 const max=filled.reduce((peak,row)=>row.requests>peak?row.requests:peak,0n);
 function download(){
  if(!filled.length||loaded?.session!==owner.getSnapshot())return;
  const data=['date_utc,checkout_requests',...filled.map(row=>row.day+','+row.requests)].join('\r\n')+'\r\n';
  const url=URL.createObjectURL(new Blob([data],{type:'text/csv;charset=utf-8'}));
  const link=document.createElement('a');
  link.href=url;
  link.download='huetix-checkout-requests-'+dates.from+'-'+dates.to+'.csv';
  link.click();
  setTimeout(()=>URL.revokeObjectURL(url),1000);
 }
 if(!value||value!=='error'&&!value.enabled)return null;
 return <Box title={t('Запросы страницы оплаты','Checkout page requests','支付页请求')}>
  <div className="hx-checkout-trend" data-checkout-request-report>
  <div className="hx-audience-controls"><FinancialDays lang={lang} today={today} value={dates} onChange={setDates}/>
   <Button type="button" variant="outline" size="sm" disabled={!filled.length} onClick={download}><Download size={15}/>CSV</Button>
  </div>
  <p>{help}</p>
  {value==='error'?<div className="hx-trend-status" role="alert">
   <span>{t('Статистика недоступна.','Statistics unavailable.','统计暂不可用。')}</span>
   <Button variant="outline" size="sm" onClick={()=>setRetry(n=>n+1)}>{t('Повторить','Retry','重试')}</Button>
  </div>:!value.rows.length?<p role="status">{t('За период нет зарегистрированных запросов.','No requests were recorded in this period.','此期间没有记录到请求。')}</p>:
   <>
    <div className="hx-audience-total"><strong>{fmt.format(total)}</strong><span>{t('Запросы за период','Requests in period','期间请求数')}</span></div>
    <figure className="hx-audience-figure" aria-label={t('Запросы по дням','Requests by day','每日请求数')}>
     {filled.map(row=><div key={row.day} title={row.day+' · '+fmt.format(row.requests)}>
      <time dateTime={row.day}>{row.day.slice(5)}</time>
      <progress value={Number(row.requests*10_000n/max)} max={10_000} aria-label={row.day+' · '+fmt.format(row.requests)}/>
      <bdi>{fmt.format(row.requests)}</bdi>
     </div>)}
    </figure>
   </>}
  </div>
 </Box>;
}
