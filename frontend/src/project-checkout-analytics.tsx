import {useEffect,useState} from 'react';
import {ArrowLeft,RefreshCw} from 'lucide-react';
import {Card} from './registry/ui/card';
import {Button} from './registry/ui/button';
import {FinancialDays,closedReportRange,defaultFinancialDays,type DayRange} from './financial-days';
import {translate,type Setup} from './project-config';
import type {Lang} from './i18n';
import {checkoutAnalyticsMethodView,checkoutAnalyticsRows,methodLabels,
 type Analytics,type CheckoutAnalyticsMethod} from './gateway/checkout-analytics-report.ts';
import './project-checkout-analytics.css';
import {CheckoutTrend} from './checkout-report-trend';
import {AudienceReport,CountryReport} from './published-checkout-reports';
import {Box,DataRow,Tabs} from './operator-read-box';
import {OperationsPicker as Picker,OperationsToggle} from './operations-shared';
import {CheckoutFunnelTools} from './checkout-funnel-tools';
import {CoinImage} from './orders-screen';
import {formatDay} from './owner-time';
import type {Owner} from './owner';

export const analyticsTitle=(lang:Lang)=>translate(lang)('Аналитика оплаты','Payment analytics','付款分析');
type Snapshot={days:DayRange;data?:Analytics;failed?:boolean};

function ratio(n:number,total:number,lang:Lang){
 if(total===0)return '—';
 return Math.round(n*100/total)+'%';
}

type AnalyticsView='funnel'|'audience'|'geography';
export function PaymentAnalytics({api,lang,project,back,owner,projectID,onReport}:{
 api:Setup;lang:Lang;project:string;back:()=>void;owner:Owner;projectID:string;onReport:()=>void;
}) {
 const t=translate(lang);
 const [view,setView]=useState<AnalyticsView>('funnel');
 const options=[
  {value:'funnel',label:t('Воронка','Funnel','漏斗')},
  {value:'audience',label:t('Аудитория','Audience','受众')},
  {value:'geography',label:t('Оплаты по странам','Payments by country','按国家付款')},
  {value:'original',label:t('Отчёт','Report','报告')},
 ] as const;
 const select=(value:string)=>{
  if(value==='original')onReport();
  else if(value==='funnel'||value==='audience'||value==='geography')setView(value);
 };
 const label=t('Раздел аналитики','Analytics section','分析分区');
 return <section className="project-context-page" data-project-view="analytics">
  <header className="project-context-header">
   <button type="button" className="project-context-back" data-analytics-back onClick={back}>
    <ArrowLeft size={19}/><span>{project}</span>
   </button>
  </header>
  <section className="op-work" data-tools-view={view}>
  <div className="op-head"><h2 id="project-section-title" tabIndex={-1}>{analyticsTitle(lang)}</h2></div>
  <div className="hx-analytics-navigation">
   <Tabs label={label} value={view} options={[...options]} onChange={select}/>
   <Picker label={label} value={view} options={[...options]} onChange={select}/>
  </div>
  {view==='funnel'?<PaymentFunnel api={api} lang={lang} owner={owner} projectID={projectID}/>:view==='audience'?
   <AudienceReport owner={owner} projectID={projectID} page="project" lang={lang}/>:
   <CountryReport owner={owner} projectID={projectID} page="project" lang={lang}/>}
  </section>
 </section>;
}

