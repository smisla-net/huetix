import {ChoiceSelect} from './choice-select';
import {ProjectPicker} from './project-picker';
import {RateFiatMark} from './rate-fiat-mark';
import {fiatScale,rateCurrencies} from './rate-rule-model';
import {useEffect,useRef,useState,type FormEvent} from 'react';
import icons from './coin-icons';
import './offer-form.css';
import {ArrowRight,Expand,KeyRound,Link2,RefreshCw} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Dialog,DialogPopup,DialogTitle,DialogTrigger} from './registry/ui/dialog';
import {Input} from './registry/ui/input';
import {CopyValue} from './copy-value';
import {demoInvoiceAmountAllowed} from './demo-invoice-amount';
import {guestPaymentPurpose} from './locale';
import {GuestError} from './demo-transport';
import {invoiceIntent,invoiceMethods,isInvoiceMethod,type InvoiceMethod} from './ordinary-invoice-wire';
import type {Owner,OwnerSessionView} from './owner';
import type {Lang} from './i18n';
import {translate} from './project-config';
import {originalLinkAmount,exactLinkUSD} from './checkout/paylink-quote';

const labels={
 ru:{title:'Создать ссылку',fixed:'Фиксированная сумма',open:'Покупатель укажет сумму',methods:'Способы оплаты',link:'Ссылка на оплату',copy:'Скопировать ссылку',checkout:'Открыть страницу оплаты',error:'Не удалось подтвердить создание ссылки.',retry:'Проверить снова',unavailable:'Ссылки недоступны для этого проекта.',working:'Загрузка…'},
 en:{title:'Create payment link',fixed:'Fixed amount',open:'Buyer enters amount',methods:'Payment methods',link:'Payment link',copy:'Copy link',checkout:'Open payment page',error:'Could not confirm the payment link.',retry:'Try again',unavailable:'Payment links are unavailable for this project.',working:'Loading…'},
 'zh-Hans':{title:'创建付款链接',fixed:'固定金额',open:'买家输入金额',methods:'付款方式',link:'付款链接',copy:'复制链接',checkout:'打开付款页面',error:'无法确认付款链接。',retry:'重试',unavailable:'该项目无法创建付款链接。',working:'加载中…'},
} as const;

const oneTimeLinkStatuses={
 open:{ru:'Доступна',en:'Available','zh-Hans':'可用'},
 issued:{ru:'Счёт выставлен',en:'Invoice issued','zh-Hans':'已创建账单'},
 waiting:{ru:'Ожидает оплаты',en:'Awaiting payment','zh-Hans':'等待付款'},
 paid:{ru:'Оплачено',en:'Paid','zh-Hans':'已付款'},
 expired:{ru:'Срок истёк',en:'Expired','zh-Hans':'已过期'},
 cancelled:{ru:'Отменено',en:'Cancelled','zh-Hans':'已取消'},
} as const;

function oneTimeLinkStatus(status:string,lang:Lang){
 return Object.hasOwn(oneTimeLinkStatuses,status)?oneTimeLinkStatuses[status as keyof typeof oneTimeLinkStatuses][lang]:
  translate(lang)('Статус неизвестен','Status unknown','状态未知');
}

type Props={
 owner:Owner;
 session:Extract<OwnerSessionView,{kind:'authenticated'}>;
 project?:{id:string;name:string};
 checkoutOrigin?:string;
 onInvoice?:()=>void;
 lang:Lang;
};

// Presentation order only. The server still determines which methods can issue.
const methodOrder:InvoiceMethod[]=[
 'usdt.bep20','usdc.bep20','bsc.bnb','usdt.ton','ton.gram','tron.trx','usdt.trc20',
 'ethereum.eth','usdt.erc20','usdc.erc20','bitcoin.btc','litecoin.ltc',
];
const network=(method:InvoiceMethod)=>invoiceMethods[method].split(' · ')[1];
const coin=(method:InvoiceMethod)=>invoiceMethods[method].split(' · ')[0];
const shortNetwork=(method:InvoiceMethod)=>network(method)==='Ethereum'?'ETH':network(method);
const methodName=(method:InvoiceMethod)=>coin(method)===shortNetwork(method)?coin(method):coin(method)+' · '+shortNetwork(method);

