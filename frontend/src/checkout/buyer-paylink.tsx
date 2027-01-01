import {buyerLanguage,readBuyerAppearance,saveBuyerAppearance} from './chosen-language';
import {Picture} from '../checkout-contact';
import {ChoiceSelect} from '../choice-select';
import {methodLabels} from '../payment-methods-i18n';
import icons from '../coin-icons';
import '../payment-methods.css';
import {useEffect,useRef,useState,type FormEvent} from 'react';
import {ArrowRight,Languages,Moon,Sun} from 'lucide-react';
import {PublicSourceLinks} from '../public-source-links';
import {BrandMark} from '../brand-mark';
import {Button} from '../registry/ui/button';
import {Card} from '../registry/ui/card';
import {OpenAmountFields} from './open-amount';
import {Menu,MenuTrigger,MenuPopup,MenuItem} from '../registry/ui/menu';
import {languageNames,type Lang} from '../i18n';
import {visitorLocale} from '../locale';
import {invoiceMethods,isInvoiceMethod,type InvoiceMethod} from '../ordinary-invoice-wire';
import {tr} from './copy';
import {decodePayLinkQuote,exactLinkUSD,type PayLinkQuote} from './paylink-quote';
import './paylink.css';

const coinNames:Record<string,string>={USDT:'Tether',USDC:'USD Coin',GRAM:'Toncoin',TRX:'TRON',ETH:'Ethereum',BTC:'Bitcoin',LTC:'Litecoin'};
const standards:Record<string,string>={BSC:'BEP-20',Ethereum:'ERC-20',TRON:'TRC-20'};
const networkIcons:Record<string,string>={TRON:'TRX',Ethereum:'ETH',BSC:'BNB',Bitcoin:'BTC',Litecoin:'LTC',TON:'TON'};
const exactUSD=exactLinkUSD;
const checkoutPath=/^\/pay\/checkout\/[A-Za-z0-9]{18}$/;
const languages:Lang[]=['ru','en','zh-Hans'];

export function payLinkID(location:Location) {
 return !location.search&&!location.hash?/^\/pay\/link\/([0-9a-f]{64})$/.exec(location.pathname)?.[1]:undefined;
}

function normalizeUSD(input:string) {
 const normalized=input.replace(',','.');
 if(!/^(0|[1-9][0-9]{0,28})(?:\.[0-9]{1,2})?$/.test(normalized)||!/[1-9]/.test(normalized))return;
 const [whole,decimal='']=normalized.split('.');
 return whole+'.'+decimal.padEnd(2,'0');
}

type Offer={
 available_methods?:InvoiceMethod[];
 quote?:PayLinkQuote;logo?:string;accent?:string;language?:string;purpose?:string;reference?:string;support?:string;merchant:string;methods:InvoiceMethod[];amount:string|null;selected_method:InvoiceMethod|null;selected_amount:string|null;checkout_path:string|null;
};
function offerView(data:unknown):Offer|undefined {
 if(!data||typeof data!=='object')return;
 const row=data as Partial<Offer>;
 for(const value of [row.logo,row.accent,row.language,row.purpose,row.reference,row.support]){
  if(value!==undefined&&typeof value!=='string')return;
 }
 if(typeof row.merchant!=='string'||!Array.isArray(row.methods)||row.methods.length<1||row.methods.length>12||!row.methods.every(isInvoiceMethod)||
  (row.amount!==null&&(typeof row.amount!=='string'||!exactUSD.test(row.amount)))||
  (row.selected_method!==null&&(!isInvoiceMethod(row.selected_method)||!row.methods.includes(row.selected_method)))||
  (row.selected_amount!==null&&(typeof row.selected_amount!=='string'||!exactUSD.test(row.selected_amount)))||
  (row.selected_method===null)!==(row.selected_amount===null)||
  (row.checkout_path!==null&&(typeof row.checkout_path!=='string'||!checkoutPath.test(row.checkout_path)||row.selected_method===null)))return;
 // The saved methods also bind the quote reference. Availability can
 // narrow a new selection without mutating that contract or a replay.
 const saved=row.methods,available=row.available_methods;
 if(new Set(saved).size!==saved.length)return;
 if(available!==undefined&&(row.selected_method!==null||!Array.isArray(available)||
    available.length>saved.length||new Set(available).size!==available.length||
    available.some(m=>!saved.includes(m))))return;
 if(row.quote!==undefined){
  if(typeof row.amount!=='string'||(row.selected_amount!==null&&row.selected_amount!==row.amount))return;
  const quote=decodePayLinkQuote(row.quote,row.amount);
  if(!quote||quote.method!==''&&!row.methods.includes(quote.method))return;
  return {...row,quote} as Offer;
 }
 return row as Offer;
}

