import {useEffect,useRef,useState,type FormEvent} from 'react';
import {Archive,ArrowDown,Check,Clock3,LockKeyhole,MessageCircle,MessagesSquare,Paperclip,RefreshCw,Send,TriangleAlert} from 'lucide-react';
import {Button} from '../registry/ui/button';
import {Dialog,DialogPopup,DialogTitle,DialogTrigger} from '../registry/ui/dialog';
import {useMediaQuery} from '../registry/hooks/use-media-query';
import type {Lang} from '../i18n';
import {buyerChatSeal,buyerChatLifecycleSeal,guestChatMayRefresh,guestChatReadGate,guestChatRefused,guestChatText,guestChatTransport,type GuestChatMessage,type GuestChatSend} from './guest-chat-wire';

const ru={label:'Чат с поддержкой',title:'Поддержка магазина',dialog:'Переписка',close:'Закрыть',consent:'Откройте диалог по этому счёту. Не отправляйте пароли и секретные фразы кошелька.',start:'Начать чат',opening:'Открываем чат…',empty:'Сообщений пока нет',text:'Текст сообщения',hint:'Сообщение…',send:'Отправить сообщение',attach:'Вложения недоступны',buyer:'Вы',staff:'Поддержка',sent:'Отправлено',closed:'Обращение закрыто',unavailable:'Переписка недоступна',retry:'Повторить',error:'Не удалось загрузить переписку',unconfirmed:'Доставка не подтверждена',retrySend:'Повторить исходное',capacity:'Достигнут лимит сообщений',latest:'К последним сообщениям'};
const en:typeof ru={label:'Chat with support',title:'Store support',dialog:'Conversation',close:'Close',consent:'Open a conversation about this invoice. Please do not send passwords or wallet recovery phrases.',start:'Start chat',opening:'Opening chat…',empty:'No messages yet',text:'Message text',hint:'Message…',send:'Send message',attach:'Attachments unavailable',buyer:'You',staff:'Support',sent:'Sent',closed:'Ticket closed',unavailable:'Conversation unavailable',retry:'Try again',error:'Could not load this conversation',unconfirmed:'Delivery unconfirmed',retrySend:'Retry original',capacity:'Message limit reached',latest:'Jump to latest messages'};
const zh:typeof ru={label:'联系客服',title:'商店客服',dialog:'对话',close:'关闭',consent:'就此账单开始对话。请勿发送密码或钱包恢复短语。',start:'开始对话',opening:'正在打开对话…',empty:'暂无消息',text:'消息内容',hint:'消息…',send:'发送消息',attach:'附件不可用',buyer:'您',staff:'客服',sent:'已发送',closed:'工单已关闭',unavailable:'对话不可用',retry:'重试',error:'无法加载对话',unconfirmed:'送达尚未确认',retrySend:'重发原消息',capacity:'已达消息上限',latest:'跳到最新消息'};
const labels:Record<Lang,typeof ru>={ru,en,'zh-Hans':zh};
type Profile='text'|'v3';
type Life='unverified'|'open'|'closed'|'unavailable';
type Status='loading'|'ready'|'error'|'refused';
type Pending=Readonly<{intent:GuestChatSend;draft:string}>;
type Transport=NonNullable<ReturnType<typeof guestChatTransport>>;

