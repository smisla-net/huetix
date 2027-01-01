import {useEffect,useRef,useState} from "react";
import {Archive,ArrowLeft,LockKeyhole,MessageCircle,MessagesSquare,RefreshCw,TriangleAlert} from "lucide-react";
import {Button} from "./registry/ui/button";
import {formatDay,formatTime} from "./owner-time";
import {SupportError,type Conversation,type InboxLifecycle,type Transcript} from "./owner-cookie/checkout-support-inbox.ts";
import type {ProjectSupportView} from "./project-support-read";
import type {Lang} from "./locale";

type Page=Extract<ProjectSupportView,{kind:"populated"}>;
type Thread=NonNullable<ReturnType<Page["reader"]["select"]>>;
type Observation=Awaited<ReturnType<Thread["inspectLifecycle"]>>;
type Selection={page:Page;ticket:Conversation;retry:number;current:()=>boolean};
type View={kind:"loaded";rows:Transcript; observation?:Observation; confirmed?:InboxLifecycle}|{kind:"refused"|"unavailable"};
const actions={
 ru:["Закрыть обращение","Статус закрытия не подтверждён","Проверить статус","Закрыть"],
 en:["Close ticket","Closure status unconfirmed","Check status","Close"],
 "zh-Hans":["关闭工单","关闭状态未确认","检查状态","关闭"],
} as const;
const copy={
 ru:["Назад к обращениям","Переписка недоступна","Не удалось загрузить переписку","Повторить","Сообщений пока нет","Покупатель","Поддержка"],
 en:["Back to inbox","Conversation unavailable","Could not load this conversation","Try again","No messages yet","Buyer","Support"],
 "zh-Hans":["返回收件箱","对话不可用","无法加载对话","重试","暂无消息","买家","客服"],
} as const;

/** The selected project conversation list supplies
 * onLifecycle; non-project embeddings remain read-only. */
