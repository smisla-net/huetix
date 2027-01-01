import {useEffect,useRef,useState} from 'react';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import {rateCurrencies,type RateQuote} from './rate-rule-model';
import {invoiceIntent,invoiceMethods,type InvoiceMethod} from './ordinary-invoice-wire';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';

type Result={usd:string;amount:string;currency:string;method:string;market:RateQuote;rate:string};
export function InvoicePrice({owner,project,method,lang,apply}:{owner:Owner;project:string;method:InvoiceMethod;lang:Lang;apply:(usd:string)=>void}){
 const [currency,setCurrency]=useState('USD'),[amount,setAmount]=useState('');
 const [price,setPrice]=useState<Result>(),[loading,setLoading]=useState(false),[error,setError]=useState(false);
 const op=useRef<AbortController|undefined>(undefined);
 useEffect(()=>()=>op.current?.abort(),[]);
 const t=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
 const coin=invoiceMethods[method].split(' · ')[0];
 async function calculate(){
  if(op.current)return;
  const active=new AbortController();
  op.current=active;
  setLoading(true);setPrice(undefined);setError(false);
  try{
   const data=await owner.workspace('projects/'+project+'/invoice-price',active.signal,{amount:amount.replace(',','.'),currency,method}) as Result;
   if(data.method!==method||data.currency!==currency||!invoiceIntent('estimate',data.usd)||!data.market?.rate||!data.rate)throw new Error();
   if(!active.signal.aborted)setPrice(data);
  }catch{if(!active.signal.aborted)setError(true)}
  finally{op.current=undefined;if(!active.signal.aborted)setLoading(false)}
 }
 return <details className="manual-setting">
  <summary className="cursor-pointer text-sm">{t('Рассчитать по правилу проекта','Calculate with project rule','按项目规则计算')}</summary>
  <div className="manual-editor">
   <div className="manual-amount-field">
    <Input aria-label={t('Исходная сумма','Input amount','原始金额')} value={amount} maxLength={33} disabled={loading} inputMode="decimal" onChange={e=>{setAmount(e.target.value);setPrice(undefined);setError(false)}}/>
    <select aria-label={t('Исходная валюта','Input currency','原始币种')} value={currency} disabled={loading} onChange={e=>{setCurrency(e.target.value);setPrice(undefined);setError(false)}}>
     {rateCurrencies.map(c=><option key={c}>{c}</option>)}
    </select>
   </div>
   <Button variant="outline" type="button" disabled={loading||!amount} onClick={()=>void calculate()}>{loading?'…':t('Рассчитать цену','Calculate price','计算价格')}</Button>
   {error&&<p className="manual-error" role="alert">{t('Проверьте сумму и доступность курса. Если котировки нет, задайте ручной курс.','Check the amount and the quote. Set a manual rate if the market quote is unavailable.','请检查金额和汇率。市场报价不可用时，可设置手动汇率。')}</p>}
   {price&&<><p className="manual-break text-sm">{price.amount} {currency} ÷ {price.rate} {currency}/{coin} × {price.market.rate} USD/{coin} ≈ <b>{price.usd} USD</b></p>
    <p className="manual-muted">{t('В счёт попадёт цена в USD. При выпуске сумма в криптовалюте может измениться.','The invoice price is in USD. The actual crypto amount may change at issue.','账单以美元计价，开单时加密货币金额可能会变化。')}</p>
    <Button type="button" onClick={()=>{apply(price.usd);setPrice(undefined)}}>{t('Подставить','Use price','使用价格')} {price.usd} USD</Button></>}
  </div>
 </details>;
}
