import {ProjectCheck} from './project-check';
import {useEffect,useState,useMemo} from 'react';
import {ArrowRight,ChartNoAxesColumn,CheckCheck,ChevronRight,Clock3,MessagesSquare,ReceiptText,Store} from 'lucide-react';
import type {OrderHistoryRow} from './gateway/orders.ts';
import type {OwnerProject} from './owner-cookie/transport.ts';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {DataStateScreen} from './data-state-screen';
import {FinancialDays,closedReportRange,defaultFinancialDays,shiftReportDay,type DayRange} from './financial-days';
import {labels,type Lang} from './i18n';
import {CoinImage,Status,decimalText,networkShort,orderRail} from './orders-screen';
import {formatStamp,formatTime,dayKey,displayCurrency} from './owner-time';
import {convertRate,fiatScale,freshMarket,marketForPair,type RateMarket} from './rate-rule-model';
import {RecentOrders,RegistrySummary,type OverviewOrder,type OrderCounts} from './overview-orders';
import {ProjectPicker} from './project-picker';
import type {Owner,OwnerSessionView} from './owner';
import type {FinancialReportLease} from './financial-report-wire';
import {ProjectCheckoutTrend} from './checkout-report-trend';
import {WorkspaceReceipts} from './workspace-receipts';
import {translate} from './project-config';
import {Badge} from './registry/ui/badge';
import {OverviewWallets} from './wallet-balances';
import {isInvoiceMethod,invoiceMethods} from './ordinary-invoice-wire';
import './overview.css';
import './owner-workspace-styles.css';

export const overviewTitles: Record<Lang,string> = {ru:'Обзор',en:'Overview','zh-Hans':'概览'};
const copy = {
 ru:{receipts:'Подтверждённые поступления',period:'Оплаты за период',counts:'Оплаты по сетям',scope:'BSC, TON, TRON и Ethereum · время включения блока (UTC)',
   assets:'Монеты и сети',received:'Получено',current:'Ожидает оплаты',waiting:'Среди последних заказов нет ожидающих оплаты',
   latest:'Последние заказы',noOrders:'Заказов пока нет',noReceipts:'За этот период нет подтверждённых поступлений',
   allOrders:'Все заказы',report:'Финансовый отчёт',openProject:'Открыть проект',choose:'Выберите проект, чтобы увидеть поступления и заказы.',
   createProject:'Создать проект',create:'Создать ссылку',loading:'Загрузка…',error:'Не удалось загрузить данные',retry:'Повторить'},
 en:{receipts:'Confirmed receipts',period:'Payments in period',counts:'Payments by network',scope:'BSC, TON, TRON and Ethereum · block inclusion time (UTC)',
   assets:'Assets and networks',received:'Received',current:'Awaiting payment',waiting:'No pending payments among recent orders',
   latest:'Recent orders',noOrders:'No orders yet',noReceipts:'No confirmed receipts in this period',
   allOrders:'All orders',report:'Financial report',openProject:'Open project',choose:'Select a project to see its receipts and orders.',
   createProject:'Create a project',create:'Create payment link',loading:'Loading…',error:'Could not load data',retry:'Retry'},
 'zh-Hans':{receipts:'已确认到账',period:'期间付款数',counts:'按网络统计付款',scope:'BSC、TON、TRON 和以太坊 · 区块纳入时间（UTC）',
   assets:'资产和网络',received:'已到账',current:'待付款',waiting:'最近订单中没有待付款订单',
   latest:'最近订单',noOrders:'暂无订单',noReceipts:'此期间没有已确认到账',
   allOrders:'所有订单',report:'财务报告',openProject:'打开项目',choose:'请选择一个项目以查看到账和订单。',
   createProject:'创建项目',create:'创建付款链接',loading:'正在加载…',error:'无法加载数据',retry:'重试'},
};

