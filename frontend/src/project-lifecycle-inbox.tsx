import {useEffect,useRef,useState} from "react";
import {Archive,CheckCircle2,Clock3} from "lucide-react";
import {ProjectSupportPane} from "./project-support-pane";
import {ProjectSupportTranscript} from "./project-support-transcript";
import {Button} from "./registry/ui/button";
import {Card} from "./registry/ui/card";
import {formatDay,formatTime} from "./owner-time";
import type {Lang} from "./locale";
import type {Owner} from "./owner";
import type {ProjectSupportView,ProjectSupportVisit} from "./project-support-read";
import type {Conversation,InboxLifecycle} from "./owner-cookie/checkout-support-inbox.ts";

type Populated=Extract<ProjectSupportView,{kind:"populated"}>;
const copy={
 ru:["Закрыто","Ожидает ответа","Ответ отправлен","Открыто","Показать ещё","Не удалось загрузить обращения"],
 en:["Closed","Awaiting reply","Replied","Opened","Show more","Could not load the inbox"],
 "zh-Hans":["已关闭","等待回复","已回复","开启于","显示更多","无法加载工单"],
} as const;

function ProjectInboxRows({view,projectLabel,lang}:{view:Populated;projectLabel:string;lang:Lang}){
 const [load,setLoad]=useState<{root:Populated;pages:Populated[]}>();
 const [pick,setPick]=useState<{root:Populated;page:Populated;ticket:Conversation}>();
 const [problem,setProblem]=useState<Populated>();
 const [observed,setObserved]=useState<{root:Populated; values:ReadonlyMap<Conversation,InboxLifecycle|null>}>();
 const [busy,setBusy]=useState<Populated>();
 const pending=useRef<AbortController|null>(null);
 const initial=load?.root===view?load.pages:[view];
 const rows=initial.flatMap(page=>page.page.items.map(ticket=>({page,ticket})));
 const selection=pick?.root===view?pick:undefined;
 const tail=initial[initial.length-1],labels=copy[lang];
 useEffect(()=>()=>{pending.current?.abort();pending.current=null;view.reader.clear()},[view]);
 if(!view.current())return null;
 const more=async()=>{
  if(!view.current()||!tail.page.before||pending.current)return;
  const turn=new AbortController();
  pending.current=turn;
  setBusy(view);
  setProblem(undefined);
  try {
   const page=await view.reader.list(turn.signal,tail.page,true);
   if(!view.current()||turn.signal.aborted||pending.current!==turn)return;
   const ids=new Set(rows.map(row=>row.ticket.ticket_id));
   if(page.items.some(ticket=>ids.has(ticket.ticket_id)))throw new Error("unexpected repeated ticket");
   setLoad({root:view,pages:[...initial,{...view,page}]});
  } catch {
   if(view.current()&&!turn.signal.aborted&&pending.current===turn)setProblem(view);
  } finally {
   if(pending.current===turn){pending.current=null;setBusy(undefined)}
  }
 };
 return <Card className={"support-inbox-grid "+(selection?"with-ticket":"")}>
  <div className="support-ticket-list">{rows.map(({page,ticket})=>{
   const values=observed?.root===view?observed.values:undefined;
   const lifecycle=values?.has(ticket)?values.get(ticket):ticket.lifecycle;
   const state=lifecycle?.closed?0:lifecycle?.waiting?1:lifecycle&&lifecycle.last_seq>0?2:undefined;
   const Icon=state===0?Archive:state===1?Clock3:CheckCircle2;
   const repeated=rows.some(item=>item.ticket!==ticket&&item.ticket.trade_id===ticket.trade_id);
   return <button type="button" className="support-ticket" key={ticket.ticket_id} data-ticket-key={ticket.ticket_id}
      data-ticket={ticket.trade_id} data-chat-ticket={ticket.ticket_id} data-ticket-project={view.reader.projectID}
      data-active={selection?.ticket===ticket} aria-pressed={selection?.ticket===ticket}
      onClick={()=>{if(view.current()&&page.current())setPick({root:view,page,ticket})}}>
     <span className="support-ticket-id"><strong>{ticket.trade_id}</strong></span>
     {repeated&&<time className="support-state" dateTime={ticket.opened_at}>{labels[3]} · {formatDay(ticket.opened_at,lang)} · {formatTime(ticket.opened_at,lang)}</time>}
     {state!==undefined&&<span className="inbox-ticket-bottom"><span className={"support-ticket-state "+(state===0?"closed":state===1?"waiting":"answered")}><Icon size={13}/>{labels[state]}</span></span>}
    </button>
  })}
  {problem===view&&<p role="status">{labels[5]}</p>}
  {tail.page.before&&<Button size="sm" variant="ghost" disabled={busy===view} onClick={()=>void more()}>{labels[4]}</Button>}
  </div>
  {selection&&<ProjectSupportTranscript key={selection.ticket.ticket_id} page={selection.page} ticket={selection.ticket}
   projectLabel={projectLabel} lang={lang}
   onLifecycle={selection.ticket.lifecycle ? status=>{
    if(!view.current()||!selection.page.current())return;
    setObserved(previous=>{
     const values=new Map(previous?.root===view?previous.values:undefined);
     values.set(selection.ticket,status);
     return {root:view,values};
    });
   } : undefined}
   onBack={()=>{view.reader.clear();setPick(undefined)}}/>}
 </Card>;
}

/** Caller owns an explicit, selected-project visit from the approved menu.
 * No URL replay or unread state. Only the selected admitted V3 thread can close. */
export function ProjectLifecycleInbox({owner,visit,lang,onBack}:{
 owner:Owner; visit:ProjectSupportVisit; lang:Lang; onBack:()=>void;
}){
 const session=owner.getSnapshot();
 if(visit.section!=="inbox"||session.kind!=="authenticated"||session.directory.kind!=="ready"||
  session.directory.selected!==visit.projectID)return null;
 const project=session.directory.items.find(item=>item.id===visit.projectID&&item.state==="active");
 if(!project)return null;
 return <ProjectSupportPane owner={owner} visit={visit} lang={lang} onBack={onBack}
  onVisit={()=>{}} renderPopulated={view=><ProjectInboxRows view={view} projectLabel={project.name} lang={lang}/>}/>;
}
