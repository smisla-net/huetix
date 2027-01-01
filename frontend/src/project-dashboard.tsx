import {walletAssetLabel} from './project-wallet-model';
import {useEffect,useState} from 'react';
import {Rocket,ArrowLeftRight,ArrowRight,ChartNoAxesColumn,ChartPie,ChevronRight,ClipboardList,CodeXml,Funnel,Globe,Headset,MessagesSquare,Plug,Plus,ReceiptText,Send,Settings2,Store,Wallet} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Dialog,DialogTitle,DialogPopup,DialogDescription} from './registry/ui/dialog';
import {Sheet,SheetPopup,SheetTitle,SheetDescription} from './registry/ui/sheet';
import {useMediaQuery} from './registry/hooks/use-media-query';
import {labels,type Lang} from './i18n';
import {ProjectLogo} from './project-catalog';
import {FinancialDays,shiftReportDay} from './financial-days';
import {demoOwnerPage,type Owner} from './owner';
import {demoLocalReceipt,translate,type Setup} from './project-config';
import {formatStamp,displayCurrency} from './owner-time';
import {convertRate,freshMarket,type RateMarket} from './rate-rule-model';
import {ProjectSetup} from './project-setup-screen';
import {setupLabels} from './project-setup-i18n';
import {invoiceMethods} from './ordinary-invoice-wire';
import {guestRecipientMethods} from './demo-settings-data';
import {CoinImage} from './orders-screen';
import {ProjectCheck} from './project-check';
import {ProjectBadge,InvoiceChart,projectNetworks,projectTotal,useProjectIndex} from './project-index';
import type {ProjectTool} from './workspace';

type Group=ProjectTool|'payments'|'connection'|'support'|'report'|'funnel'|'inbox'|'cases';
type Props={
 owner:Owner;project:{name:string;id:string};index:number;lang:Lang;api:Setup;
 onOrders:()=>void;onReport:()=>void;onOrder?:(trade:string)=>void;onCreate?:()=>void;
 steps:boolean;onSetup:()=>void;onLater:()=>void;onGroup:(group:Group)=>void;
};
const icons={support:Headset,report:ChartPie,inbox:MessagesSquare,cases:ClipboardList,profile:Store,payments:Wallet,connection:Plug,telegram:Send,rates:ArrowLeftRight,funnel:Funnel,domain:Globe,sdk:CodeXml,wallets:Wallet};

