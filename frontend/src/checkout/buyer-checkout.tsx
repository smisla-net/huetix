import {AudienceConsent} from './audience-consent';
import {buyerLanguage,readBuyerAppearance,saveBuyerAppearance} from './chosen-language';
import {useEffect,useRef,useState} from 'react';
import {Expand,ExternalLink,ArrowLeft,Check,Clock3,Copy,Languages,Moon,Sun,TriangleAlert,LoaderCircle,CheckCircle2,XCircle} from 'lucide-react';
import {Button} from '../registry/ui/button';
import {Card} from '../registry/ui/card';
import {Menu,MenuTrigger,MenuPopup,MenuItem} from '../registry/ui/menu';
import {CompactHelp} from '../compact-help';
import {CopyValue} from '../copy-value';
import {PublicSourceLinks} from '../public-source-links';
import {BrandMark} from '../brand-mark';
import {ChainReference} from '../chain-reference';
import {CheckoutContact,Picture,useCheckoutBrand} from '../checkout-contact';
import {languageNames,type Lang} from '../i18n';
import {visitorLocale} from '../locale.ts';
import coinIcons from '../coin-icons';
import {fiatAmountText} from '../fiat-symbols';
import {addressQrCaption,checkoutLabels,checkoutStateLabels,paymentGuide,tronSenderHint,tr} from './copy';
import {invoicePresentation} from './presentation';
import {CheckoutUnavailable,ContactSeller,RequestReference} from './assistance';
import {guestPaymentPurpose} from '../locale';
import {InvoiceQr} from './invoice-qr';
import {IssuedOpenAmount} from './open-amount';
import {BuyerGuestChat} from './buyer-guest-chat';
import {DemoCheckoutHelp} from './demo-checkout-help';
import {startBuyer,type View} from './reader';
import type {Terms} from './invoice';
import {decodePayLinkQuote} from './paylink-quote';

// Only the approved theme and locale strings belong on a buyer origin.
// Do not import the cabinet's full dictionary (it also contains preview examples).
const labels={
 ru:{light:'Светлая',dark:'Тёмная',language:'Язык'},
 en:{light:'Light',dark:'Dark',language:'Language'},
 'zh-Hans':{light:'浅色',dark:'深色',language:'语言'}
};
const languageKeys:Lang[]=['ru','en','zh-Hans'];
const visuals={
 waiting:{icon:Clock3,variant:'warning'},confirming:{icon:LoaderCircle,variant:'info'},
 paid:{icon:CheckCircle2,variant:'success'},expired:{icon:XCircle,variant:'neutral'},
 cancelled:{icon:XCircle,variant:'neutral'},unknown:{icon:TriangleAlert,variant:'neutral'}
};
const networkCoin:Record<Terms['network'],string>={bsc:'BNB',ton:'TON',tron:'TRX',ethereum:'ETH',bitcoin:'BTC',litecoin:'LTC'};
const icons=coinIcons as Record<string,string>;
type Session=ReturnType<typeof startBuyer>;
type CopyKind='address'|'amount'|'comment';

// The returned brand is scoped to the current trade.
const ignoreBrandLanguage=()=>{};