export function BuyerGuestChat({trade,lang}:{trade:string;lang:Lang}){
 const t=labels[lang],wide=useMediaQuery('xl');
 const [profile,setProfile]=useState<Profile>(),[open,setOpen]=useState(false),[started,setStarted]=useState(false);
 const [life,setLife]=useState<Life>('unverified'),[status,setStatus]=useState<Status>('loading'),[loading,setLoading]=useState(false);
 const [rows,setRows]=useState<readonly GuestChatMessage[]>([]),[draft,setDraft]=useState(''),[pending,setPending]=useState<Pending>();
 const transport=useRef<Transport|undefined>(undefined),flight=useRef<AbortController|undefined>(undefined);
 const cursor=useRef(0),scope=useRef<AbortController|undefined>(undefined),draftRef=useRef('');
 const pendingRef=useRef<Pending|undefined>(undefined),openRef=useRef(false);
 const messageBox=useRef<HTMLTextAreaElement>(null),log=useRef<HTMLDivElement>(null);
 const [jump,setJump]=useState(false),stick=useRef(true);
 const [reads]=useState(guestChatReadGate);
 const invalidateTranscript=()=>{
  reads.revoke();cursor.current=0;stick.current=true;setJump(false);
  setRows([]);setLife('unverified');setStatus('loading');
 };
 useEffect(()=>{
  if(!window.isSecureContext||!window.crypto?.getRandomValues||
    document.body.getAttribute('data-checkout-support-client')!=='web-v1')return;
  const client=guestChatTransport(trade,()=>window.location,(...args)=>fetch(...args));
  if(!client)return;
  const lifeScope=new AbortController();scope.current=lifeScope;transport.current=client;
  const v3Client=document.body.getAttribute('data-checkout-support-lifecycle-client')==='v3';
  const probe=()=>{
   if(lifeScope.signal.aborted||!client.current())return;
   void client.available(lifeScope.signal).then(value=>{if(!lifeScope.signal.aborted&&client.current())setProfile(value==='v3'&&!v3Client?undefined:value);},()=>{});
  };
  const hide=()=>{
   flight.current?.abort();openRef.current=false;setOpen(false);setProfile(undefined);
   // Preserve an unresolved request only in this mounted document. No send
   // or reopen is automatically attempted on bfcache restore.
   invalidateTranscript();
  };
  const restore=(event:PageTransitionEvent)=>{if(event.persisted)probe();};
  window.addEventListener('pagehide',hide);window.addEventListener('pageshow',restore);
  probe();
  return ()=>{
   lifeScope.abort();flight.current?.abort();transport.current=undefined;openRef.current=false;
   window.removeEventListener('pagehide',hide);window.removeEventListener('pageshow',restore);
  };
 },[trade]);
 useEffect(()=>{
  const target=log.current;
  if(!target||!stick.current)return;
  target.scrollTop=target.scrollHeight;
 },[rows,open]);
 const live=()=>!scope.current?.signal.aborted&&!!transport.current?.current();
 const setPendingIntent=(value?:Pending)=>{pendingRef.current=value;setPending(value);};
 const changeDraft=(value:string)=>{draftRef.current=value;setDraft(value);};
 const refused=()=>{
  invalidateTranscript();setStatus('refused');setLife('unavailable');setProfile(undefined);
  setPendingIntent(undefined);changeDraft('');
 };
 const run=async(task:(client:Transport,signal:AbortSignal,allowed:()=>boolean)=>Promise<void>)=>{
  const client=transport.current;
  if(!client||!live()||!openRef.current||document.hidden||flight.current)return;
  const ticketView=reads.capture(),attempt=new AbortController();flight.current=attempt;setLoading(true);
  const allowed=()=>!attempt.signal.aborted&&flight.current===attempt&&openRef.current&&live()&&!document.hidden&&reads.current(ticketView);
  try{await task(client,attempt.signal,allowed);}
  catch{if(allowed()){invalidateTranscript();setStatus('error');}}
  finally{if(flight.current===attempt){flight.current=undefined;if(live())setLoading(false);}}
 };
 const read=async(client:Transport,signal:AbortSignal,allowed:()=>boolean)=>{
  if(profile==='v3'){
   const mode=await client.lifecycle(signal);
   if(!allowed())return;
   if(mode===guestChatRefused){refused();return;}
   if(mode!=='open'&&mode!=='closed')throw Error('invalid lifecycle');
   setLife(mode);
  }
  const next=await client.read(cursor.current,signal);
  if(!allowed())return;
  if(next===guestChatRefused){refused();return;}
  if(!Array.isArray(next))throw Error('invalid transcript');
  if(next.length){cursor.current=next[next.length-1].seq;setRows(previous=>[...previous,...next]);}
  if(profile==='text')setLife('open');
  setStatus('ready');
 };
 useEffect(()=>{
  if(!open||!started||!profile)return;
  const poll=()=>{if(!document.hidden&&!pendingRef.current)void run(read);};
  // A pending send may be followed by an EXPLICIT transcript refresh, but
  // background polling never replays it or uses it to advance the cursor.
  void run(read);
  const timer=window.setInterval(poll,15000);
  const visibility=()=>{if(document.hidden)invalidateTranscript();else void run(read);};
  document.addEventListener('visibilitychange',visibility);window.addEventListener('online',poll);
  return()=>{clearInterval(timer);document.removeEventListener('visibilitychange',visibility);window.removeEventListener('online',poll);};
 },[open,started,profile]); // generation/profile changes replace this polling closure
 const toggle=(next:boolean)=>{
  if(next&&(!profile||!live()))return;
  invalidateTranscript();openRef.current=next;setOpen(next);
  if(!next)flight.current?.abort();
 };
 const start=()=>void run(async(client,signal,allowed)=>{
  setStatus('loading');
  if(!await client.open(signal)){if(allowed())refused();return;}
  if(!allowed())return;
  setStarted(true);
  if(profile==='text')setLife('open');
  await read(client,signal,allowed);
 });
 const submit=(e?:FormEvent)=>{
  e?.preventDefault();
  if(!started||status!=='ready'&&!pendingRef.current||profile==='v3'&&life!=='open'||cursor.current>=64)return;
  // The retry control reuses the exact intent, regardless of draft edits.
  void run(async(client,signal,allowed)=>{
   const original=pendingRef.current;
   const next=original??(()=>{const value=draftRef.current,intent=client.prepare(value,window.crypto);return intent?{intent,draft:value}:undefined;})();
   if(!next)return;
   if(profile==='v3'){
    const mode=await client.lifecycle(signal);
    if(!allowed())return;
    if(mode===guestChatRefused){refused();return;}
    if(mode!=='open'){setLife('closed');return;}
   }
   const originatingScope=scope.current;
   setPendingIntent(next);
   if(!await client.submit(next.intent,signal)){if(allowed())refused();return;}
   // Commit a verified ACK for this exact still-mounted transport even if the
   // tab became hidden or modal closed. Never publish a transcript offscreen.
   if(!originatingScope||originatingScope.signal.aborted||scope.current!==originatingScope||
      transport.current!==client||pendingRef.current!==next||!client.consumeAcknowledged(next.intent))return;
   setPendingIntent(undefined);if(draftRef.current===next.draft)changeDraft('');
   // A reply may precede our message. Only ordered GET advances the cursor.
   if(allowed())await read(client,signal,allowed);
  });
 };
 if(!profile&&status!=='refused')return null;
 const composing=started&&life==='open'&&status==='ready'&&cursor.current<64;
 const date=new Intl.DateTimeFormat(lang,{day:'numeric',month:'long',timeZone:'UTC'});
 const time=new Intl.DateTimeFormat(lang,{hour:'2-digit',minute:'2-digit',timeZone:'UTC'});
 return <Dialog open={open} onOpenChange={toggle} modal={!wide} disablePointerDismissal={wide}>
  {profile&&<DialogTrigger aria-label={t.label} title={t.label} render={<Button size="icon-xl" className="support-buyer-support" data-checkout-chat-build={buyerChatSeal} data-checkout-lifecycle-build={profile==='v3'?buyerChatLifecycleSeal:undefined}/>}>
   <MessageCircle size={24} aria-hidden="true"/>
  </DialogTrigger>}
  <DialogPopup className="support-chat-popup" portalProps={{className:wide?'support-chat-side':undefined}}
   initialFocus={kind=>kind==='touch'?null:messageBox.current} closeProps={{'aria-label':t.close}}>
   <DialogTitle className="sr-only">{t.title}</DialogTitle>
   <section className="support-conversation" data-closed={life==='closed'} aria-label={t.dialog} data-support-thread={trade}>
    <header className="support-thread-head"><span className="support-thread-icon"><MessagesSquare size={18}/></span><div className="inbox-thread-name"><strong>{t.title}</strong><span>{trade}</span></div></header>
    {status==='refused'?<div className="support-empty" role="status"><LockKeyhole size={18}/><strong>{t.unavailable}</strong></div>:!started?
     <div className="support-empty"><MessageCircle size={18}/><p>{t.consent}</p><Button variant="outline" disabled={loading} onClick={start}>{loading?t.opening:t.start}</Button>{status==='error'&&<p role="alert">{t.error}</p>}</div>:<>
     {status==='loading'&&<div className="support-empty" role="status">{t.opening}{guestChatMayRefresh(started,loading,status)&&<Button type="button" variant="outline" size="sm" onClick={()=>void run(read)}><RefreshCw/>{t.retry}</Button>}</div>}
     {status==='ready'&&<div className="support-transcript" ref={log} role="log" aria-label={t.dialog} aria-busy={loading} onScroll={e=>{const q=e.currentTarget;stick.current=q.scrollHeight-q.scrollTop-q.clientHeight<40;setJump(!stick.current);}}>
      {rows.length?rows.map((m,i)=><div key={m.seq} data-message-id={m.seq} className={'support-bubble-row '+(m.author==='buyer'?'own':'incoming')}>
       {(!i||rows[i-1].at.slice(0,10)!==m.at.slice(0,10))&&<div className="support-day">{date.format(new Date(m.at))} · UTC</div>}
       <div className="support-bubble">{m.text}</div><time dateTime={m.at}><span className="sr-only">{m.author==='buyer'?t.buyer:t.staff} · </span>{time.format(new Date(m.at))}{m.author==='buyer'&&<span className="support-channel-receipt" data-message-state="sent" role="img" title={t.sent} aria-label={t.sent}><Check size={14}/></span>}</time>
      </div>):<div className="support-empty" role="status"><MessageCircle size={18}/><strong>{t.empty}</strong></div>}
     </div>}
     {status==='ready'&&jump&&<div className="inbox-attachment-jump"><Button variant="outline" size="icon" aria-label={t.latest} onClick={()=>{const q=log.current;if(q){stick.current=true;q.scrollTop=q.scrollHeight;setJump(false);}}}><ArrowDown/></Button></div>}
     {status==='error'&&<div className="support-empty" role="status"><TriangleAlert size={18}/><strong>{t.error}</strong><Button variant="outline" size="sm" disabled={!guestChatMayRefresh(started,loading,status)} onClick={()=>void run(read)}><RefreshCw/>{t.retry}</Button></div>}
     {status==='ready'&&life==='closed'?<div className="inbox-closed" data-ticket-closed role="status"><Archive size={16}/>{t.closed}</div>:cursor.current>=64?
      <div className="inbox-closed" data-chat-limit="capacity" role="status">{t.capacity}</div>:composing&&
      <form className="support-compose" onSubmit={submit}>
       {pending&&<div className="support-uncertain" role="status"><Clock3 size={15}/><div><strong>{t.unconfirmed}</strong><span>{pending.intent.text}</span></div><Button type="button" variant="outline" size="sm" disabled={loading} onClick={()=>submit()}>{t.retrySend}</Button></div>}
       <div className="support-compose-row"><Button type="button" size="icon" variant="outline" disabled aria-label={t.attach} title={t.attach}><Paperclip size={18}/></Button>
        <textarea ref={messageBox} rows={1} maxLength={2000} aria-label={t.text} placeholder={t.hint} value={draft} onChange={e=>changeDraft(e.target.value)}
         onKeyDown={e=>{if(e.key==='Enter'&&!e.shiftKey&&!e.nativeEvent.isComposing){e.preventDefault();if(!pending)submit();}}}/>
        <Button size="icon" type="submit" disabled={loading||!!pending||!guestChatText(draft.trim())} aria-label={t.send}><Send size={17}/></Button>
       </div>
      </form>}
    </>}
   </section>
  </DialogPopup>
 </Dialog>;
}
