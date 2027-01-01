import {price,readInvoice,record,timestamp,units,USDC56,USDT56,type Asset,type Observation,type Wire} from './invoice.ts';
import {readUTXOBuyer} from './utxo.ts';

// Exact buyer projections. Merchant orders and issuance eligibility are different
// contracts; neither new permissions nor a fresh quote are needed to read a bill.
const standard=[
  'trade_id','trade_type','status','reselect','network','chain_id','token_contract','decimals',
  'fiat','money','token','actual_amount','actual_amount_raw','amount_policy',
  'created_at','expired_at','created_at_utc','expired_at_utc',
];
const bscFields=new Set([...standard,'confirmation_state']);
const tonFields=new Set([...standard,'address_raw','network_global_id','payment_contract',
  'matching_policy','memo_required','memo','payment_uri']);
const tronFields=new Set([...standard,'confirmation_state','address_raw','payment_contract','memo_required',
  'memo','mode','address','crypto','tron_chain_id','rate','rate_unit','base_amount','adjustment_amount',
  'quote_source','quote_observed_at','amount','amount_raw','created_at_ms','expires_at_ms']);
const master='EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs';
const trc20='TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t';
const alphabet='123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz';
const hex=(n:number)=>n.toString(16).padStart(2,'0');
const bytesHex=(buf:ArrayBuffer)=>Array.from(new Uint8Array(buf),hex).join('');

function network(n:unknown,chain:string,coin:string,label:string) {
  return record(n) && Object.keys(n).length===3 && n.network===chain && n.crypto===coin && n.name===label;
}

function bsc(d:Wire,address:string,amount:string,raw:string):Asset|null {
  const native=d.trade_type==='bsc.bnb', coin=native?'BNB':'USDC';
  if (Object.keys(d).some(k=>!bscFields.has(k)) || d.chain_id!==56 || d.decimals!==18 ||
      !network(d.network,'bsc',coin,native?'BNB (BSC)':'USDC (BEP20)') ||
      d.token_contract!==(native?null:USDC56) ||
      d.amount_policy!==(native?'bsc-bnb-rounded-up-reserve-v1':'m0-usdc-cent-allocation-v1') ||
      address.length!==42 || !/^0x[0-9a-f]{40}$/.test(address) || /^0x0{40}$/.test(address) ||
      address===USDT56 || address===USDC56 || (amount.split('.')[1]?.length??0)>18 ||
      !units(amount,raw,18,native?8:2)) return null;
  if (native && (/^0x0{36}/.test(address) || address==='0xbb4cdb9cbd36b01bd1cbaebf2de08d9173bc095c' ||
      address==='0xfffffffffffffffffffffffffffffffffffffffe' || address==='0x0000f90827f1c53a10cb7a02335b175320002935')) return null;
  return {method:native?'bsc.bnb':'usdc.bep20',network:'bsc',networkName:'BNB Smart Chain',
    coin,standard:native?'':'BEP-20',delegated:false,rate:''};
}

function tonOwner(address:string,raw:unknown) {
  if (address.length!==48 || !/^[A-Za-z0-9_-]+$/.test(address)) return false;
  const bytes=atob(address.replace(/-/g,'+').replace(/_/g,'/'));
  if (bytes.length!==36 || bytes.charCodeAt(0)!==0x51 || bytes.charCodeAt(1)!==0) return false;
  let crc=0, owner='0:';
  for (let i=0;i<34;i++) {
    const byte=bytes.charCodeAt(i);
    if (i>=2) owner+=hex(byte);
    crc^=byte<<8;
    for(let j=0;j<8;j++) crc=((crc<<1)^(crc&0x8000?0x1021:0))&0xffff;
  }
  return owner===raw && crc===(bytes.charCodeAt(34)<<8 | bytes.charCodeAt(35));
}

