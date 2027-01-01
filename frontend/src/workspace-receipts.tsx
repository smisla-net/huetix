import {useEffect,useState} from 'react';
import type {OwnerProject} from './owner-cookie/transport.ts';
import {closedReportRange,shiftReportDay,type DayRange} from './financial-day-range';
import {decodeWorkspaceReport,receiptDecimal as decimal,type NativeRow,type ReceiptDayTotal} from './financial-report-wire';
import {translate} from './project-config';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import type {Lang} from './i18n';
import type {Owner,OwnerSessionView} from './owner';
import {networkShort} from './orders-screen';
import {invoiceMethods} from './ordinary-invoice-wire';
import icons from './coin-icons';
import {ChartPie,Store,ArrowDownLeft,ArrowRight,CheckCheck,ChevronRight} from 'lucide-react';
import {formatStamp,displayCurrency} from './owner-time';
import {convertRate,fiatScale,freshMarket,marketForPair,type RateMarket} from './rate-rule-model';
import type {ReactNode} from 'react';
import {OverviewReceiptChart,type ReceiptDay} from './overview-receipt-chart';
import {Dialog,DialogDescription,DialogHeader,DialogPopup,DialogTitle} from './registry/ui/dialog';

type Session=Extract<OwnerSessionView,{kind:'authenticated'}>;
type Row={id:string;name:string;totals:readonly NativeRow[]};
type Loaded={dates:DayRange;session:Session;projects?:Row[];days?:ReceiptDayTotal[];failed?:true};
export function WorkspaceReceipts({owner,session,projects,dates,today,lang,nowCard,wallets,onProject,onProjects,onReset}:{
 owner:Owner;session:Session;projects:readonly OwnerProject[];dates:DayRange;today:string;lang:Lang;
 nowCard?:ReactNode;wallets?:ReactNode;onProject:(id:string)=>void;onProjects:()=>void;onReset?:()=>void;
}){
 const [loaded,setLoaded]=useState<Loaded>();
 const [market,setMarket]=useState<RateMarket>();
 const [retry,setRetry]=useState(0);
 const [assetsOpen,setAssetsOpen]=useState(false);
 const t=translate(lang),count=new Intl.NumberFormat(lang);
 useEffect(()=>{
  const ctl=new AbortController(),{signal}=ctl,range=closedReportRange(dates,shiftReportDay(today,1));
  const active=()=>!signal.aborted&&owner.getSnapshot()===session;
  const fail=()=>{if(active())setLoaded({dates,session,failed:true})};
  setLoaded(undefined);
  if(!range||session.directory.kind!=='ready'){fail();return ()=>ctl.abort()}
  const scope=session.directory.items.filter(project=>project.state==='active').map(project=>({projectID:project.id,name:project.name}));
  void owner.workspace('overview',signal,dates.to===today?{...range,live:true}:range).then(value=>decodeWorkspaceReport(value,range,scope)).then(result=>{
   if(active())setLoaded({dates,session,...result});
  },fail);
  return ()=>ctl.abort();
 },[owner,session,dates,today,retry]);
 useEffect(()=>{
  const request=new AbortController();
  setMarket(undefined);
  void owner.workspace('rates',request.signal).then(raw=>{
   if(!request.signal.aborted&&owner.getSnapshot()===session)setMarket((raw as {market:RateMarket|null}).market??{});
  },()=>undefined);
  return()=>request.abort();
 },[owner,session,retry]);
 const state=loaded?.dates===dates&&loaded.session===session?loaded:undefined;
 const totals=new Map<string,{row:NativeRow;atomic:bigint}>();
 const currency=displayCurrency();
 const scale=currency==='USDT'?6:fiatScale(currency);
 // A mixed aggregate cannot be priced by a rate belonging to example data.
 const unpriced=new Set(state?.projects?.filter(p=>owner.guest?.liveProjects.has(p.id))
  .flatMap(p=>p.totals.filter(row=>row.payment_count>0).map(row=>row.method)));
 const estimate=(row:NativeRow,value:string,projectID?:string)=>{
  if(currency==='USDT'&&row.asset==='USDT')return convertRate('1',value,scale,true);
  if(projectID?owner.guest?.liveProjects.has(projectID):unpriced.has(row.method))return;
  const quote=freshMarket(marketForPair(market??{},row.method,currency==='USDT'?'USD':currency));
  if(!quote)return;
  if(currency!=='USDT')return convertRate(quote.rate,value,scale,true);
  const base=freshMarket(market?.['usdt.bep20']);
  const usd=convertRate(quote.rate,value,18,true);
  return base&&usd?convertRate(base.rate,usd,scale):undefined;
 };
 const units=(value:string)=>BigInt(value.replace('.',''));
 const contributions=state?.projects?.map(project=>{
  let payments=0n;
  let estimateTotal:bigint|undefined=0n;
  for(const row of project.totals){
   if(!row.payment_count)continue;
   payments+=BigInt(row.payment_count);
   totals.set(row.method,{row,atomic:(totals.get(row.method)?.atomic??0n)+BigInt(row.paid_atomic)});
   const priced=estimate(row,row.paid_amount,project.id);
   estimateTotal=estimateTotal===undefined||priced===undefined?undefined:estimateTotal+units(priced);
  }
  return {project,payments,estimate:estimateTotal};
 }).filter(row=>row.payments>0n).sort((a,b)=>{
  if(a.estimate!==undefined&&b.estimate!==undefined&&a.estimate!==b.estimate)return a.estimate>b.estimate?-1:1;
  if(a.payments!==b.payments)return a.payments>b.payments?-1:1;
  return a.project.name.localeCompare(b.project.name);
 });
 const totalPayments=contributions?.reduce((sum,row)=>sum+row.payments,0n)??0n;
 // Keep one rounding basis for all project shares, including sub-cent receipts.
 const projectSum=contributions?.every(row=>row.estimate!==undefined)?
  contributions.reduce((total,row)=>total+row.estimate!,0n):undefined;
 const assetRows=[...totals.values()];
 const estimateRows=assetRows.map(({row,atomic})=>estimate(row,decimal(atomic,row.decimals)));
 const sum=estimateRows.every((v):v is string=>v!==undefined)?
  estimateRows.reduce((total,value)=>total+units(value),0n):undefined;
 const daily=new Map<string,ReceiptDay>();
 for(const item of state?.days??[]){
  const row=totals.get(item.method)?.row;
  if(!row)continue;
  const prior=daily.get(item.day)??{day:item.day,payments:0n,estimate:0n};
  const priced=estimate(row,decimal(BigInt(item.paid_atomic),row.decimals));
  daily.set(item.day,{day:item.day,payments:prior.payments+BigInt(item.payment_count),
   estimate:prior.estimate===undefined||priced===undefined?undefined:prior.estimate+units(priced)});
 }
 const calendar:ReceiptDay[]=[];
 if(daily.size)for(let day=dates.from;day<=dates.to&&calendar.length<31;day=shiftReportDay(day,1)){
  calendar.push(daily.get(day)??{day,payments:0n,estimate:0n});
 }
 const look=(project:string)=>{if(owner.getSnapshot()===session&&projects.some(p=>p.id===project))onProject(project)};
 const period=t('По времени блока · UTC','By UTC block time','按区块 UTC 时间');
 const empty=t('За этот период нет подтверждённых поступлений.','There are no verified receipts in this period.','此期间没有已确认到账。');
 const unavailable=t('Общая сводка недоступна.','Workspace totals are unavailable.','工作区汇总暂不可用。');
 const loading=t('Загрузка…','Loading…','正在加载…');
 const currencyScale=currency==='USDT'?2:scale;
 const rounding=10n**BigInt(scale-currencyScale);
 const amount=(n:bigint)=>decimal((n+rounding/2n)/rounding,currencyScale).replace(/^\d+/,digits=>digits.replace(/\B(?=(\d{3})+$)/g,'\u2009'));
 const quoteTimes=assetRows.filter(({row})=>!unpriced.has(row.method)).map(({row})=>freshMarket(marketForPair(market??{},row.method,currency==='USDT'?'USD':currency))?.observed).filter((v):v is string=>!!v).sort();
 const plural=new Intl.PluralRules(lang);
 const paymentLabel=(n:bigint)=>t(({one:'оплата',few:'оплаты'} as Record<string,string>)[plural.select(Number(n%100n))]??'оплат',n===1n?'payment':'payments','笔付款');

 const displayAsset=(row:NativeRow)=>row.asset==='GRAM'?'TON':row.asset;
 const assets=assetRows.map(({row,atomic},index)=>{
  const asset=displayAsset(row),short=networkShort(row.network);
  const network=asset===short?invoiceMethods[row.method].split(' · ')[1]:short;
  return <div className="asset-preview-row" key={row.method}>
   <img className="coin-icon" width={28} height={28} alt="" src={icons[asset]}/><div className="asset-preview-name"><strong>{asset}</strong><span>{network}</span></div>
   <div className="asset-preview-amount"><strong><bdi>{decimal(atomic,row.decimals).replace(/\B(?=(\d{3})+\.)/g,'\u2009')}</bdi> <span>{asset}</span></strong>
    {estimateRows[index]&&currency!==row.asset&&<small>≈ {amount(units(estimateRows[index]!))} {currency}</small>}</div>
  </div>;
 });
 const assetHeading=t('Состав поступлений','Receipt breakdown','到账明细');
 const projectAction=<Button variant="ghost" size="sm" className="section-link" onClick={onProjects}>
   {t('Все проекты','All projects','全部项目')}<ArrowRight size={15}/>
 </Button>;
 return <>
  <div className="overview-top-grid">
   <Card className="receipts-card overview-receipts-panel" aria-labelledby="receipts-title" data-overview-receipts={state?.failed?'error':contributions?'ready':'loading'}>
    <div className="section-heading"><h2 id="receipts-title">{t('Поступления','Receipts','到账')}</h2>
     <Button variant="ghost" size="icon-sm" data-coverage title={assetHeading} aria-label={assetHeading} onClick={()=>setAssetsOpen(true)}><ChartPie size={16}/></Button></div>
    <div className="receipt-summary">
     <div>
      {contributions&&<div className="receipt-total" data-long={(sum===undefined?'—':amount(sum)).length>9}>
       {sum===undefined?<strong>—</strong>:<><span className="approx">≈</span><strong>{amount(sum)}</strong><span className="receipt-unit">{currency}</span></>}
      </div>}
      <p title={period}>{quoteTimes.length?t('Курсы на ','Rates at ','汇率时间 ')+formatStamp(quoteTimes[0],lang):period}{sum===undefined&&' · '+t('Неполный курс','Incomplete quotes','汇率数据不完整')}</p>
     </div>
     {contributions&&<div className="paid-stat"><span className="paid-icon"><CheckCheck size={17} aria-hidden/></span>
      <div><strong data-overview-payment-count>{count.format(totalPayments)}</strong><span>{t(paymentLabel(totalPayments)+' за период',paymentLabel(totalPayments)+' in period','期间付款数')}</span></div></div>}
    </div>
    {state?.failed?<div className="hx-overview-message" role="alert">
     <p>{unavailable}</p>
     <Button size="sm" variant="outline" onClick={()=>setRetry(n=>n+1)}>{t('Повторить','Retry','重试')}</Button>
    </div>:!contributions?<p role="status">{loading}</p>:
     calendar.length?<OverviewReceiptChart key={dates.from+dates.to} rows={calendar} lang={lang} currency={currency} format={amount}/>:
     <div className="overview-panel-footer"><p className="overview-panel-footer-label"><ArrowDownLeft size={17} aria-hidden/><span>{empty}</span></p>
      {onReset&&<Button variant="outline" size="sm" onClick={onReset}>{t('Сбросить период','Reset period','重置时间范围')}</Button>}
     </div>}
   </Card>
   {nowCard}
  </div>
  {wallets}
  {contributions&&<div className="breakdown-grid" data-breakdown-empty={!assets.length||undefined}>
   <Card className="assets-card" aria-labelledby="assets-title">
    <div className="section-heading"><h2 id="assets-title">{assetHeading}</h2>
     {!!assets.length&&<span className="section-meta">{t('Получено','Received','已到账')}</span>}</div>
    {assets.length?<><div className="asset-preview">{assets.slice(0,3)}</div>
    <div className="card-bottom"><Button type="button" variant="ghost" size="sm" className="section-link" onClick={()=>setAssetsOpen(true)}>
     {t('Все монеты и сети','All assets and networks','全部资产和网络')}<ChevronRight size={15}/>
    </Button><span className="asset-count">{assets.length}</span></div></>:
     <div className="workspace-breakdown-empty"><span className="workspace-feature-icon"><ChartPie size={16} aria-hidden/></span>
      <p>{t('Монеты и сети появятся после подтверждения оплат.','Assets and networks appear once payments are confirmed.','付款确认后会显示币种和网络。')}</p>
     </div>}
   </Card>
   <Card className="projects-card" aria-labelledby="project-share">
    <div className="section-heading"><h2 id="project-share">{t('Вклад проектов','Project contributions','项目贡献')}</h2>
     {!contributions.length&&projectAction}</div>
    {contributions.length?<><div className="project-list">{contributions.map(({project,payments,estimate:priced})=><div className="project-item" key={project.id}>
     <button type="button" className="project-line w-full text-left" onClick={()=>look(project.id)} title={project.name}>
      <span className="project-avatar" aria-hidden><Store size={16}/></span>
      <span className="project-name"><strong>{project.name}</strong><span>{count.format(payments)} {paymentLabel(payments)}</span></span>
      <span className="project-value">{priced===undefined?'—':<>≈ {amount(priced)} <span className="value-unit">{currency}</span></>}</span>
     </button>
     <div className="project-track" aria-hidden><span style={{width:Number((projectSum&&priced!==undefined?priced*10_000n/projectSum:payments*10_000n/totalPayments))/100+'%'}}/></div>
    </div>)}</div>
    <div className="card-bottom">{projectAction}</div></>:
     <div className="workspace-breakdown-empty"><span className="workspace-feature-icon"><Store size={16} aria-hidden/></span>
      <p>{t('Здесь появятся проекты с подтверждёнными оплатами за выбранный период.','Projects with confirmed payments in this period appear here.','此处会显示所选期间有已确认付款的项目。')}</p>
     </div>}
   </Card>
  </div>}
  <Dialog open={assetsOpen} onOpenChange={setAssetsOpen}><DialogPopup className="overview-chart-dialog workspace-receipt-breakdown-dialog">
   <DialogHeader><DialogTitle>{assetHeading}</DialogTitle><DialogDescription>{period}</DialogDescription></DialogHeader>
   <div className="asset-preview">
    {state?.failed?<p role="alert">{unavailable}</p>:!contributions?<p role="status">{loading}</p>:assets.length?assets:<p>{empty}</p>}
   </div>
  </DialogPopup></Dialog>
 </>;
}
