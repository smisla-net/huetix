import {invoiceMethods} from './ordinary-invoice-wire.ts';

export const rateCurrencies=['USD','EUR','CHF','GBP','JPY','CNY','RUB','UAH','BYN','KZT','PLN','CZK','NOK','SEK','DKK','AUD','CAD','NZD','SGD','HKD','INR','TRY','AED','SAR','KWD','BHD','OMR','KRW','VND','CLP'] as const;
export type RateCurrency=typeof rateCurrencies[number];
export type RateMode='auto'|'adjust'|'manual'|'inherit';
export type RateBounds={minimum:string;maximum:string;low:string;high:string;max_adjustment_cents?:number};
export type RateRule={
 bounds?:RateBounds;
 mode:RateMode;
 value?:string;
 correction?:'percent'|'offset'|'factor';
 start?:string;
 end?:string;
 project_locked?:boolean;
 primary?:string;
 reserve?:string;
};
export type RateRecord=RateRule&{revision:number;changed_at:string;changed_by:string};
export type RateSettings={revision:number;global_revision:number;rules:Record<string,RateRecord>;defaults:Record<string,RateRecord>;
 history?:Record<string,RateRecord[]>;default_history?:Record<string,RateRecord[]>;providers?:Record<string,string[]>;updated:number};
export type RateQuote={rate:string;source:string;observed:string};
export type RateMarket=Record<string,RateQuote|undefined>;

const decimal=/^-?(0|[1-9][0-9]{0,42})(\.[0-9]{1,36})?$/;
const calculatedDecimal=/^-?(0|[1-9][0-9]{0,89})(\.[0-9]{1,76})?$/;
export function fiatScale(fiat:string){
 return ['JPY','KRW','VND','CLP'].includes(fiat)?0:['KWD','BHD','OMR'].includes(fiat)?3:2;
}
function fraction(value?:string,pattern=decimal){
 if(!value||!pattern.test(value))return;
 const [whole,part='']=value.split('.');
 return {n:BigInt(whole+part),scale:part.length};
}
const power=(scale:number)=>10n**BigInt(scale);
function format(integer:bigint,scale:number,trim=false){
 if(!scale)return integer.toString();
 const sign=integer<0n?'-':'';
 const digits=(integer<0n?-integer:integer).toString().padStart(scale+1,'0');
 const result=digits.slice(0,-scale)+'.'+digits.slice(-scale);
 return sign+(trim?result.replace(/0+$/,'').replace(/\.$/,''):result);
}
const pairOrder=['usdt.bep20','usdc.bep20','bsc.bnb','usdt.ton','ton.gram','tron.trx','usdt.trc20','ethereum.eth','usdt.erc20','usdc.erc20','bitcoin.btc','litecoin.ltc'];
const methodRows=Object.entries(invoiceMethods).sort(([a],[b])=>pairOrder.indexOf(a)-pairOrder.indexOf(b)).map(([method,label])=>{
 const [coin,rawNetwork]=label.split(' · ');
 const network=rawNetwork==='BSC'?'BNB Smart Chain':rawNetwork;
 const networkShort=rawNetwork==='Ethereum'?'ETH':rawNetwork==='Bitcoin'?'BTC':rawNetwork==='Litecoin'?'LTC':rawNetwork;
 const assetDecimals=method==='ton.gram'?9:method.startsWith('bitcoin.')||method.startsWith('litecoin.')?8:
  method==='bsc.bnb'||method==='ethereum.eth'?18:method.endsWith('.bep20')?18:6;
 return {method,coin:coin==='GRAM'?'TON':coin,network,networkShort,assetDecimals};
});
export const ratePairs=rateCurrencies.flatMap(fiat=>methodRows.map(method=>({...method,fiat,key:method.method+'/'+fiat})));
export const rateNetworks=Array.from(new Set(methodRows.map(row=>row.network)));
export type RatePair=typeof ratePairs[number];

export function withRateProvider(rule:RateRule,installation?:RateRule):RateRule{
 if(rule.mode==='manual'||rule.mode==='inherit')return rule;
 return {...rule,primary:installation?.primary,reserve:installation?.reserve};
}

export function effectiveRule(settings:RateSettings,row:RatePair,project:boolean):RateRule{
 const global=settings.defaults[row.key];
 const local=settings.rules[row.key];
 if(!project)return local??{mode:'auto'};
 if(!global?.project_locked&&local)return withRateProvider(local,global);
 return global??{mode:'auto'};
}

export const rateProviderLabels:Readonly<Record<string,string>>={dexpaprika:'DexPaprika',coinbase:'Coinbase',kraken:'Kraken'};

export function marketForPair(market:RateMarket,method:string,fiat:string,rule?:RateRule,now=Date.now()){
 const key=fiat==='USD'?method:method+'/'+fiat;
 if(rule?.mode==='manual'||!rule?.primary||rule.primary==='auto')return market[key];
 if(rule.primary==='off')return undefined;
 return freshMarket(market[key+'@'+rule.primary],now)??(rule.reserve?market[key+'@'+rule.reserve]:undefined);
}

export function rateStatus(rule:RateRule,now=Date.now()){
 if(rule.mode!=='manual')return 'active';
 if(Date.parse(rule.end??'')<=now)return 'expired';
 return Date.parse(rule.start??'')>now?'scheduled':'active';
}

