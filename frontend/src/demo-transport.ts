import {invoiceDraftScope,keepInvoiceDraft,readInvoiceDraft,retireInvoiceDraft,saveInvoiceDraft,type ScopedInvoiceDraft} from './demo-invoice-draft.ts';
import {demoInvoiceAmountAllowed} from './demo-invoice-amount.ts';
import {isInvoiceMethod,type InvoiceMethod} from './ordinary-invoice-wire.ts';

export type DemoProject={id:string;name:string;domain:string};
export type FixtureOrder={
 id:string;trade:string;project:string;created_at:string;expires_at:string;included_at?:string;method:InvoiceMethod;amount_usd:string;amount:string;
 crypto_amount:string;currency:string;status:'paid'|'pending'|'expired'|'cancelled';webhook:'delivered'|'retry'|'none';
};
export type Showcase={as_of:string;projects:DemoProject[];orders:FixtureOrder[];pinned_orders?:FixtureOrder[]};
export type GuestInvoice={
 id:string;recipient:string;recipient_ref:string;created_at:string;method:InvoiceMethod;amount_usd:string;amount:string;address:string;
 memo?:string;tx_hash?:string;included_at?:string;last_eligible_height?:number;
 status:'pending'|'paid'|'expired';checkout_url:string;expires_at:string;
};
type Wallet={
 recipient:string;recipient_ref:string;checkout_origin:string;
 methods:{method:InvoiceMethod;min_usd:string;max_usd:string}[];
 invoices:GuestInvoice[];
 example_receivers?:{method:InvoiceMethod;address:string}[];
 usdt_rate?:string;
};
type Session={active:boolean;csrf:string};
type Path='invoice-price'|'session'|'showcase'|'invoices'|'logout';

export class GuestError extends Error {
 readonly status:number;
 readonly code?:'payment_not_ready';
 constructor(status:number,code?:'payment_not_ready'){super('Guest request unavailable');this.status=status;this.code=code}
}

async function request<T>(path:Path,signal:AbortSignal,csrf?:string,body?:object):Promise<T>{
 const headers=new Headers({Accept:'application/json'});
 if(csrf)headers.set('X-Demo-CSRF',csrf);
 if(body)headers.set('Content-Type','application/json');
 const response=await fetch('/api/demo/'+path,{
  credentials:'same-origin',mode:'same-origin',cache:'no-store',redirect:'error',signal:AbortSignal.any([signal,AbortSignal.timeout(20_000)]),headers,
  method:body?'POST':'GET',body:body?JSON.stringify(body):undefined,
 });
 if(!response.ok){
  if(response.status===503&&path==='invoices'&&body&&
     response.headers.get('Content-Type')?.split(';')[0].trim().toLowerCase()==='application/json'){
   const data:unknown=await response.json().catch(()=>null);
   if(data&&typeof data==='object'&&Object.keys(data).length===1&&'error' in data&&data.error==='payment_not_ready')
    throw new GuestError(503,'payment_not_ready');
  }
  throw new GuestError(response.status);
 }
 return response.json() as Promise<T>;
}

