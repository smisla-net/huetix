import {utxoNetwork,utxoScript} from '../gateway/utxo-method.ts';
import {price,timestamp,units,type Observation,type Wire} from './invoice.ts';

const fields = new Set([
  'trade_id','trade_type','payment_contract','network','crypto','fiat','decimals','money','rate',
  'amount','amount_raw','address','address_raw','required_confirmations','confirmations','issue',
  'last_eligible_height','checked_height','token','actual_amount','actual_amount_raw',
  'chain_id','token_contract','memo','memo_required','status','mode','reselect','rate_unit',
  'created_at','expired_at','created_at_ms','expires_at_ms','created_at_utc','expired_at_utc',
]);

const issueCodes = ['', 'source_unavailable', 'ambiguous', 'reorg', 'late', 'orphaned'] as const;
export type UTXOIssue = typeof issueCodes[number];
export type UTXOProgress = Readonly<{
  checkedHeight:number;
  confirmations:number;
  issue:UTXOIssue;
}>;

function blockHeight(n:unknown):n is number {
  return typeof n==='number' && Number.isSafeInteger(n) && n>=0 && n<=2147483647;
}

// Mirror the server's half-up atom conversion and its two allocation bounds.
// This checks the frozen quote and retains the saved amount for display.
function matchesSavedAllocation(money:string,rate:string,raw:bigint) {
  const decimalParts=(value:string)=>{
    const [whole,fraction='']=value.split('.');
    return {digits:BigInt(whole+fraction),places:fraction.length};
  };
  const usd=decimalParts(money), quote=decimalParts(rate);
  if (quote.digits>1000000000n*10n**BigInt(quote.places)) return false;
  const numerator=usd.digits*10n**BigInt(8+quote.places);
  const denominator=quote.digits*10n**BigInt(usd.places);
  const base=(2n*numerator+denominator)/(2n*denominator);
  const adjustment=raw-base;
  return base>=294n && adjustment>=0n && adjustment<=99n && adjustment<=base/100n;
}

// backend/gateway/orderhttp.utxoBuyer. Regtest and merchant responses remain on
// their original paths. The one-hour timestamp is a display estimate only.
export function readUTXOBuyer(d:Wire,id:string):Observation|null {
  const method=d.trade_type;
  if (method!=='bitcoin.btc' && method!=='litecoin.ltc') return null;
  const bitcoin=method==='bitcoin.btc', network=bitcoin?'bitcoin:main':'litecoin:main';
  const rail=utxoNetwork(network);
  const {token:address,actual_amount:amount,actual_amount_raw:raw,money,rate,status,
    created_at_utc:created,expired_at_utc:expires,created_at:start,expired_at:end,
    last_eligible_height:lastEligibleHeight,checked_height:checkedHeight,confirmations,
    required_confirmations:requiredConfirmations}=d;

  if (!/^[A-Za-z0-9]{18}$/.test(id) || d.trade_id!==id ||
      Object.keys(d).some(key=>!fields.has(key)) ||
      d.network!==network || d.crypto!==rail.asset || d.payment_contract!==rail.contract ||
      d.mode!=='fixed' || d.reselect!==false || d.fiat!=='USD' || d.decimals!==8 ||
      d.chain_id!==null || d.token_contract!==null || d.memo!==null || d.memo_required!==false ||
      !price(money) || !/^(?:0|[1-9][0-9]{0,28})(?:\.[0-9]{1,2})?$/.test(money) ||
      !price(rate) || !/^(?:0|[1-9][0-9]{0,9})(?:\.[0-9]{1,8})?$/.test(rate) ||
      d.rate_unit!=='USD/'+rail.asset ||
      typeof address!=='string' || d.address!==address ||
      !price(amount) || !/^(?:0|[1-9][0-9]{0,7})(?:\.[0-9]{1,8})?$/.test(amount) ||
      d.amount!==amount || typeof raw!=='string' || d.amount_raw!==raw || !units(amount,raw,8,8) ||
      typeof start!=='number' || typeof end!=='number' || !timestamp(created,start) || !timestamp(expires,end) ||
      end-start!==3600 || created.slice(19)!==expires.slice(19) || /\.\d{4}/.test(created) ||
      Date.parse(created)!==d.created_at_ms || Date.parse(expires)!==d.expires_at_ms ||
      !blockHeight(lastEligibleHeight) || lastEligibleHeight<(bitcoin?6:24) ||
      !blockHeight(checkedHeight) || !blockHeight(confirmations) ||
      !blockHeight(requiredConfirmations) || requiredConfirmations<2 || requiredConfirmations>144 ||
      (status!==1 && status!==2 && status!==3)) return null;

  const script=utxoScript(address,network), atoms=BigInt(raw);
  if (!script || d.address_raw!==script || atoms>rail.maxAtoms || !matchesSavedAllocation(money,rate,atoms)) return null;
  const issue=issueCodes.find(code=>code===d.issue);
  if (issue===undefined || (status===2 && issue!=='reorg' && issue!=='source_unavailable' &&
      (issue!=='' || confirmations<requiredConfirmations))) return null;
  const reachedCutoff=checkedHeight>=lastEligibleHeight;
  if (status===3 && !issue && confirmations===0 && !reachedCutoff) return null;
  const serverExpired=status===3 || reachedCutoff;
  const state=status===2?'paid':serverExpired && confirmations===0?'expired':
    issue?'unknown':confirmations>0?'confirming':'waiting';
  return {
    terms:Object.freeze({
      method,network:bitcoin?'bitcoin':'litecoin',networkName:bitcoin?'Bitcoin':'Litecoin',coin:rail.asset,
      standard:'',delegated:false,rate,id,amount,address,raw,policy:rail.contract,created,expires,
      deadline:Date.parse(expires),invoice:money+' USD',fiatSchema:'',lastEligibleHeight,requiredConfirmations,
    }),
    state,finalized:false,serverExpired,utxo:{issue,confirmations,checkedHeight},
  };
}