type Report=Awaited<ReturnType<FinancialReportLease['native']>>;
type Load<T>={state:'loading'|'error'}|{state:'ready';value:T};
type Session=Extract<OwnerSessionView,{kind:'authenticated'}>;
type OrderLink={projectID:string;tradeID:string;originalCurrency?:boolean};
type Props={
 owner:Owner; session:Session; lang:Lang;
 onProject:()=>void; onPayments:(id:string)=>void; onOrders:(scope?:import('./orders-screen').OrderScope)=>void; onReport:()=>void; onCreate?:()=>void;
 onOrder:(row:OrderLink)=>void;
};

function ReadStatus({state,lang,retry}:{state:'loading'|'error';lang:Lang;retry:()=>void}){
 const t=copy[lang];
 return <div className="hx-overview-message" role={state==='loading'?'status':'alert'}>
  <p>{state==='loading'?t.loading:t.error}</p>
  {state==='error'&&<Button variant="outline" size="sm" onClick={retry}>{t.retry}</Button>}
 </div>;
}

function OrderLine({row,lang,onOrder}:{row:OrderHistoryRow;lang:Lang;onOrder:Props['onOrder']}){
 const {coin,network}=orderRail(row);
 return <button type="button" className="hx-overview-order" data-overview-order={row.tradeID} onClick={()=>onOrder(row)}>
  <span><strong>{row.tradeID}</strong><time dateTime={row.createdAt}>{formatStamp(row.createdAt,lang)}</time></span>
  <span><strong>{decimalText(row.amount)} {coin}</strong><small>{networkShort(network)}</small></span>
  <Status status={row.payment} lang={lang}/><ChevronRight size={16} aria-hidden="true"/>
 </button>;
}

