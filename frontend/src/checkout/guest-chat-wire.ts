// Exact buyer-side text protocol shared with the stock checkout's wire contract.
export const buyerChatSeal='huetix-buyer-web-chat-v1';
export const buyerChatLifecycleSeal='huetix-buyer-web-chat-lifecycle-v3';
const tradePattern=/^[A-Za-z0-9]{18}$/;
const keyPattern=/^[A-Za-z0-9_-]{21}[AQgw]$/;
const maxPage=24, maxSequence=64;
export type GuestChatMessage=Readonly<{seq:number;author:'buyer'|'support';text:string;at:string}>;
export type GuestChatSend=Readonly<{request_key:string;text:string}>;
type BrowserSurface=Pick<Location,'href'|'origin'|'pathname'|'protocol'>;
export function exactGuestChatSurface(location:BrowserSurface,trade:string) {
 return tradePattern.test(trade)&&location.protocol==='https:'&&location.origin!=='null'&&
  location.pathname==='/pay/checkout/'+trade&&location.href===location.origin+location.pathname;
}
export function guestChatText(body:string) {
 return typeof body==='string'&&body.length<=2000&&new TextEncoder().encode(body).length<=2000&&
  !/[\u0000-\u0009\u000B-\u001F\u007F-\u009F\u202A-\u202E\u2066-\u2069\uD800-\uDFFF]/u.test(body)&&
  /\P{White_Space}/u.test(body);
}
export function guestChatIntent(text:string,crypto:Pick<Crypto,'getRandomValues'>):GuestChatSend|undefined {
 if(typeof text!=='string')return;
 const body=text.trim();
 if(!guestChatText(body))return;
 const key=crypto.getRandomValues(new Uint8Array(16));
 if(!key.some(byte=>byte!==0))return;
 const request_key=btoa(String.fromCharCode(...key)).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,'');
 if(keyPattern.test(request_key))return Object.freeze({request_key,text:body});
}
const unavailable=()=>new Error('guest_chat_unavailable');
function record(value:unknown,keys:string):value is Record<string,unknown> {
 return value!==null&&typeof value==='object'&&!Array.isArray(value)&&Object.keys(value).join(',')===keys;
}
function timestamp(value:unknown):value is string {
 if(typeof value!=='string'||!(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(value)))return false;
 const secs=value.slice(0,19), ms=Date.parse(secs+'Z');
 return Number.isFinite(ms)&&new Date(ms).toISOString().slice(0,19)===secs;
}
function message(value:unknown,last:number):GuestChatMessage {
 if(!record(value,'seq,author,text,at'))throw unavailable();
 const {seq,author,text,at}=value;
 if(typeof seq!=='number'||!Number.isSafeInteger(seq)||seq<=last||seq>maxSequence||
  (author!=='buyer'&&author!=='support')||typeof text!=='string'||!guestChatText(text)||!timestamp(at))throw unavailable();
 return Object.freeze({seq,author,text,at});
}
export function guestChatPage(value:unknown,last:number):readonly GuestChatMessage[] {
 if(!Number.isSafeInteger(last)||last<0||last>maxSequence||!record(value,'messages')||
  !Array.isArray(value.messages)||value.messages.length>maxPage)throw unavailable();
 const out:GuestChatMessage[]=[];
 for(const row of value.messages){const next=message(row,last);out.push(next);last=next.seq;}
 return Object.freeze(out);
}
export const guestChatRefused=Object.freeze({kind:'refused' as const});
export function guestChatReadGate(){
 let epoch=Object.freeze({});
 return Object.freeze({
  capture:()=>epoch,
  current:(captured:object)=>captured===epoch,
  revoke:()=>{epoch=Object.freeze({});},
 });
}
export function guestChatMayRefresh(started:boolean,busy:boolean,status:string){
 return started&&!busy&&(status==='loading'||status==='error');
}
function noStore(value:string|null){return (value||'').split(',').some(x=>x.trim().toLowerCase()==='no-store');}
async function body(response:Response,signal:AbortSignal) {
 if(response.headers.get('content-type')!=='application/json'||!response.body)throw unavailable();
 const reader=response.body.getReader(),decode=new TextDecoder('utf-8',{fatal:true,ignoreBOM:true});
 let raw='',size=0;
 try {
  while(true){
   signal.throwIfAborted();const part=await reader.read();if(part.done)break;
   size+=part.value.length;if(size>320*1024)throw unavailable();
   raw+=decode.decode(part.value,{stream:true});
  }
  raw+=decode.decode();
  const data:unknown=JSON.parse(raw);
  const canonical=JSON.stringify(data).replace(/[<>&\u2028\u2029]/g,c=>'\\u'+c.charCodeAt(0).toString(16).padStart(4,'0'));
  if(raw!==canonical+'\n')throw unavailable();
  return data;
 }finally{void reader.cancel().catch(()=>undefined);reader.releaseLock();}
}
export function guestChatTransport(trade:string,location:()=>BrowserSurface,send:typeof fetch) {
 const initial=location(),origin=initial.origin;
 if(!exactGuestChatSurface(initial,trade))return;
 const endpoint=initial.pathname+'/support/';
 // A retry key may come only from an explicit call on this scoped transport.
 const intents=new WeakSet<GuestChatSend>(),acknowledged=new WeakSet<GuestChatSend>();
 let active=false;
 let profile:'text'|'v3'|undefined;
 let opened=false,lifecycleOpen=false;
 const current=()=>location().origin===origin&&exactGuestChatSurface(location(),trade);
 async function exchange(path:string,method:'HEAD'|'POST'|'GET',signal:AbortSignal,request?:GuestChatSend) {
  if(!current()||signal.aborted||active)throw unavailable();
  active=true;
  const stop=new AbortController(),cancel=()=>stop.abort();
  signal.addEventListener('abort',cancel,{once:true});
  const timer=setTimeout(cancel,6000);
  const live=()=>!signal.aborted&&!stop.signal.aborted&&current();
  try {
   const url=endpoint+path;
   const init:RequestInit={method,mode:'same-origin',redirect:'error',cache:'no-store',referrerPolicy:'no-referrer',
    credentials:method==='HEAD'?'omit':'same-origin',signal:stop.signal,
    ...(request?{headers:{'Content-Type':'application/json'},body:JSON.stringify(request)}:{})};
   let r=await send(url,init);
   const bound=()=>live()&&r.type==='basic'&&!r.redirected&&r.url===origin+url;
   if(!bound())throw unavailable();
   if(method==='HEAD'&&r.status===401&&/^Basic[ \t]+/i.test(r.headers.get('WWW-Authenticate')||'')){
    void r.body?.cancel().catch(()=>undefined);
    r=await send(url,{...init,credentials:'same-origin'});
    if(!bound())throw unavailable();
   }
   if(method==='HEAD'){
    if(r.status!==204||!noStore(r.headers.get('Cache-Control'))||r.headers.get('X-Huetix-Checkout-Support')!=='web-v1')return;
    const version=r.headers.get('X-Huetix-Checkout-Support-Lifecycle');
    return version===null?'text':version==='v3'?'v3':undefined;
   }
   if(!noStore(r.headers.get('Cache-Control')))throw unavailable();
   if(r.status===404){void r.body?.cancel().catch(()=>undefined);return guestChatRefused;}
   if(path==='open'?(r.status!==200&&r.status!==201):r.status!==200){void r.body?.cancel().catch(()=>undefined);throw unavailable();}
   const value=await body(r,stop.signal);if(!live())throw unavailable();
   return value;
  }finally{clearTimeout(timer);signal.removeEventListener('abort',cancel);active=false;}
 }
 return Object.freeze({
  current,
  async available(signal:AbortSignal){
   const selected=await exchange('availability','HEAD',signal);
   const next=selected==='text'||selected==='v3'?selected:undefined;
   if(profile!==next){opened=false;lifecycleOpen=false;}
   profile=next;
   return profile;
  },
  async lifecycle(signal:AbortSignal){
   if(profile!=='v3'||!opened)throw unavailable();
   lifecycleOpen=false;
   const result=await exchange('lifecycle-v1','GET',signal);
   if(result===guestChatRefused){opened=false;return guestChatRefused;}
   if(!record(result,'closed')||typeof result.closed!=='boolean')throw unavailable();
   lifecycleOpen=!result.closed;
   return result.closed?'closed' as const:'open' as const;
  },
  async open(signal:AbortSignal){
   if(!profile)throw unavailable();
   const r=await exchange('open','POST',signal);
   if(r===guestChatRefused)return false;
   if(!record(r,'opened')||r.opened!==true)throw unavailable();
   opened=true;lifecycleOpen=false;
   return true;
  },
  async read(after:number,signal:AbortSignal){
   if(!profile||!opened||!Number.isSafeInteger(after)||after<0||after>maxSequence)throw unavailable();
   const result=await exchange('messages?after='+after,'GET',signal);
   if(result===guestChatRefused){opened=false;lifecycleOpen=false;return guestChatRefused;}
   return guestChatPage(result,after);
  },
  prepare(text:string,crypto:Pick<Crypto,'getRandomValues'>){
   if(!profile||!opened||profile==='v3'&&!lifecycleOpen||!current())return;
   const intent=guestChatIntent(text,crypto);if(intent)intents.add(intent);return intent;
  },
  async submit(intent:GuestChatSend,signal:AbortSignal){
   if(!intents.has(intent)||signal.aborted||!current())throw unavailable();
   // The original mounted consumer may have become hidden after this exact
   // server ACK. Its retry never dispatches again before consuming that ACK.
   if(acknowledged.has(intent))return true;
   if(!profile||!opened||profile==='v3'&&!lifecycleOpen)throw unavailable();
   if(profile==='v3')lifecycleOpen=false;
   const result=await exchange('messages','POST',signal,intent);
   if(result===guestChatRefused){opened=false;return false;}
   const confirmed=message(result,0);
   if(confirmed.author!=='buyer'||confirmed.text!==intent.text)throw unavailable();
   acknowledged.add(intent);
   return true;
  },
  consumeAcknowledged(intent:GuestChatSend){
   if(!current()||!acknowledged.delete(intent))return false;
   intents.delete(intent);
   return true;
  }
 });
}
