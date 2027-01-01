import {useEffect,useState} from 'react';
import type {Analytics,AnalyticsRange} from './gateway/checkout-analytics-report.ts';
import {Button} from './registry/ui/button';
import {closedReportRange,shiftReportDay,type DayRange} from './financial-day-range';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import {translate} from './project-config';
import './checkout-report-trend.css';

export function CheckoutTrend({rows,range,lang,compact=false}:{rows:Analytics['rows'];range:AnalyticsRange;lang:Lang;compact?:boolean}){
 const t=translate(lang);
 const byDay=new Map<string,{issued:bigint;booked:bigint}>();
 for(const row of rows){
  const prior=byDay.get(row.day);
  byDay.set(row.day,{issued:(prior?.issued??0n)+BigInt(row.issued),booked:(prior?.booked??0n)+BigInt(row.booked)});
 }
 const days=[];
 for(let day=range.from;day<range.to;day=shiftReportDay(day,1)){
  days.push({day,...(byDay.get(day)??{issued:0n,booked:0n})});
 }
 const peak=days.reduce((max,row)=>row.issued>max?row.issued:max,1n);
 const count=new Intl.NumberFormat(lang);
 const issued=t('Выставлено','Issued','已开账单'),booked=t('Зачислено','Booked','已入账');
 const title=t('Выставленные и зачисленные счета','Issued and booked invoices','已开账单和已入账账单');
 return <figure className="hx-checkout-trend" data-compact={compact}>
  <figcaption><strong>{title}</strong><small>{t('По дате создания счёта · UTC','By invoice creation date · UTC','按开单日期 · UTC')}</small></figcaption>
  {rows.length>0?<><div className="hx-trend-key" aria-hidden="true"><span>{issued}</span><span>{booked}</span></div>
   <div className="hx-trend-plot" aria-hidden="true">
    {days.map(row=><span className="hx-trend-day" key={row.day} title={row.day+' · '+issued+' '+count.format(row.issued)+' · '+booked+' '+count.format(row.booked)}>
     <span className="hx-trend-issued" style={{height:Number(row.issued*10000n/peak)/100+'%'}}/>
     <span className="hx-trend-booked" style={{height:Number(row.booked*10000n/peak)/100+'%'}}/>
    </span>)}
   </div>
   <div className="hx-trend-axis" aria-hidden="true"><span>{range.from}</span><span>{days.at(-1)?.day}</span></div>
   <div className="hx-trend-table" tabIndex={0} role="region" aria-label={title}>
    <table><thead><tr><th scope="col">{t('Дата','Date','日期')}</th><th scope="col">{issued}</th><th scope="col">{booked}</th></tr></thead>
     <tbody>{days.map(row=><tr key={row.day}><th scope="row"><time dateTime={row.day}>{row.day}</time></th><td>{count.format(row.issued)}</td><td>{count.format(row.booked)}</td></tr>)}</tbody>
    </table>
   </div>
  </>:<p>{t('За этот период нет счетов в отчёте.','There are no invoices in the report for this period.','此期间的报告中没有账单。')}</p>}
 </figure>;
}

type Loaded={lease:NonNullable<ReturnType<Owner['checkoutAnalyticsReportLease']>>;range:AnalyticsRange;data:Analytics};
type TrendState={dates:DayRange;state:'error'}|{dates:DayRange;state:'ready';report:Loaded};
export function ProjectCheckoutTrend({owner,projectID,page,lang,dates,today,compact}:{
 owner:Owner;projectID:string;page:'overview'|'project'|'report';lang:Lang;dates:DayRange;today:string;compact?:boolean;
}){
 const t=translate(lang);
 const [retry,setRetry]=useState(0);
 const [result,setResult]=useState<TrendState>();
 useEffect(()=>{
  const controller=new AbortController(),{signal}=controller;
  const lease=owner.checkoutAnalyticsReportLease(projectID,page),range=closedReportRange(dates,today);
  const fail=()=>{if(!signal.aborted)setResult({dates,state:'error'})};
  setResult(undefined);
  if(lease&&range)void lease.analytics(range,signal).then(data=>{
   if(!signal.aborted&&lease.current())setResult({dates,state:'ready',report:{lease,range,data}});
  },fail);
  else fail();
  return ()=>controller.abort();
 },[owner,projectID,page,dates,today,retry]);
 const state=result?.dates===dates?result:undefined;
 if(state?.state==='ready'&&state.report.lease.current())
  return <CheckoutTrend rows={state.report.data.rows} range={state.report.range} lang={lang} compact={compact}/>;
 if(state?.state==='error')return <div className="hx-trend-status" role="status">
  <span>{t('Данные за дни недоступны.','Daily counts are unavailable.','每日统计暂不可用。')}</span>
  <Button variant="outline" size="sm" onClick={()=>setRetry(x=>x+1)}>{t('Повторить','Retry','重试')}</Button>
 </div>;
 return <p className="hx-trend-status" role="status">{t('Загружаем разбивку по дням…','Loading daily counts…','正在加载每日统计…')}</p>;
}