const recipientRef=(ref:string)=>typeof ref==='string'&&/^prj_[0-9a-f]{32}$/.test(ref)&&!/^prj_0{31}[0-3]$/.test(ref);
const invalid=()=>new GuestError(503);
const decimal=(value:string)=>typeof value==='string'&&/^\d{1,36}(?:\.\d{1,18})?$/.test(value);
const instant=(value:string)=>typeof value==='string'&&Number.isFinite(Date.parse(value));
export function checkedInvoice(invoice:GuestInvoice,origin:string):GuestInvoice{
 if(!invoice||typeof invoice.id!=='string'||!/^[a-zA-Z0-9]{18}$/.test(invoice.id)||
  invoice.checkout_url!==origin+'/pay/checkout/'+invoice.id||!isInvoiceMethod(invoice.method)||
  !instant(invoice.created_at)||!instant(invoice.expires_at)||!decimal(invoice.amount)||!/[1-9]/.test(invoice.amount)||
  !decimal(invoice.amount_usd)||!demoInvoiceAmountAllowed(invoice.amount_usd,invoice.amount_usd,invoice.amount_usd)||
  typeof invoice.address!=='string'||!invoice.address||typeof invoice.recipient!=='string'||!invoice.recipient||!recipientRef(invoice.recipient_ref)||
  !['pending','paid','expired'].includes(invoice.status)||
  invoice.tx_hash!==undefined&&(invoice.status!=='paid'||typeof invoice.tx_hash!=='string'||!/^(?:0x)?[0-9a-fA-F]{64}$/.test(invoice.tx_hash))||
  invoice.included_at!==undefined&&(invoice.status!=='paid'||!instant(invoice.included_at)||Date.parse(invoice.included_at)<Date.parse(invoice.created_at)&&invoice.last_eligible_height===undefined)||
  ['usdt.ton','ton.gram'].includes(invoice.method)&&(!invoice.memo||typeof invoice.memo!=='string')||
  ['bitcoin.btc','litecoin.ltc'].includes(invoice.method)&&(!Number.isSafeInteger(invoice.last_eligible_height)||invoice.last_eligible_height!<=0))
  throw invalid();
 return invoice;
}
function checkedWallet(wallet:Wallet,origin?:string):Wallet{
 if(!wallet||typeof wallet.recipient!=='string'||!Array.isArray(wallet.methods)||!Array.isArray(wallet.invoices)||
    (wallet.recipient?!recipientRef(wallet.recipient_ref):wallet.recipient_ref!==''||wallet.methods.length>0)||
    !/^https:\/\/[a-z0-9.-]+$/.test(wallet.checkout_origin)||new URL(wallet.checkout_origin).origin!==wallet.checkout_origin||
    origin&&origin!==wallet.checkout_origin||wallet.invoices.length>4||new Set(wallet.invoices.map(v=>v?.id)).size!==wallet.invoices.length||
    wallet.usdt_rate!==undefined&&wallet.usdt_rate!==''&&(!decimal(wallet.usdt_rate)||!/[1-9]/.test(wallet.usdt_rate))||
    wallet.example_receivers!==undefined&&(!Array.isArray(wallet.example_receivers)||wallet.example_receivers.length>12||
      wallet.example_receivers.some(row=>!row||!isInvoiceMethod(row.method)||typeof row.address!=='string'||
        !/^[a-zA-Z0-9_-]{1,128}$/.test(row.address))||!!wallet.example_receivers.length&&!wallet.recipient)||
    !wallet.methods.every(m=>isInvoiceMethod(m.method)&&demoInvoiceAmountAllowed(m.min_usd,m.min_usd,m.max_usd)))throw invalid();
 const names=new Map([[wallet.recipient_ref,wallet.recipient]]);
 for(const invoice of wallet.invoices){
  checkedInvoice(invoice,wallet.checkout_origin);
  if(names.has(invoice.recipient_ref)&&names.get(invoice.recipient_ref)!==invoice.recipient)throw invalid();
  names.set(invoice.recipient_ref,invoice.recipient);
 }
 return wallet;
}