export function BuyerCheckout({openAmount=false}:{openAmount?:boolean}={}){
 const [fullInvoice,setFullInvoice]=useState(false);
 const [{language,dark},appearance]=useState(readBuyerAppearance);
 const setLang=(language:Lang)=>appearance(prev=>({...prev,language}));
 const setDark=(dark:boolean)=>appearance(prev=>({...prev,dark}));
 const [view,setView]=useState<View>({state:'loading'});
 const session=useRef<Session|null>(null);
 const demo=document.querySelector('meta[name="huetix-demo"]')?.getAttribute('content')==='payment';
 const brand=useCheckoutBrand(demo?undefined:view.terms?.id,ignoreBrandLanguage);
 const lang=buyerLanguage(language,brand?.language,visitorLocale());
 const chosen=language!==undefined;
 const t=labels[lang], c=checkoutLabels[lang];
 useEffect(()=>{
  session.current=startBuyer(window,setView);
  return ()=>{session.current?.close();session.current=null};
 },[]);
 useEffect(()=>{
  document.documentElement.lang=lang;
  document.documentElement.classList.toggle('dark',dark);
  document.querySelector('meta[name=theme-color]')?.setAttribute('content',dark?'#171717':'#fafafa');
  document.title='Huetix · '+c.title;
  saveBuyerAppearance(lang,dark,chosen);
 },[lang,dark,c.title,chosen]);
 const retry=()=>session.current?.retry();
 const allow=(terms:Terms)=>session.current?.canCopy(terms)===true;
 const beginCopy=(terms:Terms)=>session.current?.beginCopy(terms);
 const demoRecipient=document.querySelector('meta[name="huetix-demo-recipient"]')?.getAttribute('content');
 const compact=openAmount&&!fullInvoice&&view.state==='waiting'&&!view.cutoffPassed&&!view.sent;
 return <main className={compact?'checkout-page payment-methods-page':'checkout-page'}>
 <div className="checkout-shell">
 <header className="checkout-header">
 <div className="brand"><BrandMark/><span>Huetix</span></div>
 {demo&&<span className="checkout-demo" title={tr(lang,'Переводы реальны. Товары и услуги не предоставляются.','Transfers are real. No goods or services are provided.','转账真实有效，不提供商品或服务。')}>{tr(lang,'Демо','Demo','演示')}</span>}
 <div className="checkout-controls">
 <Button variant="ghost" size="icon" aria-label={dark?t.light:t.dark} title={dark?t.light:t.dark} onClick={()=>setDark(!dark)}>{dark?<Sun/>:<Moon/>}</Button>
 <Menu><MenuTrigger render={<Button variant="ghost" size="icon" aria-label={t.language} title={t.language}/> }><Languages/></MenuTrigger><MenuPopup align="end">{languageKeys.map(key=><MenuItem key={key} onClick={()=>setLang(key)}><span className="flex-1">{languageNames[key]}</span>{key===lang&&<Check/>}</MenuItem>)}</MenuPopup></Menu>
 </div>
 </header>
 {view.terms?<InvoiceCard view={{...view,terms:view.terms}} lang={lang} retry={retry} allow={allow} beginCopy={beginCopy} merchant={demo?demoRecipient||brand?.title||undefined:brand?.title||undefined} logo={brand?.logo||undefined} accent={brand?.accent||undefined}
   openDetails={compact?()=>setFullInvoice(true):undefined} chatAvailable={!demo&&brand?.support}
   help={demo?undefined:brand?.help_url} returnUrl={demo?undefined:brand?.return_url} linkQuote={brand?.quote}
   purpose={demo?guestPaymentPurpose[lang]:brand?.description||(brand?.purpose?tr(lang,'Заказ','Order','订单')+' '+view.terms.id:undefined)} setSent={(q,s)=>session.current?.setSent(q,s)}/>:
  view.state==='unavailable'?<CheckoutUnavailable stage="initial" id={view.requestID} pending={view.pending} lang={lang} retry={retry}/>:
  <Card className="checkout-card detail-group-panel" role="status"><LoaderCircle size={24} aria-hidden="true"/><p>{tr(lang,'Загружаем счёт…','Loading invoice…','正在加载账单…')}</p></Card>}
 {demo&&view.terms&&<DemoCheckoutHelp key={view.terms.id} lang={lang}/>}
 {!demo&&view.terms?.method==='usdt.bep20'&&!view.terms.fiatSchema&&!brand?.support&&<BuyerGuestChat key={view.terms.id} trade={view.terms.id} lang={lang}/>}
 {!demo&&view.terms&&brand&&<CheckoutContact key={view.terms.id} trade={view.terms.id} lang={lang} brand={brand}/>}
 <footer className="checkout-footer"><span title={tr(lang,'Huetix проходит бета-тестирование. Возможны ошибки.','Huetix is in beta. You may encounter bugs.','Huetix 仍处于测试阶段，可能存在问题。')}>Powered by Huetix · {tr(lang,'Бета','Beta','测试版')}</span><PublicSourceLinks lang={lang}/></footer>
 </div>
 </main>;
}

