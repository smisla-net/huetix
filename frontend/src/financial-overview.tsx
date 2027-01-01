import {useEffect,useState,useRef,type ReactNode} from 'react';
import {Wallet,ChartPie,ChartNoAxesColumn,ReceiptText,CheckCircle2,RefreshCw,Download,Info,X} from 'lucide-react';
import {ChoiceSelect} from './choice-select';
import {Select,SelectItem,SelectPopup,SelectTrigger,SelectValue} from './registry/ui/select';
import {Dialog,DialogTitle,DialogDescription,DialogPopup} from './registry/ui/dialog';
import {Button} from './registry/ui/button';
import {FinancialDays,shiftReportDay,closedReportRange,defaultFinancialDays,type DayRange} from './financial-days';
import {decodeWorkspaceReport,receiptDecimal} from './financial-report-wire';
import {chartData,FinancialCharts,paymentValue,type ReceiptSlice,networks} from './financial-charts';
import {translate} from './project-config';
import {displayCurrency,formatStamp} from './owner-time';
import {freshMarket,fiatScale,rateCurrencies,type RateMarket} from './rate-rule-model';
import {CoinImage} from './orders-screen';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import type {FinancialReportLease,NativeRow} from './financial-report-wire';
import type {Analytics} from './gateway/checkout-analytics-report.ts';

type Data={rows:readonly NativeRow[];analytics:Analytics['rows'];window:DayRange;days:ReceiptSlice[]};
type Loaded={key:string;lease:FinancialReportLease;report:Data;previous?:Data;market:RateMarket};
const coin=(asset:string)=>asset==='GRAM'?'TON':asset;
const raw=(n:bigint,d:number)=>{
 const value=String(n).padStart(d+1,'0');
 return d?value.slice(0,-d)+'.'+value.slice(-d):value;
};
function combine(rows:NativeRow[]){
 const all=new Map<string,NativeRow>();
 const format=(atoms:bigint,scale:number)=>raw(atoms,scale).replace(/0+$/,'').replace(/\.$/,'');
 for(const row of rows){
  const previous=all.get(row.method);
  if(!previous){all.set(row.method,row);continue}
  const paid=BigInt(previous.paid_atomic)+BigInt(row.paid_atomic);
  const invoiced=BigInt(previous.invoiced_atomic)+BigInt(row.invoiced_atomic);
  all.set(row.method,{...row,payment_count:row.payment_count+previous.payment_count,invoice_count:row.invoice_count+previous.invoice_count,
   invoiced_atomic:String(invoiced),invoiced_amount:format(invoiced,row.decimals),paid_atomic:String(paid),paid_amount:format(paid,row.decimals)});
 }
 return [...all.values()];
}
function total(data:Data,currency:string,market:RateMarket,asset:string,network:string){
 const rows=data.rows.filter(r=>(asset==='all'||coin(r.asset)===asset)&&(network==='all'||r.network===network));
 const methods=new Set(rows.map(r=>r.method));
 const cohort=data.analytics.filter(row=>methods.has(row.method));
 const payments=rows.reduce((n,r)=>n+r.payment_count,0),issued=rows.reduce((n,r)=>n+r.invoice_count,0);
 const paid=issued===cohort.reduce((n,r)=>n+r.issued,0)?cohort.reduce((n,r)=>n+r.booked,0):undefined;
 const scale=fiatScale(currency);
 let sum=0n,missing=false;
 for(const row of rows){
  if(!row.payment_count)continue;
  const value=paymentValue(row.method,row.paid_amount,currency,market);
  if(value===undefined){missing=true;continue}
  sum+=value;
 }
 const unit=10n**BigInt(18-scale);
 const round=(divisor:bigint)=>raw((2n*sum+divisor)/(2n*divisor),scale);
 return {rows,payments,issued,paid,chart:chartData(data.window,data.days,currency,market,asset,network),amount:missing?undefined:round(unit),average:missing||!payments?undefined:round(unit*BigInt(payments))};
}