async function ton(d:Wire,id:string,address:string,amount:string,raw:string):Promise<Asset|null> {
  const usdt=d.trade_type==='usdt.ton', symbol=usdt?'USDT':'GRAM', precision=usdt?6:9;
  const memo=d.memo;
  if (Object.keys(d).some(k=>!tonFields.has(k)) || !network(d.network,'ton',symbol,symbol+' (TON)') ||
      d.chain_id!==null || d.network_global_id!==-239 || d.token_contract!==(usdt?master:null) ||
      d.decimals!==precision || d.payment_contract!=='ton-memo-v1' || d.amount_policy!=='ton-invoice-exact-v1' ||
      d.matching_policy!=='ton-invoice-memo-v1' || d.memo_required!==true ||
      typeof memo!=='string' || !/^[1-9][0-9]{7}$/.test(memo) ||
      !tonOwner(address,d.address_raw) || !units(amount,raw,precision,precision) || BigInt(raw)>=(1n<<120n)) return null;
  // The path contains the non-bounceable receiving owner, never the jetton wallet.
  const uri='ton://transfer/'+address+'?'+(usdt?'jetton='+master+'&':'')+'amount='+raw+'&text='+memo;
  if (uri!==d.payment_uri) return null;
  const asset:Asset={method:usdt?'usdt.ton':'ton.gram',network:'ton',networkName:'TON',
    coin:usdt?'USDT':'GRAM',standard:'',delegated:false,rate:'',memo,tonURI:uri};
  if (usdt) {
    const scope=new TextEncoder().encode('huetix-checkout-ton-usdt-sent-v1\x00/pay/checkout/'+id);
    asset.sentScope=bytesHex(await globalThis.crypto.subtle.digest('SHA-256',scope));
  }
  return asset;
}

async function tronOwner(address:string,raw:unknown) {
  if (address.length!==34 || address===trc20 || !/^T[1-9A-HJ-NP-Za-km-z]{33}$/.test(address)) return false;
  let value=0n;
  for (const c of address) value=value*58n+BigInt(alphabet.indexOf(c));
  const encoded=value.toString(16);
  if (encoded.length!==50 || !encoded.startsWith('41') || encoded.slice(0,42)!==raw || /^410{40}/.test(encoded)) return false;
  const payload=Uint8Array.from({length:21},(_,i)=>parseInt(encoded.slice(i*2,i*2+2),16));
  const digest=await globalThis.crypto.subtle.digest('SHA-256',payload);
  return encoded.slice(42)===bytesHex(await globalThis.crypto.subtle.digest('SHA-256',digest)).slice(0,8);
}

function decimal(v:unknown):v is string {
  return typeof v==='string' && v.length<=100 && /^(?:0|[1-9][0-9]*)(?:\.[0-9]+)?$/.test(v) && !/\s/.test(v);
}
function savedCents(s:string) {
  const [whole,fraction='']=s.split('.');
  return /[1-9]/.test(fraction.slice(2))?null:BigInt(whole+fraction.slice(0,2).padEnd(2,'0'));
}

// orderhttp.validTRON (tron-asset-cent-allocation-v1). Verify only:
// the card must still show the exact saved strings, including trailing zeros.
function matchesTronBase(money:string,rate:string,saved:bigint) {
  const [usdWhole,usdDecimals='']=money.split('.');
  const [rateWhole,rateDecimals='']=rate.split('.');
  const numerator=100n*BigInt(usdWhole+usdDecimals)*10n**BigInt(rateDecimals.length);
  const denominator=BigInt(rateWhole+rateDecimals)*10n**BigInt(usdDecimals.length);
  const rounded=(2n*numerator+denominator)/(2n*denominator);
  return saved===(rounded===0n?1n:rounded);
}

