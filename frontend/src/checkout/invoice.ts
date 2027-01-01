// Reader for the mounted gateway buyer projection, not the merchant API.
// Only rails with a verified mapping are admitted. Never reprice a saved order.
import type {UTXOProgress} from './utxo.ts';

export type Wire = Record<string, unknown>;
type State = 'waiting' | 'confirming' | 'expired' | 'paid' | 'cancelled' | 'unknown';
export const USDC56 = '0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d';
export const USDT56 = '0x55d398326f99059ff775485246999027b3197955';
const ethereum = {
  'ethereum.eth': {coin:'ETH', contract:null, source:'kraken-spot-eth-usd-eth-v1'},
  'usdt.erc20': {coin:'USDT', contract:'0xdac17f958d2ee523a2206206994597c13d831ec7', source:'coinbase-exchange-usdt-usd-ticker-v1'},
  'usdc.erc20': {coin:'USDC', contract:'0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48', source:'kraken-spot-usdc-usd-eth-v1'},
} as const;
type Method = keyof typeof ethereum | 'usdt.bep20' | 'usdc.bep20' | 'bsc.bnb' | 'ton.gram' | 'usdt.ton' | 'tron.trx' | 'usdt.trc20' | 'bitcoin.btc' | 'litecoin.ltc';
export type Asset = {
  method: Method; network:'ethereum'|'bsc'|'ton'|'tron'|'bitcoin'|'litecoin'; networkName:'Ethereum'|'BNB Smart Chain'|'TON'|'TRON'|'Bitcoin'|'Litecoin';
  coin:'USDT'|'USDC'|'ETH'|'BNB'|'GRAM'|'TRX'|'BTC'|'LTC'; standard:'BEP-20'|'ERC-20'|'TRC-20'|'';
  delegated:boolean; rate:string;
  memo?:string; tonURI?:string; sentScope?:string;
  quoteSource?:string; quoteTime?:string; base?:string; adjustment?:string;
};
export type Terms = Readonly<Asset & {
  id:string; invoice:string; amount:string; address:string; raw:string; policy:string;
  created:string; expires:string; deadline:number; fiatSchema:string;
  lastEligibleHeight?:number; requiredConfirmations?:number;
}>;
export type Observation = Readonly<{
  terms:Terms; state:State; finalized:boolean; hold?:boolean; utxo?:UTXOProgress;
  // A late confirmation hint can accompany status 3 on the same read.
  serverExpired:boolean;
}>;

export function record(value:unknown): value is Wire {
  return !!value && typeof value==='object' && !Array.isArray(value);
}
export function price(v:unknown): v is string {
  return typeof v==='string' && v.length<=80 && /^(?:0|[1-9][0-9]*)(?:\.[0-9]+)?$/.test(v)
    && !/\s/.test(v) && /[1-9]/.test(v);
}
export function timestamp(text:unknown,second:unknown): text is string {
  if (typeof second!=='number' || !Number.isSafeInteger(second) || second<1 || second>8640000000000 ||
      typeof text!=='string') return false;
  const utc=/^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.\d{0,8}[1-9])?Z$/.exec(text);
  return !!utc && utc[0]===text && new Date(second*1000).toISOString().slice(0,19)===utc[1];
}
export function units(amount:string,raw:string,precision:number,quantum:number) {
  const [whole,fraction='']=amount.split('.');
  if (/[1-9]/.test(fraction.slice(quantum))) return false;
  const digits=(whole+fraction.slice(0,precision).padEnd(precision,'0')).replace(/^0+/,'');
  return !!digits && digits===raw && digits.length<=78 && BigInt(digits)<(1n<<256n);
}

