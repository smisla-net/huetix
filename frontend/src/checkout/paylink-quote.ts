import {isInvoiceMethod,type InvoiceMethod} from '../ordinary-invoice-wire';
import {fiatScale,rateCurrencies} from '../rate-rule-model';

export type PayLinkQuote=Readonly<{
 currency:string;amount:string;minor:string;scale:number;usd:string;method:InvoiceMethod|'';
 rate:string;usd_price:string;source:string;observed:string;
}>;

export const exactLinkUSD=/^(0|[1-9][0-9]{0,28})\.[0-9]{2}$/;
const positiveDecimal=/^(0|[1-9]\d{0,89})(?:\.\d{1,76})?$/;

export function originalLinkAmount(value:string,scale:number){
 if(!/^(0|[1-9]\d{0,28})(?:\.\d{1,3})?$/.test(value)||!/[1-9]/.test(value))return;
 const [whole,part='']=value.split('.');
 if(part.length>scale)return;
 return whole+(scale>0?'.'+part.padEnd(scale,'0'):'');
}

function positiveFraction(value:unknown){
 if(typeof value!=='string'||!positiveDecimal.test(value)||!/[1-9]/.test(value))return;
 const digits=value.split('.')[1]?.length??0;
 return {units:BigInt(value.replace('.','')),denominator:10n**BigInt(digits)};
}

export function decodePayLinkQuote(raw:unknown,issuedUSD:string):PayLinkQuote|undefined {
 if(!raw||typeof raw!=='object'||Array.isArray(raw))return;
 const row=raw as Partial<PayLinkQuote>;
 if(typeof row.currency!=='string'||!rateCurrencies.some(code=>code===row.currency)||
  row.scale!==fiatScale(row.currency)||typeof row.amount!=='string'||originalLinkAmount(row.amount,row.scale)!==row.amount||
  typeof row.minor!=='string'||row.minor!==row.amount.replace('.','').replace(/^0+(?=\d)/,'')||
  typeof row.usd!=='string'||!exactLinkUSD.test(row.usd)||!/[1-9]/.test(row.usd)||
  originalLinkAmount(issuedUSD,2)!==row.usd)return;
 if(row.currency==='USD'){
  if(row.amount!==row.usd||row.method!==''||row.rate!=='1'||row.usd_price!=='1'||row.source!=='identity'||row.observed!=='')return;
 }else{
  const rate=positiveFraction(row.rate),usdPrice=positiveFraction(row.usd_price);
  if(!isInvoiceMethod(row.method)||!rate||!usdPrice||
   typeof row.source!=='string'||!/^[A-Za-z0-9._:/+-]{1,240}$/.test(row.source)||
   typeof row.observed!=='string'||!/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(row.observed)||
   !Number.isFinite(Date.parse(row.observed)))return;
  const minor=BigInt(row.minor)*usdPrice.units*rate.denominator*100n;
  const divisor=10n**BigInt(row.scale)*usdPrice.denominator*rate.units;
  if((minor*2n+divisor)/(2n*divisor)!==BigInt(row.usd.replace('.','')))return;
 }
 return row as PayLinkQuote;
}
