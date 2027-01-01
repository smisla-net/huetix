export type InvoiceDraft = {method:string; amount_usd:string; idempotency_key:string; recipient_ref?:string};
export type ScopedInvoiceDraft = {scope:string; request:InvoiceDraft};
type DraftStore = Pick<Storage,'getItem'|'setItem'|'removeItem'>;

const key='huetix.demo.request';

export async function invoiceDraftScope(csrf:string):Promise<string>{
 const bytes=new TextEncoder().encode('huetix.demo.invoice-draft.v1\0'+csrf);
 const digest=await crypto.subtle.digest('SHA-256',bytes);
 return Array.from(new Uint8Array(digest),byte=>byte.toString(16).padStart(2,'0')).join('');
}

export function readInvoiceDraft(scope:string,store?:DraftStore):ScopedInvoiceDraft|undefined{
 try{
  const saved=JSON.parse((store??sessionStorage).getItem(key)??'null');
  const request=saved?.request;
  if(saved?.scope===scope&&typeof request?.method==='string'&&typeof request.amount_usd==='string'&&typeof request.idempotency_key==='string'){
   const ref=request.recipient_ref;
   if(ref!==undefined&&(typeof ref!=='string'||!/^prj_[0-9a-f]{32}$/.test(ref)))return;
   return {scope,request:{method:request.method,amount_usd:request.amount_usd,idempotency_key:request.idempotency_key,...(ref?{recipient_ref:ref}:{})}};
  }
 }catch{/* The current attempt still has its in-memory form state. */}
}

export function saveInvoiceDraft(draft:ScopedInvoiceDraft,store?:DraftStore){
 try{(store??sessionStorage).setItem(key,JSON.stringify(draft))}catch{/* The form still retries in memory. */}
}

export function keepInvoiceDraft(scope?:string,store?:DraftStore){
 try{if(!scope||!readInvoiceDraft(scope,store))(store??sessionStorage).removeItem(key)}catch{/* Storage may be disabled. */}
}

export function retireInvoiceDraft(draft:ScopedInvoiceDraft,store?:DraftStore){
 try{
  const saved=readInvoiceDraft(draft.scope,store);
  if(saved?.request.idempotency_key===draft.request.idempotency_key)(store??sessionStorage).removeItem(key);
 }catch{/* Storage may be disabled. */}
}