type HookMode='inherit'|'custom'|'none';
type QuoteLimits={minimum:string;maximum:string};
type PendingQuote={key:string;bounds?:QuoteLimits;usd?:string;original?:string;rate?:string;ticket?:string;confirmed?:boolean};
type Draft={format:'huetix-paylink-v2';hook:HookMode|'local';hook_url?:string;hook_key?:string;ticket?:string;request_id:string;host?:string;methods?:string;amount?:string;merchant?:string;reference?:string;purpose?:string;minutes?:number|string;support?:string;addresses?:Record<string,string>};
type RecordRow={url:string;reference:string;merchant:string;amount:string;status:string;expires:string};
function nonce(bytes=16){return Array.from(crypto.getRandomValues(new Uint8Array(bytes)),n=>n.toString(16).padStart(2,'0')).join('')}
const signingKey=/^[!-~]{32,128}$/;
function webhookURL(text:string){
 if(text.length>512||!/^https:\/\/[^\s?#\\]+$/.test(text))return false;
 try{
  const url=new URL(text);
  return url.protocol==='https:'&&!!url.hostname&&!url.username&&!url.password;
 }catch{return false}
}

function validSupport(value:string,direct:boolean){
 if(!value)return true;
 if(value.length>512||!value.startsWith('https://')||/[\r\n\\]/.test(value))return false;
 try{
  const url=new URL(value);
  if(!url.hostname||url.username||url.password)return false;
  if(!direct)return true;
  // Standalone uses the stricter owner destination contract.
  return /^https:\/\/[a-z0-9.-]+(?:\/[^?#]*)?$/.test(value)&&url.hostname.includes('.')&&
   !/\.(?:localhost|local|internal|invalid|test)$/.test(url.hostname)&&!/^\d+(?:\.\d+){3}$/.test(url.hostname);
 }catch{return false}
}

export function OwnerPayLink({owner,session,project,checkoutOrigin,lang,onInvoice}:Props) {
 const guest=owner.guest?.access;
 const [guestStatus,setGuestStatus]=useState<number|'payment_not_ready'>();
 const t=labels[lang], [methods,setMethods]=useState<InvoiceMethod[]>(), [selected,setSelected]=useState<InvoiceMethod[]>([]);
 const [open,setOpen]=useState(false), [amount,setAmount]=useState(guest?.draft?.amount_usd??'');
 const [draft,setDraft]=useState<Draft>(), [href,setHref]=useState<string>();
 const [loading,setLoading]=useState(false), [failed,setFailed]=useState(!!guest?.draft);
 const pending=useRef<AbortController|undefined>(undefined);
 const [refresh,reload]=useState(0),[expectedHost,pinHost]=useState('');
 const [direct,setDirect]=useState(!project),[origin,setOrigin]=useState(checkoutOrigin),[history,records]=useState<RecordRow[]>([]);
 const [merchant,name]=useState(''),[reference,ref]=useState(''),[purpose,describe]=useState(''),[minutes,limit]=useState('20'),[support,help]=useState('');
 const [addresses,wallets]=useState<Record<string,string>>({});
 const [hook,setHook]=useState<HookMode>(project?'inherit':'none');
 const [confirmV2,setConfirmV2]=useState(false);
 const [localConfirmation,setLocalConfirmation]=useState(!!guest);
 const [hookURL,setHookURL]=useState(''),[hookKey,setHookKey]=useState('');
 const [quoteAttempt,requestQuote]=useState(0);
 const hookURLValid=webhookURL(hookURL),hookKeyValid=signingKey.test(hookKey);
 useEffect(()=>{window.scrollTo(0,0);document.getElementById('main-content')?.scrollTo(0,0)},[]);
 const path=direct?'standalone':'projects/'+project!.id+'/links';
 const label=translate(lang);
 const hookLabels={
  inherit:!guest&&localConfirmation?label('Huetix · без вебхука','Huetix · no webhook','Huetix · 无回调'):label('Настройки проекта','Project settings','项目设置'),
  custom:label('Свой вебхук','Custom webhook','自定义回调'),
  none:label('Без вебхука','No webhook','不发送回调'),
 };
 const resetWebhook=(mode:HookMode)=>{setConfirmV2(false);setHook(mode);setHookURL('');setHookKey('')};
 const noProject=label('Без проекта','Without a project','无项目');
 const windowLabel=label('Срок оплаты','Payment window','付款期限');
 const networkWindow=label('По сети','Network deadline','按网络确定');
 const windowTip=guest?label(
  'Реквизиты выдаются сразу. Срок счёта зависит от сети.',
  'Payment details are issued immediately. The invoice deadline depends on the network.',
  '付款详情立即生成，付款期限取决于网络。'):label('В течение этого времени покупатель может выбрать способ оплаты по ссылке. Срок самого счёта начинается после выдачи реквизитов и зависит от сети.',
  'The buyer has this long to choose a payment method using the link. The invoice deadline starts when payment details are issued and depends on the network.',
  '买家需在此时间内通过链接选择付款方式。账单的付款期限从签发付款详情时起算，取决于所选网络。');
 const current=()=>owner.getSnapshot()===session&&window.location.hash==='#/orders/create';
 useEffect(()=>{
  const control=new AbortController();
  if(guest){
   const draftMethod=guest.draft?.method;
   const offered=methodOrder.filter(method=>guest.wallet.methods.some(m=>m.method===method)||method===draftMethod);
   setMethods(offered);
   if(isInvoiceMethod(draftMethod))setSelected([draftMethod]);
   else if(offered.length===1)setSelected(offered);
   return ()=>{control.abort();pending.current?.abort()};
  }
  void owner.workspace(path,control.signal).then(data=>{
   if(control.signal.aborted||owner.getSnapshot()!==session)return;
   if(data&&typeof data==='object'&&'methods' in data&&Array.isArray(data.methods)){
    const offered=data.methods;
    setLocalConfirmation(!direct&&'local_confirmation' in data&&data.local_confirmation===true);
    if(!direct&&'host' in data&&typeof data.host==='string'&&/^[a-z0-9.-]+$/.test(data.host)){setOrigin('https://'+data.host);pinHost(data.host);}
    if(direct&&'checkout' in data&&typeof data.checkout==='string'&&/^https:\/\/[a-z0-9.-]+$/.test(data.checkout)){
     setOrigin(data.checkout);
     if('items' in data&&Array.isArray(data.items))records(data.items)
    }
    const allowed=methodOrder.filter(method=>offered.includes(method));
    setMethods(allowed);
    if(allowed.length===1)setSelected(allowed);
   }else setMethods([]);
  },()=>{if(!control.signal.aborted)setMethods([]);});
  return()=>{control.abort();pending.current?.abort();};
 },[owner,session,path,refresh]);
 const [currency,setCurrency]=useState('USD');
 const [quote,quoteResult]=useState<PendingQuote>();
 const method=selected[0];
 const original=originalLinkAmount(amount.replace(',','.'),fiatScale(currency));
 const quoteKey=JSON.stringify([path,currency,amount,selected,open,hook,hookURL,reference,merchant,purpose,minutes,support,direct?addresses:null]);
 const live=quote?.key===quoteKey?quote:undefined;
 const convert=!open&&currency!=='USD';
 useEffect(()=>{
  if(!convert||!method||!original||draft||href)return;
  const control=new AbortController();
  const active=()=>!control.signal.aborted&&owner.getSnapshot()===session;
  const timer=window.setTimeout(()=>{
   const endpoint=direct?'invoice-price':'projects/'+project!.id+'/invoice-price';
   const priceRequest=guest?guest.price(method,currency,original,control.signal):
     owner.workspace(endpoint,control.signal,{currency,method,amount:original,for_link:true});
   priceRequest.then(result=>{
    const price=result as {currency:string;method:string;amount:string;usd:string;rate:string;ticket:string;bounds?:QuoteLimits};
    if(!price||price.method!==method||price.currency!==currency||price.amount!==original||
     typeof price.usd!=='string'||!exactLinkUSD.test(price.usd)||!invoiceIntent('payment-link',price.usd)||
     typeof price.rate!=='string'||!/^(0|[1-9]\d*)(\.\d+)?$/.test(price.rate)||price.rate.length>150||
     !guest&&(typeof price.ticket!=='string'||price.ticket.length>2048||!/^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]{43}$/.test(price.ticket)))throw Error();
    if(price.bounds&&![price.bounds.minimum,price.bounds.maximum].every(value=>typeof value==='string'&&/^[0-9]{1,29}(?:[.][0-9]{1,3})?$/.test(value)))throw Error();
    if(active())quoteResult({key:quoteKey,bounds:price.bounds,original:price.amount,usd:price.usd,rate:price.rate,ticket:price.ticket});
   }).catch(()=>{if(active())quoteResult({key:quoteKey})});
  },350);
  return ()=>{window.clearTimeout(timer);control.abort()};
 },[quoteKey,owner,session,draft,href,quoteAttempt]);
 const fixed=open?undefined:convert?(live?.confirmed&&(guest||live.ticket)?live.usd:undefined):invoiceIntent('payment-link',amount)?.amount;
 const choices=rateCurrencies.map(code=>({value:code,label:code,detail:new Intl.DisplayNames([lang],{type:'currency'}).of(code),fiat:true,mark:<RateFiatMark code={code}/>}));
 const recipient=guest?.wallet.invoices.find(item=>href?item.checkout_url===href:item.recipient_ref===guest.draft?.recipient_ref);
 const projects=session.directory.kind==='ready'?session.directory.items.filter(p=>p.state==='active'):[];

 const validMinutes=/^[1-9][0-9]{0,3}$/.test(minutes);
 const validReference=direct?/^[a-zA-Z0-9._:-]{1,64}$/.test(reference):
  reference.trim()===reference&&new TextEncoder().encode(reference).length<=128&&!/\p{Cc}/u.test(reference);
 const supportValid=validSupport(support,direct);
 const rule=guest?.wallet.methods.find(m=>m.method===method);
 const demoLimit=rule&&new Intl.NumberFormat(lang,{maximumFractionDigits:2}).format(Number(rule.max_usd));
 const canIssue=!!guest&&!!fixed&&!!method&&selected.length===1&&!open&&!direct&&
  (guest.draft?guest.draft.method===method&&guest.draft.amount_usd===fixed:
   !!rule&&demoInvoiceAmountAllowed(fixed,rule.min_usd,rule.max_usd));
 const ready=guest?canIssue:(hook!=='inherit'||localConfirmation||confirmV2)&&(hook!=='custom'||hookURLValid&&hookKeyValid)&&
  selected.length>0&&(open||fixed!==undefined)&&!!origin&&validMinutes&&validReference&&supportValid&&
  (!direct||hook!=='inherit'&&!!merchant.trim()&&selected.every(m=>addresses[m]?.trim()));
 const submit=async(event:FormEvent<HTMLFormElement>)=>{
  event.preventDefault();
  if(!ready||pending.current||href||!current())return;
  if(guest){
   if(!fixed||!method||!canIssue)return;
   setLoading(true);setFailed(false);setGuestStatus(undefined);
   const control=new AbortController();pending.current=control;
   try{
    const invoice=await guest.issue(method,fixed,control.signal);
    if(current()&&!control.signal.aborted)setHref(invoice.checkout_url);
   }catch(error){
    if(current()&&!control.signal.aborted){
     setFailed(true);setGuestStatus(error instanceof GuestError?error.code??error.status:503);
    }
   }finally{
    if(pending.current===control){pending.current=undefined;if(current()&&!control.signal.aborted)setLoading(false)}
   }
   return;
  }
  const request:Draft=draft??{format:'huetix-paylink-v2',hook:hook==='inherit'&&localConfirmation?'local':hook,request_id:nonce(),
   ...(hook==='custom'?{hook_url:hookURL,hook_key:hookKey}:{}),
   ...(convert&&live?.ticket?{ticket:live.ticket}:{}),
   ...(fixed?{amount:fixed}:{}),...(direct?{merchant:merchant.trim(),reference,purpose:purpose.trim(),minutes:Number(minutes),support,addresses:Object.fromEntries(selected.map(m=>[m,addresses[m].trim()]))}:{host:expectedHost,methods:selected.join(','),minutes,reference,purpose:purpose.trim(),support})};
  setDraft(request);setFailed(false);setLoading(true);
  const control=new AbortController();
  pending.current=control;
  try{
   const data=await owner.workspace(path,control.signal,request);
   if(!current()||control.signal.aborted)return;
   const url=data&&typeof data==='object'&&'checkout_url' in data&&typeof data.checkout_url==='string'?new URL(data.checkout_url):undefined;
   if(!url||url.origin!==origin||url.href!==origin+url.pathname||!/^\/pay\/link\/[0-9a-f]{64}$/.test(url.pathname))throw new Error('invalid payment link');
   setHref(url.href);setDraft(undefined);setHookKey('');
  }catch{
   if(!control.signal.aborted&&current())setFailed(true);
  }finally{
   if(pending.current===control){pending.current=undefined;if(!control.signal.aborted&&current())setLoading(false);}
  }
 };
 const locked=loading||draft!==undefined||href!==undefined||!!guest?.draft;
 const restricted=!!guest||locked;
 const guestRetryHint=()=>{
  if(guestStatus===429)return label('Достигнут лимит. Повторите позже.','Limit reached. Try again later.','已达上限，请稍后重试。');
  if(guestStatus===403)return t.unavailable;
  if(guestStatus==='payment_not_ready'){
   if(method==='tron.trx')return label(
    'TRX в демо пока недоступен. Для счёта TRX нужен свежий курс TRX/USD. Повторите позже с той же суммой.',
    'TRX is unavailable in the demo for now. TRX invoices need a recent TRX/USD rate. Try again later with the same amount.',
    '演示中暂时无法使用 TRX。开具 TRX 账单需要近期的 TRX/USD 汇率，请稍后按原金额重试。');
   return label(
    'Этот способ оплаты в демо пока недоступен. Повторите позже с той же суммой.',
    'This payment method is unavailable in the demo for now. Try again later with the same amount.',
    '演示中暂时无法使用此付款方式，请稍后按原金额重试。');
  }
  if(guest?.draft)return label(
   'Создание ссылки не подтверждено. Нажмите «Проверить снова», чтобы повторить тот же запрос.',
   'The payment link is unconfirmed. Select “Try again” to repeat the same request.',
   '尚未确认付款链接是否已创建。请点击“重试”以重新提交原请求。');
  return t.error;
 };
 const visibleHref=current()?href:undefined;
 const selectedSummary=!guest&&methods?.length&&selected.length===methods.length?label('Все доступные','All available','全部可用')+' · '+selected.length:
  selected.length>1?label('Выбрано','Selected','已选')+' · '+selected.length:
  method?methodName(method):label('Не выбрано','None selected','未选择');
 return <form className="manual-form" data-payment-link-form data-guest-link={!!guest||undefined} noValidate onSubmit={submit}>
  <div className="manual-layout">
   <Card className="manual-main manual-form-surface">
    <section className="manual-section manual-basics" aria-labelledby="manual-basics-title">
    <h2 id="manual-basics-title">{label('Основные данные','Details','基本信息')}</h2>
    <div className="manual-basics-grid">
    <div className="manual-field manual-project-field" data-offer-scope>
     <span>{label('Проект','Project','项目')}</span>
     <ProjectPicker projects={projects} value={direct?'none':recipient?.recipient_ref??project!.id} allowNone lang={lang} disabled={restricted} onChange={value=>{
      if(value===(direct?'none':project?.id))return;
      resetWebhook(value==='none'?'none':'inherit');
      if(value!=='none'&&value!==project?.id){owner.selectProject(value);return}
      setDirect(value==='none');setLocalConfirmation(false);pinHost('');setMethods(undefined);setSelected([]);setFailed(false);setOrigin(checkoutOrigin);quoteResult(undefined);
     }}/>
    </div>
    {direct&&<label className="manual-field manual-merchant-field"><span>{label('Получатель','Recipient','收款方')}</span><Input id="manual-merchant" aria-invalid={!!merchant&&!merchant.trim()} name="link-merchant" autoComplete="off" disabled={restricted} value={merchant} maxLength={64} onChange={e=>name(e.target.value)} placeholder={label('Имя или название','Recipient name','收款方名称')}/></label>}
    <div className="manual-amount-field"><label className="manual-field"><span>{label('Сумма счёта','Amount','账单金额')}</span><Input id="manual-amount" aria-describedby={demoLimit?'demo-amount-limit':undefined} aria-invalid={!open&&!!amount&&!original} name="payment-link-amount" placeholder="0.00" inputMode="decimal" maxLength={32} value={open?'':amount} disabled={locked||open} onChange={event=>{quoteResult(undefined);setAmount(event.target.value)}}/></label>
     <div className="manual-currency" data-direct-fiat={direct||undefined} title={currency}><ChoiceSelect showMark={direct} label={label('Валюта','Currency','币种')} lang={lang} value={currency} disabled={locked||open} options={choices} onChange={code=>{quoteResult(undefined);setCurrency(code)}}/>
     </div>{demoLimit&&<small id="demo-amount-limit" className="manual-muted">{label(
      'В демо — до '+demoLimit+' USD. В обычной установке можно выставить счёт на большую сумму.',
      'Demo links are limited to '+demoLimit+' USD. Regular installations support larger amounts.',
      '演示链接最多 '+demoLimit+' USD。正式安装支持更高金额。')}</small>}</div>
    <div className="manual-field manual-external-field">
     <div className="hx-external-label"><label htmlFor="manual-external">{label('Внешний номер заказа','External order reference','外部订单编号')}</label>{!reference&&<button type="button" disabled={restricted} onClick={()=>ref('ORD-'+nonce().slice(0,8).toUpperCase())}>{label('Создать ID','Generate ID','生成编号')}</button>}</div>
     <Input id="manual-external" aria-invalid={!!reference&&!validReference} autoComplete="off" name="link-reference" disabled={restricted} value={reference} placeholder={label('Номер заказа','Order reference','订单编号')} maxLength={direct?64:128} onChange={e=>ref(e.target.value)}/>
     {reference&&!validReference&&<small role="alert">{direct?label('До 64 латинских букв, цифр и знаков . _ : -','Use at most 64 letters, digits or . _ : -','最多 64 个英文字母、数字或 . _ : -'):label('До 128 байт без пробелов по краям и управляющих знаков.','Use at most 128 bytes without outer spaces or control characters.','限 128 字节，不能有首尾空格或控制字符。')}</small>}
    </div>
    <label className="manual-field manual-purpose-field"><span>{label('Назначение','Purpose','用途')}<small>{label('Необязательно','Optional','选填')}</small></span><Input id="manual-purpose" disabled={restricted} value={guest?guestPaymentPurpose[lang]:purpose} maxLength={160} placeholder={label('Назначение платежа','Purpose of payment','付款用途')} onChange={e=>describe(e.target.value)}/></label>
    <div className="manual-field manual-site-hook"><ChoiceSelect lang={lang} label={label('Вебхук','Webhook','回调')} value={hook} disabled={restricted}
     onChange={mode=>{if(mode==='none'||mode==='custom'||mode==='inherit'&&!direct)resetWebhook(mode)}}
     options={[...(direct?[]:[{value:'inherit',label:hookLabels.inherit}]),{value:'custom',label:hookLabels.custom},{value:'none',label:hookLabels.none}]}/>
    </div>
    <label className="manual-field hx-link-duration" title={windowTip}><span>{guest?windowLabel:label('Срок оплаты, мин','Payment window (min)','付款期限（分钟）')}</span>
     <Input id="manual-duration" aria-invalid={!!minutes&&!validMinutes} aria-describedby={guest?undefined:'manual-duration-help'} inputMode="numeric" value={guest?networkWindow:minutes} disabled={restricted} maxLength={guest?undefined:4} onChange={e=>limit(e.target.value)}/>
     {!guest&&<small>{windowTip}</small>}
    </label>
    {hook==='custom'&&<>
     <label className="manual-field manual-url-field"><span>{label('Адрес вебхука','Webhook URL','回调地址')}</span>
      <Input id="manual-hook" name="link-hook-url" type="url" inputMode="url" value={hookURL} maxLength={512} disabled={restricted}
       autoComplete="off" placeholder="https://" aria-invalid={!!hookURL&&!hookURLValid}
       onChange={e=>setHookURL(e.target.value)}/>
      {hookURL&&!hookURLValid&&<small role="alert">{label('Введите HTTPS-адрес без параметров и фрагмента.','Enter an HTTPS URL without a query or fragment.','输入不含查询参数或片段的 HTTPS 地址。')}</small>}
     </label>
     <div className="manual-field manual-url-field">
      <label htmlFor="manual-hook-key">{label('Ключ подписи','Signing key','签名密钥')}</label>
      <div className="hx-offer-signing-key">
       <Input id="manual-hook-key" name="link-hook-key" type="password" aria-invalid={!!hookKey&&!hookKeyValid}
        value={hookKey} maxLength={128} autoComplete="new-password" spellCheck={false} disabled={restricted}
        data-store-secret={hookKey?true:undefined} onChange={e=>setHookKey(e.target.value)}/>
       {hookKeyValid&&!locked&&<CopyValue value={hookKey} lang={lang} label={label('Скопировать ключ подписи','Copy signing key','复制签名密钥')}
        copy={async()=>{if(!current())return false;await navigator.clipboard.writeText(hookKey);return current()}}/>}
       <Button type="button" variant="outline" disabled={restricted} onClick={()=>setHookKey(nonce(32))}><KeyRound size={14}/>
        {label('Сгенерировать','Generate','生成')}</Button>
      </div>
      <small>{label('От 32 до 128 печатных символов ASCII без пробелов. Сохраните ключ на стороне получателя.','Use 32 to 128 printable ASCII characters without spaces. Store the key on the receiver.','使用 32 至 128 个不含空格的可打印 ASCII 字符，并在接收端保存密钥。')}</small>
     </div>
    </>}
    <label className="manual-field manual-url-field hx-offer-wide"><span>{label('Ссылка на поддержку','Support URL','客服链接')}<small>{label('Необязательно','Optional','选填')}</small></span><Input id="manual-support" aria-invalid={!supportValid} type="url" value={support} disabled={restricted} maxLength={512} onChange={e=>help(e.target.value)} placeholder="https://"/>
     {!supportValid&&<small role="alert">{label('Укажите публичный HTTPS-адрес поддержки.','Enter a public HTTPS support URL.','请输入公开的 HTTPS 客服地址。')}</small>}
    </label>
    </div></section>
    <section className="manual-section manual-method-section" aria-labelledby="manual-methods-title">
     <div className="manual-section-head">
      <h2 id="manual-methods-title">{t.methods} <span>· {methods?.length??0}</span></h2>
      <Button type="button" size="sm" variant="ghost" disabled={restricted||!methods?.length} data-toggle-methods
       onClick={()=>{quoteResult(undefined);if(methods)setSelected(methods.length===selected.length?[]:methods)}}>
       {methods?.length&&selected.length===methods.length?label('Снять выбор','Clear selection','清除选择'):label('Выбрать все','Select all','全选')}
      </Button>
     </div>
     {methods===undefined?<p role="status">{t.working}</p>:methods.length===0?<p role="status">{t.unavailable}</p>:<>
      <div className="payment-available-grid" data-mode="edit">
       {methods.map(m=><label key={m} className="payment-choice" data-selected={selected.includes(m)}>
        <img width="26" height="26" alt="" src={icons[m==='ton.gram'?'TON':coin(m)]}/><span><strong>{coin(m)}</strong>
         <small title={network(m)}>{shortNetwork(m)===coin(m)?network(m):shortNetwork(m)}</small></span>
        <input type="checkbox" name="invoice-method" data-method={m} value={m} disabled={locked} checked={selected.includes(m)}
         onChange={event=>{quoteResult(undefined);setSelected(items=>event.target.checked?(guest?[m]:[...items,m]):items.filter(item=>item!==m))}}/>
       </label>)}
      </div>
      {!selected.length&&!guest&&<p role="status" className="hx-method-feedback">{label('Выберите хотя бы один способ оплаты','Choose at least one payment method','请至少选择一种付款方式')}</p>}
      {guest&&<p className="manual-muted" data-demo-method-limit>{label('В демо можно выбрать один способ оплаты. В обычной установке — несколько.','Demo links use one payment method. Regular installations support multiple methods.','演示链接可选一种付款方式，正式安装支持选择多种方式。')}</p>}
      {direct&&selected.map(m=>{
       const key='address-'+m,display=methodName(m),value=addresses[m]??'';
       const source=selected.find(item=>item!==m&&network(item)===network(m)&&addresses[item]?.trim());
       return <div key={m} className="manual-field manual-address">
        <div className="hx-external-label">
         <label htmlFor={key}>{label('Адрес получения','Recipient address','收款地址')} · {display}</label>
         {source&&!value&&<button type="button" disabled={locked} onClick={()=>wallets({...addresses,[m]:addresses[source]})}>{label('Как у','Same as','使用相同地址')} {coin(source)}</button>}
        </div>
        <div className="manual-recipient">
         <Input id={key} maxLength={128} value={value} autoComplete="off" spellCheck={false} name={'link-'+m} placeholder={network(m)}
          disabled={locked} onChange={e=>wallets({...addresses,[m]:e.target.value.trim()})}/>
         {value&&<Dialog>
          <DialogTrigger render={<Button type="button" variant="ghost" size="icon-sm" aria-label={label('Показать адрес','Show address','查看地址')+' · '+display}/>}>
           <Expand size={15}/>
          </DialogTrigger>
          <DialogPopup closeProps={{'aria-label':label('Закрыть','Close','关闭')}}>
           <DialogTitle>{display}</DialogTitle><code className="break-all" dir="ltr">{value}</code>
          </DialogPopup>
         </Dialog>}
        </div>
       </div>
      })}
      {direct&&!!selected.length&&<p className="manual-muted">{label('Используйте свободные адреса. Huetix закрепит их за разовыми ссылками.','Use unassigned addresses. These remain dedicated to direct links.','请使用未分配的地址，这些地址将用于一次性链接。')}</p>}
     </>}
    </section>
    <section className="manual-section" aria-labelledby="link-options">
     <h2 id="link-options" tabIndex={-1}>{label('Параметры ссылки','Link settings','链接设置')}</h2>
    <ChoiceSelect lang={lang} label={label('Тип ссылки','Link type','链接类型')} disabled={restricted} value={open?'open':'fixed'} onChange={value=>{setOpen(value==='open');setCurrency('USD');quoteResult(undefined)}} options={[{value:'fixed',label:t.fixed},{value:'open',label:t.open}]}/>
     {!guest&&<p className="manual-muted" id="manual-duration-help">{windowTip}</p>}
    {convert&&amount&&<div className="manual-field hx-offer-quote">
     {!method?<p>{label('Выберите способ оплаты','Select a payment method','选择付款方式')}</p>:
      !original?<p role="alert">{label('Проверьте сумму для выбранной валюты.','Check the amount for the selected currency.','检查所选币种的金额。')}</p>:
      !live?<p role="status">{t.working}</p>:
      live.usd?<><div className="hx-offer-row"><span>{label('Исходная цена','Original price','原价')}</span><strong>{live.original} {currency}</strong></div>
       <div className="hx-offer-row"><span>{label('Курс','Rate','汇率')}</span><strong>1 {invoiceMethods[method].split(' · ')[0]} = {live.rate} {currency}</strong></div>
       <div className="hx-offer-row"><span>{label('Сеть котировки','Quote network','报价网络')}</span><strong>{network(method)}</strong></div>
       <label className="owner-check"><input type="checkbox" name="accept-link-price" disabled={locked} checked={!!live.confirmed}
        onChange={event=>quoteResult({...live,confirmed:event.target.checked})}/>
        {label('Подтверждаю цену','Confirm price','确认价格')} {live.original} {currency} ≈ {live.usd} USD</label></>:
      <p role="alert">{label('Проверьте сумму и курс для выбранной валюты','Check the amount and rate for the selected currency','检查所选币种的金额和汇率。')}</p>}
     {live&&!locked&&<Button type="button" variant="ghost" size="sm" onClick={()=>{quoteResult(undefined);requestQuote(n=>n+1)}}>
      <RefreshCw size={14}/>{label('Обновить курс','Refresh quote','刷新汇率')}</Button>}
    </div>}
    {!visibleHref&&hook==='inherit'&&!localConfirmation&&<label className="owner-check"><input type="checkbox" name="accept-paylink-v2" disabled={locked} checked={confirmV2} onChange={event=>setConfirmV2(event.target.checked)}/>
     {label('Получатель проекта поддерживает новый формат и подпись вебхука Huetix Paylink v2','The project endpoint supports the new Huetix Paylink v2 webhook format and signature','项目接收端支持新版 Huetix Paylink v2 回调格式和签名')}</label>}
    {hook==='custom'&&<p className="manual-muted">{label('Формат вебхука и подписи — Huetix Paylink v2','Webhook format and signature use Huetix Paylink v2','回调格式与签名使用 Huetix Paylink v2')}</p>}
    </section>
    {direct&&!!history.length&&<section className="manual-section"><h2>{label('Разовые ссылки','Recent one-time links','最近的一次性链接')}</h2>{history.map(item=>item.url.startsWith(origin+'/pay/link/')&&<a key={item.url} href={item.url} rel="noreferrer" target="_blank" className="hx-offer-row"><span>{item.reference} · {item.merchant}</span><span>{item.amount&&item.amount+' USD · '}{oneTimeLinkStatus(item.status,lang)}</span></a>)}</section>}
   </Card>
   <aside className="manual-side" aria-labelledby="manual-summary-title">
   <Card className="manual-card manual-summary">
    <h2 id="manual-summary-title">{label('Итог заказа','Summary','订单摘要')}</h2>
    <div className="manual-total">{open?'USD':amount||'—'} {!open&&<span>{currency}</span>}</div>
    <span className="manual-muted">{direct?merchant||noProject:recipient?.recipient??project?.name}</span>
    <dl className="manual-summary-facts">
     <div><dt>{t.methods}</dt><dd>{selectedSummary}</dd></div>
     {guest&&<div><dt>{label('Назначение','Purpose','用途')}</dt><dd>{guestPaymentPurpose[lang]}</dd></div>}
    {convert&&live?.usd&&method&&<>
      <div><dt>{label('Курс','Rate','汇率')}</dt><dd>1 {coin(method)} = {live.rate} {currency}</dd></div>
      {live.bounds?<div><dt>{label('Диапазон сумм','Invoice limits','账单金额范围')}</dt><dd>{live.bounds.minimum} – {live.bounds.maximum} {currency}</dd></div>:
       <div><dt>{label('Эквивалент','Equivalent','等值')}</dt><dd>{live.usd} USD</dd></div>}
     </>}
     <div><dt>{label('Вебхук','Webhook','回调')}</dt><dd>{hookLabels[hook]}</dd></div>
     <div title={windowTip}><dt>{windowLabel}</dt><dd>{guest?networkWindow:minutes+' '+label('мин','min','分钟')}</dd></div>
    </dl>
    {!locked&&!ready&&((hook==='inherit'&&!localConfirmation&&!confirmV2)||(convert&&!live?.confirmed))&&<Button type="button" size="sm" variant="link" onClick={()=>document.getElementById('link-options')?.focus()}>
     {label('Проверить условия','Review terms','查看条款')}
    </Button>}
    {open&&<p className="manual-muted">{t.open}</p>}
    {visibleHref?<><label className="manual-field"><span>{t.link}</span><Input name="payment-link-url" readOnly value={visibleHref} onFocus={event=>event.target.select()}/></label>
     <div className="manual-outcome-actions">
      <CopyValue value={visibleHref} label={t.copy} lang={lang} copy={async()=>{if(!current())return false;await navigator.clipboard.writeText(visibleHref);return current();}}/>
      <Button type="button" variant="outline" onClick={()=>{if(current())window.location.assign(visibleHref);}}>{t.checkout}<ArrowRight/></Button>
     </div></>:<Button type="submit" size="lg" className="manual-create" disabled={!ready||loading}><Link2/>{failed?t.retry:t.title}</Button>}
    {loading&&<p role="status">{t.working}</p>}
    {guest&&rule&&fixed&&!canIssue&&!locked&&<p role="alert" className="manual-error">{label('Сумма вне диапазона','Amount outside limits','金额超出范围')}</p>}
    {guest&&failed&&<p role="alert" className="manual-error">{guestRetryHint()}</p>}
     {!guest&&failed&&<><p role="alert" className="manual-error">{t.error} {direct&&label('Проверьте адреса и подключение сети.','Check recipient addresses and network settings.','请检查收款地址和网络连接。')}</p><Button type="button" variant="outline" onClick={()=>{setFailed(false);setDraft(undefined);setMethods(undefined);setLocalConfirmation(false);setSelected([]);pinHost("");setOrigin(checkoutOrigin);quoteResult(undefined);setHookKey('');reload(n=>n+1)}}>{label('Изменить параметры','Edit details','修改信息')}</Button></>}
   </Card>
   </aside>
  </div>
  {(onInvoice||guest)&&<Button className="mt-3" type="button" variant="outline" data-ordinary-invoice-mode disabled={!!guest||!!draft} onClick={onInvoice}>
   {label('Создать счёт','Create invoice','创建账单')}
  </Button>}
 </form>;
}