export function ProjectDashboard({steps,onSetup,onLater,owner,project,index,lang,api,onOrders,onReport,onGroup,onCreate,onOrder}:Props){
 const t=translate(lang),common=labels[lang],wide=useMediaQuery('(min-width: 1100px)');
 const [drawer,setDrawer]=useState(false),[coverage,showCoverage]=useState(false);
 const today=new Date().toISOString().slice(0,10);
 const [dates,setDates]=useState(()=>({from:shiftReportDay(today,-6),to:today}));
 const {data,error,retry,market:quotes}=useProjectIndex(owner,[project],dates);
 const guest=owner.guest;
 const liveRecipient=guest?.liveProjects.has(project.id);
 const market=liveRecipient?{}:quotes;
 const figures=data?.get(project.id),total=figures&&projectTotal(figures,market);
 const available=guest&&liveRecipient?guestRecipientMethods(guest.access.wallet,project.id):figures?.methods;
 const [projectInfo,setInfo]=useState<{callback?:boolean;local?:boolean;keys?:number;telegram?:string}>();
 const info=liveRecipient?undefined:projectInfo;
 useEffect(()=>{
  if(liveRecipient)return;
  const ctl=new AbortController();
  void Promise.all([api.callback?.(ctl.signal).catch(()=>undefined),api.credentials?.(ctl.signal).catch(()=>undefined),
   owner.workspace('projects/'+project.id+'/telegram',ctl.signal).catch(()=>undefined)]).then(([hook,keys,tg])=>{
    if(ctl.signal.aborted||!api.current())return;
    const settings=(tg as {settings?:{enabled?:boolean;paused?:boolean;chat?:string;recipients?:string[]}})?.settings;
    setInfo({callback:hook===undefined?undefined:!!hook,local:demoLocalReceipt(hook?.destination,project.id),keys:keys?.filter(key=>key.state==='active').length,
     telegram:settings?String(settings.enabled&&settings.chat&&!settings.paused?1+(settings.recipients?.length??0):0):undefined});
  });
  return ()=>ctl.abort();
 },[api,owner,project.id,liveRecipient]);
 const captions:Record<Group,string>={
  profile:t('О проекте','About the project','项目简介'),payments:t('Приём платежей','Accept payments','接收付款'),
  connection:info?.local?t('Подтверждение платежей','Payment confirmation','支付确认'):t('Подключение магазина','Store integration','商店集成'),telegram:'Telegram',
  support:t('Поддержка','Support','客服'),rates:t('Курсы','Rates','汇率'),report:t('Статистика','Statistics','统计'),
  funnel:t('Аналитика оплаты','Checkout analytics','付款分析'),inbox:t('Обращения','Support inbox','买家会话'),
  cases:t('Случаи для разбора','Payment review cases','待核查收款'),domain:t('Домен страницы оплаты','Checkout domain','付款页域名'),
  sdk:t('Серверный SDK','Server SDK','服务器 SDK'),wallets:t('Балансы кошельков','Wallet balances','钱包余额'),
 };
 const menuTitle=t('Настройки проекта','Project settings','项目设置');
 const settings=<div className="project-setting-rows">
  {figures&&figures.total<=2&&(available?.length??0)<=1&&<button type="button" className="project-setting-row" data-project-group="setup"
    onClick={()=>{setDrawer(false);onSetup();window.scrollTo(0,0)}}>
   <Rocket size={17}/><span>{setupLabels[lang].title}</span><ChevronRight size={15} className="project-setting-chevron"/>
  </button>}
  {(['profile','payments','connection','telegram','support','rates','report','funnel','inbox','cases'] as Group[]).map(group=>{
   const Icon=icons[group];
   return <button type="button" key={group} className="project-setting-row" data-project-group={group}
     data-project-methods={group==='payments'||undefined} data-project-connect={group==='connection'||undefined}
     data-project-cases={group==='cases'||undefined} data-project-analytics={group==='funnel'||undefined}
     data-project-tool={group} onClick={()=>onGroup(group)}>
    <Icon size={17}/><span>{captions[group]}</span>
    {group==='inbox'&&<ProjectBadge count={figures?.unread} lang={lang}/>}
    <ChevronRight size={15} className="project-setting-chevron"/>
   </button>
  })}
 </div>;
 const states={paid:t('Оплачено','Paid','已付'),waiting:t('Ожидают','Waiting','待支付'),expired:t('Истекли','Expired','已过期'),cancelled:t('Отменены','Cancelled','已取消')};
 const paidTitle=t('Оплачено по счетам','Paid invoice total','已支付账单总额');
 const groups=projectNetworks.map(n=>{
  const all=Object.values(invoiceMethods).filter(v=>v.endsWith(' · '+n.short)).length;
  const count=available?.filter(m=>invoiceMethods[m].endsWith(' · '+n.short)).length;
  return {...n,all,count};
 });
 const chartDays=[];
 for(let day=dates.from;day<=dates.to&&chartDays.length<=31;day=shiftReportDay(day,1)){
  const cents=figures?.days.filter(r=>r.day===day).reduce((sum,r)=>sum+BigInt(convertRate('1',r.paid_usd,2)!.replace('.','')),0n)??0n;
  const paid_usd=String(cents/100n)+'.'+String(cents%100n).padStart(2,'0');
  chartDays.push({from:day,to:day,value:Number(projectTotal({paid_usd},market).amount)});
 }
 if(steps)return <><h1 id="project-context-heading" className="sr-only">{project.name}</h1><ProjectSetup key={project.id} {...{lang,owner,api,onGroup,onCreate,info}} projectID={project.id}
   configured={available} onLater={onLater}/></>;
 return <>
  <div className="project-context-identity" data-long-name={project.name.length>20||undefined}>
   <ProjectLogo brand={figures?.brand} name={project.name} index={index}/>
   <div className="project-context-name"><h1 id="project-context-heading" tabIndex={-1}>{project.name}</h1><code className="block truncate" title={project.id}>{project.id}</code></div>
   {!wide&&<Button data-project-settings onClick={()=>setDrawer(true)} variant="outline" aria-haspopup="dialog" aria-expanded={drawer}><Settings2 size={17}/>{common.settings}</Button>}
  </div>
  <div className="project-context-pane">
   <div className="project-home" data-project-home={project.id} data-balance-columns={wide&&(figures?.total??0)>=4}>
    <h2 id="project-section-title" tabIndex={-1} className="sr-only">{t('Обзор проекта','Project overview','项目概览')}</h2>
    <div className="project-home-main">
     <Card className="project-summary-card" data-project-activity={error?'unavailable':figures?'issued-cohort':'loading'}>
      <header className="project-dash-card-head">
       <h3 className="project-summary-title">{common.orders}<span data-project-metric="total"><strong data-project-order-count="total">{figures?.total??'—'}</strong></span></h3>
       <div data-project-range><FinancialDays {...{lang,today}} value={dates} onChange={setDates} includeToday compact/></div>
      </header>
      {error?<div className="hx-project-activity-status" role="alert">
       <p>{t('Данные по счетам пока недоступны.','Invoice counts are unavailable.','账单统计暂不可用。')}</p>
       <Button size="sm" variant="outline" onClick={retry}>{t('Повторить','Retry','重试')}</Button>
      </div>:<>
       <div className="project-summary-visual">
        <div className="project-paid-amount">
         <p>{paidTitle}<Button variant="ghost" size="icon-sm" data-coverage aria-label={paidTitle} onClick={()=>showCoverage(true)}><ChartPie size={15}/></Button></p>
         <div><strong data-project-paid-sum={total?.amount}>{total?.value??'—'}</strong><span>{total?.currency}</span></div>
        </div>
        {figures&&total&&<InvoiceChart lang={lang} currency={total.currency} buckets={chartDays}/>}
       </div>
       <div className="project-metrics">{(Object.keys(states) as (keyof typeof states)[]).map(key=>
        <div key={key} data-project-metric={key}><strong data-project-order-count={key}>{figures?.[key]??'—'}</strong><span>{states[key]}</span></div>)}</div>
      </>}
      <footer className="project-summary-footer"><span>{formatStamp(new Date(),lang)}</span><div className="project-summary-links">
       <Button variant="ghost" size="sm" data-project-report onClick={onReport}><ChartNoAxesColumn size={15}/>{captions.report}</Button>
       <Button variant="ghost" size="sm" data-project-all-orders onClick={onOrders}>{t('Все заказы','All orders','全部订单')}<ArrowRight size={15}/></Button>
      </div></footer>
     </Card>
     {!wide&&<Button variant="outline" className="owner-project-inbox" onClick={()=>onGroup('inbox')}>
      <MessagesSquare/>{captions.inbox}<ProjectBadge count={figures?.unread} lang={lang}/><ChevronRight/>
     </Button>}
     <ProjectWalletSummary market={market} lang={lang} owner={owner} projectID={project.id} open={()=>onGroup('wallets')}/>
     <Card className="project-recent-card">
      <header className="project-dash-card-head"><h3>{t('Последние заказы','Recent orders','最近订单')}</h3>
       {!(info?.local&&demoOwnerPage())&&<Button variant="outline" data-project-create-link data-create-invoice={!!onCreate||undefined} size="sm" onClick={onCreate??(()=>onGroup('payments'))}>
        {onCreate?<Plus size={15}/>:<Wallet size={15}/>}{onCreate?t('Создать ссылку','Create link','创建链接'):t('Настроить приём','Set up payments','设置收款')}
       </Button>}
      </header>
      {figures?.recent.length?<div className="project-recent-list">
       <div className="project-recent-columns" aria-hidden="true"><span>{t('Заказ','Order','订单')}</span><span>{t('К переводу','To transfer','应付金额')}</span><span>{t('Оплата','Payment','支付')}</span><span>{t('Создан','Created','已创建')}</span><span/></div>
       {figures.recent.slice(0,4).map(row=>{
        const [coin,network]=invoiceMethods[row.method].split(' · ');
        return <button type="button" className="project-recent-row" key={row.trade} data-project-recent-order={row.trade} onClick={()=>onOrder?onOrder(row.trade):onOrders()}>
         <span className="project-recent-id"><strong>{row.trade}</strong><span>{row.external||'—'}</span></span>
         <span className="project-recent-amount"><CoinImage coin={coin}/><span className="pricing-project-amount"><strong>{row.amount} {coin}</strong>{coin!==network&&<span>{network}</span>}</span></span>
         <span className={'project-recent-status '+row.state}><i/>{row.state==='waiting'?t('Ожидает','Waiting','待支付'):states[row.state]}</span>
         <time dateTime={row.at}>{formatStamp(row.at,lang)}</time><ChevronRight size={15} className="project-recent-arrow"/>
        </button>
       })}
      </div>:<div className="project-no-orders"><ReceiptText size={24}/><strong>{figures?t('Пока нет заказов','No orders yet','暂无订单'):'—'}</strong></div>}
     </Card>
    </div>
    <aside className="project-home-rail">
     {wide&&<Card className="project-settings-rail" data-project-settings-menu><header className="project-dash-card-head"><h3><Settings2 size={16}/>{menuTitle}</h3></header>{settings}</Card>}
     <Card className="project-info-card">
      <header className="project-dash-card-head"><h3>{t('Информация о проекте','Project information','项目信息')}</h3>
       <ProjectCheck {...{lang,api,owner,onOrders,onReport}} projectID={project.id} name={project.name} onSettings={()=>onGroup('payments')}/>
      </header>
      <dl className="project-info-facts">
       <div><dt>{t('Состояние проекта','Project status','项目状态')}</dt><dd><span className="project-home-state known"><i/>{t('Активен','Active','已启用')}</span></dd></div>
       {!wide&&<>
        <div><dt>{liveRecipient?t('Доступные способы','Available methods','可用方式'):t('Настроено способов','Configured methods','已设置的方式')}</dt><dd data-project-enabled>{available?.length??'—'}/{Object.keys(invoiceMethods).length}</dd></div>
        <div><dt>{t('Сети','Networks','网络')}</dt><dd className="project-home-networks">{groups.map(n=>n.count?<span key={n.short}>{n.short}</span>:null)}</dd></div>
       </>}
       <div><dt>{info?.local?t('Подтверждение','Confirmation','确认'):t('Вебхук','Webhook','Webhook')}</dt><dd>{info?.local?'Huetix':info?.callback===undefined?'—':info.callback?t('Настроен','Configured','已设置'):t('Не настроен','Not configured','未设置')}</dd></div>
       <div><dt>{t('Ключи магазина','Store keys','商店密钥')}</dt><dd>{info?.keys??'—'}</dd></div>
       <div><dt>{t('Получатели Telegram','Telegram recipients','Telegram 接收者')}</dt><dd data-project-telegram>{info?.telegram??'—'}</dd></div>
      </dl>
     </Card>
     {wide&&<Card className="project-acceptance-card" data-project-acceptance>
      <header className="project-dash-card-head"><h3>{captions.payments}</h3><span data-project-enabled>{available?.length??'—'}/{Object.keys(invoiceMethods).length} {liveRecipient?t('доступно','available','可用'):t('настроено','configured','已设置')}</span></header>
      <dl className="project-acceptance-facts">{groups.map(n=><div key={n.short}><dt>{n.name}</dt><dd>{n.count??'—'}/{n.all}</dd></div>)}</dl>
     </Card>}
     <Card className="project-settings-rail" style={{order:4}}><div className="project-setting-rows">
      {(['domain','sdk'] as const).map(group=>{const Icon=icons[group];return <button type="button" className="project-setting-row" key={group} data-project-tool={group} onClick={()=>onGroup(group)}>
       <Icon size={17}/><span>{captions[group]}</span><ChevronRight size={15} className="project-setting-chevron"/>
      </button>})}
     </div></Card>
    </aside>
   </div>
   {!wide&&<Sheet open={drawer} onOpenChange={setDrawer}><SheetPopup side="right" className="project-settings-drawer" closeProps={{'aria-label':common.close}}>
    <div className="project-drawer-heading"><SheetTitle>{menuTitle}</SheetTitle><SheetDescription className="sr-only">{menuTitle}</SheetDescription></div>
    <div className="project-drawer-body" data-project-settings-drawer>{settings}</div>
   </SheetPopup></Sheet>}
   <Dialog open={coverage} onOpenChange={showCoverage}><DialogPopup className="op-dialog hx-report-popup"><DialogTitle>{paidTitle}</DialogTitle>
    <DialogDescription>{dates.from} – {dates.to} · UTC</DialogDescription>
    <p>{t('Оплаченные счета по дате создания','Paid invoices by creation date','按创建日期统计已支付账单')} · {figures?.paid??'—'}</p>
    <p>{figures?.paid_usd??'—'} USD</p>
    {total?.currency==='USDT'&&<p>{total.value} USDT · {market['usdt.bep20']?.source}</p>}
   </DialogPopup></Dialog>
  </div>
 </>
}

