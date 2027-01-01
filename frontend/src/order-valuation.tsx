import {useEffect,useState} from 'react';
import type {OrderDetail} from './gateway/orders.ts';
import {Status,CoinImage,decimalText} from './orders-screen';
import {guestOrder} from './demo-catalog';
import {labels} from './i18n';
import {translate} from './project-config';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import {displayCurrency,formatStamp} from './owner-time';
import {historicalEstimate,convertRate,effectiveRate,effectiveRule,fiatScale,freshMarket,marketForPair,ratePairs,type RateMarket,type RateQuote,type RateSettings} from './rate-rule-model';
import './checkout-report-trend.css';

type Snapshot={value:string;rate:string;at?:string;source?:string;expires?:string};
type Reading={detail:OrderDetail;ownerState:ReturnType<Owner['getSnapshot']>;mode:'saved'|'market';quote?:Snapshot};
const unavailable=()=>new Error('valuation_unavailable');
const decimal=/^(?:0|[1-9]\d*)(?:\.\d+)?$/;
function readQuote(raw:unknown):RateQuote{
 const value=raw as Partial<RateQuote>|null;
 if(!value||typeof value.rate!=='string'||value.rate.length>90||!decimal.test(value.rate)||!/[1-9]/.test(value.rate)||
  typeof value.source!=='string'||!/^[A-Za-z0-9._:/+-]{0,160}$/.test(value.source)||
  typeof value.observed!=='string'||!Number.isFinite(Date.parse(value.observed)))throw unavailable();
 return value as RateQuote;
}

async function currentValuation(owner:Owner,path:string,method:string,currency:string,amount:string,signal:AbortSignal):Promise<Snapshot>{
 const row=ratePairs.find(pair=>pair.method===method&&pair.fiat===currency);
 if(row){
  const rules=await owner.workspace(path+'rate-rules',signal) as RateSettings;
  const rule=effectiveRule(rules,row,true);
  if(rule?.mode==='manual'){
   const rate=effectiveRate(rule);
   const value=convertRate(rate,amount,fiatScale(currency),true);
   if(!value||!rate)throw unavailable();
   return {value,rate,expires:rule.end};
  }
  const raw=await owner.workspace(path+'rates',signal) as {market?:RateMarket};
  const quote=freshMarket(readQuote(marketForPair(raw.market??{},method,currency,rule)));
  const rate=effectiveRate(rule,quote);
  const value=convertRate(rate,amount,fiatScale(currency),true);
  if(!value||!rate||!quote)throw unavailable();
  return {value,rate,at:quote.observed,source:quote.source};
 }
 if(currency==='USDT'&&method.startsWith('usdt.'))return {value:amount,rate:'1'};
 const raw=await owner.workspace(path+'rates',signal) as {market?:Record<string,unknown>};
 if(!raw||!raw.market||!Object.hasOwn(raw.market,method))throw unavailable();
 const quote=freshMarket(readQuote(raw.market[method]));
 if(!quote)throw unavailable();
 let value:string|undefined;
 let rate=quote.rate, at=quote.observed, source=quote.source;
 if(currency==='USDT'){
  const reference=freshMarket(readQuote(raw.market['usdt.bep20']));
  if(!reference)throw unavailable();
  rate=convertRate(reference.rate,rate,18)??'';
  value=historicalEstimate(amount,quote.rate,reference.rate);
  at=Date.parse(at)<=Date.parse(reference.observed)?at:reference.observed;
  source+=' / '+reference.source;
 }else value=convertRate(rate,amount,fiatScale(currency),true);
 if(!value||!rate)throw unavailable();
 return {value,rate,at,source};
}

function historicalUSDT(raw:unknown,paymentAt:string|undefined|null,amount:string,coin:string):Snapshot|undefined{
 const at=typeof paymentAt==='string'&&Number.isFinite(Date.parse(paymentAt))?paymentAt:undefined;
 if(coin==='USDT')return {value:amount,rate:'1',at};
 if(!at)return;
 try{
  const saved=raw as {asset:unknown;usdt:unknown};
  const asset=readQuote(saved.asset),usdt=readQuote(saved.usdt);
  for(const q of [asset,usdt]){
   const age=Date.parse(at)-Date.parse(q.observed);
   if(!Number.isFinite(age)||age<0||age>300_000)return;
  }
  const value=historicalEstimate(amount,asset.rate,usdt.rate);
  const rate=convertRate(usdt.rate,asset.rate,18);
  if(value&&rate)return {value,rate,at,source:[asset.source,asset.observed,usdt.source,usdt.observed].join(' · ')};
 }catch{return}
}