async function exchange(id:string,signal:AbortSignal,body?:{method:InvoiceMethod;amount?:string}) {
 const control=new AbortController();
 const abort=()=>control.abort();
 if(signal.aborted)abort();
 signal.addEventListener('abort',abort,{once:true});
 const timeout=window.setTimeout(abort,20_000);
 try{
  const response=await fetch('/api/portal/paylinks/'+id,{
   method:body?'POST':'GET',mode:'same-origin',credentials:'omit',cache:'no-store',redirect:'error',
   headers:{Accept:'application/json',...(body?{'Content-Type':'application/json'}:{})},
   body:body?JSON.stringify(body):undefined,signal:control.signal,
  });
  const {status}=response;
  if(status!==200&&(status!==503||!body))return {status};
  const envelope:unknown=await response.json();
  if(!envelope||typeof envelope!=='object'||!('code' in envelope)||envelope.code!==status)return {status};
  if(status===503){
   const error='error' in envelope?envelope.error:undefined;
   return {status,notReady:!!error&&typeof error==='object'&&'code' in error&&error.code==='payment_not_ready'};
  }
  return {status,data:'data' in envelope?envelope.data:undefined};
 }catch{
  return {status:0};
 }finally{
  window.clearTimeout(timeout);signal.removeEventListener('abort',abort);
 }
}