function ProjectWalletSummary({owner,lang,projectID,open,market}:{market:RateMarket;owner:Owner;lang:Lang;projectID:string;open:()=>void}){
 const t=translate(lang);
 const [snapshot,store]=useState<{at:string;more:boolean;wallets:{project:string;network:string;amounts:Record<string,string>}[]}>();
 useEffect(()=>{
  const ctl=new AbortController();
  void owner.workspace('projects/'+projectID+'/balances',ctl.signal).then(value=>{
   const data=value as typeof snapshot;
   if(!ctl.signal.aborted&&data&&Array.isArray(data.wallets)&&data.wallets.every(w=>w.project===projectID)&&Number.isFinite(Date.parse(data.at)))store(data);
  }).catch(()=>{});
  return ()=>ctl.abort();
 },[owner,projectID]);
 const currency=displayCurrency();
 // Monetary items from different chains can only be valued with their own quote.
 // An incomplete read must never be presented as the entire wallet balance.
 let complete=!!snapshot?.wallets.length&&!snapshot.more,estimate=0n;
 const totals=new Map<string,bigint>();
 for(const wallet of snapshot?.wallets??[]){
  const rails=Object.entries(invoiceMethods).filter(([,label])=>label.split(' · ')[1].toLowerCase()===wallet.network);
  if(!rails.length)complete=false;
  for(const [method,label] of rails){
   const coin=label.split(' · ')[0].replace('GRAM','TON'),value=wallet.amounts?.[coin];
   if(typeof value!=='string'||!/^(0|[1-9]\d{0,42})(\.\d{1,18})?$/.test(value)){complete=false;continue}
   const exact=BigInt(convertRate('1',value,18)!.replace('.',''));
   if(!exact)continue;
   totals.set(coin,(totals.get(coin)??0n)+exact);
   const key=currency==='USDT'||currency==='USD'?method:method+'/'+currency;
   const quoted=convertRate(freshMarket(market[key])?.rate,value,18,true);
   const shown=currency==='USDT'?coin==='USDT'?value:quoted&&convertRate(freshMarket(market['usdt.bep20'])?.rate,quoted,18):quoted;
   if(!shown){complete=false;continue}
   estimate+=currency==='USDT'&&coin==='USDT'?exact:BigInt(shown.replace('.',''));
  }
 }
 const values=Array.from(totals,([coin,total])=>{
  const s=total.toString().padStart(19,'0');
  return [coin,(s.slice(0,-18)+'.'+s.slice(-18)).replace(/0+$/,'').replace(/\.$/,'')];
 });
 const cents=(estimate+5n*10n**15n)/10n**16n;
 const summary='≈ '+String(cents/100n)+'.'+String(cents%100n).padStart(2,'0')+' '+currency;
 const missing=t('Нет данных','No data','暂无数据');
 return <Card className="owner-wallets" data-wallets="project">
  <div className="owner-wallet-heading"><h2>{t('Балансы кошельков','Wallet balances','钱包余额')}</h2>
   <Button size="sm" variant="ghost" data-project-tool="wallets" data-open-wallets onClick={open}>{t('Все балансы','All balances','全部余额')}<ArrowRight size={14}/></Button>
  </div>
  <div className="owner-wallet-total"><strong>{complete?summary:values.length?t('По активам','By asset','按币种'):missing}</strong>
   <span>{snapshot&&formatStamp(snapshot.at,lang)}</span></div>
  {values.length?<div className="owner-wallet-list">{values.slice(0,4).map(([coin,amount],i)=>
   <button type="button" key={i} data-wallet-coin={coin} onClick={open}>
    <span className="owner-token"><CoinImage coin={coin}/>{walletAssetLabel(coin)}</span><strong>{amount}</strong>
   </button>)}</div>:!complete&&<span className="owner-muted">{missing}</span>}
 </Card>
}