export function OrderValuation({owner,item,coin,lang,paymentAt,historical}:{historical?:unknown;paymentAt?:string|null;owner:Owner;item:OrderDetail;coin:string;lang:Lang}){
 const t=translate(lang);
 const [mode,setMode]=useState<'original'|'saved'|'market'>('original');
 const [reading,setReading]=useState<Reading>();
 const currency=displayCurrency();
 const guest=guestOrder(item);
 const liveGuestEstimate=!!guest?.invoice&&mode==='market';
 const method=guest?.method??item.bitcoin?.method??item.litecoin?.method??item.ethereum?.method??item.tron?.method??item.ton?.method??item.bnb?.method??item.usdc?.method??'usdt.bep20';
 useEffect(()=>{
  if(mode==='original'||mode==='saved'&&item.payment==='paid'||liveGuestEstimate)return;
  const control=new AbortController(),{signal}=control,ownerState=owner.getSnapshot();
  const path='projects/'+item.projectID+'/';
  const active=()=>!signal.aborted&&owner.getSnapshot()===ownerState;
  const update=(quote?:Snapshot)=>{if(active())setReading({detail:item,ownerState,quote,mode})};
  let expiry:ReturnType<typeof setTimeout>|undefined;
  // Background tabs can pause timers. Recheck the absolute deadline on return.
  let dueAt:number|undefined=0;
  function checkDue(){
   clearTimeout(expiry);
   if(!active()||dueAt===undefined)return;
   const remaining=dueAt-Date.now();
   if(remaining>0){
    expiry=setTimeout(checkDue,Math.min(2_147_483_647,remaining));
    return;
   }
   update();
   if(!document.hidden)void refresh();
  }
  async function refresh(){
   if(!active()||dueAt===undefined||(mode==='market'&&document.hidden))return;
   dueAt=undefined;
   try{
    const request=AbortSignal.any([signal,AbortSignal.timeout(12_000)]);
    const quote:Snapshot=mode==='saved'?await owner.workspace(path+'quote-fact',request,{trade:item.tradeID,method}).then(readQuote).then(q=>({
     value:item.money,rate:q.rate,at:q.observed,source:q.source,
    })):await currentValuation(owner,path,method,currency,item.amount,request);
    request.throwIfAborted();
    if(!active())return;
    const expiresAt=quote.expires?Date.parse(quote.expires):quote.at?Date.parse(quote.at)+5*60_000+1:undefined;
    if(mode==='market'&&expiresAt!==undefined){
     if(!Number.isFinite(expiresAt)||expiresAt<=Date.now())throw unavailable();
     dueAt=expiresAt;
    }
    update(quote);
   }catch{
    if(!active())return;
    update();
    if(mode==='market')dueAt=Date.now()+60_000;
   }finally{checkDue()}
  }
  setReading(undefined);
  if(mode==='market')document.addEventListener('visibilitychange',checkDue,{signal});
  void refresh();
  return ()=>{control.abort();clearTimeout(expiry)};
 },[owner,item,method,mode,currency,liveGuestEstimate]);
 const shown=reading?.detail===item&&reading.ownerState===owner.getSnapshot()&&mode===reading.mode?reading:undefined;
 const paid=item.payment==='paid';
 const historicalMode=mode==='saved'&&paid;
 const quote=historicalMode?historicalUSDT(historical,paymentAt,item.amount,coin):shown?.quote;
 const original=mode==='original';
 const choices=[['original',coin],['saved',paid?t('При оплате','At payment','付款时'):t('При создании','At issue','创建时')],['market',t('Сейчас','Now','现在')]] as const;
 const current=liveGuestEstimate?guest?.estimate:quote&&mode==='market'?convertRate('1',quote.value,currency==='USDT'?2:fiatScale(currency),true):undefined;
 const issued=mode==='market'&&!current&&(liveGuestEstimate||!!shown);
 const code=original?coin:(mode==='saved'&&!historicalMode)||issued?'USD':historicalMode||liveGuestEstimate?'USDT':currency;
 const detail=quote?.rate?quote.rate+' '+code+'/'+coin:'';
 const at=quote?.at??(mode==='saved'&&!paid?item.createdAt:undefined);
 const estimate=historicalMode?quote?(coin==='USDT'?'':'≈ ')+decimalText(quote.value):'—':(mode==='saved'||issued)?decimalText(item.money):current?'≈ '+decimalText(current):'—';
 return <>
 <div className="owner-order-head"><div className="invoice-summary-summary-label">{original?labels[lang].amount:issued?t('При создании','At issue','创建时'):t('Оценка','Estimate','估值')}</div>
 <div className="owner-modes" role="group" aria-label={t('Оценка суммы заказа','Order valuation','订单金额估值')}>{choices.map(([key,title])=><button type="button" data-value-mode={key==='saved'?'then':key==='market'?'now':key} key={key} aria-pressed={key===mode} onClick={()=>{if(mode!==key){setReading(undefined);setMode(key)}}}>{title}</button>)}</div></div>
 <div className="invoice-summary-amount-body"><div className="invoice-summary-money" data-owner-value={original?'original':mode==='saved'?'then':'now'} aria-live="polite">
  {(original||code==='USDT')&&<CoinImage coin={code}/>}<strong>{original?decimalText(item.amount):estimate}</strong><span>{code}</span></div><Status status={item.payment} lang={lang}/></div>
 {!original&&<div className="owner-source-amount" title={[detail,quote?.source,quote?.expires].filter(Boolean).join(' · ')}>{decimalText(item.amount)} {coin} · {issued?t('Нет свежего курса','No current rate','暂无最新汇率')+' '+(liveGuestEstimate?'USDT':currency):at?formatStamp(at,lang):liveGuestEstimate?t('По сумме счёта','From invoice amount','按账单金额估算'):historicalMode?quote?t('Дата платежа недоступна','Payment time unavailable','付款时间不可用'):t('Нет исторического курса','No historical quote','暂无历史汇率')+' · '+t('При создании','At issue','创建时')+' '+decimalText(item.money)+' USD':quote?t('Ручной курс','Manual rate','手动汇率'):shown?t('Курс недоступен','No quote','暂无汇率'):t('Загружаем курс…','Loading…','加载中…')}</div>}
 </>;
}
