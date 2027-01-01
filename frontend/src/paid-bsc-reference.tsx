import {useEffect,useState,type MouseEvent} from 'react';
import {Check,CheckCircle2,Copy} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {LastChecked,Adjustment} from './order-facts';
import {ChainReference} from './chain-reference';
import type {Lang} from './i18n';
import type {Owner} from './owner';

type Reference = NonNullable<ReturnType<Owner['paidBSCReferenceForDetail']>>;

const labels = {
 ru:{pay:'Платёж',transfer:'Перевод',found:'Найден',credit:'Зачисление Huetix',receipt:'Реквизиты',recipient:'Адрес получателя',transaction:'Транзакция',copy:'Копировать',copied:'Скопировано',copyFailed:'Не удалось скопировать'},
 en:{pay:'Payment',transfer:'Transfer',found:'Found',credit:'Huetix credit',receipt:'Payment details',recipient:'Recipient address',transaction:'Transaction',copy:'Copy',copied:'Copied',copyFailed:'Could not copy'},
 'zh-Hans':{pay:'付款',transfer:'转账',found:'已发现',credit:'Huetix 入账',receipt:'收款信息',recipient:'收款地址',transaction:'交易',copy:'复制',copied:'已复制',copyFailed:'无法复制'},
} as const;

function CopyValue({label,value,kind,lang,reference}:{label:string;value:string;kind:'address'|'transaction';lang:Lang;reference:Reference}){
 const current=reference.current;
 const o=labels[lang],[feedback,setFeedback]=useState('');
 useEffect(()=>setFeedback(''),[value]);
 const copy=async()=>{
  if(!current())return;
  try{await navigator.clipboard.writeText(value);if(current())setFeedback(o.copied)}
  catch{if(current())setFeedback(o.copyFailed)}
 };
 return <div className="detail-code-field order-detail-ref-field"><div className="detail-code-label"><span>{label}</span></div><div className="order-detail-ref-control"><div className="detail-code"><ChainReference value={value} network="bsc" kind={kind} lang={lang} liveExplorer={{current,open:()=>{reference.openExplorer(kind,(url,target,features)=>window.open(url,target,features))}}}/></div><Button size="icon-sm" variant="ghost" aria-label={o.copy+': '+label} title={o.copy} onClick={copy}>{feedback===o.copied?<Check/>:<Copy/>}</Button></div><span className="copy-feedback" aria-live="polite">{feedback}</span></div>;
}

export function PaidBSCReference({reference,lang,checked,adjustment}:{adjustment?:string|null;reference:Reference;lang:Lang;checked?:string}){
 if(!reference.current())return null;
 const o=labels[lang];
 // This also covers the existing dialog's portal actions through React.
 const current=(e:MouseEvent)=>{
  if(!reference.current()){e.preventDefault();e.stopPropagation()}
 };
 return <Card className="order-detail-card order-detail-payment" data-order-detail-card="payment" onClickCapture={current} onAuxClickCapture={current}>
  <header className="order-detail-card-heading"><h2>{o.pay}</h2><LastChecked lang={lang} at={checked}/></header>
  <div className="payment-payment-facts" data-payment-facts><div><span>{o.transfer}</span><strong className="payment-status payment-green"><CheckCircle2 size={15}/><span>{o.found}</span></strong></div><div><span>{o.credit}</span><strong data-credit-state="paid" className="payment-status payment-green"><CheckCircle2 size={15}/><span>{reference.amount} USDT</span></strong></div></div>
  <Adjustment amount={adjustment} lang={lang}/>
  <section className="order-detail-requisites"><h3>{o.receipt}</h3><div className="order-detail-refs"><CopyValue label={o.recipient} value={reference.address} kind="address" lang={lang} reference={reference}/><CopyValue label={o.transaction} value={reference.txHash} kind="transaction" lang={lang} reference={reference}/></div></section>
 </Card>;
}
