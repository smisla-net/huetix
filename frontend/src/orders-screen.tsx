import {OrderQr} from './order-qr';
import {UnselectedLinks} from './unselected-links';
import {guestOrder} from './demo-catalog';
import {pendingObservation} from './order-facts';
import {useCallback,useEffect,useLayoutEffect,useMemo,useRef,useState,type KeyboardEvent,type MouseEvent} from 'react';
import {translate} from './project-config';
import {Input} from './registry/ui/input';
import {Select,SelectTrigger,SelectValue,SelectPopup,SelectItem} from './registry/ui/select';
import {FinancialDays,shiftReportDay,type DayRange} from './financial-days';
import type {RateMarket} from './rate-rule-model';
import {orderIndexEstimate,twoPlaces,type EstimateRow,type OrderIndexEstimate} from './order-index-estimate';
import {ArrowUp,ArrowDown,MessagesSquare,ListFilter,Plus,Search,ArrowLeft,ArrowRight,Check,CheckCheck,ChevronLeft,ChevronRight,Clock3,SlidersHorizontal,TriangleAlert,X,CheckCircle2,CircleHelp,Send,Copy,ExternalLink,Pin} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Badge} from './registry/ui/badge';
import {Card} from './registry/ui/card';
import {Sheet,SheetTrigger,SheetPopup,SheetTitle,SheetDescription} from './registry/ui/sheet';
import {Table,TableHeader,TableBody,TableHead,TableRow,TableCell} from './registry/ui/table';
import {labels,type Lang} from './i18n';
import {DataStateScreen} from './data-state-screen';
import {ProjectPicker,ProjectField,pickerLabels} from './project-picker';
import {Dialog,DialogPopup,DialogTitle} from './registry/ui/dialog';
import {OperationsPicker} from './operations-shared';
import {CopyValue as CopyDestination} from './copy-value';
import {OrderAdminEditor,PaymentInspection} from './order-inspection';
import {ordinaryOwnerPage,projectHomeHash,copyCurrentCheckoutHref,withCurrentCheckoutHref,type OrderLinkAccess,type Owner,type OwnerSessionView} from './owner';
import type {OwnerProject} from './owner-cookie/transport.ts';
import type {OrderHistoryRow,OrderHistoryPage,OrderDetail} from './gateway/orders.ts';
import {compactLabels} from './compact-i18n';
import {CompactHelp} from './compact-help';
import {OrderInboxSearch} from './project-inbox';
import {OrderSupportEmpty} from './order-support-empty';
import {OrderTelegramDelivery} from './telegram-delivery';
import {PaidBSCReference} from './paid-bsc-reference';
import {contractLabels} from './contract-i18n';
import {orderLabels} from './orders-i18n';
import {adminLabels} from './order-admin-i18n';
import {ownerZone,formatDay,formatTime,formatStamp as timestampText} from './owner-time';
import coinIcons from './coin-icons';
import {OriginalCurrencyOrders,originalOrdersTitle} from './original-currency-orders';
import {orderReviewHash} from './owner';
import {ChatBadge,ChatTicket,InvoiceDay,useOrderFacts,OrderPaymentFacts,OrderTimeline} from './order-facts';
import {OrderValuation} from './order-valuation';

const webhookHelp:Record<Lang,string[]>={
 "ru":["Подтверждённый вебхук означает, что магазин подтвердил получение уведомления об оплате. Это не подтверждение зачисления на баланс покупателя в магазине.","Выданные счета и события сохраняют исходные URL, версию и подпись. Новая настройка не меняет историю."],
 "en":["A confirmed webhook means the store acknowledged receiving the payment notification. It does not confirm credit to the buyer’s store balance.","Issued invoices and events retain their original URL, version and signature. New settings do not change history."],
 "zh-Hans":["Webhook 已确认表示商店确认收到付款通知，并不表示买家在商店的余额已入账。","已发行账单和事件保留原 URL、版本及签名，新设置不改变历史。"],
};

export function decimalText(value: number|string): string {
  const [whole,fraction] = String(value).split('.');
  return whole.replace(/\B(?=(\d{3})+(?!\d))/g,'\u2009') + (fraction===undefined?'':'.'+fraction);
}
export function networkShort(network:string):string {
  if(network==='bsc'||network==='BNB Smart Chain · BEP-20'||network==='BNB Smart Chain') return 'BSC';
  if(network==='ton'||network==='TON') return 'TON';
  if(network==='ethereum'||network==='Ethereum') return 'ETH';
  if(network==='tron'||network==='TRON') return 'TRON';
  if(network==='btc'||network==='Bitcoin')return 'BTC';
  if(network==='ltc'||network==='Litecoin')return 'LTC';
  return network;
}
type Delivery=Exclude<OrderHistoryRow['delivery'],'not_started'>|'not-sent'|'unknown';
export function DeliveryState({status,lang}:{status:Delivery;lang:Lang}){const t=compactLabels[lang],Icon=status==='acknowledged'?CheckCircle2:status==='pending'||status==='retry'||status==='stopped'?TriangleAlert:status==='unknown'?CircleHelp:status==='unavailable'?TriangleAlert:Send;return <span data-delivery-state={status} className={'payment-status '+(status==='acknowledged'?'payment-green':['pending','retry','stopped','unavailable'].includes(status)?'payment-amber':'payment-neutral')}><Icon size={14}/><span>{({acknowledged:t.ack,pending:t.pending,retry:t.retry,stopped:t.stopped,unavailable:t.unavailable,unknown:t.unknown,'not-sent':t.notSent})[status]}</span></span>}

// Projected only after the stock decoder admits the complete response. PriceUSD
// is the ordinary history's saved USD field; no offline quote or estimate.
// original-currency-orders is a distinct collection, not inferred from this one.
export function orderRail(row:OrderHistoryRow){
 const guest=guestOrder(row);
 if(guest){const [network,coin]=rails[guest.method];return {network,coin}}
 if(row.tron)return {network:'tron',coin:row.tron.method==='tron.trx'?'TRX':'USDT'};
 if(row.ethereum)return {network:'ethereum',coin:row.ethereum.method==='ethereum.eth'?'ETH':row.ethereum.method==='usdc.erc20'?'USDC':'USDT'};
 if(row.ton)return {network:'ton',coin:row.ton.method==='ton.gram'?'GRAM':'USDT'};
 if(row.bitcoin)return {network:'btc',coin:'BTC'};
 if(row.litecoin)return {network:'ltc',coin:'LTC'};
 return {network:'bsc',coin:row.bnb?'BNB':row.usdc?'USDC':'USDT'};
}
function display(row:OrderHistoryRow){
 return {...orderRail(row), id:row.tradeID,external:row.externalOrderID,project:row.projectID,
   status:row.payment,createdAt:row.createdAt,payAmount:row.amount,money:row.money,
   delivery:row.delivery==='not_started'?'not-sent' as const:row.delivery,
   hook:row.delivery==='acknowledged'?'confirmed':row.delivery==='not_started'?'not_sent':'unconfirmed'};
}
type OrderRecord=ReturnType<typeof display>;
export function CoinImage({coin}:{coin:string}) {return <img className="order-coin" src={coinIcons[coin==='GRAM'?'TON':coin]} width="20" height="20" alt=""/>;}
function Amount({order,icon=true,showNetwork=false}:{order:OrderRecord;icon?:boolean;showNetwork?:boolean}) {return <span className="order-amount" data-precise={order.payAmount.length>12||undefined}>{icon&&<CoinImage coin={order.coin}/>}<span className="index-quantity">{decimalText(order.payAmount)}</span><span className="index-denomination"><small>{order.coin}</small>{showNetwork&&networkShort(order.network)!==order.coin&&<> <span className="order-network-short">{networkShort(order.network)}</span></>}</span></span>;}
function paymentText(status:string,lang:Lang) {const t=labels[lang],o=orderLabels[lang];return status==='manual_paid'?adminLabels[lang].manual:status==='confirming'?adminLabels[lang].confirming:status==='unknown'?adminLabels[lang].unknown:status==='paid'?t.paid:status==='waiting'?t.pending:status==='expired'?o.expired:status==='cancelled'?o.cancelled:adminLabels[lang].unknown;}
function hookText(status:string,lang:Lang) {const t=labels[lang];return status==='private'?translate(lang)('Нет данных','No data','暂无数据'):status==='disabled'?translate(lang)('Отключён','Disabled','已禁用'):status==='confirmed'?t.confirmed:status==='unconfirmed'?t.unconfirmed:orderLabels[lang].not_sent;}
export function Status({status,lang}:{status:string;lang:Lang}) {const Icon=status==='paid'?Check:status==='cancelled'?X:Clock3;return <Badge data-payment-state={status} className={status==='manual_paid'?'manual-paid-badge':''} variant={status==='paid'?'success':status==='manual_paid'?'warning':status==='confirming'?'info':status==='waiting'?'warning':'secondary'}><Icon/>{paymentText(status,lang)}</Badge>;}
function WebhookStatus({status,lang}:{status:string;lang:Lang}) {return <span className={'order-hook '+(status==='unconfirmed'?'text-warning-foreground':status==='confirmed'?'text-success-foreground':'text-muted-foreground')}>{status==='confirmed'?<CheckCheck/>:status==='unconfirmed'?<TriangleAlert/>:null}<span>{hookText(status,lang)}</span></span>;}

