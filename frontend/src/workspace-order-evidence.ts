export const transferMethods={'bsc.bnb':'BNB Smart Chain · BNB','bitcoin.btc':'Bitcoin · BTC','litecoin.ltc':'Litecoin · LTC'} as const;
export type TransferMethod=keyof typeof transferMethods;
export function isTransferMethod(value:string):value is TransferMethod{return Object.hasOwn(transferMethods,value)}
export function normalizeTransferHash(value:string,method:TransferMethod){
 const lower=value.trim().toLowerCase(),hex=method==='bsc.bnb'?lower.slice(2):lower;
 if((method!=='bsc.bnb'||lower.startsWith('0x'))&&/^[a-f0-9]{64}$/.test(hex)&&!/^0+$/.test(hex))return lower;
}
const transferStates=['observed','booked','cancelled_order','already_paid','unmatched','ambiguous'] as const;
type TransferState=typeof transferStates[number];
type TransferRow=Readonly<{amount:string;observed_at:string;position:number|null;status:TransferState;trade_id:string|null}>;
const states=['sent','inactive','exhausted','attempted','queued'] as const;
type NotificationState=typeof states[number];
export type WorkspaceNotice=Readonly<{scope:'project'|'installation';event:'created'|'paid';state:NotificationState;attempts:number;sent:string|null}>;
const trade=/^[A-Za-z0-9]{18}$/;
function fields(raw:unknown,keys:string[]):raw is Record<string,unknown>{
 return raw!==null&&typeof raw==='object'&&!Array.isArray(raw)&&Object.keys(raw).length===keys.length&&keys.every(key=>Object.hasOwn(raw,key));
}
function stamp(value:unknown):value is string{
 return typeof value==='string'&&/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(value)&&Number.isFinite(Date.parse(value));
}
const failure=()=>new Error('evidence_unavailable');
export function readWorkspaceTransfer(raw:unknown,expected:TransferMethod,hash:string){
 if(!fields(raw,['method','hash','items','has_more'])||raw.method!==expected||raw.hash!==hash||
  !Array.isArray(raw.items)||raw.items.length>50||typeof raw.has_more!=='boolean'||(raw.has_more&&raw.items.length!==50))throw failure();
 const bnb=expected==='bsc.bnb';
 if(bnb&&raw.items.length>1)throw failure();
 let after=-1;
 const items=raw.items.map((item:unknown):TransferRow=>{
  if(!fields(item,['amount','observed_at','position','status','trade_id'])||typeof item.amount!=='string'||
   !/^(?:0|[1-9]\d{0,77})(?:\.\d{1,18})?$/.test(item.amount)||!/[1-9]/.test(item.amount)||
   (!bnb&&(item.amount.split('.')[1]?.length??0)>8)||!stamp(item.observed_at)||
   (bnb?item.position!==null:typeof item.position!=='number'||!Number.isSafeInteger(item.position)||item.position<=after||item.position>4294967295)||
   !transferStates.includes(item.status as TransferState)||
   (!bnb&&item.status!=='observed'&&item.status!=='booked')||
   (item.trade_id!==null&&(typeof item.trade_id!=='string'||!trade.test(item.trade_id)))||
   ((!bnb||item.status==='booked')&&item.trade_id===null))throw failure();
  if(typeof item.position==='number')after=item.position;
  return item as TransferRow;
 });
 return {method:expected,hash,items,hasMore:raw.has_more};
}
export function readOriginalTONInvoice(raw:unknown,expected:string) {
 if(!fields(raw,['trade_id'])||(raw.trade_id!==''&&raw.trade_id!==expected))throw failure();
 return raw.trade_id===expected ? expected : undefined;
}

export function baseUnits(value:string,places:number) {
 const [whole,fraction='']=value.split('.');
 return BigInt(whole+fraction.padEnd(places,'0')).toString();
}
export function readWorkspaceNotices(raw:unknown,tradeID:string):WorkspaceNotice[]{
 if(!fields(raw,['trade_id','items'])||raw.trade_id!==tradeID||!Array.isArray(raw.items)||raw.items.length>100)throw failure();
 return raw.items.map((item:unknown)=>{
  if(!fields(item,['scope','event','state','attempts','sent'])||(item.scope!=='project'&&item.scope!=='installation')||
   (item.event!=='created'&&item.event!=='paid')||!states.includes(item.state as NotificationState)||
   typeof item.attempts!=='number'||!Number.isInteger(item.attempts)||item.attempts<0||item.attempts>5||
   (item.state==='sent'?!stamp(item.sent)||item.attempts<1:item.sent!==null)||
   (item.state==='queued'&&item.attempts!==0)||
   (item.state==='attempted'&&(item.attempts<1||item.attempts>4))||
   (item.state==='exhausted'&&item.attempts!==5))throw failure();
  return item as WorkspaceNotice;
 });
}