function Metric({title,value,unit,detail,icon:Icon,hero=false,previous}:{title:string;value:string;unit?:string;detail?:ReactNode;icon:typeof Wallet;hero?:boolean;previous?:number}){
 const change=previous&&Number.isFinite(+value)?Math.round((+value/previous-1)*100):undefined;
 return <div className={'an-card an-metric '+(hero?'hero':'')}>
  <div className="an-metric-head"><span>{title}</span><span className="an-metric-icon"><Icon size={16}/></span></div>
  <div className="an-metric-value" data-amount-length={unit&&value.length>8?(value.length>13?'long':'medium'):undefined}>
   <strong>{value}</strong>{unit&&<span>{unit}</span>}
  </div>
  <div className="an-metric-foot">{change!==undefined&&change!==0&&<span className={'an-delta '+(change>=0?'up':'down')}>{change>0?'+':''}{change}%</span>}{detail}</div>
 </div>
}
function Filter({label,value,options,onChange,coins=false}:{label:string;value:string;options:{value:string;label:string}[];onChange:(value:string)=>void;coins?:boolean}){
 return <div className="an-filter">
  <Select items={options} value={value} onValueChange={v=>{if(v!==null)onChange(v)}}>
   <SelectTrigger aria-label={label} size="sm"><SelectValue/></SelectTrigger>
   <SelectPopup alignItemWithTrigger={false} className="an-filter-menu">
    {options.map(o=><SelectItem key={o.value} value={o.value}><span className="an-filter-option">{coins&&o.value!=='all'&&<CoinImage coin={o.value}/>}{o.label}</span></SelectItem>)}
   </SelectPopup>
  </Select>
 </div>;
}