export function BuyerPayLink({id,onOpenAmount}:{id:string;onOpenAmount?:(path:string)=>void}) {
 const [{language,dark},setAppearance]=useState(readBuyerAppearance);
 const [offer,setOffer]=useState<Offer>(), [loading,setLoading]=useState(true), [pending,setPending]=useState(false);
 const [error,setError]=useState<'missing'|'expired'|'load'>();
 const [issue,setIssue]=useState<{method:InvoiceMethod;notReady:boolean}>();
 const [needsRead,setNeedsRead]=useState(false);
 const [coinChoice,setCoin]=useState(''), [networkChoice,setNetwork]=useState(''), [input,setInput]=useState('');
 const [refresh,setRefresh]=useState(0);
 const submission=useRef<AbortController|undefined>(undefined);
 const attemptedLink=useRef<string|undefined>(undefined);
 const lang=buyerLanguage(language,offer?.language,visitorLocale());
 const chosen=language!==undefined;
 const t=(ru:string,en:string,zh:string)=>tr(lang,ru,en,zh);
 const title=t('Выберите способ оплаты','Choose a payment method','选择付款方式');

 useEffect(()=>{
  document.documentElement.lang=lang;
  document.documentElement.classList.toggle('dark',dark);
  document.querySelector('meta[name=theme-color]')?.setAttribute('content',dark?'#171717':'#fafafa');
  document.title='Huetix · '+title;
  saveBuyerAppearance(lang,dark,chosen);
 },[lang,dark,title,chosen]);

 const terminalError=error==='missing'||error==='expired';
 const canRecheck=terminalError&&attemptedLink.current===id;
 const openCheckout=(path:string,inlineOpenAmount:boolean)=>{
  attemptedLink.current=undefined;
  if(inlineOpenAmount&&offer?.amount===null&&onOpenAmount)onOpenAmount(path);
  else window.location.replace(path);
 };
 const readOffer=async(signal:AbortSignal,inlineOpenAmount=false)=>{
  const {status,data}=await exchange(id,signal);
  if(signal.aborted)return;
  const current=offerView(data);
  const attempted=attemptedLink.current===id;
  if(status===404||status===410){
   // An earlier POST can still commit regardless of how the latest one
   // answered. Keep the draft for an explicit GET after any attempt.
   if(!attempted){setOffer(undefined);setIssue(undefined);}
   setNeedsRead(attempted);setError(status===404?'missing':'expired');
  }else if(current?.checkout_path){
   openCheckout(current.checkout_path,inlineOpenAmount);
  }else if(current){
   setOffer(current);setNeedsRead(false);setError(undefined);
  }else if(attempted){
   setNeedsRead(true);
  }else{
   setOffer(undefined);setError('load');
  }
 };

 useEffect(()=>{
  const control=new AbortController();
  void readOffer(control.signal,canRecheck)
   .finally(()=>{if(!control.signal.aborted)setLoading(false);});
  return()=>{control.abort();submission.current?.abort();};
 },[id,refresh]);

 const offered=offer?.available_methods??offer?.methods??[];
 // Keep the attempted choice in the form if availability changed. It can
 // be checked again, but only the current offer can permit another POST.
 const unavailableDraft=issue&&!offer?.selected_method&&offer?.methods.includes(issue.method)&&!offered.includes(issue.method)?issue.method:undefined;
 const choices:InvoiceMethod[]=unavailableDraft?[...offered,unavailableDraft]:offered;
 const methods=choices.map(method=>{
  const [coin,network]=invoiceMethods[method].split(' · ');
  return {method,coin,network};
 });
 const coins=Array.from(new Set(methods.map(({coin})=>coin)));
 const coin=coins.length===1?coins[0]:coins.includes(coinChoice)?coinChoice:'';
 const networks=methods.filter(method=>method.coin===coin);
 const openAmount=offer?.amount===null;
 const candidate=offer?.selected_method??(openAmount?(methods.find(item=>item.method===networkChoice)??methods[0])?.method:
  networks.length===1?networks[0].method:
  networks.find(item=>item.method===networkChoice)?.method);
 const method=isInvoiceMethod(candidate)?candidate:undefined;
 const USD=offer?.selected_amount??offer?.amount??normalizeUSD(input);
 const busy=loading||pending;
 const checkOnly=needsRead||!!method&&!offered.includes(method);
 const refreshOffer=()=>{setLoading(true);if(!canRecheck)setError(undefined);setRefresh(count=>count+1);};
 const submit=async(event:FormEvent<HTMLFormElement>)=>{
  event.preventDefault();
  if(!offer||!method||!USD||busy||terminalError||checkOnly||submission.current)return;
  const control=new AbortController();
  submission.current=control;attemptedLink.current=id;setPending(true);setIssue(undefined);
  setCoin(invoiceMethods[method].split(' · ')[0]);setNetwork(method);
  try{
   const {status,data,notReady}=await exchange(id,control.signal,{method,...(offer.amount===null?{amount:USD}:{})});
   if(control.signal.aborted)return;
   const path=data&&typeof data==='object'&&'checkout_path' in data?data.checkout_path:undefined;
   if(status===200&&typeof path==='string'&&checkoutPath.test(path)){
    openCheckout(path,true);
    return;
   }
   setIssue({method,notReady:!!notReady});
   // Even a typed refusal can race an invoice from another request. Read
   // one authoritative snapshot before enabling any manual retry.
   await readOffer(control.signal,true);
  }finally{
   if(submission.current===control){submission.current=undefined;if(!control.signal.aborted)setPending(false);}
  }
 };
 const issueMessage=issue&&(issue.notReady&&(!offer?.selected_method||offer.selected_method===issue.method)?t(
  `Способ оплаты «${invoiceMethods[issue.method]}» временно недоступен. Попробуйте позже.`,
  `${invoiceMethods[issue.method]} is temporarily unavailable. Please try again shortly.`,
  `${invoiceMethods[issue.method]} 暂时无法付款，请稍后重试。`,
 ):t('Не удалось подтвердить готовность реквизитов. Повторите попытку.','Could not confirm that payment details are ready. Please try again.','无法确认付款信息是否已生成，请重试。'));
 const checkLabel=t('Проверить ссылку','Check payment link','检查付款链接');
 const m=methodLabels[lang];

 return <main className="checkout-page payment-methods-page"><div className="checkout-shell">
  <header className="checkout-header">
   <div className="brand"><BrandMark/><span>Huetix</span></div>
   <div className="checkout-controls">
    <Button variant="ghost" size="icon" aria-label={t('Изменить тему','Change theme','切换主题')} onClick={()=>setAppearance(prev=>({...prev,dark:!prev.dark}))}>{dark?<Sun/>:<Moon/>}</Button>
    <Menu><MenuTrigger render={<Button variant="ghost" size="icon" aria-label={t('Язык','Language','语言')}/> }><Languages/></MenuTrigger>
     <MenuPopup align="end">{languages.map(item=><MenuItem key={item} onClick={()=>setAppearance(prev=>({...prev,language:item}))}>{languageNames[item]}</MenuItem>)}</MenuPopup>
    </Menu>
   </div>
  </header>
  <Card className="checkout-card payment-methods-card" data-checkout-accent={offer?.accent} aria-labelledby="method-merchant">
   <h1 id="method-merchant" className="checkout-merchant hx-checkout-identity">{offer?.logo&&<Picture value={offer.logo}/>}<span>{offer?.merchant||title}</span></h1>
   {offer&&!openAmount&&<div className="methods-invoice">
    {(offer.amount||offer.selected_amount)&&<strong className="paylink-total" data-link-original-price={offer.quote?.currency}>
     {offer.quote?.amount??USD}<span className="invoice-unit"> {offer.quote?.currency??'USD'}</span></strong>}
    {offer.quote&&offer.quote.currency!=='USD'&&<span data-link-usd-equivalent>
     {t('Эквивалент','Equivalent','等值')} · {offer.quote.usd} USD</span>}
    {(offer.purpose||offer.reference)&&<span>{offer.purpose||'#'+offer.reference}</span>}
   </div>}
   {loading&&!offer?<p role="status">{t('Загружаем условия оплаты…','Loading payment options…','正在加载付款选项…')}</p>:
    !terminalError&&offer&&!choices.length?<div className="paylink-fields" data-payment-paused role="status">
     <p>{t('Сейчас нет доступных способов оплаты.','No payment methods are currently available.','暂无可用付款方式。')}</p>
     <Button type="button" variant="outline" disabled={busy} onClick={refreshOffer}>{t('Повторить','Try again','重试')}</Button>
    </div>:
    !terminalError&&offer&&openAmount&&method?<section className="methods-body offer-standalone" aria-labelledby="offer-title">
     <h2 id="offer-title">{t('Свободная сумма','Open amount','自定金额')}</h2>
     {(offer.purpose||offer.reference)&&<span>{offer.purpose||'#'+offer.reference}</span>}
     <form className="payment-offer-offer-form" data-buyer-paylink noValidate onSubmit={submit}>
      <OpenAmountFields lang={lang} amount={offer.selected_amount??input} method={method} methods={choices} disabled={busy}
       change={offer.selected_method?undefined:(amount,choice)=>{setInput(amount);setNetwork(choice);if(choice!==method&&!needsRead)setIssue(undefined)}}
       invalid={!!input&&!USD}/>
      {input&&!USD&&<p className="nr-error" role="alert">{t('Введите положительную сумму с точностью до цента','Enter a positive amount to the nearest cent','请输入正数金额，最多两位小数')}</p>}
      {issueMessage&&<p className="nr-error" role="alert">{issueMessage}</p>}
      {USD&&!offer.selected_method&&<p className="method-choice-note">{t('Сумму и способ оплаты можно выбрать только один раз.','The amount and payment method cannot be changed after confirming.','确认后无法更改金额或付款方式。')}</p>}
      <Button type={checkOnly?'button':'submit'} data-continue-method onClick={checkOnly?refreshOffer:undefined} disabled={busy||!checkOnly&&!USD} loading={busy}>{checkOnly?checkLabel:issue?m.retry:t('Получить реквизиты','Get payment details','获取付款信息')}<ArrowRight size={15}/></Button>
     </form>
     {offer.support?.startsWith('https://')&&<a className="overview-support-link" target="_blank" rel="noopener noreferrer" href={offer.support}>{t('Поддержка','Support','支持')}</a>}
    </section>:!terminalError&&offer?<form className="methods-body" data-buyer-paylink aria-labelledby="method-title" noValidate onSubmit={submit}>
     <h2 id="method-title" tabIndex={-1}>{m.title}</h2>
     {offer.selected_method?<p>{invoiceMethods[offer.selected_method]}</p>:<div className="pricing-method-selects">
      <ChoiceSelect label={m.coin} placeholder={m.chooseCoin} lang={lang} value={coin??''} disabled={busy} onChange={value=>{if(value!==coin){setCoin(value);setNetwork('');if(!needsRead)setIssue(undefined)}}} options={coins.map(asset=>({value:asset,label:asset,detail:coinNames[asset],icon:icons[asset==='GRAM'?'TON':asset]}))}/>
      <ChoiceSelect label={m.network} placeholder={m.chooseNetwork} lang={lang} value={method??''} disabled={!coin||busy} onChange={value=>{setNetwork(value);if(value!==method&&!needsRead)setIssue(undefined)}} options={networks.map(item=>({value:item.method,label:item.network==='BSC'?'BNB Smart Chain':item.network,detail:['USDT','USDC'].includes(item.coin)?standards[item.network]:item.network==='BSC'?'BSC':undefined,icon:icons[networkIcons[item.network]]}))}/>
     </div>}
     <div className="method-continue">
      <span className="sr-only" aria-live="polite">{method&&m.selection+' · '+invoiceMethods[method]}</span>
      {issueMessage?<p role="alert" className="method-choice-note nr-error">{issueMessage}</p>:
       method&&<p id="method-choice-note" className="method-choice-note">{t('Монету и сеть можно выбрать только один раз.','You cannot change the coin or network after confirming.','确认后无法更改币种和网络。')}</p>}
      <Button type={checkOnly?'button':'submit'} data-continue-method size="lg" onClick={checkOnly?refreshOffer:undefined} loading={busy} disabled={busy||!checkOnly&&(!method||!USD)} aria-describedby={method&&!issue?'method-choice-note':undefined}>{checkOnly?checkLabel:issue?m.retry:!method?m.continue:t('Подтвердить способ','Confirm payment method','确认付款方式')}<ArrowRight/></Button>
     </div>
     {offer.support?.startsWith('https://')&&<a className="overview-support-link" target="_blank" rel="noopener noreferrer" href={offer.support}>{t('Поддержка','Support','支持')}</a>}
    </form>:<div className="paylink-fields" role="status">
     <p>{error==='expired'?t('Срок действия ссылки истёк.','This payment link has expired.','付款链接已过期。'):t('Ссылка сейчас недоступна.','This payment link is unavailable.','付款链接暂不可用。')}</p>
     {canRecheck&&<Button type="button" variant="outline" loading={loading} onClick={refreshOffer}>{checkLabel}</Button>}
     {error==='load'&&<Button variant="outline" onClick={refreshOffer}>{t('Повторить','Try again','重试')}</Button>}
    </div>}
  </Card>
  <footer className="checkout-footer"><span title={tr(lang,'Huetix проходит бета-тестирование. Возможны ошибки.','Huetix is in beta. You may encounter bugs.','Huetix 仍处于测试阶段，可能存在问题。')}>Powered by Huetix · {tr(lang,'Бета','Beta','测试版')}</span><PublicSourceLinks lang={lang}/></footer>
 </div></main>;
}