export function ProjectSupportTranscript({page,ticket,projectLabel,lang,onBack,onLifecycle}:{
 page:Page;ticket:Conversation;projectLabel:string;lang:Lang;onBack:()=>void;
 onLifecycle?:(status:InboxLifecycle|null)=>void;
}){
 const [retry,setRetry]=useState(0);
 const [result,setResult]=useState<Selection&{view:View}>();
 const [unknown,setUnknown]=useState<{page:Page;ticket:Conversation}>();
 const [busy,setBusy]=useState<Selection>();
 const running=useRef<AbortController|null>(null);
 const publish=useRef(onLifecycle);
 useEffect(()=>{publish.current=onLifecycle},[onLifecycle]);
 useEffect(()=>{
  if(!page.current()||!page.page.items.includes(ticket))return;
  const thread=page.reader.select(ticket);
  if(!thread)return;
  const turn=new AbortController(),current=()=>!turn.signal.aborted&&page.current()&&thread.current();
  const show=(view:View)=>{if(current())setResult({page,ticket,retry,current,view})};
  void thread.transcript(turn.signal).then(async rows=>{
   show({kind:"loaded",rows});
   try {
    // Inspect is bodyless and read-only. Never infer state from an
    // unmounted v3 route or from an old transcript.
    const lifecycle=await thread.inspectLifecycle(rows,turn.signal);
    if(current()&&lifecycle.current()){
     show({kind:"loaded",rows,observation:lifecycle});
     publish.current?.(lifecycle.status);
     setUnknown(previous=>previous?.page===page&&previous.ticket===ticket?undefined:previous);
    }
   } catch { /* Base text transcript still works without v3. */ }
  },error=>
   show({kind:error instanceof SupportError&&error.message==="refused"?"refused":"unavailable"}));
  return()=>{turn.abort();running.current?.abort();running.current=null};
 },[page,ticket,retry]);
 if(!page.current()||!page.page.items.includes(ticket))return null;
 const view=result?.page===page&&result.ticket===ticket&&result.retry===retry&&result.current()?result.view:undefined;
 const [back,refused,unavailable,again,empty,buyer,support]=copy[lang];
 const title=ticket.trade_id;
 const rows=view?.kind==="loaded"?view.rows:undefined;
 const evidence=view?.kind==="loaded"?view.confirmed??(view.observation?.current()?view.observation.status:undefined):undefined;
 const closed=evidence?.closed===true;
 const uncertain=unknown?.page===page&&unknown.ticket===ticket;
 const [closeTitle,unknownText,check,closeLabel]=actions[lang];
 const close=async()=>{
  const observation=view?.kind==="loaded"?view.observation:undefined;
  if(!onLifecycle||view?.kind!=="loaded"||!result?.current()||!observation?.canClose()||running.current||uncertain)return;
  const turn=new AbortController(),selected=result,visible=()=>!turn.signal.aborted&&running.current===turn&&selected.current();
  running.current=turn;
  setBusy(selected);
  // Invalidate the old state even if the operator leaves during the request.
  // No presumed closed state is shown until the exact write readback.
  onLifecycle(null);
  setResult({...selected,view:{kind:"loaded",rows:view.rows}});
  try{
   const reply=await observation.close(turn.signal);
   if(!visible()||!reply.current())return;
   onLifecycle(reply.status);
   setResult({...selected,view:{kind:"loaded",rows:view.rows,confirmed:reply.status}});
  }catch{
   if(visible())setUnknown({page,ticket});
  }finally{
   if(running.current===turn){running.current=null;setBusy(undefined)}
  }
 };
 const closedLabel=lang==="ru"?"Обращение закрыто":lang==="en"?"Ticket closed":"工单已关闭";
 return <section className="support-conversation" aria-label={title} data-support-thread={title} data-thread-ticket={ticket.ticket_id} aria-busy={!view||undefined}>
  <header className="support-thread-head">
   <Button variant="ghost" size="icon-sm" onClick={()=>{if(page.current())onBack()}} aria-label={back}><ArrowLeft/></Button>
   <span className="support-thread-icon"><MessagesSquare size={18}/></span>
   <div className="inbox-thread-name"><strong>{title}</strong><span title={projectLabel}>{projectLabel}</span></div>
   {onLifecycle&&view?.kind==="loaded"&&(view.observation?.canClose()||busy?.current())&&!uncertain&&
    <Button variant="outline" size="sm" className="inbox-close-ticket" aria-label={closeTitle}
      disabled={!!busy?.current()} title={closeTitle} data-close-ticket onClick={()=>void close()}><Archive size={15}/><span>{closeLabel}</span></Button>}
  </header>
  {view?.kind==="refused"?<div className="support-empty"><LockKeyhole size={23}/><strong>{refused}</strong></div>
   :view?.kind==="unavailable"?<div className="support-empty"><TriangleAlert size={23}/><strong>{unavailable}</strong>
    <Button variant="outline" size="sm" onClick={()=>{if(page.current())setRetry(n=>n+1)}}><RefreshCw/>{again}</Button></div>
   :rows&&<div className="support-transcript" role="log" aria-label={title}>
    {rows.length?rows.map((message,index)=><div key={message.seq} data-message-id={message.seq} className={"support-bubble-row "+(message.author==="support"?"own":"incoming")}>
      {(!index||rows[index-1].at.slice(0,10)!==message.at.slice(0,10))&&<div className="support-day">{formatDay(message.at,lang)}</div>}
      <div className="support-bubble">{message.text}</div>
      <time dateTime={message.at}><span className="sr-only">{message.author==="buyer"?buyer:support} · </span>{formatTime(message.at,lang)}</time>
    </div>):<div className="support-empty"><MessageCircle size={23}/><strong>{empty}</strong></div>}
   </div>}
  {uncertain&&<div className="inbox-closed" role="status">{unknownText}
   <Button size="sm" variant="outline" disabled={!view} onClick={()=>{if(page.current())setRetry(n=>n+1)}}><RefreshCw/>{check}</Button>
  </div>}
  {closed&&<div className="inbox-closed" data-ticket-closed role="status"><Archive size={16}/>{closedLabel}</div>}
 </section>;
}