// Serialize the initial cookie handshake across tabs on this origin. Restoring
// an active guest never rotates their idempotency scope or issues an invoice.
export async function enterGuest(signal:AbortSignal,expired:()=>void,changed:()=>void){
 const sessionLock=<T>(run:()=>Promise<T>)=>navigator.locks?navigator.locks.request('huetix-guest-session',{signal},run):run();
 const enter=async()=>{
  let session=await request<Session>('session',signal);
  if(!session.active)session=await request<Session>('session',signal,session.csrf,{});
  if(!session.active||!session.csrf)throw invalid();
  return session.csrf;
 };
 const csrf=await sessionLock(enter);
 const [scope,showcase,initial]=await Promise.all([
  invoiceDraftScope(csrf),request<Showcase>('showcase',signal,csrf),request<Wallet>('invoices',signal,csrf),
 ]);
 signal.throwIfAborted();
 let wallet=checkedWallet(initial);
 let revision=0,queue=Promise.resolve();
 let draft=readInvoiceDraft(scope);
 keepInvoiceDraft(scope);
 const handle=(error:unknown)=>{
  if(!signal.aborted&&error instanceof GuestError&&(error.status===401||error.status===403)){
   // A denied method is also 403. Confirm session loss before discarding state.
   if(error.status===401)expired();
   else void request<Session>('session',signal).then(next=>{
    if(!signal.aborted&&(!next.active||next.csrf!==csrf))expired();
   }).catch(()=>{});
  }
 };
 // Polls and explicit link checks must never resolve from an older snapshot.
 // A commit invalidates any read that was already in flight at issuance.
 function refresh(cancel:AbortSignal){
  const operation=queue.then(async()=>{
   signal.throwIfAborted();cancel.throwIfAborted();
   const read=revision;
   try{
    const next=checkedWallet(await request<Wallet>('invoices',AbortSignal.any([signal,cancel]),csrf),wallet.checkout_origin);
    signal.throwIfAborted();cancel.throwIfAborted();
    if(read!==revision)throw invalid();
    const notify=JSON.stringify(wallet)!==JSON.stringify(next);
    wallet=next;
    if(notify)changed();
    return wallet;
   }catch(error){
    handle(error);
    // A lost refresh does not change invoice state. Its optional reference rate
    // cannot be treated as current without a successful read of this revision.
    if(!signal.aborted&&!cancel.aborted&&read===revision&&wallet.usdt_rate){
     wallet={...wallet,usdt_rate:''};
     changed();
    }
    throw error;
   }
  });
  queue=operation.then(()=>{},()=>{});
  return operation;
 }
 let issuing=false;
 return {
  showcase,refresh,scope,
  get wallet(){return wallet},
  get draft(){return draft?.request},
  async price(method:InvoiceMethod,currency:string,amount:string,cancel:AbortSignal){
   try{return await request<unknown>('invoice-price',AbortSignal.any([signal,cancel]),csrf,{method,currency,amount})}
   catch(error){handle(error);throw error}
  },
  async issue(method:InvoiceMethod,amount:string,cancel:AbortSignal){
   signal.throwIfAborted();cancel.throwIfAborted();
   if(issuing)throw invalid();
   const rule=wallet.methods.find(m=>m.method===method);
   if(!draft&&(!rule||!demoInvoiceAmountAllowed(amount,rule.min_usd,rule.max_usd)))throw new GuestError(400);
   // Only retry the saved tuple. The server replays the exact committed
   // invoice, even if the owner has since withdrawn the method.
   const pending:ScopedInvoiceDraft=draft??{scope,request:{method,amount_usd:amount,idempotency_key:crypto.randomUUID(),recipient_ref:wallet.recipient_ref}};
   if(pending.request.method!==method||pending.request.amount_usd!==amount)throw invalid();
   draft=pending;saveInvoiceDraft(pending);issuing=true;
   const retire=()=>{retireInvoiceDraft(pending);draft=undefined};
   try{
    const saved=checkedInvoice(await request<GuestInvoice>('invoices',AbortSignal.any([signal,cancel]),csrf,pending.request),wallet.checkout_origin);
    signal.throwIfAborted();cancel.throwIfAborted();
    if(saved.method!==method||pending.request.recipient_ref&&saved.recipient_ref!==pending.request.recipient_ref||!demoInvoiceAmountAllowed(saved.amount_usd,amount,amount))throw invalid();
    ++revision;
    wallet={...wallet,invoices:[saved,...wallet.invoices.filter(v=>v.id!==saved.id)].slice(0,4)};
    retire();changed();window.dispatchEvent(new Event('huetix-invoice-issued'));
    return saved;
   }catch(error){
    if(error instanceof GuestError&&[400,403,409,422,429].includes(error.status))retire();
    handle(error);throw error;
   }finally{issuing=false}
  },
  async logout(){
   await sessionLock(async()=>{
    try{
     await request('logout',signal,csrf,{});
    }catch(error){
     signal.throwIfAborted();
     // The server may have committed the deletion before the response was
     // lost. Observe the existing cookie without entering a guest session.
     const next=await request<Session>('session',signal);
     if(typeof next?.active!=='boolean'||typeof next.csrf!=='string'||!/^[a-f0-9]{64}$/.test(next.csrf)||
        next.active&&next.csrf===csrf)throw error;
    }
    signal.throwIfAborted();
    if(draft)retireInvoiceDraft(draft);
   });
  },
 };
}
export type GuestAccess=Awaited<ReturnType<typeof enterGuest>>;