function PaymentFunnel({api,lang,owner,projectID}:{api:Setup;lang:Lang;owner:Owner;projectID:string}){
 const t=translate(lang),today=new Date().toISOString().slice(0,10);
 const [days,setDays]=useState(()=>defaultFinancialDays(today));
 const [method,setMethod]=useState<CheckoutAnalyticsMethod|''>('');
 const [detailDay,setDetailDay]=useState('');
 const [group,setGroup]=useState<'method'|'day'>('method');
 const [missingOnly,setMissingOnly]=useState(false);
 const [refresh,setRefresh]=useState(0);
 const [snapshot,setSnapshot]=useState<Snapshot>();
 useEffect(()=>{
  const controller=new AbortController();
  const signal=controller.signal,range=closedReportRange(days,today);
  let live=true;
  setSnapshot(undefined);
  const fail=()=>{if(live&&api.current())setSnapshot({days,failed:true})};
  const timeout=setTimeout(()=>{controller.abort();fail()},15000);
  if(!range||!api.checkoutAnalytics){clearTimeout(timeout);fail()}
  else void api.checkoutAnalytics(range,signal).then(data=>{
   if(!signal.aborted&&api.current())setSnapshot({days,data});
  },fail).finally(()=>clearTimeout(timeout));
  return ()=>{live=false;clearTimeout(timeout);controller.abort()};
 },[api,days,refresh,today]);
 const data=snapshot?.days===days?snapshot.data:undefined;
 const range=closedReportRange(days,today);
 const view=data&&checkoutAnalyticsMethodView(data,method),counts=view?.count;
 const details=view?checkoutAnalyticsRows(view,detailDay,missingOnly):[];
 const reportDays=view?[...new Set(view.rows.map(row=>row.day))]:[];
 const failed=snapshot?.days===days&&snapshot.failed;
 const ready=view?.ready,count=ready?.state==='observed_lower_bound'?ready.count:null;
 const formatter=new Intl.NumberFormat(lang);
 const breakdown=new Map<string,number[]>();
 for(const row of details){
  const key=group==='method'?row.method:row.day;
  const totals=breakdown.get(key)??[0,0,0,0];
  totals[0]+=row.issued;totals[1]+=row.booked;totals[2]+=row.ack;totals[3]+=row.noAck;
  breakdown.set(key,totals);
 }
 function breakdownLabel(key:string){
  if(group==='day')return <time dateTime={key}>{formatDay(key,lang)}</time>;
  const [coin,network]=methodLabels[key as CheckoutAnalyticsMethod].split(' · ');
  return <span className="funnel-method"><CoinImage coin={coin}/><span><strong>{coin}</strong><span>{network}</span></span></span>;
 }
 const stages=counts?[
  {name:t('Счета выданы','Invoices issued','已开账单'),value:counts.issued},
  {name:t('Реквизиты показаны','Payment details displayed','已显示付款详情'),value:count,minimum:true},
  {name:t('Оплачено','Paid','已付款'),value:counts.booked},
  {name:t('Вебхук подтверждён','Webhook acknowledged','回调已确认'),value:counts.ack},
 ]:[];
 return <section className="op-work" data-analytics-state={failed?'error':view?'ready':'loading'}>
  <Box><div className="hx-funnel-filters">
   <FinancialDays invoice today={today} value={days} onChange={value=>{setDetailDay('');setDays(value)}} lang={lang}/>
   <Picker label={t('Способ оплаты','Payment method','付款方式')} value={method||'all'} onChange={next=>{
    setDetailDay('');setMethod(next==='all'?'':next as CheckoutAnalyticsMethod)
   }} options={[{value:'all',label:t('Все способы','All methods','所有方式')},...Object.entries(methodLabels).map(([value,label])=>({value,label}))]}/>
  </div></Box>
  {failed?<Card role="alert">{t('Не удалось загрузить отчёт.','Report unavailable.','无法加载报表。')}
   <Button variant="outline" onClick={()=>setRefresh(n=>n+1)}><RefreshCw/>{t('Повторить','Retry','重试')}</Button></Card>:
   !view||!counts?<p role="status">{t('Загружаем отчёт…','Loading report…','正在加载报表…')}</p>:<>
    <div className="op-metrics">
     {[[t('Оплачено от выданных','Paid out of issued','已付款占比'),counts.booked,counts.issued],
       [t('Подтверждено вебхуков','Webhooks acknowledged','回调确认率'),counts.ack,counts.booked]
     ].map(([title,n,total])=><Box key={title}><span className="op-kpi-label">{title}</span>
      <strong className="op-big">{ratio(Number(n),Number(total),lang)}</strong>
      <span>{formatter.format(Number(n))} / {formatter.format(Number(total))}</span></Box>)}
    </div>
    <Box title={t('От счёта до оплаты','From invoice to payment','从账单到付款')}>
     {stages.map(({name,value,minimum},i)=>minimum&&method?null:<div className="op-bar-row" key={name}>
      <DataRow name={name} value={value===null?t('Нет данных','Not measured','暂无数据'):(minimum?'≥ ':'')+formatter.format(value)}/>
      {!minimum&&value!==null&&<div className="op-track" data-funnel-stage={['issued','shown','paid','ack'][i]}>
       <span style={{width:(counts.issued?100*value/counts.issued:0)+'%'}}/></div>}
     </div>)}
    </Box>
    <Box title={t('Разбивка','Breakdown','细分')} action={range&&data&&
     <CheckoutFunnelTools key={data.asOf+method} snapshot={data} {...{owner,api,projectID,lang,range,method,missingOnly}}
      day={detailDay} hasRows={details.length>0} onRefresh={()=>setRefresh(n=>n+1)}/>}>
     <Tabs label={t('Группировка','Grouping','分组')} value={group} onChange={setGroup}
      options={[{value:'method',label:t('По способам','By method','按方式')},{value:'day',label:t('По дням','By day','按日期')}]}/>
     <div className="hx-transfer-row hx-row-filters">
      <Picker label={t('День · UTC','Day · UTC','日期 · UTC')} value={detailDay} onChange={setDetailDay}
       options={[{value:'',label:t('Все дни','All days','全部日期')},...reportDays.map(value=>({value,label:formatDay(value,lang)}))]}/>
      <OperationsToggle label={t('Без ответа магазина','Missing acknowledgements','包含未确认回调')}
       checked={missingOnly} onChange={()=>setMissingOnly(value=>!value)}/>
     </div>
     <table className="op-table funnel-table" data-breakdown={group}>
      <thead><tr>
       <th scope="col">{group==='day'?t('Дата','Date','日期'):t('Способ','Method','方式')}</th>
       <th scope="col">{t('Счета','Issued','账单')}</th>
       <th scope="col">{t('Оплачено','Paid','已付')}</th>
       <th scope="col">{t('Принято','Ack','已确认')}</th>
       <th scope="col">{t('Без ответа','No ack','未确认')}</th>
      </tr></thead>
      <tbody>{Array.from(breakdown).sort(([a],[b])=>a.localeCompare(b)).map(([key,totals])=>
       <tr key={key}><td>{breakdownLabel(key)}</td>{totals.map((value,index)=><td key={index}>{formatter.format(value)}</td>)}</tr>)}</tbody>
     </table>
     {!breakdown.size&&<p className="op-empty" role="status">{t('Нет подходящих строк','No matching rows','此期间没有账单')}</p>}
    </Box>
    {range&&<Card className="hx-funnel-breakdown"><CheckoutTrend rows={view.rows} range={range} lang={lang}/></Card>}
   </>}
  <p className="hx-funnel-note">{t('Счета сгруппированы по дате создания. Отчёт охватывает BSC, Ethereum, TRON и TON.',
   'Grouped by invoice creation date. Includes BSC, Ethereum, TRON and TON.','按开单日期分组，覆盖 BSC、Ethereum、TRON 和 TON。')}</p>
 </section>;
}
