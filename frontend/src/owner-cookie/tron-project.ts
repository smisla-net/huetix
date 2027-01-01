/** The owner UI never guesses a rail or rewrites case-sensitive Base58. */
export const tronUSDT = "usdt.trc20", tronTRX = "tron.trx";
export const tronUSDTContract = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t";
export const tronOrderContract = "tron-amount-v1", tronCallbackContract = "epusdt-tron-amount-v1";
export type TRONMethod = typeof tronUSDT | typeof tronTRX;
export const isTRONMethod = (v: unknown): v is TRONMethod => v === tronUSDT || v === tronTRX;
const alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz";
export async function tronRecipientHex(value: unknown): Promise<string | undefined> {
  if (typeof value !== "string") return;
  if (value.length === 42 && /^41[0-9a-fA-F]{40}$/.test(value)) {
    return /^410{40}$/.test(value) ? undefined : value.toLowerCase();
  }
  if (value.length !== 34 || value[0] !== "T") return;
  let n = 0n;
  for (const ch of value) {
    const digit = alphabet.indexOf(ch);
    if (digit < 0) return;
    n = n * 58n + BigInt(digit);
  }
  const all = n.toString(16);
  if (all.length !== 50 || !all.startsWith("41") || /^410{40}/.test(all)) return;
  const body = Uint8Array.from(all.slice(0,42).match(/../g)!, pair => parseInt(pair,16));
  const checksum = new Uint8Array(await crypto.subtle.digest("SHA-256", await crypto.subtle.digest("SHA-256", body)));
  const hex = [...checksum.subarray(0,4)].map(b => b.toString(16).padStart(2,"0")).join("");
  if (all.slice(42) === hex) return all.slice(0,42);
}
const scanReason = ["source_backoff","source_unavailable","history_unavailable","receipt_pending","held","verification_pending","source_not_configured","history_rechecking"] as const;
type ScanReason = typeof scanReason[number];
type Scan = Readonly<{ reason: ScanReason; retry_not_before?: string }>;
type MethodState = Readonly<{ receiving_ready: boolean; issuance_enabled: boolean; quote_ready: boolean; scan?: Scan }>;

const scanCopy: Readonly<Record<"en"|"ru"|"zh-CN", Readonly<Record<ScanReason,string>>>> = {
  en: {
    source_backoff: "The TRON source paused reads. It won't retry before",
    source_unavailable: "The scanner couldn't verify a finalized block.",
    history_unavailable: "The scanner couldn't read the address history.",
    history_rechecking: "The scanner hasn't finished rechecking the saved history range.",
    receipt_pending: "The scanner is waiting to verify a transaction receipt.",
    held: "Receiving checks are on hold. Check the scanner before issuing new invoices.",
    verification_pending: "The scanner has not yet confirmed a fresh range.",
    source_not_configured: "The TRON source is not configured."
  },
  ru: {
    source_backoff: "Источник TRON приостановил чтение. Повтор не раньше",
    source_unavailable: "Сканер не смог проверить финализированный блок.",
    history_unavailable: "Сканер не смог прочитать историю адреса.",
    history_rechecking: "Сканер ещё не закончил повторную проверку сохранённого диапазона.",
    receipt_pending: "Сканер ждёт проверки квитанции транзакции.",
    held: "Проверка приёма приостановлена. Проверьте сканер перед выдачей новых счетов.",
    verification_pending: "Сканер ещё не подтвердил свежий диапазон.",
    source_not_configured: "Источник TRON не настроен."
  },
  "zh-CN": {
    source_backoff: "TRON 数据源已暂停读取。最早重试时间：",
    source_unavailable: "扫描器未能核验已最终确认的区块。",
    history_unavailable: "扫描器未能读取收款地址的交易记录。",
    history_rechecking: "扫描器尚未完成对已保存历史区间的重新核验。",
    receipt_pending: "扫描器正在等待核验交易回执。",
    held: "收款检查已暂停。创建新账单前请检查扫描器。",
    verification_pending: "扫描器尚未确认新的扫描区间。",
    source_not_configured: "尚未配置 TRON 数据源。"
  }
};
export function tronScanText(state: TRONReadiness, method: TRONMethod, locale: keyof typeof scanCopy): string|undefined {
  const scan=(method===tronUSDT ? state.usdt : state.trx).scan;
  if (!scan) return;
  const text=scanCopy[locale][scan.reason];
  return scan.retry_not_before ? text+" "+scan.retry_not_before.replace("T"," ").replace(/Z$/," UTC") : text;
}
export type TRONReadiness = Readonly<{ projectID: string; address: string; addressHex: string;
 callbackCompatible: boolean; usdt: MethodState; trx: MethodState }>;
export function canIssueTRON(state:TRONReadiness | undefined,method:TRONMethod):boolean {
  if (!state?.address || !state.callbackCompatible || !isTRONMethod(method)) return false;
  const row= method===tronUSDT ? state.usdt : state.trx;
  return row.receiving_ready && row.issuance_enabled && row.quote_ready;
}
function exact(v:unknown,keys:string[]):v is Record<string,unknown> {
  return typeof v==="object" && v!==null && !Array.isArray(v) && Object.keys(v).length===keys.length && keys.every(k=>Object.hasOwn(v,k));
}
function parseScan(v:unknown):Scan|undefined {
  if (!exact(v,["reason"]) && !exact(v,["reason","retry_not_before"])) return;
  if (typeof v.reason!=="string" || !(scanReason as readonly string[]).includes(v.reason)) return;
  const reason=v.reason as ScanReason;
  if (reason!=="source_backoff") {
    if (Object.hasOwn(v,"retry_not_before")) return;
    return Object.freeze({reason});
  }
  const retry=v.retry_not_before;
  if (typeof retry!=="string" || !/^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,9})?Z$/.test(retry)) return;
  const ms=Date.parse(retry);
  if (!Number.isFinite(ms) || new Date(ms).toISOString().slice(0,19)!==retry.slice(0,19) || retry.startsWith("0000")) return;
  return Object.freeze({reason,retry_not_before:retry});
}
function methodState(v:unknown):MethodState|undefined {
  const legacy=["issuance_enabled","receiving_ready","quote_ready"];
  if ((!exact(v,legacy) && !exact(v,[...legacy,"scan"])) || typeof v.issuance_enabled!=="boolean" ||
      typeof v.receiving_ready!=="boolean" || typeof v.quote_ready!=="boolean") return;
  const state={issuance_enabled:v.issuance_enabled,receiving_ready:v.receiving_ready,quote_ready:v.quote_ready};
  if (!Object.hasOwn(v,"scan")) return Object.freeze(state);
  const scan=parseScan(v.scan);
  if (!scan || state.receiving_ready) return;
  return Object.freeze({...state,scan});
}
export async function tronProjectState(v:unknown,projectID:string):Promise<TRONReadiness|undefined> {
  if (!exact(v,["project_id","address","address_hex","callback_compatible","usdt","trx"]) || v.project_id!==projectID ||
      typeof v.address!=="string" || typeof v.address_hex!=="string" || typeof v.callback_compatible!=="boolean") return;
  const usdt=methodState(v.usdt), trx=methodState(v.trx);
  if (!usdt || !trx) return;
  if (v.address!=="" ? (v.address.length!==34 || await tronRecipientHex(v.address)!==v.address_hex) :
      (v.address_hex!=="" || usdt.receiving_ready || trx.receiving_ready || usdt.scan || trx.scan)) return;
  return Object.freeze({projectID,address:v.address,addressHex:v.address_hex,callbackCompatible:v.callback_compatible,usdt,trx});
}