const paymentLinkLabels={
 ru:{paymentLink:'Ссылка на оплату',linkUnavailable:'Ссылка недоступна',receipt:'Квитанция',openReceipt:'Открыть квитанцию',receiptUnavailable:'Квитанция недоступна',copy:'Копировать',copied:'Скопировано',copyFailed:'Не удалось скопировать',open:'Открыть'},
 en:{paymentLink:'Payment link',linkUnavailable:'Link unavailable',receipt:'Receipt',openReceipt:'Open receipt',receiptUnavailable:'Receipt unavailable',copy:'Copy',copied:'Copied',copyFailed:'Could not copy',open:'Open'},
 'zh-Hans':{paymentLink:'付款链接',linkUnavailable:'链接不可用',receipt:'收据',openReceipt:'打开收据',receiptUnavailable:'收据不可用',copy:'复制',copied:'已复制',copyFailed:'无法复制',open:'打开'}
} as const;
function blankCheckoutTab(tab:Window){
 try{return !tab.closed&&tab.location.href==='about:blank'&&tab.opener===null}
 catch{return false}
}
function closeBlankCheckoutTab(tab:Window){if(blankCheckoutTab(tab))tab.close()}
function OrderPaymentLink({owner,item,lang,refreshDetail}:{owner:Owner;item:OrderDetail;lang:Lang;refreshDetail:()=>void}){
 const receipt=item.payment==='paid',access=useMemo(()=>owner.checkoutForDetail(item),[owner,item]);
 // A failed BNB snapshot requires another read of the saved order.
 return <VerifiedOrderLink access={access} receipt={receipt} lang={lang} trade={item.tradeID}
  retryable={receipt||item.payment==='waiting'&&!!item.checkoutURL} renew={item.bnb&&!receipt?refreshDetail:undefined}/>;
}
export function VerifiedOrderLink({access,receipt,lang,trade,retryable,renew}:{
 access?:OrderLinkAccess;receipt:boolean;lang:Lang;trade:string;retryable:boolean;renew?:()=>void;
}){
 const o=paymentLinkLabels[lang];
 const [resolved,setResolved]=useState<NonNullable<typeof access>|null>();
 const [attempt,retry]=useState(0);
 const [copyResult,setCopyResult]=useState<{access:NonNullable<typeof access>;text:string}>();
 const feedback=copyResult?.access===access?copyResult?.text??'':'';
 const mount=useRef<AbortController|null>(null), opening=useRef<Window|null>(null);
 useLayoutEffect(()=>{
  setResolved(undefined);
  setCopyResult(undefined);
  if(!access)return;
  const turn=new AbortController();mount.current=turn;
  const close=()=>{
   if(mount.current!==turn)return;
   mount.current=null;turn.abort();
   const tab=opening.current;opening.current=null;
   if(tab)closeBlankCheckoutTab(tab);
  };
  access.watchDeadline(turn.signal,()=>{
   close();setResolved(undefined);setCopyResult(undefined);
  });
  const finish=(href?:string)=>{
   if(mount.current===turn&&!turn.signal.aborted&&access.current())setResolved(href?access:null);
  };
  void access.read(turn.signal).then(finish,()=>finish());
  return close;
 },[access,attempt]);
 const ready=access&&resolved===access&&access.current();
 const canRetry=resolved===null&&access?.current()&&retryable;
 function open(e:MouseEvent<HTMLAnchorElement>|KeyboardEvent<HTMLAnchorElement>){
  e.preventDefault();
  const turn=mount.current;
  if(!ready||!access||!turn||turn.signal.aborted||!access.current()||opening.current)return;
  // Reserve only an inert tab while the direct user gesture is active. Never
  // put a checkout destination in the anchor or that tab before revalidation.
  const tab=window.open('about:blank','_blank');
  if(!tab)return;
  try{tab.opener=null;if(!blankCheckoutTab(tab)){tab.close();return}}
  catch{tab.close();return}
  opening.current=tab;
  const selected=()=>mount.current===turn&&opening.current===tab;
  void withCurrentCheckoutHref(access,turn.signal,selected,href=>{
   if(!blankCheckoutTab(tab))return;
   const a=tab.document.createElement('a');
   a.href=href;a.target='_self';a.rel='noopener noreferrer';a.referrerPolicy='no-referrer';
   tab.document.body.append(a);a.click();a.remove();
   opening.current=null;
  }).then(ok=>{
   if(!ok&&selected()&&!turn.signal.aborted&&access.current())setResolved(null);
  }).catch(()=>{
   if(selected()&&!turn.signal.aborted&&access.current())setResolved(null);
  }).finally(()=>{
   if(opening.current===tab){opening.current=null;closeBlankCheckoutTab(tab)}
  });
 }
 async function copy(e:MouseEvent<HTMLButtonElement>){
  const turn=mount.current;
  if(receipt||!e.isTrusted||!ready||!access||!turn||turn.signal.aborted)return;
  const selected=()=>mount.current===turn;
  try{
   const clipboard=navigator.clipboard;
   if(!clipboard||typeof clipboard.writeText!=='function'&&
      (typeof ClipboardItem!=='function'||typeof clipboard.write!=='function')){
    setCopyResult({access,text:o.copyFailed});
    return;
   }
   const ok=await copyCurrentCheckoutHref(access,turn.signal,selected,clipboard,
    typeof ClipboardItem==='function'?ClipboardItem:undefined);
   if(!selected()||turn.signal.aborted||!access.current())return;
   if(ok)setCopyResult({access,text:o.copied});
   else{setResolved(null);setCopyResult(undefined)}
  }catch{
   if(selected()&&!turn.signal.aborted&&access.current())setCopyResult({access,text:o.copyFailed});
  }
 }
 return <div className="order-detail-link-row" data-payment-link={!receipt||undefined} data-receipt-link={receipt||undefined}>
  <span>{receipt?o.receipt:o.paymentLink}</span>
  <div className="order-detail-link-actions">{ready&&<a role="link" tabIndex={0} className="cursor-pointer"
   data-payment-url={!receipt||undefined} data-open-payment={!receipt||undefined} data-open-receipt={receipt||undefined}
   onClick={open} onAuxClick={e=>{if(e.button===1)open(e)}} onKeyDown={e=>{if(e.key==='Enter'&&!e.repeat)open(e)}}>
   {receipt?o.openReceipt:o.open}<ExternalLink size={13}/></a>}
   {access&&resolved!==null&&<OrderQr key={receipt?'receipt':'payment'} lang={lang} access={access} receipt={receipt} trade={trade} ready={!!ready} renew={renew}/>}
   {ready?<>{!receipt&&<Button variant="ghost" size="icon-sm" data-copy-payment aria-label={o.copy+': '+o.paymentLink} title={o.copy} onClick={copy}>
    {feedback===o.copied?<Check/>:<Copy/>}</Button>}</>:canRetry?
   <Button type="button" size="sm" variant="outline" data-retry-checkout onClick={renew??(()=>retry(value=>value+1))}>
    {translate(lang)('Проверить снова','Check again','重新检查')}
   </Button>:<strong>{receipt?o.receiptUnavailable:o.linkUnavailable}</strong>}</div>
  <span className="order-detail-link-feedback" aria-live="polite">{feedback}</span>
 </div>;
}
type OrderDirectory=Extract<Extract<OwnerSessionView,{kind:'authenticated'}>['directory'],{kind:'ready'}>;
type OrderReturnPosition={directory:OrderDirectory;trade:string;top:number;trigger:HTMLElement};
function orderDirectory(owner:Owner):OrderDirectory|undefined{
 const view=owner.getSnapshot();
 return view.kind==='authenticated'&&view.directory.kind==='ready'?view.directory:undefined;
}
export function selectOrderProject(owner:Owner,session:OwnerSessionView,id:string){
 if(!ordinaryOwnerPage()||owner.getSnapshot()!==session||session.kind!=='authenticated'||
    session.directory.kind!=='ready'||!session.directory.items.some(p=>p.id===id&&p.state==='active'))return false;
 if(session.directory.selected!==id)owner.selectProject(id);
 const next=orderDirectory(owner);
 return next?.selected===id&&next.items.some(p=>p.id===id&&p.state==='active');
}
function orderViewportFrame(run:()=>void){
 const frame=window.requestAnimationFrame(run);
 return ()=>window.cancelAnimationFrame(frame);
}
function canReturnFromOrderOnEscape(event:globalThis.KeyboardEvent){
 if(event.key!=='Escape'||event.defaultPrevented||event.repeat||event.isComposing)return false;
 const field='[role=dialog],[role=alertdialog],[role=menu],[role=listbox],[role=combobox],[role=textbox],input,textarea,select,[contenteditable]:not([contenteditable=false])';
 const target=event.target as Element|null;
 const focused=target?.ownerDocument?.activeElement;
 return !target?.closest?.(field)&&!focused?.closest(field);
}
function restoreOrderViewport(owner:Owner,position:OrderReturnPosition,list:HTMLElement,heading:HTMLElement|null){
 if(orderDirectory(owner)!==position.directory)return;
 const original=position.trigger;
 const sameTrigger=list.contains(original)&&original.getClientRects().length;
 const target=sameTrigger?original:Array.from(list.querySelectorAll<HTMLElement>('[data-order-id]')).find(el=>el.dataset.orderId===position.trade&&el.getClientRects().length);
 // A fresh list render replaces elements. Keep the stored scroll if the
 // restored trigger is on the same responsive surface as its predecessor.
 const sameSurface=!!sameTrigger||!!target&&target.matches('.compact-order-row')===original.matches('.compact-order-row');
 window.scrollTo({top:position.top,behavior:'auto'});
 if(target)target.focus({preventScroll:sameSurface});
 else heading?.focus({preventScroll:true});
}