function SelectedOverview({owner,session,lang,onOrders,onReport,onProject,onCreate,onOrder,projectID,projectName,today,dates}:Props & {
 projectID:string;projectName:string;today:string;dates:DayRange;
}){
 const t=copy[lang];
 const [report,setReport]=useState<Load<Report>&{dates:DayRange}>({state:'loading',dates});
 const [history,setHistory]=useState<Load<readonly OrderHistoryRow[]>>({state:'loading'});
 const [reportAttempt,retryReport]=useState(0),[historyAttempt,retryHistory]=useState(0);
 useEffect(()=>{
  const ctl=new AbortController(),{signal}=ctl;
  const current=()=>!signal.aborted&&owner.getSnapshot()===session;
  const range=closedReportRange(dates,today),lease=owner.overviewReportLease(projectID);
  const fail=()=>{if(current())setReport({state:'error',dates})};
  setReport({state:'loading',dates});
  if(range&&lease)void lease.native(range,signal).then(value=>{
   if(current()&&lease.current())setReport({state:'ready',dates,value});
  },fail);
  else fail();
  return ()=>ctl.abort();
 },[owner,session,projectID,today,dates,reportAttempt]);
 useEffect(()=>{
  const ctl=new AbortController(),{signal}=ctl;
  const current=()=>!signal.aborted&&owner.getSnapshot()===session;
  setHistory({state:'loading'});
  void owner.list(projectID,undefined,signal).then(page=>{
   if(current())setHistory({state:'ready',value:page.orders});
  },()=>{if(current())setHistory({state:'error'})});
  return ()=>ctl.abort();
 },[owner,session,projectID,historyAttempt]);
 const reportState=report.dates===dates?report.state:'loading';
 const assets=report.dates===dates&&report.state==='ready'?report.value.totals.filter(row=>row.payment_count>0):[];
 const counts=new Map<string,bigint>();
 for(const row of assets)counts.set(row.network,(counts.get(row.network)??0n)+BigInt(row.payment_count));
 const paid=[...counts.values()].reduce((sum,count)=>sum+count,0n);
 const max=[...counts.values()].reduce((peak,count)=>count>peak?count:peak,0n);
 const waiting=history.state==='ready'?history.value.find(row=>row.payment==='waiting'):undefined;
 const countFormat=new Intl.NumberFormat(lang);
 const reportRetry=()=>retryReport(n=>n+1),historyRetry=()=>retryHistory(n=>n+1);
 return <>
  <div className="hx-overview-grid hx-overview-top">
   <Card className="hx-overview-card" data-overview-receipts={reportState}>
    <header><div><h2>{t.receipts}</h2><p>{t.scope}</p></div><CheckCheck size={18} aria-hidden="true"/></header>
    {reportState!=='ready'?<ReadStatus state={reportState} lang={lang} retry={reportRetry}/>:<>
     <div className="hx-overview-major"><strong data-overview-payment-count>{countFormat.format(paid)}</strong><span>{t.period}</span></div>
     {counts.size>0?<ul className="hx-overview-bars" aria-label={t.counts}>{[...counts].map(([network,count])=>
      <li key={network}><span>{networkShort(network)}</span><progress value={Number(count)} max={Number(max)} aria-hidden="true"/><strong>{countFormat.format(count)}</strong></li>)}</ul>:
      <p className="hx-overview-message" role="status">{t.noReceipts}</p>}
    </>}
   </Card>
   <Card className="hx-overview-card" data-overview-waiting={history.state}>
    <header><h2>{t.current}</h2><Clock3 size={17} aria-hidden="true"/></header>
    {history.state!=='ready'?<ReadStatus state={history.state} lang={lang} retry={historyRetry}/>:waiting?
     <OrderLine row={waiting} lang={lang} onOrder={onOrder}/>:
     <div className="hx-overview-message"><ReceiptText size={24} aria-hidden="true"/><p>{t.waiting}</p></div>}
    {onCreate&&<Button className="hx-overview-action" variant="outline" size="sm" data-overview-create onClick={onCreate}>{t.create}<ArrowRight size={15}/></Button>}
   </Card>
  </div>
  {reportState!=='loading'&&<Card className="hx-overview-card">
   <ProjectCheckoutTrend owner={owner} projectID={projectID} page="overview" lang={lang} dates={dates} today={today}/>
  </Card>}
  <div className="hx-overview-grid">
   <Card className="hx-overview-card">
    <header><h2>{t.assets}</h2>{assets.length>0&&<span>{t.received}</span>}</header>
    {assets.length>0?<ul className="hx-overview-assets">{assets.map(row=>
     <li key={row.method}><CoinImage coin={row.asset}/><span><strong>{row.asset}</strong><small>{networkShort(row.network)}</small></span>
      <strong data-overview-paid-amount={row.method}>{decimalText(row.paid_amount)} {row.asset}</strong></li>)}</ul>:
     reportState==='ready'&&<p className="hx-overview-message">{t.noReceipts}</p>}
    <Button className="hx-overview-action" variant="ghost" size="sm" data-overview-report onClick={onReport}><ChartNoAxesColumn size={15}/>{t.report}<ArrowRight size={15}/></Button>
   </Card>
   <Card className="hx-overview-card">
    <header><h2>{labels[lang].project}</h2><Store size={17} aria-hidden="true"/></header>
    <div className="hx-overview-project"><strong>{projectName}</strong><code>{projectID}</code></div>
    <Button className="hx-overview-action" variant="ghost" size="sm" data-overview-project onClick={onProject}>{t.openProject}<ArrowRight size={15}/></Button>
   </Card>
  </div>
  <Card className="hx-overview-card hx-overview-recent" data-overview-recent={history.state}>
   <header><h2>{t.latest}</h2><Button variant="ghost" size="sm" data-overview-orders onClick={()=>onOrders({project:projectID})}>{t.allOrders}<ArrowRight size={15}/></Button></header>
   {history.state!=='ready'?<ReadStatus state={history.state} lang={lang} retry={historyRetry}/>:history.value.length?
    <ul>{history.value.map(row=><li key={row.tradeID}><OrderLine row={row} lang={lang} onOrder={onOrder}/></li>)}</ul>:
    <p className="hx-overview-message">{t.noOrders}</p>}
  </Card>
 </>;
}