export function validRateBounds(rule:RateRule,fiat:string){
 if(!rule.bounds)return true;
 const price=(s:string)=>s.split('.')[0].length<=29&&(s.split('.')[1]?.length??0)<=fiatScale(fiat);
 const {minimum,maximum,low,high,max_adjustment_cents}=rule.bounds;
 if(max_adjustment_cents!==undefined&&(!Number.isInteger(max_adjustment_cents)||max_adjustment_cents<0||max_adjustment_cents>4))return false;
 const positive=(s?:string)=>{const f=fraction(s);return f&&f.n>0n?f:undefined};
 const lte=(a:string,b?:string)=>{
  const x=positive(a),y=positive(b);
  return !!x&&!!y&&x.n*power(y.scale)<=y.n*power(x.scale);
 };
 return rule.mode==='manual'&&fiat!=='USD'&&price(minimum)&&price(maximum)&&lte(minimum,maximum)&&
  !!rule.value&&lte(low,rule.value)&&lte(rule.value,high)&&
  (max_adjustment_cents===undefined||!!rateBoundsAmounts(rule));
}

// Mirror the issuance quantum for the range endpoints, including the
// largest atomic amount the highest allowed adjustment could produce.
export function rateBoundsAmounts(rule:RateRule){
 if(!rule.bounds)return;
 const cap=rule.bounds.max_adjustment_cents??0;
 if(!Number.isInteger(cap)||cap<0||cap>4)return;
 const min=convertRate(rule.value,rule.bounds.minimum,2);
 const max=convertRate(rule.value,rule.bounds.maximum,2);
 if(!min||!max||min==='0.00'||max==='0.00')return;
 if((BigInt(max.replace('.',''))+BigInt(cap))*10n**16n>=2n**256n)return;
 return [min,max];
}

export function validRateDraft(rule:RateRule,now=Date.now()){
 if(rule.mode==='auto'||rule.mode==='inherit')return true;
 const value=fraction(rule.value);
 if(!value)return false;
 if(rule.mode==='manual')return value.n>0n&&Date.parse(rule.start??'')<Date.parse(rule.end??'')&&Date.parse(rule.end??'')>now;
 const unit=power(value.scale);
 if(rule.correction==='percent')return value.n>-100n*unit&&value.n<=10000n*unit;
 if(rule.correction==='factor')return value.n>0n&&value.n<=101n*unit;
 return rule.correction==='offset';
}

export function freshMarket(quote?:RateQuote,now=Date.now()){
 if(!quote)return undefined;
 const age=now-Date.parse(quote.observed);
 return age>=-30_000&&age<=5*60_000?quote:undefined;
}

export function effectiveRate(rule?:RateRule,quote?:RateQuote,now=Date.now()){
 if(!rule)return;
 if(rule.mode==='manual')return validRateDraft(rule,now)&&rateStatus(rule,now)==='active'?rule.value:undefined;
 const market=freshMarket(quote,now),rate=fraction(market?.rate);
 if(!rate||rate.n<=0n)return;
 if(rule.mode!=='adjust')return market?.rate;
 const delta=fraction(rule.value);
 if(!delta||!validRateDraft(rule,now))return;
 const scale=rate.scale+delta.scale;
 let result:bigint;
 if(rule.correction==='percent'){
  result=rate.n*(100n*power(delta.scale)+delta.n);
  return result>0n?format(result,scale+2,true):undefined;
 }
 if(rule.correction==='factor')result=rate.n*delta.n;
 else result=rate.n*power(delta.scale)+delta.n*power(rate.scale);
 return result>0n?format(result,scale,true):undefined;
}

// Compute amount × USD/asset ÷ USD/USDT, rounding exactly once.
export function historicalEstimate(amount:string,asset:string,usdt:string){
 const a=fraction(amount,calculatedDecimal),b=fraction(asset),c=fraction(usdt);
 if(!a||!b||!c||a.n<=0n||b.n<=0n||c.n<=0n)return;
 const n=a.n*b.n*power(c.scale+2),d=c.n*power(a.scale+b.scale);
 return format((2n*n+d)/(2n*d),2);
}

export function convertRate(price:string|undefined,amount:string,scale:number,reverse=false){
 const value=fraction(amount),rate=fraction(price,calculatedDecimal);
 if(!value||value.n<0n||!rate||rate.n<=0n)return;
 const numerator=reverse?value.n*rate.n*power(scale):value.n*power(rate.scale+scale);
 const denominator=reverse?power(rate.scale+value.scale):rate.n*power(value.scale);
 return format((2n*numerator+denominator)/(2n*denominator),scale);
}

export function matchesRatePair(row:RatePair,query:string,names:Intl.DisplayNames){
 const compact=(row.coin+row.fiat).toLowerCase();
 const exact=[row.coin,row.fiat].map(value=>value.toLowerCase());
 const known=new Set([...rateCurrencies,...methodRows.map(method=>method.coin)].map(value=>value.toLowerCase()));
 const searchable=[row.network,row.networkShort,row.coin+' / '+row.fiat,names.of(row.fiat)??''].join(' ').toLowerCase();
 return query.trim().toLowerCase().split(/[\s/:·—–_-]+/u).filter(Boolean).every(token=>
  known.has(token)?exact.includes(token):searchable.includes(token)||token===compact);
}