function OrderDetails({owner,item,projectID,tradeID,projectNameText,lang,onBack,refreshDetail,sourceTitle}:{
 owner:Owner;item:OrderDetail;projectID:string;tradeID:string;projectNameText:string;lang:Lang;onBack:()=>void;refreshDetail:()=>void;sourceTitle?:string;
}){
 const t=labels[lang],o=orderLabels[lang],v=compactLabels[lang],backLabel=sourceTitle??o.back;
 const headingRef=useRef<HTMLHeadingElement>(null);
 useLayoutEffect(()=>{
  const directory=orderDirectory(owner);
  if(!directory||directory.selected!==item.projectID)return;
  return orderViewportFrame(()=>{
   if(orderDirectory(owner)!==directory)return;
   window.scrollTo({top:0,behavior:'auto'});
   headingRef.current?.focus({preventScroll:true});
  });
 },[owner,item.projectID,item.tradeID]);
 const order={...display(item),expiresAt:item.expiresAt};
 const {facts,read}=useOrderFacts(owner,item);
 const [retryTime,setRetryTime]=useState<{detail:OrderDetail;at:string}>();
 useEffect(()=>{
  if(item.payment!=='paid'||item.delivery!=='retry')return;
  const turn=new AbortController();
  void owner.webhookRetryForDetail(item,turn.signal).then(at=>{
   if(at&&!turn.signal.aborted)setRetryTime({detail:item,at});
  });
  return ()=>turn.abort();
 },[owner,item]);
 const retryAt=retryTime?.detail===item?retryTime.at:undefined;
 const missingTerms=!facts&&item.externalOrderID.startsWith('paylink2:');
 const [chat,showChat]=useState(false);
 const tr=translate(lang);
 const paidBSC=owner.paidBSCReferenceForDetail(projectID,tradeID,item);
 const networkName=({bsc:'BNB Smart Chain',ethereum:'Ethereum',ton:'TON',tron:'TRON',btc:'Bitcoin',ltc:'Litecoin'} as Record<string,string>)[order.network];
 const standard=['USDT','USDC'].includes(order.coin)&&order.network!=='ton'?({bsc:'BEP-20',ethereum:'ERC-20',tron:'TRC-20'} as Record<string,string>)[order.network]:undefined;
  return <section className="order-detail-page order-detail-order" data-long-amount={decimalText(order.payAmount).length > 12 || undefined} aria-labelledby="order-detail-title">
 <div className="order-detail-order-back"><Button variant="ghost" size="sm" onClick={onBack}><ArrowLeft size={16}/>{backLabel}</Button></div>
 <header className="order-detail-order-heading"><div><div className="order-detail-project-name" title={projectNameText}>{projectNameText}</div><h1 id="order-detail-title" ref={headingRef} tabIndex={-1}>{t.order} <span>{order.id}</span></h1></div>
 <div className="owner-order-actions">
 {facts?.threads.some(t=>t.unread)&&<ChatBadge lang={lang} open={()=>showChat(true)}/>}
 <Button variant="outline" size="sm" className="order-detail-review-action" data-open-payment-review onClick={()=>{if(ordinaryOwnerPage())location.hash=orderReviewHash}}><Search size={16}/>{tr('Проверить перевод','Check a transfer','核查转账')}</Button></div></header>
 <div className="order-detail-detail-grid invoice-summary-detail-grid">
 <Card className="invoice-summary-summary invoice-summary-amount-card" data-order-detail-ui-hero data-invoice-summary-amount>
  <OrderValuation historical={facts?.historical_market} paymentAt={facts?.valuation_at} owner={owner} item={item} coin={order.coin} lang={lang}/>
  </Card>
 <Card className="invoice-summary-summary invoice-summary-context-card" data-invoice-summary-context>
 <div className="invoice-summary-context-fact invoice-summary-network"><span className="invoice-summary-summary-label">{t.network}</span><div className="invoice-summary-context-value"><CoinImage coin={order.network==='bsc'?'BNB':order.network==='tron'?'TRX':order.network==='ethereum'?'ETH':order.network.toUpperCase()}/><div className="invoice-summary-network-name"><strong>{networkName}</strong>{standard&&<span>{standard}</span>}</div></div></div>
 <div className="invoice-summary-context-fact invoice-summary-invoice"><span className="invoice-summary-summary-label">{o.storeInvoice}</span><div className="invoice-summary-context-value"><strong>{missingTerms?'—':<>{facts?.original??order.money} <span>{facts?.currency??"USD"}</span></>}</strong></div></div>
 </Card>
 {paidBSC?<PaidBSCReference adjustment={facts?.adjustment} checked={facts?.checked} key={projectID+'/'+tradeID} reference={paidBSC} lang={lang}/>:
  (owner.guest||item.payment!=='paid'||order.network!=='bsc'||!!item.usdc||!!item.bnb)&&<OrderPaymentFacts adjustment={facts?.adjustment} item={item} network={order.network} coin={order.coin} lang={lang} checked={facts?.checked}/>}
 <Card className="order-detail-card order-detail-info" data-order-detail-card="info" data-order-info>
 <header className="order-detail-card-heading"><h2>{v.details}</h2><div className="hx-order-extra"><span className="order-detail-zone">{ownerZone()}</span>{facts&&<InvoiceDay lang={lang} item={item} facts={facts}/>}
 <PaymentInspection privateWebhook={!!guestOrder(item)?.invoice} observed={!!pendingObservation(item)} key={'inspection/'+projectID+'/'+tradeID} lang={lang} facts={facts} method={order.coin+' · '+order.network.toUpperCase()} refresh={refreshDetail}/>
 {facts&&<OrderAdminEditor key={projectID+'/'+tradeID} owner={owner} item={item} lang={lang} facts={facts} refresh={read}/>}</div></header>
  <dl className="order-detail-fact-list"><div><dt>{o.internalNumber}</dt><dd><code data-huetix-id>{order.id}</code></dd></div><div><dt>{o.merchantNumber}</dt><dd><code data-store-id>{order.external||'—'}</code></dd></div><div><dt>{t.created}</dt><dd><time dateTime={order.createdAt}>{timestampText(order.createdAt,lang)}</time></dd></div><div><dt>{item.bitcoin||item.litecoin||guestOrder(item)?.invoice?.last_eligible_height?tr('Срок счёта · оценка','Estimated expiry','预计到期时间'):o.expires}</dt><dd><time data-invoice-deadline dateTime={order.expiresAt}>{timestampText(order.expiresAt,lang)}</time></dd></div></dl>
  <OrderPaymentLink key={item.tradeID} owner={owner} item={item} lang={lang} refreshDetail={refreshDetail}/>
 </Card>
 <OrderTimeline item={item} lang={lang} facts={facts}/>
 <Card className="order-detail-card order-detail-webhook" data-order-detail-card="webhook">
 <header className="order-detail-card-heading"><h2>{t.webhook}</h2><CompactHelp lang={lang} title={t.webhook} body={webhookHelp[lang]}/></header>
 {missingTerms||guestOrder(item)?.invoice?<div className="order-detail-delivery" data-order-detail-delivery>{tr('Нет данных','No data','暂无数据')}</div>:facts&&!facts.merchant_hook?<div className="order-detail-delivery" data-order-detail-delivery>{tr('Вебхук отключён','Webhook disabled','回调已禁用')}</div>:<>
 <div className="order-detail-delivery" data-order-detail-delivery><DeliveryState status={order.delivery} lang={lang}/>{facts&&item.payment==='paid'&&<span>{tr('Попыток','Attempts','尝试次数')}: <b>{facts.attempts}</b></span>}</div>
 {retryAt&&<dl className="order-detail-fact-list"><div><dt>{tr('Запланированный повтор','Scheduled retry','计划重试')}</dt><dd><time data-retry-time dateTime={retryAt} title={retryAt}>{timestampText(retryAt,lang)}</time></dd></div></dl>}
 {facts?.acknowledged&&<dl className="order-detail-fact-list"><div><dt>{tr('Время подтверждения','Confirmed at','确认时间')}</dt><dd><time data-ack-time dateTime={facts.acknowledged} title={facts.acknowledged}>{timestampText(facts.acknowledged,lang)}</time></dd></div></dl>}
 {facts?.historical_destination&&<div className="order-detail-historical" data-historical-callback>
  <div className="detail-code-field order-detail-ref-field">
   <div className="detail-code-label"><span>{tr('Адрес при создании счёта','URL when invoiced','开单时的地址')}</span></div>
   <div className="order-detail-ref-control"><div className="detail-code"><span>{facts.historical_destination}</span></div>
    <CopyDestination lang={lang} label={tr('Скопировать адрес','Copy URL','复制地址')} value={facts.historical_destination}/></div>
  </div>
 </div>}
 </>}
 </Card>
 </div>
 <div className="order-detail-detail-grid order-detail-order-notices">
   <OrderTelegramDelivery key={item.projectID+'/'+item.tradeID} owner={owner} detail={item} lang={lang}/>
   {facts?.threads.length?<ChatTicket item={item} lang={lang} facts={facts} owner={owner} name={projectNameText} open={chat} show={showChat} refresh={read}/>:
    facts?<OrderInboxSearch key={item.projectID+'/'+item.tradeID} owner={owner} projectID={item.projectID} trade={item.tradeID} lang={lang}/>:
    <OrderSupportEmpty key={'support/'+item.projectID+'/'+item.tradeID} owner={owner} item={item} lang={lang}/>}
 </div>
 </section>;
}

function LegacyFilterFields({lang,projects,value,select}:{lang:Lang;projects:readonly OwnerProject[];value:string;select:(id:string)=>void}){
 const o=orderLabels[lang],t=labels[lang];
 const [filterOpen,setFilterOpen]=useState(false),[draft,setDraft]=useState(value);
 const field=(id:string,change:(id:string)=>void)=><div className="order-filter-field field-project"><span className="filter-label">{t.project}</span><ProjectPicker projects={projects} value={id} lang={lang} onChange={change}/></div>;
 return <>
 <div className="order-toolbar">
  <Sheet open={filterOpen} onOpenChange={next=>{setFilterOpen(next);if(next)setDraft(value)}}><SheetTrigger render={<Button variant="outline" className="mobile-filter-button"/>}><SlidersHorizontal/>{o.filters}</SheetTrigger><SheetPopup side="bottom" className="order-filter-sheet" closeProps={{'aria-label':t.close}}><div className="sheet-head"><SheetTitle>{o.filters}</SheetTitle><SheetDescription className="sr-only">{t.project}</SheetDescription></div><div className="sheet-scroll filter-sheet-fields">{field(draft,setDraft)}</div><div className="filter-sheet-actions"><Button variant="outline" onClick={()=>setFilterOpen(false)}>{t.cancel}</Button><Button disabled={!draft} onClick={()=>{if(draft)select(draft);setFilterOpen(false);}}>{t.apply}</Button></div></SheetPopup></Sheet>
 </div>
 <div className="desktop-filter-fields">{field(value,select)}</div>
 </>;
}

