import {useEffect,useRef,useState} from 'react';
import {Archive,ArchiveRestore,ArrowDown,ArrowLeft,ArrowUpRight,Check,CheckCheck,Clock3,LockKeyhole,MessageCircle,MessagesSquare,Paperclip,RefreshCw,Send,TriangleAlert} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Dialog,DialogTrigger,DialogPopup,DialogTitle} from './registry/ui/dialog';
import {useMediaQuery} from './registry/hooks/use-media-query';
import {dayKey,formatDate,formatTime} from './owner-time';
import type {Lang} from './i18n';
import './workspace.css';
import './checkout-contact.css';

export type Brand={quote?:unknown;help_url?:string;return_url?:string;description?:string;title:string;logo:string;accent:string;language:string;purpose:boolean;hide_purpose?:boolean;support:boolean}
export type History={messages:{id:number;buyer:boolean;sent:string;seen:boolean;text:string;photo:string;request_id?:string}[];closed:boolean}
export function Picture({value,size=48}:{value:string;size?:number}){
 const ref=useRef<HTMLCanvasElement>(null);
 useEffect(()=>{
  let active=true;
  void createImageBitmap(new Blob([Uint8Array.from(atob(value),c=>c.charCodeAt(0))],{type:'image/jpeg'})).then(img=>{
   const cn=ref.current;
   if(active&&cn){cn.width=img.width;cn.height=img.height;cn.getContext('2d')?.drawImage(img,0,0)}
   img.close()
  }).catch(()=>{});
  return ()=>{active=false}
 },[value]);
 return <canvas className={size===48?'hx-brand-picture':'hx-chat-picture'} ref={ref} aria-label="JPEG"/>;
}
export async function photoData(file:File,size:number){
 if(!['image/jpeg','image/png','image/webp'].includes(file.type)||file.size>4*1024*1024)throw Error();
 const img=await createImageBitmap(file);
 try{
 const scale=Math.min(1,size/Math.max(img.width,img.height));
 const canvas=document.createElement('canvas');
 canvas.width=Math.max(1,Math.round(img.width*scale));canvas.height=Math.max(1,Math.round(img.height*scale));
 canvas.getContext('2d')!.drawImage(img,0,0,canvas.width,canvas.height);
 const result=canvas.toDataURL('image/jpeg',.76).split(',')[1];
 if(!result||result.length>290000)throw Error();
 return result;
 }finally{img.close()}
}
export type Msg={action:'send'|'read'|'close'|'open';text?:string;photo?:string;request_id?:string};
type Send=Msg&{action:'send';request_id?:string};
const chatText=(lang:Lang)=>(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
const randomHex=(size:number)=>Array.from(crypto.getRandomValues(new Uint8Array(size)),n=>n.toString(16).padStart(2,'0')).join('');

class ContactError extends Error {
 constructor(readonly kind:'disabled'|'rejected'|'unknown'){super(kind)}
}
export type ConversationDraft={text:string;photo:string;pending?:Send};
type InboxThread={name:string;trade:string;readOnly?:boolean;draft?:ConversationDraft;onDraft?:(draft:ConversationDraft)=>void;back?:()=>void;onOrder?:()=>void;onRead?:(history:History)=>void};
type ConversationProps={
 call:(message:Msg,signal:AbortSignal)=>Promise<History>;lang:Lang;active?:boolean;
}&({buyer:true;trade:string;inbox?:never}|{buyer:false;trade?:never;inbox:InboxThread});

export function Conversation({call,buyer,lang,active=true,trade,inbox}:ConversationProps){
 const t=chatText(lang),readOnly=!!inbox?.readOnly;
 const [history,setHistory]=useState<History>();
 const draft=useRef<ConversationDraft>(inbox?.draft??{text:'',photo:''});
 const [text,updateText]=useState(draft.current.text),[photo,updatePhoto]=useState(draft.current.photo);
 const [error,setError]=useState<'disabled'|'rejected'|'unknown'|'read'|'image'|undefined>(draft.current.pending?'unknown':undefined);
 const [busy,wait]=useState(false),[preparing,setPreparing]=useState(false);
 const [uncertain,setUncertain]=useState<Send|undefined>(draft.current.pending);
 const pending=useRef<AbortController|null>(null), end=useRef<HTMLDivElement>(null);
 const currentCall=useRef(call);
 const pendingSend=useRef<Send>(draft.current.pending);
 const draftCallback=useRef(inbox?.onDraft);
 const mounted=useRef(false);
 useEffect(()=>{draftCallback.current=inbox?.onDraft},[inbox?.onDraft]);
 function saveDraft(change:Partial<ConversationDraft>){
  if(readOnly)return;
  draft.current={...draft.current,...change};
  draftCallback.current?.(draft.current);
 }
 function setText(value:string){if(!readOnly){updateText(value);saveDraft({text:value})}}
 function setPhoto(value:string){if(!readOnly){updatePhoto(value);saveDraft({photo:value})}}
 useEffect(()=>{currentCall.current=call},[call]);
 function clearDraft(){
  pendingSend.current=undefined;setUncertain(undefined);updateText('');updatePhoto('');saveDraft({text:'',photo:'',pending:undefined});
 }
 async function run(action:Msg['action']){
  if(pending.current||readOnly&&action!=='read')return;
  const active=new AbortController();pending.current=active;
  let intent:Msg={action};
  if(action==='send'){
   intent=pendingSend.current??{action,text:text.trim(),photo,request_id:randomHex(16)};
   pendingSend.current=intent as Send;
   saveDraft({pending:pendingSend.current});
  }
  if(action!=='read'){wait(true);setError(undefined)}
  try{
   const result=await currentCall.current(intent,active.signal);
   if(active.signal.aborted)return;
   if(!result.messages.every(m=>m&&Number.isFinite(Date.parse(m.sent))))throw new ContactError('unknown');
   if(!buyer&&result.messages.some(m=>m.buyer)&&!history?.messages.length)window.dispatchEvent(new Event('huetix-inbox-read'));
   setHistory(result);
   inbox?.onRead?.(result);
   const receipt=pendingSend.current?.request_id;
   if(action==='send'||receipt&&result.messages.some(message=>message.buyer===buyer&&message.request_id===receipt)){
    clearDraft();setError(undefined);
   }else if(action==='read'){
    setError(previous=>previous==='read'||previous==='disabled'?undefined:previous);
   }
  }catch(failure){
   if(active.signal.aborted)return;
   if(failure instanceof ContactError&&failure.kind==='disabled'){
    setHistory(undefined);setError('disabled');
   }else if(action==='send'&&pendingSend.current){
    if(failure instanceof ContactError&&failure.kind==='rejected'){
     pendingSend.current=undefined;saveDraft({pending:undefined});setUncertain(undefined);setError('rejected');
    }else{
     setUncertain(pendingSend.current);setError('unknown');
    }
   }else{
    setError(previous=>previous==='unknown'?previous:action==='read'?'read':'unknown');
   }
  }finally{
   if(pending.current===active){pending.current=null;wait(false)}
  }
 }
 useEffect(()=>{mounted.current=true;return()=>{mounted.current=false;pending.current?.abort();pending.current=null}},[]);
 useEffect(()=>{
  if(!active)return;
  void run('read');
  const timer=setInterval(()=>{if(!document.hidden)void run('read')},15000);
  return()=>clearInterval(timer);
 },[active]);
 const thread=useRef<HTMLElement>(null);
 // Read replies arrive after the popup mounts. Transfer focus only on its
 // first load, and leave touch keyboards and an existing selection alone.
 const loaded=!!history||!!error;
 useEffect(()=>{
  if(!buyer||!active||!loaded||window.matchMedia('(pointer: coarse)').matches)return;
  const target=thread.current?.querySelector<HTMLElement>('textarea,[role="alert"] button');
  const trigger=document.activeElement;
  if(trigger===document.body||trigger?.closest('.support-chat-popup,[data-contact-seller]'))target?.focus({preventScroll:true});
 },[active,buyer,loaded]);
 const [jump,setJump]=useState(false);
 const stick=useRef(true),attach=useRef<HTMLInputElement>(null);
 useEffect(()=>{
  const box=end.current;
  if(box&&stick.current)box.scrollTop=box.scrollHeight;
 },[history?.messages.length,active]);
 const problems=<>
  {error==='image'&&<p role="alert">{t('Поддерживаются JPEG, PNG и WebP до 4 МБ.','JPEG, PNG and WebP up to 4 MB are supported.','支持最大 4 MB 的 JPEG、PNG 和 WebP。')}</p>}
  {error==='rejected'&&<p role="alert">{t('Сообщение не принято. Проверьте состояние обращения.','Message rejected. Check the conversation status.','消息未被接受，请检查对话状态。')}</p>}
  {error==='unknown'&&<div className="support-uncertain" role="status">
   <Clock3 size={16}/><div><strong>{t('Ответ потерян','Response lost','响应丢失')}</strong>
   <p>{t('Проверьте, появилось ли сообщение в переписке.','Check whether the message appears in the conversation.','请检查对话中是否已有此消息。')}</p></div>
   {uncertain&&<Button variant="outline" disabled={readOnly||busy} onClick={()=>void run('send')}>{t('Повторить это сообщение','Retry this message','重试此消息')}</Button>}
   {uncertain&&<Button variant="ghost" disabled={readOnly||busy} onClick={()=>{clearDraft();setError(undefined)}}>{t('Отменить повтор','Discard retry','取消重试')}</Button>}
  </div>}
 </>;
 const addPhoto=t('Добавить изображение','Attach image','添加图片');
 const upload=<input type="file" ref={attach} hidden accept="image/jpeg,image/png,image/webp" aria-label={addPhoto} disabled={readOnly||busy||preparing} onChange={e=>{
  if(readOnly)return;
  const f=e.target.files?.[0];e.target.value='';
  if(f){
   setPreparing(true);
   void photoData(f,768).then(value=>{if(mounted.current){setPhoto(value);setError(undefined)}}).catch(()=>{if(mounted.current)setError('image')}).finally(()=>{if(mounted.current)setPreparing(false)});
  }
 }}/>;
 const preview=photo&&<div className="hx-contact-attachment"><Picture value={photo} size={120}/><Button variant="outline" type="button" disabled={readOnly||busy} onClick={()=>setPhoto('')}>{t('Убрать фото','Remove photo','移除图片')}</Button></div>;
 const support=t('Поддержка магазина','Store support','商店客服');
 const title=t('Переписка','Conversation','对话');
 const close=t('Закрыть обращение','Close ticket','关闭工单');
 const sent=t('Отправлено','Sent','已发送'),seen=t('Прочитано','Read','已读');
 const date=new Intl.DateTimeFormat(lang,{day:'numeric',month:'long',timeZone:'UTC'});
 const time=new Intl.DateTimeFormat(lang,{hour:'2-digit',minute:'2-digit',timeZone:'UTC'});
 const day=(stamp:string)=>buyer?dayKey(stamp,'UTC'):dayKey(stamp);
 const rows=history?.messages??[];
 const order=buyer?trade:inbox.trade;
 const retry=<Button type="button" variant="outline" size="sm" onClick={()=>void run('read')}><RefreshCw/>{t('Повторить','Try again','重试')}</Button>;
 return <section ref={thread} className={'support-conversation'+(readOnly?' guest-pane':'')} data-guest-readonly={readOnly||undefined} data-buyer-chat={buyer||undefined} data-closed={!!history?.closed} aria-label={title} data-support-thread={order}>
  <header className="support-thread-head">
   {inbox?.back&&<Button variant="ghost" size="icon-sm" onClick={inbox.back} aria-label={t('Назад к обращениям','Back to inbox','返回收件箱')}><ArrowLeft/></Button>}
   <span className="support-thread-icon"><MessagesSquare size={18}/></span>
   <div className="inbox-thread-name">
    {inbox?.onOrder?<button className="inbox-order" type="button" data-support-order={order} onClick={inbox.onOrder} aria-label={t('Открыть заказ','Open order','查看订单')+' '+order}><strong>{order}</strong><ArrowUpRight size={15}/></button>:<strong>{buyer?support:order}</strong>}
    <span title={inbox?.name}>{buyer?order:inbox?.name}</span>
   </div>
   {inbox&&history&&!history.closed&&<Button variant="outline" size="sm" className="inbox-close-ticket" aria-label={close} disabled={readOnly||busy} title={close} data-close-ticket onClick={()=>void run('close')}>
    <Archive size={15}/><span>{t('Закрыть','Close','关闭')}</span>
   </Button>}
  </header>
  {error==='disabled'?<div className="support-empty" role="status"><LockKeyhole size={23}/><strong>{t('Переписка недоступна','Conversation unavailable','对话不可用')}</strong></div>:
   !history?error==='read'||error==='unknown'?<div className="support-empty" role="alert"><TriangleAlert size={23}/><strong>{t('Не удалось загрузить переписку','Could not load this conversation','无法加载对话')}</strong>{retry}</div>:
    <div className="support-empty" role="status">{t('Загрузка переписки…','Loading conversation…','正在加载对话…')}</div>:<>
   <div className="support-transcript" ref={end} role="log" aria-label={title} onScroll={e=>{
    const box=e.currentTarget;stick.current=box.scrollHeight-box.scrollTop-box.clientHeight<40;setJump(!stick.current);
   }}>
    {rows.length?rows.map((m,i)=><div key={m.id} data-message-id={m.id} className={'support-bubble-row '+(m.buyer===buyer?'own':'incoming')}>
     {(!i||day(rows[i-1].sent)!==day(m.sent))&&<div className="support-day">{buyer?date.format(new Date(m.sent))+' · UTC':formatDate(m.sent,lang)}</div>}
     <div className="support-bubble">{m.text}{m.photo&&<Picture value={m.photo} size={300}/>}</div>
     <time dateTime={m.sent}><span className="sr-only">{m.buyer?t('Покупатель','Buyer','买家'):t('Поддержка','Support','客服')} · </span>{buyer?time.format(new Date(m.sent)):formatTime(m.sent,lang)}
      {m.buyer===buyer&&<span className={'support-channel-receipt '+(m.seen?'is-read':'')} data-message-state={m.seen?'read':'sent'} role="img" title={m.seen?seen:sent} aria-label={m.seen?seen:sent}>{m.seen?<CheckCheck size={14}/>:<Check size={14}/>}</span>}
     </time>
    </div>):<div className="support-empty" role="status"><MessageCircle size={23}/><strong>{t('Сообщений пока нет','No messages yet','暂无消息')}</strong></div>}
   </div>
   {jump&&<div className="inbox-attachment-jump"><Button variant="outline" size="icon" aria-label={t('К последним сообщениям','Jump to latest messages','跳到最新消息')} data-jump-latest onClick={()=>{const box=end.current;if(box){stick.current=true;box.scrollTop=box.scrollHeight;setJump(false)}}}><ArrowDown/></Button></div>}
   {error==='read'&&<div role="alert">{t('Нет связи с чатом.','Chat could not connect.','无法连接聊天。')}{retry}</div>}
   {problems}
   {history.closed?<div className="inbox-closed" data-ticket-closed role="status"><Archive size={16}/>{t('Обращение закрыто','Ticket closed','工单已关闭')}
     {inbox&&<Button size="sm" variant="outline" disabled={readOnly||busy} data-reopen-ticket onClick={()=>void run('open')}><ArchiveRestore/>{t('Возобновить','Reopen','重新打开')}</Button>}
    </div>:!uncertain&&<form className="support-compose" onSubmit={e=>{e.preventDefault();if(!readOnly&&!busy&&!preparing&&(text.trim()||photo))void run('send')}}>
     {preview}{upload}
     <div className="support-compose-row">
      <Button type="button" size="icon" variant="outline" disabled={readOnly||busy||preparing} aria-label={addPhoto} onClick={()=>attach.current?.click()}><Paperclip size={18}/></Button>
      <textarea rows={1} value={text} disabled={readOnly||busy} maxLength={1000} aria-label={t('Текст сообщения','Message text','消息内容')} placeholder={t('Сообщение…','Message…','输入消息…')}
       onChange={e=>setText(e.target.value)} onKeyDown={e=>{if(e.key==='Enter'&&!e.shiftKey&&!e.nativeEvent.isComposing){e.preventDefault();e.currentTarget.form?.requestSubmit()}}}/>
      <Button size="icon" type="submit" loading={busy} disabled={readOnly||busy||preparing||(!text.trim()&&!photo)} aria-label={t('Отправить сообщение','Send message','发送消息')}><Send size={17}/></Button>
     </div>
    </form>}
  </>}
 </section>;
}

const validBrand=(value:unknown):value is Brand=>!!value&&typeof value==='object'&&
 'title' in value&&typeof value.title==='string'&&'logo' in value&&typeof value.logo==='string'&&
 'accent' in value&&typeof value.accent==='string'&&'language' in value&&typeof value.language==='string'&&
 'purpose' in value&&typeof value.purpose==='boolean'&&'support' in value&&typeof value.support==='boolean';

export function useCheckoutBrand(trade:string|undefined,onLanguage:(lang:Lang)=>void){
 const [result,set]=useState<{trade:string;brand:Brand}>();
 const changeLanguage=useRef(onLanguage);
 useEffect(()=>{changeLanguage.current=onLanguage},[onLanguage]);
 useEffect(()=>{
  if(!trade||!/^[a-zA-Z0-9]{18}$/.test(trade))return;
  const ctl=new AbortController();
  void fetch('/api/portal/checkout/'+trade+'/brand',{signal:ctl.signal,cache:'no-store',credentials:'omit',redirect:'error',mode:'same-origin'}).then(r=>r.ok?r.json():undefined).then(r=>{
   if(r?.code!==200||!validBrand(r.data)||ctl.signal.aborted)return;
   const b=r.data;
   set({trade,brand:b});
   if(b.language==='ru'||b.language==='en'||b.language==='zh')changeLanguage.current(b.language==='zh'?'zh-Hans':b.language);
  }).catch(()=>{});
  return()=>ctl.abort();
 },[trade]);
 return result&&result.trade===trade?result.brand:undefined;
}

export function CheckoutContact({trade,brand,lang}:{trade:string;brand:Brand;lang:Lang}){
 const [open,toggle]=useState(false),[unread,setUnread]=useState(0);
 const deviceKey=useRef('');
 const wide=useMediaQuery('xl');
 const t=chatText(lang);
 function device(create:boolean){
  const storage='hx.contact.'+trade;
  if(!deviceKey.current){
   try{
    const existing=sessionStorage.getItem(storage);
    if(existing&&/^[0-9a-f]{64}$/.test(existing))deviceKey.current=existing;
    else if(create){
     deviceKey.current=randomHex(32);
     sessionStorage.setItem(storage,deviceKey.current);
    }
   }catch{
    if(create)deviceKey.current ||= randomHex(32);
   }
  }
  return deviceKey.current;
 }
 const request=(m:Msg|{action:'count'},key:string,signal:AbortSignal)=>fetch('/api/portal/checkout/'+trade+'/contact',{
  method:'POST',headers:{'Content-Type':'application/json'},signal,body:JSON.stringify({...m,device:key}),
  cache:'no-store',credentials:'omit',redirect:'error',mode:'same-origin',
 });
 // A count must not create a device, open a thread, or mark messages read.
 useEffect(()=>{
  setUnread(0);
  if(!brand.support||open)return;
  const key=device(false);
  if(!key)return;
  const controller=new AbortController();
  let busy=false;
  async function check(){
   if(busy||document.hidden)return;
   busy=true;
   try{
    const response=await request({action:'count'},key,controller.signal);
    const wire=response.ok?await response.json():undefined;
    const count=wire?.code===200?wire.data?.unread:undefined;
    if(!controller.signal.aborted)setUnread(Number.isSafeInteger(count)&&count>0?count:0);
   }catch{if(!controller.signal.aborted)setUnread(0)}
   finally{busy=false}
  }
  void check();
  const timer=window.setInterval(check,15000);
  document.addEventListener('visibilitychange',check);
  return()=>{controller.abort();window.clearInterval(timer);document.removeEventListener('visibilitychange',check)};
 },[trade,brand.support,open]);
 const call=async(m:Msg,signal:AbortSignal)=>{
  const result=await request(m,device(true),signal);
  const wire=await result.json().catch(()=>undefined);
  if(result.status===403&&wire?.error?.code==='chat.disabled')throw new ContactError('disabled');
  if(result.status===400||result.status===409)throw new ContactError('rejected');
  if(result.status!==200||wire?.code!==200||!Array.isArray(wire.data?.messages)||typeof wire.data?.closed!=='boolean')throw new ContactError('unknown');
  return wire.data as History;
 };
 if(!brand.support)return null;
 const label=t('Чат с поддержкой','Chat with support','联系客服');
 const notice=t('Непрочитанных сообщений','Unread messages','未读消息');
 return <Dialog open={open} onOpenChange={toggle} modal={!wide} disablePointerDismissal={wide}>
   <DialogTrigger aria-label={label} title={unread?notice+' · '+unread:label} aria-describedby={unread?'chat-unread':undefined} data-contact-seller render={<Button size="icon-xl" className="support-buyer-support"/>}>
    <MessageCircle size={24} aria-hidden="true"/>
    {unread>0&&<span id="chat-unread" data-chat-unread role="status"><span className="sr-only">{notice} </span>{unread>99?'99+':unread}</span>}
   </DialogTrigger>
   <DialogPopup className="support-chat-popup" portalProps={{keepMounted:true,className:wide?'support-chat-side':undefined}}
    initialFocus={kind=>kind==='touch'?null:document.querySelector<HTMLTextAreaElement>('.support-chat-popup textarea')} closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
    <DialogTitle className="sr-only">{t('Поддержка магазина','Store support','商店客服')}</DialogTitle>
    <Conversation buyer trade={trade} call={call} lang={lang} active={open}/>
   </DialogPopup>
  </Dialog>;
}