function ethTerms(d:Wire,method:keyof typeof ethereum,address:string,amount:string,raw:string):Asset|null {
  const rail=ethereum[method], native=method==='ethereum.eth', profile=d.ethereum_native_payment_profile;
  const normalized=address.toLowerCase();
  const decimals=native?18:6;
  if (d.network!=='ethereum-mainnet' || d.chain_id!==1 || d.crypto!==rail.coin ||
      d.mode!=='fixed' || d.fiat!=='USD' || 'fiat_schema' in d || d.token_contract!==rail.contract ||
      d.quote_source!==rail.source || d.rate_unit!=='USD/'+rail.coin || !price(d.rate) ||
      d.decimals!==decimals || d.payment_contract!=='ethereum-amount-v1' ||
      d.amount_policy!==(native?'ethereum-native-micro-allocation-v1':'ethereum-token-cent-allocation-v1') ||
      d.address!==address || d.address_raw!==normalized || /^0x0{36}/.test(normalized) ||
      normalized===ethereum['usdt.erc20'].contract || normalized===ethereum['usdc.erc20'].contract ||
      normalized==='0x000f3df6d732807ef1319fb7b8bb8522d0beac02' || normalized==='0x0000f90827f1c53a10cb7a02335b175320002935' ||
      normalized==='0x00000961ef480eb55e80d19ad83579a64c007002' || normalized==='0x0000bbddc7ce488642fb579f8b00f3a590007251' ||
      d.amount!==amount || d.amount_raw!==raw || (amount.split('.')[1]?.length??0)>decimals ||
      !units(amount,raw,decimals,native?6:2) || d.memo!==null || d.memo_required!==false ||
      (native ? profile!=='plain-direct-v1' && profile!=='eip7702-direct-v1' : 'ethereum_native_payment_profile' in d)) return null;
  return {method,network:'ethereum',networkName:'Ethereum',coin:rail.coin,standard:native?'':'ERC-20',
    delegated:profile==='eip7702-direct-v1',rate:d.rate};
}

// backend/gateway/fiatamount/manual_v2.go: saved denomination contract, not
// the browser locale, exchange rates or a list of issuable pairs.
const manualScale:Readonly<Record<string,0|2|3>>=Object.freeze({
  USD:2, EUR:2, CHF:2, GBP:2, JPY:0,
  CNY:2, RUB:2, UAH:2, BYN:2, KZT:2,
  PLN:2, CZK:2, NOK:2, SEK:2, DKK:2,
  AUD:2, CAD:2, NZD:2, SGD:2, HKD:2,
  INR:2, TRY:2, AED:2, SAR:2, KWD:3,
  BHD:3, OMR:3, KRW:0, VND:0, CLP:0,
});

function bscTerms(d:Wire,address:string,amount:string,raw:string,money:string,fiat:string):Asset|null {
  const n=d.network;
  if (!record(n) || n.name!=='Bsc' || n.network!=='bsc' || n.crypto!=='USDT' ||
      address.toLowerCase()===USDT56 || 'ethereum_native_payment_profile' in d ||
      'memo' in d || 'memo_required' in d || 'payment_contract' in d) return null;
  let rate='';
  if ('fiat_schema' in d) {
    const legacy=d.fiat_schema==='huetix-fixed-checkout-v2';
    const scale=d.fiat_scale;
    if (legacy ? fiat!=='RUB' || scale!==2 || d.amount_policy!=='bsc-usdt-fiat-cent-half-up-v1' :
       d.fiat_schema!=='huetix-bsc-usdt-checkout-v3' || d.amount_policy!=='bsc-usdt-manual-fiat-cent-half-up-v2' ||
       !Object.hasOwn(manualScale,fiat) || scale!==manualScale[fiat]) return null;
    const [integer,fraction]=money.split('.');
    if ((scale!==0 && scale!==2 && scale!==3) || integer.length>29 ||
        (scale===0 ? fraction!==undefined : fraction?.length!==scale) ||
        d.fiat_minor!==money.replace('.','').replace(/^0+/,'') ||
        d.rate_unit!==fiat+'/USDT' || !price(d.rate) || d.rate.replace('.','').length>64 ||
        d.chain_id!==56 || d.token_contract!==USDT56 || d.decimals!==18 ||
        address!==address.toLowerCase() || !/\.\d\d$/.test(amount)) return null;
    rate=d.rate;
  } else if (fiat!=='USD' || (d.amount_policy!=='m0-usdt-cent-allocation-v1' && d.amount_policy!=='legacy-half-up18') ||
             'token_contract' in d || 'chain_id' in d || 'decimals' in d || 'fiat_minor' in d ||
             'fiat_scale' in d || 'rate' in d || 'rate_unit' in d) return null;
  if (!units(amount,raw,18,d.amount_policy==='legacy-half-up18'?18:2)) return null;
  return {method:'usdt.bep20',network:'bsc',networkName:'BNB Smart Chain',standard:'BEP-20',
    coin:'USDT',delegated:false,rate};
}