type Scope={owner:Owner;session:Extract<OwnerSessionView,{kind:'authenticated'}>;lang:Lang};
type CatalogRoute={initialOrder?:{projectID:string;tradeID:string};onOpen:(order:{projectID:string;tradeID:string})=>void;onReturnToSource?:()=>void;sourceTitle?:string};
export function OrdersScreen({owner,session,lang,onOpen,onCreate,onReview,initialFilter,initialOrder,onReturnToSource,sourceTitle}:Scope&CatalogRoute&{
 onCreate?:()=>void; onReview?:()=>void; initialFilter?:OrderScope; initialOrder?:{projectID:string;tradeID:string}; onReturnToSource?:()=>void; sourceTitle?:string;
}){
 const [fallback,setFallback]=useState(false);
 const fail=useCallback(()=>setFallback(true),[]);
 const directory=session.directory;
 if(directory.kind!=='ready')return <DataStateScreen screen="projects" state={directory.kind==='loading'?'loading':'error'} lang={lang} onReady={owner.retryProjects}/>;
 const projects=directory.items.filter(item=>item.state==='active');
 const project=projects.find(item=>item.id===directory.selected);
 const initialTrade=initialOrder?.projectID===project?.id?initialOrder?.tradeID:undefined;
 if(!initialOrder&&initialFilter?.originalTrade){
  if(!project||initialFilter.project!==project.id)return <DataStateScreen screen="orders"
   state={projects.some(p=>p.id===initialFilter.project)?'loading':'error'} lang={lang} onReady={()=>history.back()}/>;
  return <OriginalCurrencyOrders key={project.id+initialFilter.originalTrade} owner={owner} projectID={project.id} lang={lang}
   initialTrade={initialFilter.originalTrade} back={()=>history.back()}/>;
 }
 if(fallback&&!projects.length)return <DataStateScreen screen="orders" state="error" lang={lang} onReady={()=>setFallback(false)}/>;
 if(initialOrder&&!initialTrade)return <DataStateScreen screen="orders" state={projects.some(p=>p.id===initialOrder.projectID)?'loading':'error'} lang={lang} onReady={()=>onReturnToSource?.()}/>;
 if(!fallback||initialOrder)return <Catalog {...{initialOrder,onOpen,onReturnToSource,sourceTitle}} initialFilter={initialFilter} owner={owner} session={session} lang={lang} onCreate={session.canCreatePayment?onCreate:undefined} onReview={onReview} fallback={fail}/>;
 return <History session={session} key={(project?.id??'')+'/'+(initialTrade??'')} owner={owner} lang={lang} project={project} projects={projects}
  initialTrade={initialTrade} onReturnToSource={onReturnToSource} sourceTitle={sourceTitle}
  onReview={onReview} onCreate={session.canCreatePayment?onCreate:undefined}/>;
}

// The inclusion window is fixed, but finality may arrive after expiry.
// Only the server can turn a closed invoice into a receipt.
export function watchOrderUpdates(detail:{payment:string;delivery:string},read:(signal:AbortSignal)=>Promise<void>){
  const waiting=detail.payment==='waiting';
  const delivering=detail.payment==='paid'&&(detail.delivery==='pending'||detail.delivery==='retry');
  if(!waiting&&detail.payment!=='expired'&&!delivering)return;
  const ctl=new AbortController(),{signal}=ctl;
  let reading=false;
  const refresh=async()=>{
   if(reading||document.hidden||signal.aborted)return;
   reading=true;
   try{await read(signal)}
   catch{/* A failed refresh is not a payment transition. */}
   finally{reading=false}
  };
  const timer=setInterval(refresh,waiting?12_000:45_000);
  document.addEventListener('visibilitychange',refresh,{signal});
  window.addEventListener('focus',refresh,{signal});
  return ()=>{ctl.abort();clearInterval(timer)};
}
function useLiveOrder(owner:Owner,session:OwnerSessionView,detail:OrderDetail|null|undefined,attempt:number,
 publish:(previous:OrderDetail,next:OrderDetail)=>void){
 useEffect(()=>{
  if(owner.guest||!detail||session.kind!=='authenticated'||session.directory.kind!=='ready'||
     session.directory.selected!==detail.projectID)return;
  return watchOrderUpdates(detail,async signal=>{
   if(session!==owner.getSnapshot())return;
   const next=await owner.detail(detail.projectID,detail.tradeID,signal);
   if(!signal.aborted&&session===owner.getSnapshot()&&next.projectID===detail.projectID&&
      next.tradeID===detail.tradeID&&JSON.stringify(next)!==JSON.stringify(detail))publish(detail,next);
  });
 },[owner,session,detail,attempt,publish]);
}

type Result={state:'loading'|'error'}|{state:'ready';history:OrderHistoryPage}|{state:'detail';detail:OrderDetail};
function History({owner,session,lang,project,projects,onCreate,onReview,initialTrade,onReturnToSource,sourceTitle}:{
 session:Scope['session'];
 owner:Owner;lang:Lang;project:OwnerProject|undefined;projects:readonly OwnerProject[];
 onCreate?:()=>void;onReview?:()=>void;initialTrade?:string;onReturnToSource?:()=>void;sourceTitle?:string;
}){
 const listHeadingRef=useRef<HTMLHeadingElement>(null),listRef=useRef<HTMLElement>(null);
 const source=useRef<OrderReturnPosition|null>(null),returnPosition=useRef<OrderReturnPosition|null>(null);
 const t=labels[lang],o=orderLabels[lang],id=project?.id;
 const [trail,setTrail]=useState<(string|undefined)[]>([undefined]),page=trail.length-1;
 const [original,setOriginal]=useState(false);
 const [trade,setTrade]=useState(initialTrade),[attempt,setAttempt]=useState(0);
 const [result,setResult]=useState<Result>({state:'loading'});
 const publish=useCallback((previous:OrderDetail,next:OrderDetail)=>{
  setResult(current=>current.state==='detail'&&current.detail===previous?{state:'detail',detail:next}:current);
 },[]);
 useLiveOrder(owner,session,result.state==='detail'&&trade===result.detail.tradeID?result.detail:null,attempt,publish);
 useEffect(()=>{
   if(!id||original)return;
   const ctl=new AbortController();
   const load=async():Promise<Result>=>trade?
     {state:'detail',detail:await owner.detail(id,trade,ctl.signal)}:
     {state:'ready',history:await owner.list(id,trail.at(-1),ctl.signal)};
   load().then(value=>{if(!ctl.signal.aborted)setResult(value)},()=>{if(!ctl.signal.aborted)setResult({state:'error'})});
   return ()=>ctl.abort();
 },[owner,id,trade,trail,attempt,original]);
 useLayoutEffect(()=>{
  const requested=returnPosition.current;
  if(result.state!=='ready'||trade||!id||!requested)return;
  return orderViewportFrame(()=>{
   const list=listRef.current;
   if(!list||returnPosition.current!==requested)return;
   returnPosition.current=null;
   if(requested.directory.selected!==id)return;
   restoreOrderViewport(owner,requested,list,listHeadingRef.current);
  });
 },[id,owner,result,trade]);
 const loading=()=>setResult({state:'loading'});
 const retry=()=>{loading();setAttempt(x=>x+1)};
 const back=useCallback(()=>{
  if(trade&&trade===initialTrade&&onReturnToSource){onReturnToSource();return}
  const opened=source.current;source.current=null;
  returnPosition.current=opened&&opened.trade===trade&&opened.directory.selected===id&&orderDirectory(owner)===opened.directory?opened:null;
  setResult({state:'loading'});setTrade(undefined);
 },[id,owner,trade,initialTrade,onReturnToSource]);
 useLayoutEffect(()=>{
  if(result.state!=='detail'||!trade)return;
  const directory=orderDirectory(owner);
  if(!directory||directory.selected!==id||result.detail.projectID!==id)return;
  const escape=(event:globalThis.KeyboardEvent)=>{
   if(orderDirectory(owner)!==directory||!canReturnFromOrderOnEscape(event))return;
   event.preventDefault();back();
  };
  window.addEventListener('keydown',escape);
  return()=>window.removeEventListener('keydown',escape);
 },[back,id,owner,result,trade]);
 const heading=<div className="page-heading orders-heading"><div className="heading-with-count"><h1 id="orders-page-title" ref={listHeadingRef} tabIndex={-1}>{t.orders}</h1></div>
  <div className="hx-order-actions">{projects.length>0&&onReview&&<Button variant="outline" data-order-review onClick={onReview}><Search size={16}/>{lang==='ru'?'Проверить перевод':lang==='en'?'Check a transfer':'核查转账'}</Button>}
   {onCreate&&<Button onClick={onCreate}>{lang==='ru'?'Создать счёт':lang==='en'?'Create invoice':'创建账单'}</Button>}</div></div>;
 if(id&&original)return <OriginalCurrencyOrders key={id} owner={owner} projectID={id} lang={lang} back={()=>setOriginal(false)}/>;
 if(id&&trade&&result.state==='detail'&&project)return <OrderDetails owner={owner} item={result.detail} projectID={id} tradeID={trade} projectNameText={project.name} lang={lang} refreshDetail={()=>setAttempt(v=>v+1)} onBack={back}
  sourceTitle={trade===initialTrade?sourceTitle:undefined}/>;
 if(id&&(result.state==='loading'||result.state==='error'))return <DataStateScreen screen="orders" state={result.state} lang={lang} onReady={retry}
  headingAction={trade?<Button variant="outline" onClick={back}><ArrowLeft size={16}/>{trade===initialTrade&&sourceTitle?sourceTitle:o.back}</Button>:
   onReview&&<Button variant="outline" data-order-review onClick={onReview}><Search size={16}/>{lang==='ru'?'Проверить перевод':lang==='en'?'Check a transfer':'核查转账'}</Button>}/>;
 const history=result.state==='ready'?result.history:null,rows=history?.orders.map(display)??[];
 const openOrder=(order:OrderRecord,el:HTMLElement)=>{
  const directory=orderDirectory(owner);
  if(!id||directory?.selected!==id||order.project!==id)return;
  returnPosition.current=null;
  source.current={directory,trade:order.id,top:window.scrollY,trigger:el};
  loading();setTrade(order.id);
 };
 const move=(dir:-1|1)=>{
   if(!history||dir===1&&!history.nextCursor||dir===-1&&!page)return;
   loading();setTrail(dir===1?[...trail,history.nextCursor!]:trail.slice(0,-1));
 };
 return <section ref={listRef} className="orders-screen">
 {heading}
 <Card className="order-index-card">
 <LegacyFilterFields lang={lang} projects={projects} value={id??''} select={owner.selectProject}/>
 {id&&<Button variant="ghost" size="sm" onClick={()=>setOriginal(true)}>{originalOrdersTitle(lang)}</Button>}
 {!projects.length?<div className="order-empty"><h2>{pickerLabels[lang].noProjects}</h2><Button size="lg" onClick={()=>{if(ordinaryOwnerPage())location.hash=projectHomeHash;}}>{labels[lang].projects}</Button></div>:project&&history?<>
 {rows.length?<>
  <div className="full-orders-table"><Table aria-label={t.orders}><colgroup><col className="col-order"/><col className="col-project"/><col className="col-amount"/><col className="col-invoice"/><col className="col-payment"/><col className="col-webhook"/><col className="col-created"/></colgroup><TableHeader><TableRow><TableHead>{t.order}</TableHead><TableHead>{t.project}</TableHead><TableHead>{t.amount}</TableHead><TableHead>{o.storeInvoice}</TableHead><TableHead>{t.payment}</TableHead><TableHead>{t.webhook}</TableHead><TableHead>{t.created}</TableHead></TableRow></TableHeader><TableBody>{rows.map(order=><TableRow key={order.id} className="order-index-row" onClick={e=>openOrder(order,e.currentTarget.querySelector('button')!)}><TableCell><button type="button" className="order-id-button" onClick={e=>{e.stopPropagation();openOrder(order,e.currentTarget)}} data-order-id={order.id} aria-label={o.openOrder+' '+order.id+', '+project.name+', '+order.payAmount+' '+order.coin+' '+networkShort(order.network)}><span>{order.id}</span></button></TableCell><TableCell><span className="order-project-name" title={project.name}>{project.name}</span></TableCell><TableCell><Amount order={order} icon={false} showNetwork/></TableCell><TableCell><span className="order-invoice">{order.money} <small>USD</small></span></TableCell><TableCell><Status status={order.status} lang={lang}/></TableCell><TableCell>{order.delivery==='unavailable'?<DeliveryState status={order.delivery} lang={lang}/>:<WebhookStatus status={order.hook} lang={lang}/>}</TableCell><TableCell><time dateTime={order.createdAt}>{formatDay(order.createdAt,lang)} <span>{formatTime(order.createdAt,lang)}</span></time></TableCell></TableRow>)}</TableBody></Table></div>
 <div className="compact-orders-list">{rows.map(order=><button key={order.id} className="compact-order-row" data-order-id={order.id} onClick={e=>openOrder(order,e.currentTarget)} aria-label={o.openOrder+' '+order.id+', '+project.name+', '+order.payAmount+' '+order.coin+' '+networkShort(order.network)+', '+paymentText(order.status,lang)+', '+timestampText(order.createdAt,lang)}><span className="compact-order-top"><span className="compact-project-name">{project.name}</span><Amount order={order} icon={false} showNetwork/></span><span className="owner-mobile-info"><span className="hx-compact-order-id">{order.id}{order.external&&' · '+order.external}</span></span><span className="compact-order-bottom"><Status status={order.status} lang={lang}/><time dateTime={order.createdAt}>{formatDay(order.createdAt,lang)} · {formatTime(order.createdAt,lang)}</time></span><span className="contract-order-delivery"><span>{contractLabels[lang].webhook}</span><DeliveryState status={order.delivery} lang={lang}/></span></button>)}</div>
 </>:<div className="order-empty"><span><Search size={24}/></span><h2>{lang==='ru'?'Заказов пока нет':lang==='en'?'No orders yet':'暂无订单'}</h2></div>}
  {(page>0||history.nextCursor)&&<footer className="orders-pagination"><div><Button variant="outline" size="icon-sm" disabled={page===0} aria-label={o.previous} onClick={()=>move(-1)}><ChevronLeft/></Button><Button variant="outline" size="icon-sm" disabled={!history.nextCursor} aria-label={o.next} onClick={()=>move(1)}><ChevronRight/></Button></div></footer>}
 </>:null}
 </Card>
 </section>;
}

