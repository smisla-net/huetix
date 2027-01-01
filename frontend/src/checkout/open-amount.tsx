import {useEffect,useRef,useState,type ReactNode} from 'react';
import {Check,ChevronDown,Copy,ScanLine} from 'lucide-react';
import {Button} from '../registry/ui/button';
import {Input} from '../registry/ui/input';
import {ChainReference} from '../chain-reference';
import {ChoiceSelect} from '../choice-select';
import icons from '../coin-icons';
import type {Lang} from '../i18n';
import {invoiceMethods,isInvoiceMethod,type InvoiceMethod} from '../ordinary-invoice-wire';
import {addressQrCaption,tr} from './copy';
import {InvoiceQr} from './invoice-qr';
import type {Terms} from './invoice';

function options(methods:InvoiceMethod[]){
 return methods.map(value=>{
  const label=invoiceMethods[value],coin=label.split(' · ')[0];
  return {value,label,icon:icons[coin==='GRAM'?'TON':coin]};
 });
}

export function OpenAmountFields({lang,amount,method,methods,change,disabled,invalid,details}:{
 lang:Lang;amount:string;method:InvoiceMethod;methods:InvoiceMethod[];
 change?:(amount:string,method:InvoiceMethod)=>void;disabled?:boolean;invalid?:boolean;details?:()=>void;
}){
 const label=tr(lang,'Способ оплаты','Payment method','付款方式');
 const choices=options(methods);
 return <>
  <label>{tr(lang,'Сумма в USD','Amount in USD','美元金额')}
   <Input value={amount} readOnly={!change} disabled={disabled} aria-invalid={!!invalid} inputMode="decimal" maxLength={32} placeholder="0.00" required
    onChange={e=>change?.(e.target.value.trim().replace(',','.'),method)}/>
  </label>
  {details?<div className="choice-select">
   <span className="pricing-field-label">{label}</span>
   <Button type="button" variant="outline" className="choice-select-trigger" data-open-invoice onClick={details}
    title={tr(lang,'Открыть счёт','Open invoice','打开账单')} aria-label={tr(lang,'Открыть счёт','Open invoice','打开账单')+' · '+choices[0].label}>
    <img src={choices[0].icon} alt="" width={24} height={24}/><span>{choices[0].label}</span><ChevronDown size={16}/>
   </Button>
  </div>:<ChoiceSelect lang={lang} label={label} value={method} disabled={disabled||!change}
   options={choices} onChange={value=>{if(isInvoiceMethod(value))change?.(amount,value)}}/>}
 </>;
}

type CopyKind='address'|'amount'|'comment';
// The link is single-use. Only a verified invoice can supply these rows.
// The editable draft and the link itself are never a source of payment data.
export function IssuedOpenAmount({lang,usd,purpose,terms,payload,copy,copied,beginCopy,details,heading,children,addressHint}:{
 lang:Lang;usd:string;purpose?:string;addressHint?:string;terms:Terms;payload:string;copy:(kind:CopyKind)=>void;copied:CopyKind|null;beginCopy:()=>((()=>boolean)|undefined);details:()=>void;heading:ReactNode;children:ReactNode;
}){
 const t=(ru:string,en:string,zh:string)=>tr(lang,ru,en,zh);
 const [showQr,setShowQr]=useState(false);
 const square=useRef<HTMLDivElement>(null);
 useEffect(()=>{if(showQr)square.current?.scrollIntoView({block:'nearest'})},[showQr]);
 const copyButton=(kind:CopyKind,label:string)=><Button type="button" data-copy={kind} className="pricing-copy" size="icon-sm" variant="ghost" aria-label={label} title={label} onClick={()=>copy(kind)}>{copied===kind?<Check size={16}/>:<Copy size={16}/>}</Button>;
 const network=invoiceMethods[terms.method].split(' · ')[1];
 const addressOnly=payload===terms.address;
 // The open-amount summary omits trailing decimal zeros. Copy and QR use
 // the exact issued strings, including all non-zero allocation digits.
 const amount=terms.amount.replace(/\.0+$/,'').replace(/(\.\d*[1-9])0+$/,'$1');
 return <section className="methods-body offer-standalone" aria-labelledby="offer-title">
  <h2 id="offer-title">{t('Свободная сумма','Open amount','自定金额')}</h2>
  {purpose&&<span className="break-words">{purpose}</span>}
  <div className="payment-offer-offer-form" data-issued-open-amount>
   <OpenAmountFields lang={lang} amount={usd} method={terms.method} methods={[terms.method]} details={details}/>
  </div>
  <section className="payment-offer-offer-records" aria-live="polite">
   <h3 className="open-amount-heading"><span>{t('Реквизиты','Payment details','付款详情')}</span>{heading}</h3>
   <dl className="payment-offer-facts">
    <div><dt>{t('Исходная сумма','Invoice amount','账单金额')}</dt><dd>{usd} USD</dd></div>
    <div><dt>{t('К оплате','Asset amount','付款金额')}</dt><dd><strong>{amount} {terms.coin}{terms.coin!==network&&<span> · {network}</span>}</strong>{copyButton('amount',t('Скопировать сумму','Copy amount','复制金额'))}</dd></div>
    <div><dt>{t('Адрес','Address','地址')}</dt><dd><code data-issued-address><ChainReference value={terms.address} network={terms.network} lang={lang} hideExplorer beginCopy={beginCopy}/></code>{copyButton('address',t('Скопировать адрес','Copy address','复制地址'))}</dd></div>
    {terms.memo&&<div><dt>{t('Обязательный комментарий','Required memo','必填备注')}</dt><dd><span>{terms.memo}</span>{copyButton('comment',t('Скопировать комментарий','Copy memo','复制备注'))}</dd></div>}
    <div><dt>{t('Время выдачи','Issued at','签发时间')}</dt><dd>{new Intl.DateTimeFormat(lang,{hour:'2-digit',minute:'2-digit',second:'2-digit',timeZone:'UTC'}).format(new Date(terms.created))} UTC</dd></div>
   </dl>
   {addressHint&&<p className="checkout-field-note" data-payment-sender-note>{addressHint}</p>}
   <Button type="button" variant="outline" aria-expanded={showQr} onClick={()=>setShowQr(!showQr)}><ScanLine size={15}/>{showQr?t('Скрыть QR','Hide QR','隐藏二维码'):t('Показать QR','Show QR','显示二维码')}</Button>
   {showQr&&<><div ref={square} className="payment-offer-future-qr" role="img" aria-label={t('QR для оплаты','Payment QR','付款二维码')} aria-describedby={addressOnly?'checkout-address-qr-note':undefined}><InvoiceQr payload={payload}/></div>
    {addressOnly&&<p id="checkout-address-qr-note" className="checkout-field-note checkout-qr-caption" data-address-only-qr>{addressQrCaption(lang)}</p>}</>}
   {children}
  </section>
 </section>;
}