export function OverviewScreen(props:Props){
 const {owner,session,lang,onProject}=props,t=copy[lang];
 const directory=session.directory;
 const today=new Date().toISOString().slice(0,10);
 const week={from:shiftReportDay(today,-6),to:today};
 const [dates,setDates]=useState<DayRange>(week);
 const [check,checkProject]=useState('');
 const checkAPI=useMemo(()=>{
  if(!check||directory.kind!=='ready'||directory.selected!==check)return;
  const lease=owner.checkoutAnalyticsReportLease(check,'overview');
  return lease?{checkoutAnalytics:lease.analytics,current:lease.current}:undefined;
 },[owner,check,directory]);
 const [scope,setScope]=useState<'project'|'workspace'>('workspace');
 const [pendingOrder,setPendingOrder]=useState<OrderLink>();
 useEffect(()=>{
  if(!pendingOrder||session.directory.kind!=='ready'||session.directory.selected!==pendingOrder.projectID)return;
  setPendingOrder(undefined);
  props.onOrder(pendingOrder);
 },[pendingOrder,session,props.onOrder]);
 if(directory.kind!=='ready')return <DataStateScreen screen="overview" state={directory.kind==='loading'?'loading':'error'} lang={lang} onReady={owner.retryProjects}/>;
 const projects=directory.items.filter(item=>item.state==='active');
 const project=projects.find(item=>item.id===directory.selected);
 const choose=(id:string)=>{
  if(owner.getSnapshot()!==session)return;
  if(id==='all'){setDates(week);setScope('workspace');return}
  if(!projects.some(item=>item.id===id))return;
  owner.selectProject(id);
  if(scope==='workspace')setDates(defaultFinancialDays(today));
  setScope('project');
 };
 const open=(order:OrderLink)=>{
  if(owner.getSnapshot()!==session||!projects.some(item=>item.id===order.projectID))return;
  if(directory.selected===order.projectID)props.onOrder(order);
  else {setPendingOrder(order);owner.selectProject(order.projectID)}
 };
 const workspace=scope==='workspace'||!projects.length;
 const canReset=projects.length>0&&(dates.from!==week.from||dates.to!==week.to);
 return <section className={workspace?'hx-overview owner-overview-layout':'hx-overview'} data-overview data-overview-scope={project?.id} aria-labelledby="overview-title">
  <div className="page-heading hx-overview-heading"><h1 id="overview-title" tabIndex={-1}>{overviewTitles[lang]}</h1>
   {!projects.length&&<Button data-overview-create-project onClick={onProject}>{t.createProject}<ArrowRight size={15}/></Button>}
   {projects.length>0&&(workspace?<div className="hx-transfer-heading">
    <ProjectPicker lang={lang} projects={projects} action={translate(lang)('Проверить проект','Check project','检查项目')} value={project?.id??projects[0].id} onChange={id=>{
     if(owner.getSnapshot()===session&&projects.some(p=>p.id===id)){owner.selectProject(id);checkProject(id)}
    }}/>
    {project&&check===project.id&&checkAPI&&<ProjectCheck lang={lang} projectID={check} owner={owner} name={project.name}
      api={checkAPI} onClose={()=>checkProject('')} onSettings={()=>props.onPayments(check)} onOrders={()=>props.onOrders({project:check})} onReport={props.onReport}/>}
    <FinancialDays lang={lang} today={today} compact includeToday value={dates} onChange={setDates}/>
   </div>:<div className="hx-overview-controls">
    <div className="hx-overview-picker"><span>{labels[lang].project}</span><ProjectPicker lang={lang} projects={projects} allowAll value={project?.id??''}
     onChange={choose}/></div>
    <FinancialDays lang={lang} today={today} value={dates} onChange={setDates}/>
   </div>)}
  </div>
  {workspace?<WorkspaceOverview {...props} projects={projects} dates={dates} today={today}
   onProjectScope={choose} onReset={canReset?()=>setDates(week):undefined} onTrade={open}/>:
   project?<SelectedOverview key={project.id} {...props} projectID={project.id} projectName={project.name} dates={dates} today={today}/>:
   <Card className="hx-overview-card hx-overview-empty"><h2>{t.choose}</h2></Card>}
 </section>;
}

type CompactOrder={project:string;name:string;trade:string;method:keyof typeof invoiceMethods;amount:string;money?:string;original_currency?:true;
 state:OrderHistoryRow['payment'];at:string};