type FilterKey='project'|'network'|'coin'|'payment'|'hook';
export type OrderFilters=Record<FilterKey,string>&{range:DayRange|null;oldestFirst:boolean;query:string};
export const rails:Record<string,[string,string]>={
 'usdt.bep20':['bsc','USDT'],'usdc.bep20':['bsc','USDC'],'bsc.bnb':['bsc','BNB'],
 'usdt.ton':['ton','USDT'],'ton.gram':['ton','GRAM'],'usdt.trc20':['tron','USDT'],'tron.trx':['tron','TRX'],
 'usdt.erc20':['ethereum','USDT'],'usdc.erc20':['ethereum','USDC'],'ethereum.eth':['ethereum','ETH'],
 'bitcoin.btc':['btc','BTC'],'litecoin.ltc':['ltc','LTC']
};
const paymentNetworks=Object.entries({bsc:'BNB Smart Chain',ton:'TON',tron:'TRON',ethereum:'Ethereum',btc:'Bitcoin',ltc:'Litecoin'})
 .map(([id,name])=>({id,name,short:networkShort(id),methods:Object.values(rails).filter(([n])=>n===id).map(([,coin])=>({coin}))}));
export const initialFilters=(today:string)=>({project:'all',network:'all',coin:'all',payment:'all',hook:'all',oldestFirst:false,query:'',range:{from:shiftReportDay(today,-6),to:today}});
type IndexEntry={original:string;currency:string;merchant_hook:boolean;project:string;trade:string;external:string;method:string;amount:string;money:string;state:OrderRecord['status'];at:string;delivery:OrderHistoryRow['delivery'];unread:number;pinned?:boolean;estimate?:string;acknowledged?:string;attempts:number};
type OrderIndexListItem=OrderRecord & {unit:string;unread:number;name:string;pinned?:boolean};
type OrderIndexRow=OrderIndexListItem & {valuation:EstimateRow;liveGuestProject:boolean};
export type IndexOrder=OrderIndexListItem & {estimate:OrderIndexEstimate};
interface IndexPage<Row=IndexOrder>{orders:Row[];total:number}
type OrderTarget=Pick<OrderRecord,'id'|'project'>;
function queryFor(filters:OrderFilters,page:number,pageSize=6){
 const methods=Object.keys(rails).filter(key=>(filters.network==='all'||rails[key][0]===filters.network)&&(filters.coin==='all'||rails[key][1]===filters.coin));
 return {...filters.range,query:filters.query.trim(),project:filters.project==='all'?'':filters.project,
  state:filters.payment==='all'?'':filters.payment,methods,offset:page*pageSize,oldest:filters.oldestFirst,
  delivery:filters.hook==='confirmed'?'acknowledged':filters.hook==='not_sent'?'not_started':filters.hook==='all'?'':filters.hook};
}
function readIndex(data:unknown,projects:readonly OwnerProject[],liveGuestProjects?:ReadonlySet<string>,pageSize=6):IndexPage<OrderIndexRow>{
 const result=data as {orders:IndexEntry[];total:number};
 if(!Array.isArray(result?.orders)||result.orders.length>pageSize||!Number.isSafeInteger(result.total)||result.total<result.orders.length)throw Error('invalid order index');
 return {total:result.total,orders:result.orders.map(row=>{
  const p=projects.find(item=>item.id===row.project);
  if(!p||!Object.hasOwn(rails,row.method)||!(/^[A-Za-z0-9]{18}$/).test(row.trade)||typeof row.external!=='string'||
    typeof row.merchant_hook!=='boolean'||!(/^[A-Z]{3}$/).test(row.currency)||![row.amount,row.money,row.original].every(x=>typeof x==='string'&&x.length<=96&&/^\d+(?:\.\d+)?$/.test(x))||
    !['waiting','expired','cancelled','paid'].includes(row.state)||!Number.isFinite(Date.parse(row.at))||
    !['not_started','pending','acknowledged','retry','unavailable'].includes(row.delivery)||
    (row.state==='paid')===(row.delivery==='not_started')||!Number.isSafeInteger(row.unread)||row.unread<0)throw Error('invalid order');
  const [network,coin]=rails[row.method];
  const liveGuestProject=liveGuestProjects?.has(p.id)??false;
  return {project:p.id, name:p.name, external:row.external,id:row.trade,network,coin, status:row.state,createdAt:row.at,unread:row.unread,
    payAmount:twoPlaces(row.amount),unit:row.currency,money:row.currency==='USD'?twoPlaces(row.original):row.original,
    valuation:{amount:row.amount,method:row.method,money:row.money,estimate:row.estimate,pinned:row.pinned},liveGuestProject,
    pinned:!!liveGuestProjects&&row.pinned===true,
    delivery:row.delivery==='not_started'?'not-sent' as const:row.delivery,
    hook:liveGuestProject&&!row.pinned?'private':!row.merchant_hook?'disabled':row.delivery==='acknowledged'?'confirmed':row.delivery==='not_started'?'not_sent':'unconfirmed'};
 })};
}
function PinBadge({label}:{label:string}){
 return <span className="guest-order-pin" title={label} aria-hidden="true"><Pin size={13}/></span>;
}
function InboxBadge({count,lang}:{count:number;lang:Lang}){
 const title=translate(lang)('Непрочитанные обращения','Unread tickets','未读工单')+' · '+count;
 return count?<Badge size="sm" className="inbox-unread-count" title={title} aria-label={title} data-unread-count={count}><MessagesSquare size={12} aria-hidden="true"/>{count>99?'99+':count}</Badge>:null;
}
function FilterFields({value,onChange,lang,projects}:{value:OrderFilters;onChange:(next:OrderFilters)=>void;lang:Lang;projects:OwnerProject[]}) {
  const t=labels[lang],o=orderLabels[lang];
  const definitions:{key:FilterKey;label:string;items:{value:string;label:string}[]}[]=[
    {key:'project',label:t.project,items:[]},
    {key:'network',label:t.network,items:[{value:'all',label:o.allNetworks},...paymentNetworks.map(n=>({value:n.id,label:n.name+(n.name===n.short?'':' ('+n.short+')')}))]},
    {key:'coin',label:o.coin,items:[{value:'all',label:o.allCoins},...Array.from(new Set(paymentNetworks.flatMap(n=>n.methods.map(m=>m.coin)))).map(coin=>({value:coin,label:coin}))]},
    {key:'payment',label:t.payment,items:[{value:'all',label:o.allStatuses},...['paid','waiting','expired','cancelled'].map(status=>({value:status,label:paymentText(status,lang)}))]},
    {key:'hook',label:t.webhook,items:[{value:'all',label:o.anyWebhook},...['unconfirmed','confirmed','not_sent'].map(status=>({value:status,label:hookText(status,lang)}))]},
  ];
  return <>{definitions.map(field=><div className={'order-filter-field field-'+field.key} key={field.key}><span className="filter-label">{field.label}</span>{field.key==='project'?<ProjectPicker allowAll projects={projects} value={value.project} lang={lang} onChange={id=>onChange({...value,project:id,range:value.range})}/>:<Select items={field.items} value={value[field.key]} onValueChange={next=>{if(next!==null)onChange({...value,[field.key]:next});}}><SelectTrigger aria-label={field.label} className={value[field.key]!=='all'?'filter-active':''}><SelectValue/></SelectTrigger><SelectPopup className="order-filter-popup">{field.items.map(item=><SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}</SelectPopup></Select>}</div>)}</>;
}
const emptyOrderMarket:RateMarket={};
const orderRatesInterval=60_000;

function useOrderIndexMarket(owner:Owner,session:OwnerSessionView,enabled:boolean){
 const [snapshot,save]=useState<{owner:Owner;session:OwnerSessionView;market:RateMarket}>();
 const cadence=useRef<{owner:Owner;session:OwnerSessionView;nextAt:number}|null>(null);
 useEffect(()=>{
  if(!enabled)return;
  const previous=cadence.current;
  const clock=previous?.owner===owner&&previous.session===session?previous:{owner,session,nextAt:0};
  cadence.current=clock;
  const lifetime=new AbortController();
  let pending:AbortController|undefined,timer:number|undefined;
  const current=()=>!lifetime.signal.aborted&&owner.getSnapshot()===session;
  function schedule(){
   window.clearTimeout(timer);
   if(current()&&!document.hidden&&!pending)timer=window.setTimeout(refresh,Math.max(0,clock.nextAt-Date.now()));
  }
  async function refresh(){
   if(!current()||document.hidden||pending)return;
   if(Date.now()<clock.nextAt){schedule();return}
   const request=new AbortController();
   const signal=AbortSignal.any([request.signal,AbortSignal.timeout(20_000)]);
   pending=request;
   clock.nextAt=Date.now()+orderRatesInterval;
   try{
    const response=await owner.workspace('rates',signal) as {market?:RateMarket}|undefined;
    if(current()&&!signal.aborted&&!document.hidden)save({owner,session,market:response?.market??emptyOrderMarket});
   }catch{/* Cached observations have their own expiry even when a refresh fails. */}
   finally{pending=undefined;schedule()}
  }
  function visibility(){
   if(document.hidden)pending?.abort();
   schedule();
  }
  document.addEventListener('visibilitychange',visibility,{signal:lifetime.signal});
  schedule();
  return ()=>{
   lifetime.abort();
   pending?.abort();
   window.clearTimeout(timer);
  };
 },[owner,session,enabled]);
 return snapshot?.owner===owner&&snapshot.session===session?snapshot.market:emptyOrderMarket;
}

function useOrderIndexExpiry(expiresAt:number|undefined){
 const [,repaint]=useState(0);
 useEffect(()=>{
  if(expiresAt===undefined)return;
  const deadline=expiresAt;
  let timer:number|undefined;
  function schedule(){
   window.clearTimeout(timer);
   if(document.hidden)return;
   const remaining=deadline-Date.now();
   if(remaining<=0)repaint(version=>version+1);
   else timer=window.setTimeout(schedule,remaining);
  }
  document.addEventListener('visibilitychange',schedule);
  schedule();
  return ()=>{window.clearTimeout(timer);document.removeEventListener('visibilitychange',schedule)};
 },[expiresAt]);
}

export type OrderScope={project?:string;originalTrade?:string;waiting?:boolean;allTime?:boolean};
function Catalog({owner,session,lang,onCreate,onReview,fallback,initialFilter,initialOrder,onOpen,onReturnToSource,sourceTitle}:Scope&CatalogRoute&{initialFilter?:OrderScope;onCreate?:()=>void;onReview?:()=>void;fallback:()=>void}){
 const directory=session.directory;
 const projects=useMemo(()=>directory.kind==='ready'?directory.items.filter(p=>p.state==='active'):[],[directory]);
 const today=new Date().toISOString().slice(0,10);
 const [filters,setFilters]=useState<OrderFilters>(()=>({...initialFilters(today),
  range:initialFilter?.allTime||(initialFilter?.project&&!initialFilter.waiting)?null:initialFilters(today).range,
  payment:initialFilter?.waiting?'waiting':'all',project:projects.find(p=>p.id===initialFilter?.project)?.id??'all'})),[page,setPage]=useState(0);
 const [result,setResult]=useState<IndexPage<OrderIndexRow>&{guestMarket?:RateMarket}>(),[typedProject,setTypedProject]=useState<string>();
 const selected=useMemo(()=>initialOrder?{id:initialOrder.tradeID,project:initialOrder.projectID,
  name:projects.find(p=>p.id===initialOrder.projectID)?.name??''}:undefined,[initialOrder,projects]);
 const [attempt,retry]=useState(0);
 const [detail,setDetail]=useState<OrderDetail|null>();
 const listHeadingRef=useRef<HTMLHeadingElement>(null),listRef=useRef<HTMLElement>(null);
 const position=useRef<OrderReturnPosition|null>(null);
 const o=orderLabels[lang];
 const guestPageSize=owner.guest?(filters.project==='all'?10:6):undefined;
 const pageSize=guestPageSize??6;
 const change=(v:OrderFilters)=>{setResult(undefined);setFilters(v);setPage(0)};
 const id=directory.kind==='ready'?directory.selected:undefined;
 const historyID=filters.project==='all'?id:filters.project;
 const originalProject=projects.find(p=>p.id===historyID);
 const typed=!!typedProject&&typedProject===id&&typedProject===originalProject?.id;
 const registryOpen=!selected&&!typed;
 const usesMarket=registryOpen&&!owner.guest&&!!result?.orders.some(order=>order.coin!=='USDT');
 const privateMarket=useOrderIndexMarket(owner,session,usesMarket);
 const market=owner.guest?result?.guestMarket??emptyOrderMarket:privateMarket;
 const now=Date.now();
 let expiresAt:number|undefined;
 const viewResult=registryOpen&&result?{total:result.total,orders:result.orders.map(({valuation,liveGuestProject,...order})=>{
  const estimate=orderIndexEstimate(valuation,market,liveGuestProject,now);
  if(usesMarket&&estimate.source==='market')expiresAt=Math.min(expiresAt??Infinity,estimate.expiresAt);
  return {...order,estimate};
 })}:undefined;
 useOrderIndexExpiry(expiresAt);
 useEffect(()=>{if(typedProject&&!typed)setTypedProject(undefined)},[typedProject,typed]);
 useEffect(()=>{
  if(selected||typed)return;
  const ctl=new AbortController(),{signal}=ctl;
  const timer=setTimeout(async()=>{
   try{
    const [data,showcase]=await Promise.all([
     owner.workspace('order-index',signal,{...queryFor(filters,page,pageSize),...(guestPageSize?{registry_limit:guestPageSize}:{})}),
     owner.guest?owner.workspace('rates',signal).catch(()=>undefined):undefined,
    ]);
    const orders=readIndex(data,projects,owner.guest?.liveProjects,pageSize);
    if(signal.aborted||session!==owner.getSnapshot())return;
    if(page&&page*pageSize>=orders.total){setPage(Math.max(0,Math.ceil(orders.total/pageSize)-1));return}
    setResult({...orders,guestMarket:(showcase as {market?:RateMarket}|undefined)?.market});
   }catch{if(!signal.aborted&&session===owner.getSnapshot())fallback()}
  },filters.query?200:0);
  return ()=>{clearTimeout(timer);ctl.abort()};
 },[owner,session,selected,typed,filters,page,pageSize,guestPageSize,projects,fallback]);
 useEffect(()=>{
  if(!selected||selected.project!==id)return;
  const ctl=new AbortController();
  owner.detail(selected.project,selected.id,ctl.signal).then(item=>{if(!ctl.signal.aborted)setDetail(item)},()=>{if(!ctl.signal.aborted)setDetail(null)});
  return ()=>ctl.abort();
 },[owner,session,selected,id,attempt]);
 const publish=useCallback((previous:OrderDetail,next:OrderDetail)=>{
  setDetail(current=>current===previous?next:current);
 },[]);
 useLiveOrder(owner,session,selected?.project===id&&detail?.tradeID===selected?.id?detail:null,attempt,publish);
 const back=useCallback(()=>{setDetail(undefined);onReturnToSource?.()},[onReturnToSource]);
 useLayoutEffect(()=>{
  if(selected){
    const escape=(e:globalThis.KeyboardEvent)=>{if(canReturnFromOrderOnEscape(e)){e.preventDefault();back()}};
    window.addEventListener('keydown',escape);return ()=>window.removeEventListener('keydown',escape);
  }
  const saved=position.current;
  if(!result||!saved)return;
  return orderViewportFrame(()=>{if(position.current===saved&&listRef.current){position.current=null;restoreOrderViewport(owner,saved,listRef.current,listHeadingRef.current)}});
 },[selected,owner,back,result]);
 function openOrder(order:OrderTarget,el:HTMLElement){
  if(!ordinaryOwnerPage()||session!==owner.getSnapshot())return;
  const top=window.scrollY;
  onOpen({projectID:order.project,tradeID:order.id});
  const active=orderDirectory(owner);
  if(active?.selected!==order.project)return;
  position.current={directory:active,trade:order.id,top,trigger:el};
 }
 if(typed&&id&&!selected)return <OriginalCurrencyOrders key={id} owner={owner} projectID={id} lang={lang} back={()=>setTypedProject(undefined)}/>;
 if(selected&&selected.project===id){
  if(detail&&detail.projectID===id&&detail.tradeID===selected.id)return <OrderDetails owner={owner} item={detail} projectID={id} tradeID={selected.id} projectNameText={selected.name} sourceTitle={sourceTitle} lang={lang} refreshDetail={()=>retry(v=>v+1)} onBack={back}/>;
  return <DataStateScreen screen="orders" state={detail===null?'error':'loading'} lang={lang} onReady={()=>{setDetail(undefined);retry(v=>v+1)}} headingAction={<Button onClick={back} variant="outline"><ArrowLeft/>{o.back}</Button>}/>;
 }
 return <OrderRegistry result={viewResult} {...{lang,projects,today,filters,change,page,pageSize,setPage,openOrder,listRef,listHeadingRef,onReview,onCreate}}
  selectProject={id=>{if(id!=='all')owner.selectProject(id)}}
  links={!owner.guest&&<UnselectedLinks owner={owner} session={session} lang={lang} filters={filters}/>}
  tools={<DeliveryAudit lang={lang} owner={owner} session={session} projects={projects} project={filters.project} onOpen={openOrder}/>}
  footer={originalProject&&<Button className="mt-3" size="sm" variant="ghost" onClick={()=>{
   if(selectOrderProject(owner,session,originalProject.id))setTypedProject(originalProject.id);
  }}>{originalOrdersTitle(lang)}</Button>}/>;
}

function IndexEstimate({value,lang,className,id}:{value:OrderIndexEstimate;lang:Lang;className?:string;id?:string}){
 const tr=translate(lang);
 const caption=value.source==='guest'?tr('По сумме счёта','Based on invoice amount','按账单金额'):tr('При выдаче','At issue','签发时');
 const explanation=value.source==='guest'?tr(
  'Оценка в USDT рассчитана по сумме счёта в USD.',
  'The USDT estimate is based on the invoice amount in USD.',
  'USDT 估算基于账单的美元金额。',
 ):tr(
  'Оценка в USDT недоступна. Показана сумма в USD, сохранённая при выдаче счёта.',
  'The USDT estimate is unavailable. The USD amount saved when the invoice was issued is shown.',
  '无法提供 USDT 估算，显示的是账单签发时保存的美元金额。',
 );
 return <span id={id} className={className} data-index-estimate={value.source}>
  {value.source==='market'||value.source==='guest'?'≈ ':''}{value.amount} {value.unit}
  {(value.source==='issue'||value.source==='guest')&&<span className="owner-estimate-source" title={explanation}>{caption}
   <span className="sr-only">{tr('. ','. ','。')}{explanation}</span>
  </span>}
 </span>;
}

// The guest renderer receives display rows and actions only. All owner
// capabilities, session handling and detail requests stay in Catalog.
export function OrderRegistry({lang,projects,today,earliest,result,filters,change,page,setPage,openOrder,listRef,listHeadingRef,onReview,onCreate,selectProject,tools,links,footer,base='USDT',pageSize=6}:{
 lang:Lang;projects:OwnerProject[];today:string;earliest?:string;result?:IndexPage;filters:OrderFilters;change:(filters:OrderFilters)=>void;
 page:number;pageSize?:number;setPage:(index:number)=>void;openOrder:(order:IndexOrder,trigger:HTMLElement)=>void;
 listRef?:React.Ref<HTMLElement>;listHeadingRef?:React.Ref<HTMLHeadingElement>;
 onReview?:()=>void;onCreate?:()=>void;selectProject?:(id:string)=>void;tools?:React.ReactNode;links?:React.ReactNode;footer?:React.ReactNode;base?:'USD'|'USDT'
}){
 const tr=translate(lang),t=labels[lang],o=orderLabels[lang];
 const [draft,setDraft]=useState(filters),[filterOpen,setFilterOpen]=useState(false);
 const count=[filters.coin,filters.network,filters.payment,filters.hook].filter(v=>v!=='all').length;
 const week=initialFilters(today).range;
 const hasChanges=count>0||!!filters.query||filters.oldestFirst||filters.range?.from!==week.from||filters.range?.to!==week.to;
 const activeLabels=(['network','coin','payment','hook'] as const).filter(key=>filters[key]!=='all').map(key=>({
  key,label:key==='payment'?paymentText(filters[key],lang):key==='hook'?hookText(filters[key],lang):key==='network'?networkShort(filters[key]):filters[key]
 }));
 const rows=result?.orders??[],found={length:result?.total??0};
 const pages=Math.ceil(found.length/pageSize),currentPage=page+1;
 const pinnedLabel=tr('Закреплённый пример','Pinned example','置顶示例');
 return <section ref={listRef} className="orders-screen">
 <div className="page-heading orders-heading"><div className="heading-with-count"><h1 id="orders-page-title" ref={listHeadingRef} tabIndex={-1}>{t.orders}</h1>{result&&<Badge variant="secondary" data-order-count>{found.length}</Badge>}</div>
 <div className="orders-heading-actions">{!!projects.length&&<>{tools}
 <Button size="sm" variant="outline" data-order-review data-open-payment-review disabled={!onReview} onClick={()=>{selectProject?.(filters.project);onReview?.()}}><Search size={14}/>{tr('Проверить перевод','Check a transfer','核查转账')}</Button>
 <FinancialDays lang={lang} earliest={earliest} compact includeToday today={today} value={filters.range??week} onChange={range=>change({...filters,range})}
  orders={{all:!filters.range,allLabel:o.allTime,onAll:()=>change({...filters,range:null})}}/></>}
 <Button size="sm" data-create-link disabled={!onCreate} onClick={()=>{selectProject?.(filters.project);onCreate?.()}}><Plus/>{tr('Создать ссылку','Create link','创建链接')}</Button>
 </div></div>
 {links}
 <Card className="order-index-card">
 {!projects.length?<div role="status" className="order-empty">{result?<><h2>{pickerLabels[lang].noProjects}</h2>
  <Button size="lg" onClick={()=>{if(ordinaryOwnerPage())location.hash=projectHomeHash;}}>{t.projects}</Button></>:'…'}</div>:<>
 <div className="order-toolbar"><div className="order-search"><Search size={16}/><Input type="search" placeholder={tr('Номер заказа или ID','Order number or ID','订单号或 ID')} aria-label={o.search} value={filters.query} onChange={e=>change({...filters,query:e.target.value})}/></div>

 <Sheet open={filterOpen} onOpenChange={next=>{setFilterOpen(next);if(next)setDraft({...filters});}}><SheetTrigger render={<Button variant="outline" className="mobile-filter-button"/>}><SlidersHorizontal/>{o.filters}{count>0&&<Badge variant="secondary">{count}</Badge>}</SheetTrigger><SheetPopup side="bottom" className="order-filter-sheet" closeProps={{'aria-label':t.close}}><div className="sheet-head"><SheetTitle>{o.filters}</SheetTitle><SheetDescription className="sr-only">{t.project+', '+t.network+', '+o.coin+', '+t.payment+', '+t.webhook}</SheetDescription></div><div className="sheet-scroll filter-sheet-fields"><FilterFields value={draft} onChange={setDraft} lang={lang} projects={projects}/></div><div className="filter-sheet-reset"><Button variant="ghost" size="sm" onClick={()=>setDraft({...draft,network:'all',coin:'all',payment:'all',hook:'all'})}>{o.reset}</Button></div><div className="filter-sheet-actions"><Button variant="outline" onClick={()=>setFilterOpen(false)}>{t.cancel}</Button><Button onClick={()=>{change(draft);setFilterOpen(false);}}>{t.apply}</Button></div></SheetPopup></Sheet>

 <Button className="order-sort" variant="ghost" size="sm" onClick={()=>change({...filters,oldestFirst:!filters.oldestFirst})}>{filters.oldestFirst?<ArrowUp/>:<ArrowDown/>}<span>{filters.oldestFirst?o.oldest:o.newest}</span></Button>

 </div>

 <div className="desktop-filter-fields"><FilterFields value={filters} onChange={change} lang={lang} projects={projects}/></div>

 <div className="order-selection-row"><span className="order-result-count" role="status" aria-live="polite">{o.found}: <strong>{result?found.length:'—'}</strong></span>{hasChanges&&<Button variant="ghost" size="sm" className="reset-filters" onClick={()=>change({...initialFilters(today),project:filters.project})}><X/>{o.reset}</Button>}<Button className="mobile-sort" variant="ghost" size="sm" onClick={()=>change({...filters,oldestFirst:!filters.oldestFirst})}>{filters.oldestFirst?<ArrowUp/>:<ArrowDown/>}{filters.oldestFirst?o.oldest:o.newest}</Button></div>

 {filters.project!=='all'&&projects.length>1&&<button type="button" className="hx-project-context" onClick={()=>{setDraft({...filters});setFilterOpen(true)}}>{t.project} · {projects.find(p=>p.id===filters.project)?.name}<ChevronRight size={15}/></button>}
 {activeLabels.length>0&&<div className="order-active-filters">{activeLabels.map(({key,label})=><Button key={key} variant="outline" size="sm"
  title={label} aria-label={o.reset+': '+label} onClick={()=>change({...filters,[key]:'all'})}><span>{label}</span><X/></Button>)}</div>}
 {result&&rows.length?<>
 <div className="full-orders-table"><Table aria-label={t.orders}><colgroup><col className="col-order"/><col className="col-project"/><col className="col-amount"/><col className="col-estimate"/><col className="col-invoice"/><col className="col-payment"/><col className="col-webhook"/><col className="col-created"/></colgroup><TableHeader><TableRow><TableHead>{t.order}</TableHead><TableHead>{t.project}</TableHead><TableHead>{t.amount}</TableHead><TableHead className="owner-estimate-col">{base==='USD'?'≈ USD':tr('Оценка','Estimate','估算')}</TableHead><TableHead>{o.storeInvoice}</TableHead><TableHead>{t.payment}</TableHead><TableHead>{t.webhook}</TableHead><TableHead>{t.created}</TableHead></TableRow></TableHeader><TableBody>{rows.map(order=><TableRow key={order.id} className="order-index-row" onClick={e=>openOrder(order,e.currentTarget.querySelector('button')!)}><TableCell><button type="button" className="order-id-button" onClick={e=>{e.stopPropagation();openOrder(order,e.currentTarget)}} data-order-id={order.id} data-pinned-example={order.pinned||undefined} aria-label={(order.pinned?pinnedLabel+' · ':'')+o.openOrder+' '+order.id+', '+order.name+', '+order.payAmount+' '+order.coin+' '+networkShort(order.network)}><span title={order.id}>{order.pinned?order.external||order.id:order.id}</span>{order.pinned&&<PinBadge label={pinnedLabel}/>}<InboxBadge count={order.unread} lang={lang}/></button></TableCell><TableCell><span className="order-project-name" title={order.name}>{order.name}</span></TableCell><TableCell><Amount order={order} icon={false} showNetwork/>{order.coin!==base&&<IndexEstimate value={order.estimate} lang={lang} className="owner-inline-estimate"/>}</TableCell><TableCell className="owner-estimate-col"><IndexEstimate value={order.estimate} lang={lang}/></TableCell><TableCell><span className="order-invoice">{order.money} <small>{order.unit}</small></span></TableCell><TableCell><Status status={order.status} lang={lang}/></TableCell><TableCell><WebhookStatus status={order.hook} lang={lang}/></TableCell><TableCell><time dateTime={order.createdAt}>{formatDay(order.createdAt,lang)} <span>{formatTime(order.createdAt,lang)}</span></time></TableCell></TableRow>)}</TableBody></Table></div>
 <div className="compact-orders-list">{rows.map(order=><button key={order.id} className="compact-order-row" data-order-id={order.id} data-pinned-example={order.pinned||undefined} onClick={e=>openOrder(order,e.currentTarget)} aria-label={(order.pinned?pinnedLabel+' · ':'')+o.openOrder+' '+order.id+', '+order.name+', '+order.payAmount+' '+order.coin+' '+networkShort(order.network)+', '+paymentText(order.status,lang)+', '+timestampText(order.createdAt,lang)} aria-describedby={order.coin!==base?'mobile-order-estimate-'+order.id:undefined}><span className="compact-order-top"><span className="compact-project-name">{order.name}</span><Amount order={order} icon={false} showNetwork/></span><span className="owner-mobile-info"><span className="hx-compact-order-id">{order.pinned&&<PinBadge label={pinnedLabel}/>}<InboxBadge count={order.unread} lang={lang}/>{order.pinned?order.external||order.id:order.id+(order.external?' · '+order.external:'')}</span>{order.coin!==base&&<IndexEstimate value={order.estimate} lang={lang} className="owner-mobile-estimate" id={'mobile-order-estimate-'+order.id}/>}</span><span className="compact-order-bottom"><Status status={order.status} lang={lang}/><time dateTime={order.createdAt}>{formatDay(order.createdAt,lang)} · {formatTime(order.createdAt,lang)}</time></span><span className="contract-order-delivery"><span>{contractLabels[lang].webhook}</span>{(order.hook==='disabled'||order.hook==='private')?<WebhookStatus status={order.hook} lang={lang}/>:<DeliveryState status={order.delivery} lang={lang}/>}</span></button>)}</div>
 </>:<div role="status" className="order-empty">{result?o.empty:"…"}</div>}
 {pages>1&&<footer className="orders-pagination"><span>{found.length?((currentPage-1)*pageSize+1)+'–'+Math.min(currentPage*pageSize,found.length):'0'} {o.of} {found.length}</span><div><Button variant="outline" size="icon-sm" disabled={currentPage===1} aria-label={o.previous} onClick={()=>setPage(page-1)}><ChevronLeft/></Button><span className="page-index" aria-label={o.page+' '+currentPage+' '+o.of+' '+pages}>{currentPage} / {pages}</span><Button variant="outline" size="icon-sm" disabled={currentPage===pages} aria-label={o.next} onClick={()=>setPage(page+1)}><ChevronRight/></Button></div></footer>}
 </>}
 </Card>
 {footer}
 </section>;
}


// The audit is scoped to one project across its whole history. The server
// filters before pagination and excludes links without a merchant webhook.
function DeliveryAudit({lang,owner,session,projects,project,onOpen}:Scope&{
 projects:OwnerProject[];project:string;onOpen:(order:OrderTarget,el:HTMLElement)=>void;
}){
 const t=translate(lang),title=t('Оплачены без подтверждения вебхука','Paid without webhook acknowledgement','已付款但回调未确认');
 const [open,show]=useState(false);
 const [filter,apply]=useState({project:'',query:'',method:'all',reason:'all',order:'new'});
 const [after,inspect]=useState(''),[revision,load]=useState(0),[failed,fail]=useState(false);
 const [data,save]=useState<IndexPage<OrderIndexRow>>(),[loading,wait]=useState(false);
 const all=t('Все','All','全部');
 const reasons:Record<string,string>={retry:t('Повтор','Retry','重试'),unavailable:t('Недоступно','Unavailable','不可用'),pending:t('Ожидание','Pending','等待')};
 function change(part:Partial<typeof filter>){
  apply(previous=>({...previous,...part}));inspect('');save(undefined);fail(false);
 }
 useEffect(()=>{
  if(!open||!filter.project)return;
  const ctrl=new AbortController(),{signal}=ctrl;
  const live=()=>!signal.aborted&&owner.getSnapshot()===session;
  wait(true);fail(false);
  const timer=setTimeout(async()=>{
   try{
    const raw=await owner.workspace('order-index',signal,{
     project:filter.project,state:'paid',delivery:filter.reason==='all'?'unconfirmed':filter.reason,
     methods:filter.method==='all'?undefined:[filter.method],oldest:filter.order==='old',query:filter.query.trim(),after_trade:after||undefined,
    });
    const next=readIndex(raw,projects);
    if(!live())return;
    if(next.orders.some(r=>r.project!==filter.project||r.status!=='paid'||r.hook!=='unconfirmed'))throw Error();
    save(previous=>{
     const rows=new Map((after?previous?.orders:undefined)?.map(row=>[row.id,row]));
     for(const row of next.orders)rows.set(row.id,row);
     return {total:rows.size+next.total-next.orders.length,orders:Array.from(rows.values())};
    });
   }catch{if(live())fail(true)}
   finally{if(live())wait(false)}
  },filter.query?220:0);
  return ()=>{clearTimeout(timer);ctrl.abort()};
 },[revision,filter,open,after,projects,owner,session]);
 const more=!!data&&data.orders.length<data.total;
 return <><Button className="hx-audit-open" variant="outline" size="sm" title={title} aria-label={title} data-audit-open onClick={()=>{
  change({project:projects.find(p=>p.id===project)?.id??projects[0].id,order:'new',query:'',method:'all',reason:'all'});show(true);
 }}><ListFilter size={15}/>{t('Вебхуки','Webhooks','回调')}</Button>
 <Dialog open={open} onOpenChange={show}><DialogPopup className="op-dialog hx-report-popup"><DialogTitle>{title}</DialogTitle>
  <ProjectField lang={lang} projects={projects} value={filter.project} onChange={project=>change({project})}/>
  {data&&<div className="hx-report-note"><strong>{t('Проверено','Checked','已检查')} · {data.orders.length}</strong> · {more||failed?t('Есть ещё записи','More records','还有更多记录'):t('Конец выборки','End of results','已到列表末尾')}</div>}
  <div className="hx-transfer-row"><label className="op-field"><span>{t('Поиск','Search','搜索')}</span>
   <Input aria-label="ID" type="search" maxLength={64} value={filter.query} placeholder={t('ID счёта или заказа','Invoice or order ID','账单号或订单号')} onChange={e=>change({query:e.target.value})}/></label>
   <OperationsPicker label={t('Порядок','Order','排序')} value={filter.order} onChange={order=>change({order})}
    options={[{value:'new',label:t('Сначала новые','Newest first','最新优先')},{value:'old',label:t('Сначала старые','Oldest first','最早优先')}]}/></div>
  <div className="hx-transfer-row"><OperationsPicker label={t('Причина','Reason','原因')} value={filter.reason} onChange={reason=>change({reason})}
   options={[{value:'all',label:all},...Object.entries(reasons).map(([value,label])=>({value,label}))]}/>
   <OperationsPicker label={t('Способ','Method','方式')} value={filter.method} onChange={method=>change({method})}
    options={[{value:'all',label:all},...Object.entries(rails).map(([value,[network,coin]])=>({value,label:coin+' · '+network.toUpperCase()}))]}/></div>
  {loading&&<p role="status">{t('Загрузка…','Loading…','加载中…')}</p>}
  {!loading&&!failed&&data&&!data.orders.length&&<p className="op-empty">{t('Совпадений нет','No matches','无匹配项')}</p>}
  {data?.orders.map(order=><div key={order.id} className="hx-transfer-match"><button onClick={e=>{show(false);onOpen(order,e.currentTarget)}}>
   <span>{order.id}<small>{order.external} · {order.coin} · {order.network.toUpperCase()}</small></span><span>{reasons[order.delivery]}</span><ArrowRight size={15}/></button></div>)}
  {failed&&<p role="alert">{t('Связь прервалась. Позиция сохранена.','Connection lost. Position saved.','连接中断，已保留进度。')}</p>}
  {(failed||more)&&<Button data-audit-more disabled={loading} onClick={()=>{if(failed)load(v=>v+1);else if(data)inspect(data.orders[data.orders.length-1].id)}}>
   {failed?t('Продолжить проверку','Resume check','继续检查'):t('Проверить ещё','Check more','继续检查')}</Button>}
 </DialogPopup></Dialog></>;
}