export function FinancialOverview({owner,projectID,projectName,lang}:{owner:Owner;projectID:string;projectName:string;lang:Lang}){
 const t=translate(lang),today=new Date().toISOString().slice(0,10);
 const [dates,change]=useState(()=>defaultFinancialDays(today)),[currency,setCurrency]=useState(displayCurrency);
 const [compare,setCompare]=useState(true),[help,show]=useState(false),[retry,refresh]=useState(0);
 const [asset,setAsset]=useState('all'),[network,setNetwork]=useState('all');
 const [loaded,store]=useState<Loaded>(),[error,fail]=useState(false),[exportError,failExport]=useState(false);
 const exporting=useRef<AbortController|null>(null);
 const key=[projectID,projectName,dates.from,dates.to,compare,retry].join('|');
 useEffect(()=>{
  const lease=owner.financialReportLease(projectID),trend=owner.checkoutAnalyticsReportLease(projectID,'report');
  const ctl=new AbortController(),signal=ctl.signal;
  store(undefined);fail(false);failExport(false);
  if(!lease||!trend){fail(true);return}
  async function period(window:DayRange):Promise<Data>{
   const rows:NativeRow[]=[],days:ReceiptSlice[]=[],analytics:Analytics['rows'][number][]=[];
   for(let from=window.from;from<=window.to;from=shiftReportDay(from,31)){
    const end=shiftReportDay(from,30),range=closedReportRange({from,to:end<window.to?end:window.to},today);
    if(!range||!lease?.current()||!trend?.current()||signal.aborted)throw Error('report_scope');
    const response=await owner.workspace('overview',signal,{...range,project:projectID});
    if(!lease.current()||!trend.current()||signal.aborted)throw Error('report_scope');
    const {projects,days:daily}=decodeWorkspaceReport(response,range,[{projectID,name:projectName}]);
    const totals=projects[0].totals;
    rows.push(...totals);
    for(const item of daily){
     const {method,asset,network,decimals}=totals.find(row=>row.method===item.method)!;
     days.push({day:item.day,method,asset,network,payments:item.payment_count,paid_amount:receiptDecimal(BigInt(item.paid_atomic),decimals)});
    }
    const funnel=await trend.analytics(range,signal);
    analytics.push(...funnel.rows);
   }
   return {rows:combine(rows),analytics,window,days};
  }
  const previousTo=shiftReportDay(dates.from,-1),duration=1+(Date.parse(dates.to)-Date.parse(dates.from))/86400000;
  void Promise.all([
   period(dates).then(async report=>{
    const previous=compare?await period({from:shiftReportDay(dates.from,-duration),to:previousTo}).catch(()=>undefined):undefined;
    return {report,previous};
   }),
   owner.guest?.liveProjects.has(projectID)?{}:owner.workspace('rates',signal).then(r=>(r as {market?:RateMarket})?.market??{}).catch(()=>({})),
  ]).then(([{report,previous},market])=>{
   if(!signal.aborted&&lease.current()&&trend.current())store({key,lease,report,previous,market});
  }).catch(()=>{if(!signal.aborted)fail(true)});
  return ()=>{ctl.abort();exporting.current?.abort();exporting.current=null};
 },[key,projectID,owner,today,dates,compare]);
 const snapshot=loaded?.key===key&&loaded.lease.current()?loaded:undefined;
 const current=snapshot&&total(snapshot.report,currency,snapshot.market,asset,network);
 const previous=snapshot?.previous&&total(snapshot.previous,currency,snapshot.market,asset,network);
 const period=1+(Date.parse(dates.to)-Date.parse(dates.from))/86400000;
 const amount=(s?:string)=>s?(lang==='ru'?s.replace(/\B(?=(\d{3})+(?:\.|$))/g,'\u00a0').replace('.',','):s):'—';
 const allAssets=t('Все монеты','All coins','全部币种'),allNetworks=t('Все сети','All networks','全部网络');
 const label=t('Статистика','Statistics','统计'),caption=t('С прошлым периодом','Compare previous','与上期对比');
 const updated=freshMarket(snapshot?.market['usdt.bep20'])?.observed;
 async function download(){
  if(owner.guest||!snapshot||!current||exporting.current)return;
  const ctl=new AbortController();exporting.current=ctl;
  try{
   if(!await snapshot.lease.confirmExport(ctl.signal)||ctl.signal.aborted||!snapshot.lease.current())throw Error('report_scope');
   const url=URL.createObjectURL(new Blob([JSON.stringify({project_id:projectID,from:dates.from,to_inclusive:dates.to,
    invoice_time_basis:'created_at',payment_time_basis:'verified_block_inclusion',rows:current.rows},null,2)],{type:'application/json'}));
   const link=document.createElement('a');link.download='huetix-receipts.json';link.href=url;link.click();setTimeout(()=>URL.revokeObjectURL(url),1000);
  }catch{if(!ctl.signal.aborted)failExport(true)}
  finally{if(exporting.current===ctl)exporting.current=null}
 }
 return <div className="analytics" data-report-project={projectID} data-report-state={error?'error':current?'ready':'loading'}>
  <div className="an-top"><div className="an-project"><h2 className="project-view-title" id="project-section-title" tabIndex={-1}>{label}</h2></div>
   <div className="an-tools">
    <div className="an-select-currency"><ChoiceSelect label={t('Валюта','Currency','币种')} lang={lang} value={currency} onChange={setCurrency}
     options={['USDT',...rateCurrencies].map(value=>({value,label:value}))}/></div>
    <Button variant="outline" size="icon-sm" aria-label={t('Обновить','Refresh','刷新')} onClick={()=>refresh(n=>n+1)}><RefreshCw size={15}/></Button>
    <Button variant="outline" size="icon-sm" disabled={!!owner.guest||!current} className="an-export" aria-label={t('Скачать JSON','Download JSON','下载 JSON')} onClick={()=>void download()}><Download size={17}/></Button>
   </div>
  </div>
  <div className="an-toolbar">
   <div className="an-periods">
    <div className="an-segment" role="group" aria-label={t('Период','Period','期间')}>
     {([1,7,30,90] as const).map((length,i)=>{
      const selected=dates.to===shiftReportDay(today,-1)&&period===length;
      return <button type="button" key={length} aria-pressed={selected} className={selected?'selected':''}
       onClick={()=>change({from:shiftReportDay(today,-length),to:shiftReportDay(today,-1)})}>
       {[t('Вчера','Yesterday','昨天'),t('7 дней','7 days','7 天'),t('30 дней','30 days','30 天'),t('90 дней','90 days','90 天')][i]}
      </button>
     })}
    </div>
    <FinancialDays statistics compact lang={lang} today={today} value={dates} onChange={change}/>
   </div>
   <div className="an-toolbar-right"><label className="an-compare">
    <input type="checkbox" aria-label={caption} checked={compare} onChange={e=>setCompare(e.target.checked)}/>
    <span className="an-compare-full">{caption}</span><span className="an-compare-short" aria-hidden="true">{t('Сравнить','Compare','对比')}</span></label>
    <button className="an-help" type="button" onClick={()=>show(true)} aria-label={t('Как считать','Methodology','计算方式')}><Info size={17}/></button>
   </div>
  </div>
  <div className="an-filters">
   <Filter coins label={allAssets} value={asset} onChange={setAsset} options={[{value:'all',label:allAssets},...['USDT','USDC','TON','BNB','TRX','ETH','BTC','LTC'].map(value=>({value,label:value}))]}/>
   <Filter label={allNetworks} value={network} onChange={setNetwork} options={[{value:'all',label:allNetworks},...Object.entries(networks).map(([value,label])=>({value,label}))]}/>
   {(asset!=='all'||network!=='all')&&<button type="button" className="an-reset" aria-label={t('Сбросить','Reset','重置')} onClick={()=>{setAsset('all');setNetwork('all')}}><X size={15}/></button>}
  </div>
  {(error||exportError)&&<p role="alert">{t('Не удалось загрузить отчёт. Обновите данные.','Unable to load the report. Refresh to retry.','无法加载报表，请刷新重试。')}</p>}
  {current&&<>
   <div className="an-kpis">
    <Metric title={t('Поступления','Receipts','收款')} hero icon={Wallet} value={current.amount?'≈\u00a0'+amount(current.amount):'—'} unit={current.amount?currency:undefined}
     detail={updated&&<button type="button" className="an-quote" onClick={()=>show(true)}>{t('Курсы на ','Rates as of ','汇率截至 ')}{formatStamp(updated,lang)}<Info size={12}/></button>}/>
    <Metric title={t('Подтверждено оплат','Confirmed payments','已确认支付')} icon={CheckCircle2} value={String(current.payments)} previous={previous?.payments}/>
    <Metric title={t('Средний платёж','Average payment','平均支付额')} icon={ChartNoAxesColumn} value={amount(current.average)} unit={current.average?currency:undefined}/>
    <Metric title={t('Выставлено счетов','Issued invoices','已开账单')} icon={ReceiptText} value={String(current.issued)} previous={previous?.issued}/>
    <Metric title={t('Оплата счетов','Invoice conversion','支付率')} icon={ChartPie} value={current.issued&&current.paid!==undefined?new Intl.NumberFormat(lang,{maximumFractionDigits:1}).format(current.paid*100/current.issued)+'%':'—'}
     detail={current.issued&&current.paid!==undefined?current.paid+' '+t('из','of','/ ')+' '+current.issued:undefined}/>
   </div>
   {current.chart&&current.chart.payments>0&&<FinancialCharts a={current.chart} previous={previous?.chart} {...{lang,asset,setAsset,network,setNetwork}}/>}
   <section className="an-card">
    <div className="an-card-head"><h3 id="receipts-by-method-title">{t('Поступления по способам','Receipts by method','按方式收款')}</h3></div>
    {current.rows.length>0?<table className="an-receipts-by-method" aria-labelledby="receipts-by-method-title">
     <thead><tr>
      <th scope="col">{t('Способ','Method','方式')}</th>
      <th scope="col">{t('Выставлено','Invoiced','已开账单')}</th>
      <th scope="col">{t('Получено','Received','已收款')}</th>
     </tr></thead>
     <tbody>{current.rows.map(row=><tr key={row.method}>
      <th scope="row"><span className="an-receipt-method">
       <CoinImage coin={coin(row.asset)}/><span>{coin(row.asset)}<small>{networks[row.network]}</small></span>
      </span></th>
      <td><strong>{row.invoiced_amount}</strong><small>{t('Счета','Invoices','账单')} · {row.invoice_count}</small></td>
      <td><strong>{row.paid_amount}</strong><small>{t('Оплаты','Payments','付款')} · {row.payment_count}</small></td>
     </tr>)}</tbody>
    </table>:<p className="an-no-rows" role="status">{t('Нет данных по выбранным способам.','No data for the selected methods.','所选方式暂无数据。')}</p>}
   </section>
  </>}
  <Dialog open={help} onOpenChange={show}><DialogPopup className="op-dialog">
   <DialogTitle>{label}</DialogTitle>
   <DialogDescription>{t('Счета и конверсия сгруппированы по дате создания. Поступления учитываются по времени включения в блок. Показаны полные дни UTC. Если нет данных о конверсии для всех выбранных способов, вместо процента показано тире. Пересчёт по доступным текущим курсам — оценка.','Invoices and conversion use the issue date. Payments use block inclusion time. Only complete UTC days are shown. A dash means conversion data is incomplete for the selected methods. Converted totals use estimated current rates.','账单与转化率按创建日期统计。收款按入块时间统计。仅显示完整的 UTC 日。所选方式的转化数据不完整时显示短横线。换算值采用当前估算汇率。')}</DialogDescription>
  </DialogPopup></Dialog>
 </div>;
}