function recentRows(raw:unknown,projects:readonly {id:string;name:string}[],atInclusion=false):CompactOrder[]{
 if(!Array.isArray(raw)||raw.length>8)throw new Error('overview_activity_unavailable');
 const allowed=new Map(projects.map(project=>[project.id,project.name]));
 const decimal=/^(0|[1-9]\d*)(\.\d+)?$/;
 return raw.map(row=>{
  if(!row||typeof row!=='object'||typeof row.name!=='string'||allowed.get(row.project)!==row.name||
   typeof row.trade!=='string'||!/^[A-Za-z0-9]{18}$/.test(row.trade)||!isInvoiceMethod(row.method)||
   typeof row.amount!=='string'||!decimal.test(row.amount)||(row.original_currency===true?(!atInclusion||row.method!=='usdt.bep20'||row.money!==undefined):typeof row.money!=='string'||!decimal.test(row.money))||
   !['waiting','paid','expired','cancelled'].includes(row.state)||typeof row.at!=='string'||!Number.isFinite(Date.parse(row.at))){
    throw new Error('overview_activity_unavailable');
   }
  return row as CompactOrder;
 });
}

function WorkspaceOverview({owner,session,lang,projects,dates,today,onProjectScope,onReset,onTrade,onCreate,onOrders,onProject}:Props&{
 projects:readonly OwnerProject[];dates:DayRange;today:string;
 onProjectScope:(id:string)=>void;onReset?:()=>void;onTrade:(order:OrderLink)=>void;
}){
 const t=translate(lang);
 const [recent,setRecent]=useState<Load<{paid?:CompactOrder;waiting:bigint}>>({state:'loading'});
 const [retry,setRetry]=useState(0);
 const [inbox,setInbox]=useState<number>();
 const [registryProject,setRegistryProject]=useState('all');
 const [registryRetry,retryRegistry]=useState(0);
 const [summary,setSummary]=useState<Load<OrderCounts>>({state:'loading'});
 const [listing,setListing]=useState<Load<OverviewOrder[]>>({state:'loading'});
 const unit=displayCurrency();
 const readCounts=(raw:unknown):OrderCounts=>{
  const c=raw as OrderCounts;
  if(!c||!['total','paid','waiting','expired','cancelled'].every(k=>Number.isSafeInteger(c[k as keyof OrderCounts])&&c[k as keyof OrderCounts]>=0)||c.total!==c.paid+c.waiting+c.expired+c.cancelled)throw Error('invalid counts');
  return c;
 };
 useEffect(()=>{
  const request=new AbortController(),{signal}=request;
  const valid=()=>!signal.aborted&&owner.getSnapshot()===session;
  setListing({state:'loading'});
  const estimate=(method:string,amount:string,market:RateMarket)=>{
   const scale=unit==='USDT'?6:fiatScale(unit);
   if(unit==='USDT'&&method.startsWith('usdt.'))return convertRate('1',amount,scale,true);
   const quote=freshMarket(marketForPair(market,method,unit==='USDT'?'USD':unit));
   if(!quote)return;
   if(unit!=='USDT')return convertRate(quote.rate,amount,scale,true);
   const usd=convertRate(quote.rate,amount,18,true),base=freshMarket(market['usdt.bep20']);
   return usd&&base?convertRate(base.rate,usd,scale):undefined;
  };
  void Promise.all([owner.workspace('order-index',signal,{}),owner.workspace('rates',signal).catch(()=>undefined)]).then(([raw,rates])=>{
   const data=raw as {orders:unknown};
   const market=(rates as {market?:RateMarket})?.market??{};
   if(!Array.isArray(data?.orders)||data.orders.length>6)throw Error('invalid orders');
   const allowed=new Map(projects.map(p=>[p.id,p.name]));
   const decimal=(v:unknown):v is string=>typeof v==='string'&&v.length<=96&&/^\d+(?:\.\d+)?$/.test(v);
   const rows:OverviewOrder[]=data.orders.slice(0,4).map(row=>{
    const name=allowed.get(row.project);
    if(!name||typeof row.trade!=='string'||!/^[A-Za-z0-9]{18}$/.test(row.trade)||!isInvoiceMethod(row.method)||!decimal(row.amount)||!decimal(row.original)||
     typeof row.currency!=='string'||!/^[A-Z]{3}$/.test(row.currency)||!['waiting','paid','expired','cancelled'].includes(row.state)||typeof row.at!=='string'||!Number.isFinite(Date.parse(row.at))||!Number.isSafeInteger(row.unread)||row.unread<0)throw Error('invalid order');
    const [coin,network]=invoiceMethods[row.method as keyof typeof invoiceMethods].split(' · ');
    return {id:row.trade,project:row.project,name,amount:row.amount,coin,network,original:row.original,currency:row.currency,at:row.at,status:row.state,unread:row.unread,estimate:estimate(row.method,row.amount,owner.guest?.liveProjects.has(row.project)?{}:market)};
   });
   if(valid())setListing({state:'ready',value:rows});
  }).catch(()=>{if(valid())setListing({state:'error'})});
  return()=>request.abort();
 },[owner,session,projects,registryRetry,unit]);
 const registryScope=registryProject==='all'||projects.some(p=>p.id===registryProject)?registryProject:'all';
 useEffect(()=>{
  const request=new AbortController(),{signal}=request;
  const valid=()=>!signal.aborted&&owner.getSnapshot()===session;
  setSummary({state:'loading'});
  void owner.workspace('order-index',signal,{project:registryScope==='all'?'':registryScope,include_counts:true}).then(raw=>{
   const counts=readCounts((raw as {counts?:unknown})?.counts);
   if(valid())setSummary({state:'ready',value:counts});
  }).catch(()=>{if(valid())setSummary({state:'error'})});
  return()=>request.abort();
 },[owner,session,registryScope,registryRetry]);
 useEffect(()=>{
  const request=new AbortController(),{signal}=request;
  const valid=()=>!signal.aborted&&owner.getSnapshot()===session;
  setRecent({state:'loading'});setInbox(undefined);
  void owner.workspace('overview-activity',signal).then(raw=>{
   if(!raw||typeof raw!=='object'||!('recent' in raw)||!('waiting' in raw)||
    typeof raw.waiting!=='string'||!(/^(0|[1-9]\d{0,18})$/.test(raw.waiting)))throw new Error('overview_activity_unavailable');
   const rows=recentRows(raw.recent,projects);
   const paid='last_paid' in raw?(raw.last_paid===null?undefined:recentRows([raw.last_paid],projects,true)[0]):rows.find(row=>row.state==='paid');
   if(paid&&paid.state!=='paid')throw new Error('overview_activity_unavailable');
   return {paid,waiting:BigInt(raw.waiting)};
  }).then(value=>{
   if(valid())setRecent({state:'ready',value});
  },()=>{if(valid())setRecent({state:'error'})});
  void owner.workspace('inbox-count',signal).then(raw=>{
   const unread=(raw as {unread?:number})?.unread;
   if(valid()&&typeof unread==='number'&&Number.isSafeInteger(unread)&&unread>=0)setInbox(unread);
  },()=>undefined);
  return()=>request.abort();
 },[owner,session,retry]);
 const waiting=recent.state==='ready'?recent.value.waiting:0n;
 const paid=recent.state==='ready'?recent.value.paid:undefined;
 const [asset,chain]=paid?invoiceMethods[paid.method].split(' · '):[];
 const network=chain&&networkShort(chain);
 const navigate=(row:CompactOrder)=>onTrade({projectID:row.project,tradeID:row.trade,originalCurrency:row.original_currency===true});
 const nowCard=<Card className="current-card overview-current-panel" aria-labelledby="current-title"
  data-current-empty={recent.state==='ready'&&waiting===0n||undefined} data-current-activity={waiting>0n||!!paid||undefined}>
  <div className="section-heading"><h2 id="current-title">{t('Сейчас','Now','现在')}</h2><span className="text-muted-foreground"><Clock3 size={16} aria-hidden/></span></div>
  <div className="overview-current-panel-body">{recent.state==='ready'?<>
   {waiting>0n?<div className="current-waiting"><span className="current-number">{new Intl.NumberFormat(lang).format(waiting)}</span>
    <div><h3>{t(waiting===1n?'Ожидает оплаты':'Ожидают оплаты','Waiting for payment','待付款')}</h3><p>{t('Платёж ещё не получен','Payment not yet received','尚未收到付款')}</p></div>
    <Button type="button" size="icon-sm" variant="ghost" aria-label={t('Ожидают оплаты','Waiting for payment','待付款')} onClick={()=>onOrders({waiting:true})}><ChevronRight size={16}/></Button>
   </div>:<div className="overview-current-idle"><span className="workspace-feature-icon"><ReceiptText size={18} aria-hidden/></span><div>
    <strong>{t('Нет ожидающих оплат','No pending payments','暂无待付款订单')}</strong>
    {onCreate&&(projects.length?<Button size="sm" type="button" variant="outline" onClick={onCreate}>{t('Создать ссылку','Create payment link','创建付款链接')}<ArrowRight size={15}/></Button>:
     <span className="text-xs text-muted-foreground">{t('Создайте проект, чтобы выставить первый счёт.','Create a project to issue your first invoice.','创建项目后即可开出第一张账单。')}</span>)}
   </div></div>}
   {paid&&<button type="button" className="current-recent-payment" onClick={()=>navigate(paid)}>
    <span className="current-recent-content"><span className="current-recent-label">{t('Недавняя оплата','Recent payment','最近付款')}</span>
     <strong>{paid.amount} {asset}{network&&network!==asset&&<> <span className="order-network-short">{network}</span></>}</strong>
     <span className="current-recent-meta">{paid.name} · {dayKey(paid.at)===dayKey(new Date())?formatTime(paid.at,lang):formatStamp(paid.at,lang)}</span></span>
    <ChevronRight size={16} aria-hidden/>
   </button>}
  </>:<ReadStatus state={recent.state} lang={lang} retry={()=>setRetry(value=>value+1)}/>}</div>
  <div className="overview-panel-footer"><div className="overview-panel-footer-label"><MessagesSquare size={17} aria-hidden/>
   <h3>{inbox===undefined?t('Обращения покупателей','Customer conversations','客户对话'):
    inbox>0?t('Непрочитанные обращения','Unread tickets','未读工单'):
    t('Все обращения прочитаны','All tickets read','工单已全部阅读')} {!!inbox&&<Badge size="sm" className="inbox-unread-count" data-unread-count={inbox}>{inbox>99?'99+':inbox}</Badge>}</h3></div>
   <Button size="sm" type="button" variant="outline" data-open-inbox aria-label={t('Открыть обращения','Open tickets','打开工单')} onClick={()=>{if(owner.getSnapshot()===session)window.location.hash='#/inbox'}}>
    {t('Открыть','Open','打开')}<ArrowRight size={15}/>
   </Button>
  </div>
 </Card>;
 return <>
  <WorkspaceReceipts owner={owner} session={session} lang={lang} projects={projects} dates={dates} today={today}
   onProject={onProjectScope} onProjects={onProject} onReset={onReset} nowCard={nowCard}
   wallets={projects.length>0&&<OverviewWallets owner={owner} lang={lang} projects={projects} onProject={onProjectScope}/>}/>
  <RecentOrders lang={lang} rows={listing.state==='ready'?listing.value:[]} unit={unit} state={listing.state}
   notice={listing.state!=='ready'?<ReadStatus state={listing.state} lang={lang} retry={()=>retryRegistry(n=>n+1)}/>:undefined}
   onOpen={row=>onTrade({projectID:row.project,tradeID:row.id})} onOrders={()=>onOrders()}/>
  <RegistrySummary lang={lang} projects={projects} project={registryScope} onProject={setRegistryProject} counts={summary.state==='ready'?summary.value:undefined}
   notice={summary.state!=='ready'?<ReadStatus state={summary.state} lang={lang} retry={()=>retryRegistry(n=>n+1)}/>:undefined}
   onOrders={()=>onOrders({allTime:true,project:registryScope==='all'?undefined:registryScope})}/>
 </>;
}