type CardProps={
 view:View & {terms:Terms};lang:Lang;retry:()=>void;allow:(terms:Terms)=>boolean;
 beginCopy:(terms:Terms)=>(()=>boolean)|undefined;
 openDetails?:()=>void;chatAvailable?:boolean;help?:string;returnUrl?:string;linkQuote?:unknown;merchant?:string;purpose?:string;logo?:string;accent?:string;
 setSent:(terms:Terms,sent:boolean)=>void;
};

export function InvoiceCard({view,lang,retry,allow,beginCopy,merchant,purpose,logo,accent,help,returnUrl,linkQuote,openDetails,chatAvailable,setSent}:CardProps){
 const demo=document.querySelector('meta[name="huetix-demo"]')?.getAttribute('content')==='payment';
 const {terms}=view;
 const [now,setNow]=useState(Date.now);
 const copyFeedback=useRef<(()=>boolean)|undefined>(undefined);
 const [lastCopied,setCopied]=useState<CopyKind|null>(null);
 const [lastCopyFailed,setCopyFailed]=useState(false);
 const copied=copyFeedback.current?.()?lastCopied:null;
 const copyFailed=copyFeedback.current?.()===true&&lastCopyFailed;
 const {created,expires,deadline,lastEligibleHeight}=terms;
 const utxo=lastEligibleHeight!==undefined;
 const renderedAt=Math.max(now,Date.now());
 const {state,statusTitle,statusHint,qr,canPay,paused,disconnected,blockDeadline,
  suppressed,toggleSent,showCountdown,nextRead}=invoicePresentation(view,lang,renderedAt);
 const secondsLeft=Math.max(0,Math.ceil((deadline-renderedAt)/1000));
 const c=checkoutLabels[lang],{icon:StatusIcon,variant}=visuals[state];
 const detailsUnavailable=checkoutStateLabels[lang].invalidHint;
 const qrMark=state==='paid'?tr(lang,'Оплачено','Paid','已付款'):tr(lang,'Не оплачивать','Do not pay','请勿付款');
 const v={created:tr(lang,'Создан','Created','创建时间'),deadline:tr(lang,'Срок счёта','Invoice deadline','账单截止时间')};
 useEffect(()=>{
  if (!showCountdown) return;
  const timer=window.setInterval(()=>setNow(Date.now()),1000);
  return ()=>window.clearInterval(timer);
 },[showCountdown]);
 useEffect(()=>{
  if (!copied && !copyFailed) return;
  const timer=window.setTimeout(()=>{setCopied(null);setCopyFailed(false)},copyFailed?4000:1800);
  return ()=>window.clearTimeout(timer);
 },[copied,copyFailed]);
 async function copyValue(kind:CopyKind){
  if (!canPay) return;
  const value=kind==='comment'?terms.memo:terms[kind];
  if (!value) return;
  const valid=beginCopy(terms);
  if (!valid) return;
  copyFeedback.current=valid;
  setCopied(null);setCopyFailed(false);
  try {await navigator.clipboard.writeText(value);if(valid()){setCopied(kind);setCopyFailed(false)}}
  catch {if(valid()){setCopied(null);setCopyFailed(true)}}
 }
 const feedback=copyFailed?c.copyError:copied==='amount'?c.amountCopied:copied==='address'?c.addressCopied:copied==='comment'?c.commentCopied:'';
 const time=(s:string)=>{
  const at=new Date(s);
  const date=new Intl.DateTimeFormat(lang,{day:'2-digit',month:'2-digit',year:at.getUTCFullYear()===new Date(created).getUTCFullYear()?undefined:'numeric',timeZone:'UTC'}).format(at);
  return date+' '+(terms.network==='tron'&&s===expires?s.slice(11).replace(/Z$/,''):at.toISOString().slice(11,16)+(at.getUTCSeconds()?at.toISOString().slice(16,19):''))+' UTC';
 };
 const countdown=new Intl.NumberFormat(lang,{style:'unit',unit:secondsLeft>=60?'minute':'second',unitDisplay:'short'}).format(secondsLeft>=60?Math.ceil(secondsLeft/60):secondsLeft);
 const timeRemaining=tr(lang,'Осталось на оплату','Remaining time to pay','剩余付款时间');
 const guideTitle=tr(lang,'Как оплатить','How to pay','如何付款');
 const estimated=tr(lang,'Ориентировочное время','Estimated deadline','预计截止时间')+' · '+time(expires);
 const blocksLeft=utxo&&view.utxo?tr(lang,'Осталось блоков','Blocks remaining','剩余区块')+' · '+Math.max(0,lastEligibleHeight-view.utxo.checkedHeight):'';
 const addressOnly=qr===terms.address;
 const addressHint=canPay&&terms.network==='tron'?tronSenderHint(lang):undefined;
 const guide=canPay?[
  ...(utxo?[estimated,blocksLeft].filter(Boolean):[]),
  tr(lang,'В кошельке выберите '+terms.coin+' в сети '+terms.networkName+'.','In your wallet, choose '+terms.coin+' on '+terms.networkName+'.','在钱包中选择 '+terms.networkName+' 链上的 '+terms.coin+'。'),
  ...paymentGuide(lang,terms.method,terms.delegated),
  tr(lang,'Отсканируйте QR-код или скопируйте адрес. Получателю должно поступить ровно '+terms.amount+' '+terms.coin+'.','Scan the QR code or copy the address. Make sure the recipient gets exactly '+terms.amount+' '+terms.coin+'.','扫描二维码或复制地址。请确保到账金额为 '+terms.amount+' '+terms.coin+'。'),
  ...(terms.memo?[tr(lang,'Обязательно вставьте комментарий к переводу в поле Memo или «Комментарий».','Paste the required comment into the memo field.','请把必填备注复制到 Memo 栏。')]:[]),
  tr(lang,'После отправки дождитесь подтверждения на этой странице. Не переводите повторно.','After sending, wait for confirmation here. Do not send a second transfer.','转账后请在此页面等待确认，不要重复转账。')
 ]:[];

 const usd=/^([0-9]+(?:\.[0-9]{1,2})?) USD$/.exec(terms.invoice)?.[1];
 const quote=usd===undefined?undefined:decodePayLinkQuote(linkQuote,usd);
 const original=quote&&quote.currency!=='USD'?quote:undefined;
 const inline=!!openDetails&&canPay&&!!usd&&!quote&&!terms.fiatSchema;
 const showSummary=state==='paid'||state==='expired'||state==='confirming';
 const supportCode=tr(lang,'QR с ID счёта для поддержки. Не для оплаты.','Invoice ID QR for support only. Do not pay.','客服使用的账单编号二维码，请勿付款。');
 const receiptCode=tr(lang,'QR-код квитанции','Receipt QR code','收据二维码');
 const merchantTitle=(merchant||logo)&&<h1 id="checkout-merchant" className="checkout-merchant hx-checkout-identity">{logo&&<Picture value={logo}/>}<span>{merchant??"Huetix"}</span></h1>;
 const merchantLinks=(help||returnUrl)&&<div className="checkout-report-checkout-links">
  {help?.startsWith('https://')&&<a className="overview-support-link" data-support-link href={help} target="_blank" rel="noopener noreferrer">{tr(lang,'Помощь с оплатой','Payment help','付款帮助')}<ExternalLink size={14}/></a>}
  {returnUrl?.startsWith('https://')&&<a className="overview-return-link" data-return-link href={returnUrl} target="_blank" rel="noopener noreferrer"><ArrowLeft size={14}/>{tr(lang,'Вернуться в магазин','Return to store','返回商店')}</a>}
 </div>;
 const copyStatus=<div className={canPay&&copyFailed?"checkout-copy-feedback":"sr-only"} aria-live="polite" role="status">{canPay?feedback:""}</div>;
 const sentToggle=toggleSent&&<Button variant="outline" className="detail-group-ton" data-payment-sent aria-pressed={suppressed} onClick={()=>setSent(terms,!suppressed)}>{suppressed?tr(lang,'Показать реквизиты','Show payment details','显示付款信息'):tr(lang,'Уже отправил','Already sent','已转账')}</Button>;
 const protectCopy=(event:React.MouseEvent)=>{
    // ChainReference's expanded copy button lives in a portal. Enforce the same
    // deadline and read barrier at activation, not just at the previous paint.
    if(event.target instanceof Element && event.target.closest('[data-full-copy]') && !allow(terms)){
     event.preventDefault();event.stopPropagation();
    }
   };
 const blockLabel=tr(lang,'Последний блок для оплаты','Last eligible block','最后可付款区块');
 const deadlineLabel=utxo?blockLabel:blockDeadline?tr(lang,'Включение в блок до','Block inclusion by','入块截止时间'):v.deadline;
 if(inline&&openDetails&&qr!==null)return <Card className="checkout-card payment-methods-card" data-method={terms.method} data-checkout-accent={accent} aria-labelledby={merchant?'checkout-merchant':undefined} onClickCapture={protectCopy}>
  {merchantTitle}
  <IssuedOpenAmount lang={lang} usd={usd} purpose={purpose} terms={terms} payload={qr} copy={copyValue} copied={copied} beginCopy={()=>beginCopy(terms)} addressHint={addressHint}
   details={openDetails} heading={<>
    <span className="open-amount-deadline" role="status" data-pay-state={state} aria-label={c.details+' · '+terms.id+' · '+statusTitle+' · '+deadlineLabel+' '+(utxo?lastEligibleHeight:time(expires))} title={c.details+' · '+terms.id}>
     <Clock3 size={14}/>{utxo?<span data-issued-block-deadline>{lastEligibleHeight}</span>:<span data-issued-deadline>{time(expires)}</span>}
    </span>
    <CompactHelp lang={lang} title={guideTitle} body={guide}/>
   </>}>
   {copyStatus}{sentToggle}
   {!demo&&<AudienceConsent key={terms.id} trade={terms.id} lang={lang}/>}
   {merchantLinks}
  </IssuedOpenAmount>
 </Card>;
 return <Card className="checkout-card checkout-persistent" data-checkout-accent={accent} aria-labelledby={merchant?'checkout-merchant':undefined}
   data-method={terms.method} onClickCapture={protectCopy}>
 {merchantTitle}
 {original&&<div className="grid min-w-0 gap-1 text-center break-words" data-link-original-price={original.currency}>
  <strong>{original.amount} <span className="invoice-unit">{original.currency}</span></strong>
  <small className="text-muted-foreground">{tr(lang,'Эквивалент','Equivalent','等值')} · {original.usd} USD</small>
 </div>}
 <div className="checkout-price">
 <div className="checkout-amount" aria-label={c.amount}><img className="checkout-coin" src={icons[terms.coin==='GRAM'?'TON':terms.coin]} alt="" width={28} height={28}/><strong className={terms.amount.length>10?'pricing-precise-amount':undefined} data-digits={terms.amount.length>10?terms.amount.length:undefined}><span className="checkout-amount-number">{terms.amount}</span><span className="checkout-amount-symbol">{terms.coin}</span></strong>{canPay?<Button className="checkout-copy compact-copy" data-copy="amount" variant="ghost" size="icon" onClick={()=>copyValue('amount')} aria-label={c.copyAmount} title={c.copyAmount}>{copied==='amount'?<Check/>:<Copy/>}</Button>:<Button disabled aria-hidden="true" className="checkout-copy compact-copy" variant="ghost" size="icon"><Copy/></Button>}</div>
 <div className="checkout-network">{networkCoin[terms.network]===terms.coin?<span className="checkout-standard">{c.network}</span>:<img src={icons[networkCoin[terms.network]]} width={18} height={18} alt=""/>}<span>{terms.networkName}{terms.standard&&<span className="checkout-standard"> · {terms.standard}</span>}</span></div>
 </div>
 {/* Stopped invoices may show a receipt or support QR, with the status in a separate row. */}
 {(!suppressed||!toggleSent)&&<div className={'checkout-qr'+(canPay?'':' project-security-qr-held')}
  data-qr-held={!canPay||undefined} role={canPay?'img':undefined} aria-label={canPay?c.qr:undefined} aria-describedby={addressOnly?'checkout-address-qr-note':undefined}>
   {/* A paid receipt links to the same checkout, never to a transfer URI. */}
  {qr!==null?<InvoiceQr payload={qr}/>:<>
   {showSummary&&<div className="hx-receipt-code" role="img" aria-label={state==='paid'?receiptCode:supportCode} title={state==='paid'?receiptCode:supportCode}>
    <InvoiceQr payload={state==='paid'?location.origin+'/pay/checkout/'+terms.id:terms.id}/>
   </div>}
   <span className="project-security-qr-status">{qrMark}</span>
  </>}
 </div>}
 {addressOnly&&<p id="checkout-address-qr-note" className="checkout-field-note checkout-qr-caption" data-address-only-qr>{addressQrCaption(lang)}</p>}
 {/* Preserve the approved row geometry when payment stops; only the payable branch receives values or actions. */}
 {(!suppressed||!toggleSent)&&<div className="checkout-requisites">
 <div className="checkout-recipient">
 <span className="checkout-label">{c.address}</span>
 <div className="checkout-compact-row">{canPay?<><span className="payment-details-checkout-address" data-issued-address><ChainReference value={terms.address} network={terms.network} lang={lang} explicitView hideExplorer beginCopy={()=>beginCopy(terms)}/></span><Button className="checkout-copy compact-copy" data-copy="address" variant="ghost" size="icon" onClick={()=>copyValue('address')} aria-label={c.copyAddress} title={c.copyAddress}>{copied==='address'?<Check/>:<Copy/>}</Button></>:<>
  {showSummary?<span className="payment-details-checkout-address"><span className="chain-reference payment-details-chain-reference hx-closed-address">
  <span className="chain-value" aria-label={detailsUnavailable}><span className="chain-edge">{terms.address.slice(0,8)}</span><span className="chain-middle">{terms.address.slice(8,-12)}…</span><span className="chain-edge">{terms.address.slice(-8)}</span></span>
  <span className="payment-details-chain-view" aria-hidden="true"><Expand size={14}/></span>
 </span></span>:<span className="payment-details-checkout-address"><span className="chain-reference payment-details-chain-reference"><span className="chain-edge" aria-hidden="true">—</span><span className="sr-only">{detailsUnavailable}</span></span></span>}
 <Button disabled aria-hidden="true" className="checkout-copy compact-copy" variant="ghost" size="icon"><Copy/></Button>
 </>}</div>
 {addressHint&&<p className="checkout-field-note" data-payment-sender-note>{addressHint}</p>}
 </div>
 {terms.memo&&<div className="checkout-comment" aria-labelledby="checkout-comment-label">
 <div className="checkout-comment-heading"><span id="checkout-comment-label" className="checkout-label">{c.comment}</span><span className="checkout-comment-required">{c.required}</span></div>
 <div className="checkout-compact-row">{canPay?<><code className="checkout-comment-value" dir="ltr">{terms.memo}</code><Button className="checkout-copy compact-copy" data-copy="comment" variant="ghost" size="icon" onClick={()=>copyValue('comment')} aria-label={c.copyComment} title={c.copyComment}>{copied==='comment'?<Check/>:<Copy/>}</Button></>:<>
 <code className="checkout-comment-value" dir="ltr"><span aria-hidden="true">—</span><span className="sr-only">{detailsUnavailable}</span></code>
 <Button disabled aria-hidden="true" className="checkout-copy compact-copy" variant="ghost" size="icon"><Copy/></Button>
 </>}</div>
 </div>}
 </div>}
 {sentToggle}{copyStatus}
 <section className="checkout-record" aria-labelledby="checkout-record-title">
 <h2 id="checkout-record-title">{c.details}</h2>
 <dl className="checkout-record-list">
 <div><dt>{c.invoice}</dt><dd>{original?original.amount+' '+original.currency:fiatAmountText(terms.invoice)}</dd></div>
 {original&&<div><dt>{tr(lang,'Эквивалент в USD','USD equivalent','美元等值')}</dt><dd>{original.usd} USD</dd></div>}
 {purpose&&<div><dt>{c.purpose}</dt><dd>{purpose}</dd></div>}
 <div id="checkout-invoice-id"><dt>{c.orderId}</dt><dd className="checkout-id"><code title={v.created+': '+time(created)}>{terms.id}</code><CopyValue value={terms.id} lang={lang} label={tr(lang,'Скопировать ID заказа','Copy order ID','复制订单号')}/></dd></div>
 {utxo?<div><dt>{blockLabel}</dt><dd title={[blocksLeft,estimated].filter(Boolean).join(' · ')}><span data-issued-block-deadline>{lastEligibleHeight}</span></dd></div>:
  <div><dt>{deadlineLabel}</dt><dd data-issued-deadline title={showCountdown?timeRemaining+' · '+countdown:undefined}>{time(expires)}</dd></div>}
 </dl>
 </section>
 <div className={'checkout-state state-'+variant} data-pay-state={state} role="status" aria-live="polite">
 <StatusIcon className={state==='confirming'?'checkout-state-spinner':''} size={20} aria-hidden="true"/>
      <div><h2>{statusTitle}</h2>{statusHint&&<p>{statusHint}</p>}</div>
     {showCountdown&&<span className={quote?'checkout-time-left':'sr-only'} aria-live="off" role="timer" title={timeRemaining} aria-label={timeRemaining}>{countdown}</span>}
     {canPay&&<span className="checkout-guide"><CompactHelp lang={lang} title={guideTitle} body={guide}/></span>}
 </div>
 {view.statusUnavailable&&view.requestID&&<RequestReference key={view.requestID} lang={lang} id={view.requestID}/>}
 {paused&&<Button data-retry-watch variant="outline" disabled={view.pending} onClick={retry}>{tr(lang,'Проверить снова','Check again','再次检查')}</Button>}
 {disconnected&&<Button data-retry-invoice variant="outline" disabled={view.pending} onClick={retry}>{tr(lang,'Обновить статус','Refresh status','刷新状态')}</Button>}
 {nextRead&&<Button data-next-read variant="outline" disabled={view.pending} onClick={retry}>{tr(lang,'Обновить статус','Refresh status','刷新状态')}</Button>}
 {!demo&&canPay&&<AudienceConsent key={terms.id} trade={terms.id} lang={lang}/>}
 {!demo&&!chatAvailable&&!canPay&&!toggleSent&&state!=='paid'&&state!=='cancelled'&&<ContactSeller lang={lang} tron={terms.network==='tron'}/>}
 {merchantLinks}
 </Card>;
}