async function tron(d:Wire,address:string,amount:string,raw:string,money:string,created:string,expires:string):Promise<Asset|null> {
  const usdt=d.trade_type==='usdt.trc20', coin=usdt?'USDT':'TRX';
  const {rate,base_amount:base,adjustment_amount:adjustment,quote_source:quoteSource,quote_observed_at:quoteTime}=d;
  if (Object.keys(d).some(k=>!tronFields.has(k)) || d.mode!=='fixed' || d.network!=='tron-mainnet' ||
      d.crypto!==coin || d.chain_id!==null || d.tron_chain_id!=='0x2b6653dc' || d.token_contract!==(usdt?trc20:null) ||
      d.decimals!==6 || d.memo!==null || d.memo_required!==false || d.payment_contract!=='tron-amount-v1' ||
      d.amount_policy!=='tron-asset-cent-allocation-v1' || d.address!==address || d.amount!==amount ||
      d.amount_raw!==raw || !units(amount,raw,6,2) || (!usdt && BigInt(raw)>=(1n<<63n)) ||
      !decimal(rate) || !/[1-9]/.test(rate) || d.rate_unit!=='USD/'+coin || !decimal(base) || !decimal(adjustment) ||
      typeof quoteSource!=='string' || !/^[A-Za-z0-9._:-]{1,128}$/.test(quoteSource) || /\s/.test(quoteSource) ||
      typeof quoteTime!=='string' || !timestamp(quoteTime,Math.floor(Date.parse(quoteTime)/1000)) ||
      !Number.isSafeInteger(d.created_at_ms) || !Number.isSafeInteger(d.expires_at_ms) ||
      /\.\d{4}/.test(created) || /\.\d{4}/.test(expires) ||
      Date.parse(created)!==d.created_at_ms || Date.parse(expires)!==d.expires_at_ms) return null;
  // Check the persisted allocation, not a client-side quote or float conversion.
  const cents=savedCents(base), delta=savedCents(adjustment);
  if (cents===null || !matchesTronBase(money,rate,cents) || delta===null || delta>100n ||
      (cents+delta)*10000n!==BigInt(raw) ||
      !await tronOwner(address,d.address_raw)) return null;
  return {method:usdt?'usdt.trc20':'tron.trx',network:'tron',networkName:'TRON',
    coin,standard:usdt?'TRC-20':'',delegated:false,rate,base,adjustment,quoteSource,quoteTime};
}

export async function readBuyerInfo(envelope:unknown,id:string):Promise<Observation|null> {
  if (!record(envelope) || envelope.status_code!==200 || !record(envelope.data)) return null;
  const d=envelope.data;
  if (d.trade_type==='bitcoin.btc' || d.trade_type==='litecoin.ltc') return readUTXOBuyer(d,id);
  const {trade_type:method,token:address,actual_amount:amount,actual_amount_raw:raw,
    amount_policy:policy,money,created_at_utc:created,expired_at_utc:expires,
    created_at:start,expired_at:end,status,confirmation_state:hint}=d;
  const isBsc=method==='usdc.bep20' || method==='bsc.bnb';
  const isTon=method==='ton.gram' || method==='usdt.ton';
  const isTron=method==='tron.trx' || method==='usdt.trc20';
  if (!isBsc && !isTon && !isTron) return readInvoice(envelope,id);
  if (id.length!==18 || !/^[A-Za-z0-9]+$/.test(id) || d.trade_id!==id || d.reselect!==false ||
      d.fiat!=='USD' || !price(money) || !price(amount) || typeof address!=='string' ||
      typeof raw!=='string' || typeof policy!=='string' || typeof start!=='number' || typeof end!=='number' ||
      !timestamp(created,start) || !timestamp(expires,end) || end-start!==1200 ||
      created.slice(19)!==expires.slice(19) || (status!==1 && status!==2 && status!==3 && status!==4)) return null;
  if ('confirmation_state' in d && (isTon || (status!==1 && status!==3) ||
      (hint!=='confirming' && !(isTron && status===1 && hint==='unverified')))) return null;
  let asset:Asset|null;
  try {
    asset=isBsc?bsc(d,address,amount,raw):isTon?await ton(d,id,address,amount,raw)
      :await tron(d,address,amount,raw,money,created,expires);
  } catch { return null; } // CryptoUnavailable or checksum error never produces payable details.
  if (!asset) return null;
  const terms=Object.freeze({...asset,id,amount,address,raw,policy,created,expires,
    deadline:isTron?Date.parse(expires):end*1000,invoice:money+' USD',fiatSchema:''});
  return {terms,finalized:false,serverExpired:status===3,state:hint==='unverified'?'unknown':hint==='confirming'?'confirming':
    status===2?'paid':status===3?'expired':status===4?'cancelled':'waiting'};
}