export function readInvoice(envelope:unknown,id:string):Observation|null {
  if (!record(envelope) || envelope.status_code!==200 || !record(envelope.data) ||
      id.length!==18 || !/^[A-Za-z0-9]+$/.test(id)) return null;
  const d=envelope.data;
  const {trade_type:method,token:address,actual_amount:amount,actual_amount_raw:raw,fiat,money,
         amount_policy:policy,created_at_utc:created,expired_at_utc:expires,created_at:start,expired_at:end,status}=d;
  if (id!==d.trade_id || d.reselect!==false || !price(amount) || !price(money) ||
      typeof raw!=='string' || typeof policy!=='string' || typeof fiat!=='string' || !/^[A-Z]{3}$/.test(fiat) ||
      typeof address!=='string' || address.length!==42 || !/^0x[0-9a-fA-F]{40}$/.test(address) || /^0x0{40}$/.test(address) ||
      typeof start!=='number' || typeof end!=='number' || !timestamp(created,start) || !timestamp(expires,end) ||
      end<=start || (('fiat_schema' in d || method!=='usdt.bep20') && end-start!==1200) ||
      'payment_uri' in d || 'created_at_ms' in d || 'expires_at_ms' in d ||
      (status!==1 && status!==2 && status!==3 && status!==4)) return null;
  const asset=method==='usdt.bep20' ? bscTerms(d,address,amount,raw,money,fiat) :
    (method==='ethereum.eth' || method==='usdt.erc20' || method==='usdc.erc20') ?
      ethTerms(d,method,address,amount,raw) : null;
  if (!asset) return null;
  const hint=d.confirmation_state, finalized=hint==='network_confirmed';
  if ('confirmation_state' in d && ((status!==1 && status!==3) ||
      (asset.delegated ? !finalized : hint!=='confirming') ||
      (asset.network==='bsc' && (status!==1 || 'fiat_schema' in d)))) return null;
  const hold=d.ethereum_observation_held;
  if ('ethereum_observation_held' in d && (method!=='usdc.erc20' || status!==1 ||
      typeof hold!=='boolean' || (hold && hint!==undefined))) return null;
  const terms=Object.freeze({...asset,id,amount,address,raw,policy,created,expires,
    deadline:end*1000,invoice:money+' '+fiat,fiatSchema:typeof d.fiat_schema==='string'?d.fiat_schema:''});
  return {terms,finalized,serverExpired:status===3,hold:typeof hold==='boolean'?hold:undefined,
    state:hint?'confirming':status===2?'paid':status===3?'expired':status===4?'cancelled':'waiting'};
}

export function sameTerms(a:Terms,b:Terms) {
  return Object.keys(a).length===Object.keys(b).length && (Object.keys(a) as (keyof Terms)[]).every(key=>a[key]===b[key]);
}

export function beforeWallDeadline(terms:Terms,now:number) {
  return terms.lastEligibleHeight!==undefined || now<terms.deadline;
}

/** Only an actual, still-open Waiting observation may produce a wallet payload. */
export function paymentPayload(view:{terms?:Terms;state:string;sent?:boolean;cutoffPassed?:true},now:number) {
  const q=view.terms;
  if (!q || view.state!=='waiting' || view.sent || view.cutoffPassed || !beforeWallDeadline(q,now)) return null;
  switch (q.method) {
    case 'usdt.bep20':
    case 'usdc.bep20': {
      const contract=q.method==='usdt.bep20'?USDT56:USDC56;
      return 'ethereum:'+contract+'@56/transfer?address='+q.address+'&uint256='+q.raw;
    }
    case 'bsc.bnb':
      return 'ethereum:'+q.address+'@56?value='+q.raw;
    case 'ton.gram':
    case 'usdt.ton':
      return q.tonURI??null;
    case 'ethereum.eth':
    case 'usdt.erc20':
    case 'usdc.erc20':
    case 'tron.trx':
    case 'usdt.trc20':
    case 'bitcoin.btc':
    case 'litecoin.ltc':
      return q.address;
    default: return null;
  }
}
