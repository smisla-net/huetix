import {useEffect,useState} from "react";
import {Card} from "./registry/ui/card";
import {ProjectSupportTranscript} from "./project-support-transcript";
import type {ProjectSupportView} from "./project-support-read";
import type {Conversation} from "./owner-cookie/checkout-support-inbox.ts";
import type {Lang} from "./locale";
import {formatDay,formatTime} from "./owner-time";

type Populated=Extract<ProjectSupportView,{kind:"populated"}>;
export function ProjectPopulatedInbox({view,trade,projectLabel,lang}:{
 view:Populated;trade:string;projectLabel:string;lang:Lang;
}){
 const rows=view.page.items.filter(item=>item.trade_id===trade);
 const [pick,setPick]=useState<{view:Populated;ticket:Conversation}>();
 const ticket=pick?.view===view&&rows.includes(pick.ticket)?pick.ticket:undefined;
 useEffect(()=>()=>view.reader.clear(),[view]);
 if(!view.current()||view.page.before!==undefined||!rows.length)return null;
 const opened=lang==="ru"?"Открыто":lang==="en"?"Opened":"开启于";
 return <Card className={"support-inbox-grid "+(ticket?"with-ticket":"")}>
  <div className="support-ticket-list">{rows.map(item=>
    <button type="button" className="support-ticket" key={item.ticket_id} data-ticket-key={item.ticket_id}
      data-ticket={trade} data-chat-ticket={item.ticket_id} data-ticket-project={view.reader.projectID}
      data-active={ticket===item} aria-pressed={ticket===item} onClick={()=>{if(view.current())setPick({view,ticket:item})}}>
     <span className="support-ticket-id"><strong>{trade}</strong></span>
     <time className="support-state" dateTime={item.opened_at}>{opened} · {formatDay(item.opened_at,lang)} · {formatTime(item.opened_at,lang)}</time>
    </button>)}</div>
  {ticket&&<ProjectSupportTranscript key={ticket.ticket_id} page={view} ticket={ticket} projectLabel={projectLabel} lang={lang}
    onBack={()=>{view.reader.clear();setPick(undefined)}}/>}
 </Card>;
}
