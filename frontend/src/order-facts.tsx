import {guestOrder} from './demo-catalog';
import {useCallback,useEffect,useState} from 'react';
import {ArrowRight,CalendarDays,Check,CheckCircle2,CircleHelp,Clock3,MessagesSquare,TriangleAlert} from 'lucide-react';
import {CompactHelp} from './compact-help';
import {ReviewHistory} from './order-inspection';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Dialog,DialogPopup,DialogTitle} from './registry/ui/dialog';
import {Conversation,type Msg,type History} from './checkout-contact';
import {ownerZone,formatDate,formatStamp,formatTime} from './owner-time';
import {translate} from './project-config';
import {ChainReference} from './chain-reference';
import {CopyValue} from './copy-value';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import type {OrderDetail as Detail} from './gateway/orders.ts';

type Daily={unit:string;count:number;payments:number;issued:string;paid:string};
type Thread={id:string;waiting:boolean;closed:boolean;unread:boolean};
export type ReviewEntry={kind:"note"|"manual";value:string;at:string;author:string};
export type Facts={historical_market?:unknown;valuation_at?:string|null;historical_destination?:string|null;review?:ReviewEntry[]|null;adjustment?:string|null;included?:string|null;credited?:string|null;merchant_hook:boolean;trade:string;state:string;at:string;checked:string;currency:string;original:string;delivery:string;attempts:number;acknowledged:string|null;totals:Daily[];threads:Thread[]};
type Props={item:Detail;lang:Lang};
const day=(item:Detail)=>new Date(item.createdAt).toISOString().slice(0,10);
const price=(x:string)=>typeof x==='string'&&/^\d{1,60}(?:\.\d{1,18})?$/.test(x);
const instant=(x:string)=>typeof x==='string'&&Number.isFinite(Date.parse(x));
const integer=(x:number)=>Number.isSafeInteger(x)&&x>=0;
export function useOrderFacts(owner:Owner,item:Detail){
 const [result,setResult]=useState<{detail:Detail;facts:Facts}>();
 const [refresh,reload]=useState(0);
 useEffect(()=>{
  const ctl=new AbortController();
  void owner.workspace('projects/'+item.projectID+'/order-facts',ctl.signal,{trade:item.tradeID,day:day(item)}).then(raw=>{
   const f=raw as Facts;
   if(ctl.signal.aborted||!f||typeof f.merchant_hook!=='boolean'||f.trade!==item.tradeID||f.state!==item.payment||f.delivery!==item.delivery||
    f.historical_destination!=null&&(!f.merchant_hook||typeof f.historical_destination!=='string'||!/^https:\/\/[a-zA-Z0-9.-]+(\/[^?#\s]*)?$/.test(f.historical_destination))||
    f.review!=null&&(!Array.isArray(f.review)||!f.review.every(e=>(e.kind==='note'||e.kind==='manual')&&typeof e.value==='string'&&typeof e.author==='string'&&instant(e.at)))||
    !instant(f.checked)||!instant(f.at)||Date.parse(f.at)!==Date.parse(item.createdAt)||!integer(f.attempts)||
    f.adjustment!=null&&(!price(f.adjustment)||item.usdc||item.bnb||item.ethereum||item.ton||item.tron||item.bitcoin||item.litecoin)||
    [f.included,f.credited].some(at=>at!=null&&(!instant(at)||f.state!=='paid'||Date.parse(at)<Date.parse(f.at)))||
    !price(f.original)||!/^[A-Z]{3}$/.test(f.currency)||f.acknowledged!==null&&(!instant(f.acknowledged)||f.delivery!=='acknowledged')||
    !Array.isArray(f.totals)||!f.totals.every(r=>/^[A-Z]{3}$/.test(r.unit)&&integer(r.count)&&integer(r.payments)&&price(r.issued)&&price(r.paid))||
    !Array.isArray(f.threads)||!f.threads.every(t=>/^msg_[0-9a-f]{32}$/.test(t.id)&&typeof t.unread==='boolean'&&typeof t.closed==='boolean'))return;
   setResult({detail:item,facts:f});
  }).catch(()=>{});
  return ()=>ctl.abort();
 },[owner,item,refresh]);
 return {facts:result?.detail===item?result.facts:undefined,read:useCallback(()=>reload(v=>v+1),[])};
}

export function InvoiceDay({item,lang,facts}:Props&{facts:Facts}){
 const [open,show]=useState(false);
 const t=translate(lang),title=t('Итоги за день','Daily totals','每日汇总');
 const fmt=(s:string)=>lang==='ru'?s.replace('.',','):s;
 return <><Button type="button" title={title} aria-label={title} variant="ghost" size="icon-sm" data-invoice-day onClick={()=>show(true)}><CalendarDays size={16}/></Button>
 <Dialog open={open} onOpenChange={show}><DialogPopup className="op-dialog hx-report-popup" initialFocus={false}>
  <DialogTitle>{t('Итоги проекта','Project totals','项目汇总')} · {formatDate(day(item),lang)} UTC</DialogTitle>
  {facts.totals.length?<div className="hx-financial hx-day-totals">
   <div className="hx-financial-head"><span>{t('Валюта','Currency','币种')}</span><span>{t('Выставлено','Invoiced','已开账单')}</span><span>{t('Оплачено','Paid','已付款')}</span></div>
   {facts.totals.map(r=><div key={r.unit} className="hx-financial-row" data-invoice-unit={r.unit} aria-current={facts.currency===r.unit}>
    <strong>{r.unit}</strong><div>{fmt(r.issued)}<small>{t('Счета','Invoices','账单')} · {r.count}</small></div>
    <div><strong>{fmt(r.paid)}</strong><small>{t('Оплаты','Payments','付款')} · {r.payments}</small></div>
   </div>)}
  </div>:<p>{t('Нет счетов за этот день','No invoices for this day','当天没有账单')}</p>}
 </DialogPopup></Dialog></>;
}

export function LastChecked({at,lang}:{at?:string;lang:Lang}){
 return at?<span className="order-detail-last-check" data-poll-state="fresh" title={at}><CheckCircle2 size={14}/>{translate(lang)('Данные обновлены','Data updated','数据已更新')} · {formatTime(at,lang)}</span>:null;
}
export function Adjustment({amount,lang}:{amount?:string|null;lang:Lang}){
 if(!amount)return null;
 const t=translate(lang),title=t('Разница суммы','Amount difference','金额差额');
 return <div className="order-detail-adjustment"><span>{title}</span><strong>+{amount} USDT</strong><CompactHelp lang={lang} title={title}
  body={[t('Для распознавания перевода к сумме добавлено '+amount+' USDT. Разница уже входит в сумму к переводу.',
    'The requested transfer already includes '+amount+' USDT to distinguish this invoice.','转账金额已包含用于识别此账单的 '+amount+' USDT。')]}/></div>;
}
export function pendingObservation(item:Detail){
 const coin=item.bitcoin??item.litecoin;
 return item.payment==='waiting'&&coin?.payment==='waiting'&&coin.issue===''&&coin.confirmations>0?coin:undefined;
}
export function OrderPaymentFacts({item,network,coin,lang,checked,adjustment}:Props&{adjustment?:string|null;network:string;coin:string;checked?:string}){
 const guest=guestOrder(item),memo=item.ton?.memo??guest?.invoice?.memo;
 const t=translate(lang),paid=item.payment==='paid'&&(!!item.txHash||!!guest&&!guest.invoice);
 const observed=pendingObservation(item);
 const issue=(item.bitcoin??item.litecoin)?.issue;
 const evidence=issue==='ambiguous'?t('Найдено несколько переводов','Multiple transfers found','发现多笔转账'):
  issue==='late'?t('Перевод после срока оплаты','Transfer after payment deadline','逾期转账'):
  issue==='orphaned'||issue==='reorg'?t('Сеть изменилась. Требуется повторная проверка','Chain changed. Recheck required','区块链发生变化，请重新核查'):
  issue==='source_unavailable'?t('Источник недоступен','Source unavailable','数据源不可用'):'';
 const label=t('Не подтверждён','Unconfirmed','未确认');
 function field(value:string,caption:string,kind?:'address'|'transaction'){
  return <div className="detail-code-field order-detail-ref-field"><div className="detail-code-label"><span>{caption}</span></div><div className="order-detail-ref-control"><div className="detail-code">{kind?<ChainReference value={value} network={network} kind={kind} lang={lang}/>:<span>{value}</span>}</div><CopyValue label={caption} value={value} lang={lang}/></div></div>;
 }
 return <Card className="order-detail-card order-detail-payment" data-order-detail-card="payment">
  <header className="order-detail-card-heading"><h2>{t('Платёж','Payment','付款')}</h2><LastChecked at={checked} lang={lang}/></header>
  <div className="payment-payment-facts" data-payment-facts>
   <div><span>{t('Перевод','Transfer','转账')}</span><strong className={'payment-status '+(paid?'payment-green':'payment-neutral')}>{paid?<CheckCircle2 size={15}/>:<CircleHelp size={15}/>}<span>{paid||observed?t('Найден','Found','已发现'):label}</span></strong></div>
   <div><span>{t('Зачисление Huetix','Huetix credit','Huetix 入账')}</span><strong className={'payment-status '+(paid?'payment-green':'payment-neutral')}>{paid?<CheckCircle2 size={15}/>:<Clock3 size={15}/>}<span>{paid?item.amount+' '+coin:t('Не подтверждено','Unconfirmed','未确认')}</span></strong></div>
  </div>
  {observed?<section className="payment-observation" data-evidence="confirming"><strong>{t('Перевод найден. Зачисление не подтверждено','Transfer found. Credit unconfirmed','已发现转账，尚未确认入账')}</strong>
   <div data-observed-amount>{observed.amount} {coin}</div>
   <div>{t('Подтверждения','Confirmations','确认数')} · {observed.confirmations} / {observed.requiredConfirmations}</div></section>:
   evidence&&item.payment!=='paid'?<section className="payment-observation" data-evidence={issue}><strong>{evidence}</strong></section>:null}
  <Adjustment amount={adjustment} lang={lang}/>
  <section className="order-detail-requisites"><h3>{t('Реквизиты','Payment details','付款信息')}</h3><div className="order-detail-refs">
   {item.address&&guest&&!guest.invoice?<div className="order-detail-ref-field"><div className="detail-code-label">{t('Текущий публичный адрес проекта','Current public project address','项目当前公开地址')}</div><div className="detail-code"><code className="break-all" dir="ltr">{item.address}</code></div><div className="detail-code-label">{t('Пример заказа. Не переводите средства.','Example order. Do not send funds.','订单示例，请勿转账。')}</div></div>:
    item.address?field(item.address,t('Адрес получателя','Recipient address','收款地址'),'address'):
    <div className="detail-code-label">{t('Адрес получателя','Recipient address','收款地址')} · —</div>}
   {memo&&field(memo,t('Комментарий','Comment','备注'))}
   {guest?.invoice?.last_eligible_height&&<div>{t('Последний допустимый блок','Last eligible block','最后有效区块')} · {guest.invoice.last_eligible_height}</div>}
   {item.txHash&&field(item.txHash,t('Транзакция','Transaction','交易'),'transaction')}
  </div></section>
 </Card>;
}

export function OrderTimeline({item,lang,facts}:Props&{facts?:Facts}){
 const t=translate(lang);
 const events=[{key:'issued',at:item.createdAt,label:t('Счёт выдан','Invoice issued','账单已创建'),icon:ArrowRight}];
 if(facts?.included)events.push({key:'included',at:facts.included,label:t('Перевод включён в блок','Transfer included in block','转账已打包'),icon:Clock3});
 if(facts?.credited)events.push({key:'credit',at:facts.credited,label:t('Оплата подтверждена','Payment confirmed','付款已确认'),icon:CheckCircle2});
 if(item.payment==='expired'&&!item.bitcoin&&!item.litecoin&&!guestOrder(item)?.invoice?.last_eligible_height)events.push({key:'expired',at:item.expiresAt,label:t('Срок счёта истёк','Expired','已过期'),icon:Clock3});
 if(facts?.merchant_hook&&facts.acknowledged)events.push({key:'ack',at:facts.acknowledged,label:t('Вебхук подтверждён','Webhook acknowledged','回调已确认'),icon:Check});
 return <Card className="order-detail-card order-detail-history" data-order-detail-card="history" data-event-count={events.length}>
 <header className="order-detail-card-heading"><h2>{t('История заказа','Order history','订单历史')}</h2><span className="order-detail-zone">{ownerZone()}</span></header>
 <ol className="order-detail-timeline" data-access-timeline="limited">{events.sort((a,b)=>Date.parse(a.at)-Date.parse(b.at)).map(r=><li key={r.key} data-event={r.key} data-evidence-time={r.at} className={'order-detail-event '+(r.key==='ack'||r.key==='credit'?'green':r.key==='issued'||r.key==='included'?'blue':'amber')}><span className="order-detail-event-marker"><r.icon size={15}/></span><strong>{r.label}</strong><time title={r.at} dateTime={r.at}>{formatStamp(r.at,lang)}</time></li>)}
 {item.payment==='cancelled'&&<li data-event="cancelled" className="order-detail-event amber">
  <span className="order-detail-event-marker"><TriangleAlert size={15}/></span>
  <strong>{t('Заказ отменён','Order cancelled','订单已取消')}</strong>
  <span title={t('Время отмены не сохранено','Cancellation time not recorded','未记录取消时间')}>—</span>
 </li>}</ol>
 {facts?.review?.length?<ReviewHistory lang={lang} trade={item.tradeID} entries={facts.review}/>:null}
 </Card>;
}
export function ChatBadge({lang,open}:{lang:Lang;open:()=>void}){
 const t=translate(lang);
 return <Button onClick={open} variant="outline" size="sm" data-open-unread aria-label={t('Чат · новое обращение','Chat · unread ticket','聊天 · 未读工单')}>
   <MessagesSquare/><span className="ticket-full-title">{t('Новое обращение','Unread ticket','未读工单')}</span><span className="ticket-short-title">{t('Чат','Chat','聊天')}</span><span className="inbox-unread-dot" aria-hidden/>
 </Button>;
}
export function ChatTicket({owner,item,name,lang,facts,open,show,refresh}:Props&{owner:Owner;name:string;facts:Facts;open:boolean;show:(v:boolean)=>void;refresh:()=>void}){
 const t=translate(lang),[selected,pick]=useState<string>();
 const list=facts.threads,first=list[0],multiple=list.length>1;
 const id=multiple?selected:first?.id;
 const status=multiple?t('Бесед','Conversations','对话')+' · '+list.length:first.closed?t('Закрыто','Closed','已关闭'):first.unread?t('Не прочитано','Unread','未读'):first.waiting?t('Ожидает ответа','Awaiting reply','等待回复'):t('Ответ отправлен','Replied','已回复');
 const action=multiple?t('Выбрать беседу','Choose conversation','选择对话'):t('Открыть чат','Open chat','打开聊天');
 const call=useCallback(async(msg:Msg,signal:AbortSignal)=>{
  if(!id||!list.some(x=>x.id===id))throw Error('conversation unavailable');
  const response=await owner.workspace('projects/'+item.projectID+'/reply',signal,{...msg,id,...(owner.guest?{lang}:{})}) as History;
  if(!signal.aborted)window.dispatchEvent(new Event('huetix-inbox-read'));
  return response;
 },[id,owner,item,list,lang]);
 return <Card className="order-detail-card order-detail-ticket" data-order-support={item.projectID+'/'+item.tradeID}>
  <header className="order-detail-card-heading"><h2>{t('Обращение по заказу','Order conversation','订单对话')}</h2></header>
  <div className="order-detail-notice-row"><span className={first.waiting&&!first.closed?'text-warning-foreground':''}>{status}</span>
   <Button onClick={()=>show(true)} variant="outline" size="sm"><MessagesSquare/>{action}</Button></div>
  <Dialog open={open} onOpenChange={next=>{show(next);if(!next){pick(undefined);refresh()}}}><DialogPopup className="support-inbox-popup">
   <DialogTitle className="sr-only">{action}</DialogTitle>
   {open&&(id?<Conversation key={owner.guest?id+'/'+lang:id} buyer={false} lang={lang} call={call} inbox={{trade:item.tradeID,name,readOnly:!!owner.guest,back:multiple?()=>pick(undefined):undefined}}/>:
    list.map((thread,i)=><Button variant="outline" key={thread.id} onClick={()=>pick(thread.id)}>{t('Беседа','Conversation','对话')} {i+1}{thread.unread?' •':''}</Button>))}
  </DialogPopup></Dialog>
 </Card>;
}
