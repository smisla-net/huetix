import { isTRONMethod, tronUSDT, tronUSDTContract, tronOrderContract, tronRecipientHex } from "../owner-cookie/tron-project.ts";

const fields = ("trade_id trade_type network chain_id tron_chain_id token_contract decimals crypto fiat money rate rate_unit quote_source quote_observed_at " +
  "base_amount adjustment_amount amount amount_raw address address_raw amount_policy payment_contract memo_required memo status mode reselect " +
  "created_at expired_at created_at_ms expires_at_ms created_at_utc expired_at_utc external_order_id payment_url checkout_url").split(" ");
export async function tronOwnerProjection(v:unknown,variant:"create"|"history"|"detail",projectID:string,origin:string) {
  if (typeof v!=="object" || !v || Array.isArray(v)) return;
  const d=v as Record<string,unknown>;
  if (!isTRONMethod(d.trade_type)) return;
  const keys=variant==="create" ? fields : [...fields,"project_id","payment_state","delivery_state",...(variant==="detail"?["expires_at","tx_hash"]:[])];
  if (Object.keys(d).length!==keys.length || !keys.every(k=>Object.hasOwn(d,k))) return;
  const isUSDT=d.trade_type===tronUSDT, crypto=isUSDT?"USDT":"TRX";
  const isText=(v:unknown,max:number,re:RegExp):v is string=>typeof v==="string" && v.length<=max && re.exec(v)?.[0]===v;
  const asDecimal=(v:unknown,digits:number,positive:boolean)=>{
    if(!isText(v,80,/^(?:0|[1-9][0-9]*)(?:\.[0-9]+)?$/)) return;
    const [whole,frac=""]=v.split(".");
    if(frac.length>digits) return;
    const n=BigInt(whole+frac.padEnd(digits,"0"));
    return (!positive || n>0n)?n:undefined;
  };
  const amount=asDecimal(d.amount,6,true), base=asDecimal(d.base_amount,6,true), adj=asDecimal(d.adjustment_amount,6,false);
  const usd=asDecimal(d.money,2,true), rate=asDecimal(d.rate,32,true);
  if (d.network!=="tron-mainnet" || d.tron_chain_id!=="0x2b6653dc" || d.chain_id!==null || d.token_contract!==(isUSDT?tronUSDTContract:null) ||
      d.decimals!==6 || d.crypto!==crypto || d.fiat!=="USD" || d.rate_unit!=="USD/"+crypto || d.payment_contract!==tronOrderContract ||
      d.memo!==null || d.memo_required!==false || d.mode!=="fixed" || d.reselect!==false || d.amount_policy!=="tron-asset-cent-allocation-v1" ||
      d.quote_source!==(isUSDT?"coinbase-exchange-usdt-usd-ticker-v1":"kraken-spot-trx-usd-trade-v1") ||
      !isText(d.trade_id,18,/^[A-Za-z0-9]{18}$/) || !isText(d.external_order_id,128,/^[^\p{Cc}\p{Cs}]+$/u) ||
      d.external_order_id.trim()!==d.external_order_id || new TextEncoder().encode(d.external_order_id).length>128 ||
      d.checkout_url!==origin+"/pay/checkout/"+d.trade_id || d.payment_url!==d.checkout_url ||
      typeof d.address!=="string" || d.address.length!==34 || typeof d.address_raw!=="string" || await tronRecipientHex(d.address)!==d.address_raw ||
      !amount || !base || adj===undefined || !usd || !rate || adj>1000000n || (adj%10000n)!==0n || base+adj!==amount ||
      d.amount_raw!==amount.toString() || amount>=(isUSDT?1n<<256n:1n<<63n) ||
      typeof d.amount!=="string" || typeof d.money!=="string" || typeof d.status!=="number" || ![1,2,3,4].includes(d.status)) return;
  const cents=(2n*usd*10n**32n+rate)/(2n*rate);
  if (base!==10000n*(cents>0n?cents:1n)) return;
  const canonicalUtc=(v:unknown):v is string=>{
    if (!isText(v,30,/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.[0-9]{0,8}[1-9])?Z$/)) return false;
    const ms=Date.parse(v);
    return Number.isFinite(ms) && new Date(ms).toISOString().slice(0,19)===v.slice(0,19);
  };
  if (!canonicalUtc(d.created_at_utc) || !canonicalUtc(d.expired_at_utc) || !canonicalUtc(d.quote_observed_at) ||
      d.created_at_utc.length>24 || d.expired_at_utc.length>24 ||
      typeof d.created_at_ms!=="number" || !Number.isSafeInteger(d.created_at_ms) || d.created_at_ms<=0 ||
      Date.parse(d.created_at_utc)!==d.created_at_ms || d.expires_at_ms!==d.created_at_ms+1200000 ||
      Date.parse(d.expired_at_utc)!==d.expires_at_ms || d.expired_at!==Math.floor(d.expires_at_ms/1000)) return;
  if (variant==="create") {
    if (d.created_at!==Math.floor(d.created_at_ms/1000)) return;
  } else {
    if (d.project_id!==projectID || d.created_at!==d.created_at_utc ||
        d.payment_state!==["waiting","paid","expired","cancelled"][d.status-1] ||
        (variant==="detail" && (d.expires_at!==d.expired_at_utc ||
          (d.status===2 ? !isText(d.tx_hash,64,/^[0-9a-f]{64}$/) || /^0{64}$/.test(d.tx_hash) : d.tx_hash!==null)))) return;
  }
  return Object.freeze({method:d.trade_type,address:d.address,addressRaw:d.address_raw,amount:d.amount,amountRaw:amount.toString()});
}
export type TRONInvoiceTerms = NonNullable<Awaited<ReturnType<typeof tronOwnerProjection>>>;
