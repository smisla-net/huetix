import {freshMarket,historicalEstimate,type RateMarket} from './rate-rule-model.ts';

export const twoPlaces=(amount:string)=>/^[0-9]+(?:\.[0-9])?$/.test(amount)?amount+(amount.includes('.')?'0':'.00'):amount;

export type EstimateRow={amount:string;method:string;money:string;estimate?:string;pinned?:boolean};
export type OrderIndexEstimate=
 | {source:'exact'|'guest';amount:string;unit:'USDT'}
 | {source:'market';amount:string;unit:'USDT';expiresAt:number}
 | {source:'issue';amount:string;unit:'USD'};

export function orderIndexEstimate(row:EstimateRow,market:RateMarket,liveGuestProject:boolean,now=Date.now()):OrderIndexEstimate{
 if(row.method.startsWith('usdt.'))return {source:'exact',amount:twoPlaces(row.amount),unit:'USDT'};
 if(liveGuestProject&&!row.pinned){
  // The real guest invoice uses only the estimate supplied for that invoice.
  if(typeof row.estimate==='string'&&row.estimate.length<=96&&/^\d+(?:\.\d+)?$/.test(row.estimate)){
   return {source:'guest',amount:twoPlaces(row.estimate),unit:'USDT'};
  }
 }else{
  // For the guest workspace this market contains only the showcase rates.
  const asset=freshMarket(market[row.method],now);
  const usdt=freshMarket(market['usdt.bep20'],now);
  if(asset&&usdt){
   const amount=historicalEstimate(row.amount,asset.rate,usdt.rate);
   // freshMarket includes the observation's fifth minute at millisecond precision.
   const expiresAt=Math.min(Date.parse(asset.observed),Date.parse(usdt.observed))+5*60_000+1;
   if(amount)return {source:'market',amount,unit:'USDT',expiresAt};
  }
 }
 return {source:'issue',amount:twoPlaces(row.money),unit:'USD'};
}
