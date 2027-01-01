import {useEffect,useMemo,useState} from 'react';
import {ArrowLeft,ChevronLeft,ChevronRight} from 'lucide-react';
import type {OriginalCurrencyOrder,OriginalCurrencyPage} from './owner-cookie/original-currency-history.ts';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import {translate} from './project-config';
import {Box} from './operator-read-box';
import {Button} from './registry/ui/button';
import {formatStamp,ownerZone} from './owner-time';
import {labels} from './i18n';
import {CoinImage,DeliveryState,Status,VerifiedOrderLink,decimalText,watchOrderUpdates} from './orders-screen';
import {Card} from './registry/ui/card';
import './checkout-report-trend.css';

export const originalOrdersTitle=(lang:Lang)=>translate(lang)('Счета в исходной валюте','Orders in original currency','原币订单');
type Lease=NonNullable<ReturnType<Owner['originalCurrencyOrdersLease']>>;
type Result=({page:OriginalCurrencyPage}|{detail:OriginalCurrencyOrder})&{lease:Lease;cursor:string|undefined;trade:string|undefined};
export function OriginalCurrencyOrders({owner,projectID,lang,back,fromProject=false,initialTrade}:{
 owner:Owner;projectID:string;lang:Lang;back:()=>void;fromProject?:boolean;initialTrade?:string;
}){
 const t=translate(lang);
 const [trail,setTrail]=useState<(string|undefined)[]>([undefined]);
 const [trade,setTrade]=useState<string|undefined>(initialTrade),[attempt,setAttempt]=useState(0);
 const [result,setResult]=useState<Result>(),[error,setError]=useState(false);
 const cursor=trail.at(-1);
 useEffect(()=>{
  const request=new AbortController(),{signal}=request,lease=owner.originalCurrencyOrdersLease(projectID,fromProject);
  setResult(undefined);setError(false);
  const fail=()=>{if(!signal.aborted)setError(true)};
  if(lease)void (trade?lease.detail(trade,signal).then(detail=>({detail})):lease.page(cursor,signal).then(page=>({page}))).then(value=>{
   if(!signal.aborted&&lease.current())setResult({...value,lease,cursor,trade});
  },fail);
  else fail();
  return ()=>request.abort();
 },[owner,projectID,cursor,trade,attempt,fromProject]);
 const data=result?.cursor===cursor&&result?.trade===trade&&result?.lease.current()?result:undefined;
 const page=data&&'page' in data?data.page:undefined;
 const detail=data&&'detail' in data?data.detail:undefined;
 const access=useMemo(()=>detail&&data?.lease.checkoutForDetail(detail),[data,detail]);
 useEffect(()=>{
  if(owner.guest||!detail||!data)return;
  return watchOrderUpdates(detail,async signal=>{
   if(!data.lease.current())return;
   const next=await data.lease.detail(detail.tradeID,signal);
   if(signal.aborted||!data.lease.current()||JSON.stringify(next)===JSON.stringify(detail))return;
   setResult(prior=>prior===data?{...data,detail:next}:prior);
  });
 },[owner,detail,data]);
 const pay={waiting:t('Ожидает оплаты','Awaiting payment','待付款'),paid:t('Оплачен','Paid','已付款'),
  expired:t('Истёк','Expired','已过期'),cancelled:t('Отменён','Cancelled','已取消')};
 const goBack=trade&&!initialTrade?()=>setTrade(undefined):back;
 const backLabel=initialTrade?t('К обзору','Back to overview','返回概览'):!trade&&fromProject?t('Назад к SDK','Back to SDK','返回 SDK'):t('Назад к заказам','Back to orders','返回订单');
 useEffect(()=>{
  if(!trade)return;
  const escape=(event:KeyboardEvent)=>{
   if(event.key==='Escape'&&!event.defaultPrevented&&!document.querySelector('[role=dialog]'))goBack();
  };
  window.addEventListener('keydown',escape);
  return()=>window.removeEventListener('keydown',escape);
 },[trade,goBack]);
 useEffect(()=>{
  if(!detail)return;
  document.getElementById('order-detail-title')?.focus({preventScroll:true});
  document.getElementById('main-content')?.scrollTo(0,0);window.scrollTo(0,0);
 },[detail?.tradeID]);
 const snapshot=owner.getSnapshot();
 const project=snapshot.kind==='authenticated'&&snapshot.directory.kind==='ready'?
  snapshot.directory.items.find(item=>item.id===projectID)?.name:undefined;
 if(detail){
  return <section className="order-detail-page order-detail-order" data-original-detail data-long-amount={detail.payable.length>12||undefined} aria-labelledby="order-detail-title">
   <div className="order-detail-order-back"><Button variant="ghost" size="sm" onClick={goBack}><ArrowLeft size={16}/>{backLabel}</Button></div>
   <header className="order-detail-order-heading"><div>
    <div className="order-detail-project-name">{project}</div>
    <h1 id="order-detail-title" tabIndex={-1}>{labels[lang].order} <span>{detail.tradeID}</span></h1>
   </div></header>
   <div className="order-detail-detail-grid invoice-summary-detail-grid">
    <Card className="invoice-summary-summary invoice-summary-amount-card" data-order-detail-ui-hero data-invoice-summary-amount>
     <div className="owner-order-head"><div className="invoice-summary-summary-label">{labels[lang].amount}</div></div>
     <div className="invoice-summary-amount-body"><div className="invoice-summary-money">
      <CoinImage coin="USDT"/><strong>{decimalText(detail.payable)}</strong><span>USDT</span>
     </div><Status status={detail.payment} lang={lang}/></div>
    </Card>
    <Card className="invoice-summary-summary invoice-summary-context-card" data-invoice-summary-context>
     <div className="invoice-summary-context-fact invoice-summary-network"><span className="invoice-summary-summary-label">{labels[lang].network}</span>
      <div className="invoice-summary-context-value"><CoinImage coin="BNB"/><div className="invoice-summary-network-name"><strong>BNB Smart Chain</strong><span>BEP-20</span></div></div>
     </div>
     <div className="invoice-summary-context-fact invoice-summary-invoice"><span className="invoice-summary-summary-label">{t('Счёт магазина','Store invoice','商户账单')}</span>
      <div className="invoice-summary-context-value"><strong><bdi>{detail.money} <span>{detail.fiat}</span></bdi></strong></div>
     </div>
    </Card>
    <Card className="order-detail-card order-detail-info" data-order-info>
     <header className="order-detail-card-heading"><h2>{t('Детали заказа','Order details','订单详情')}</h2><span className="order-detail-zone">{ownerZone()}</span></header>
     <dl className="order-detail-fact-list">
      <div><dt>{t('Номер заказа','Order ID','订单编号')}</dt><dd><code data-huetix-id>{detail.tradeID}</code></dd></div>
      <div><dt>{t('Номер магазина','Merchant reference','商户编号')}</dt><dd><code data-store-id><bdi>{detail.externalID}</bdi></code></dd></div>
      <div><dt>{t('Создан','Created','创建时间')}</dt><dd><time dateTime={detail.createdAt}>{formatStamp(detail.createdAt,lang)}</time></dd></div>
      <div><dt>{t('Срок оплаты','Payment deadline','付款截止时间')}</dt><dd><time dateTime={detail.expiresAt}>{formatStamp(detail.expiresAt,lang)}</time></dd></div>
     </dl>
     {access&&<VerifiedOrderLink access={access} lang={lang} trade={detail.tradeID} receipt={detail.payment==='paid'} retryable/>}
    </Card>
    <Card className="order-detail-card">
     <header className="order-detail-card-heading"><h2>{labels[lang].webhook}</h2></header>
     <div className="order-detail-delivery"><DeliveryState status={detail.delivery==='not_started'?'not-sent':detail.delivery} lang={lang}/></div>
    </Card>
   </div>
  </section>;
 }
 return <div className="op-work">
  <Button variant="ghost" size="sm" onClick={goBack}><ArrowLeft size={16}/>{backLabel}</Button>
  <Box title={originalOrdersTitle(lang)}>
   {project&&<div className="order-detail-project-name"><bdi>{project}</bdi></div>}
   {error?<div className="hx-trend-status" role="alert">
    <span>{t('История исходных валют недоступна для этого проекта или профиля установки.','Original-currency history is unavailable for this project or installation profile.','此项目或安装配置无法使用原币历史。')}</span>
    <Button variant="outline" size="sm" onClick={()=>setAttempt(n=>n+1)}>{t('Повторить','Retry','重试')}</Button>
   </div>:!data?<p role="status">{t('Загрузка…','Loading…','正在加载…')}</p>:null}
   {page&&<>
    {page.rows.length?<ul className="hx-original-orders">
     {page.rows.map(row=><li key={row.tradeID}><button type="button" onClick={()=>{if(data?.lease.current())setTrade(row.tradeID)}}>
      <span><strong>{row.externalID}</strong><small>{row.tradeID}</small></span>
      <span><strong><bdi>{row.money} {row.fiat}</bdi></strong><small>{pay[row.payment]}</small></span>
     </button></li>)}
    </ul>:<p role="status">{t('Счетов в исходной валюте нет.','There are no original-currency orders.','没有原币订单。')}</p>}
    <div className="op-actions"><Button variant="outline" size="sm" disabled={trail.length===1} onClick={()=>setTrail(values=>values.slice(0,-1))}><ChevronLeft size={14}/>{t('Назад','Previous','上一页')}</Button>
     <Button variant="outline" size="sm" disabled={!page.next} onClick={()=>setTrail(values=>[...values,page.next!])}>{t('Далее','Next','下一页')}<ChevronRight size={14}/></Button></div>
   </>}
  </Box>
 </div>;
}
