import { useEffect, useState, useSyncExternalStore } from "react";
import { MessagesSquare } from "lucide-react";
import { Button } from "./registry/ui/button";
import { Card } from "./registry/ui/card";
import { Dialog, DialogPopup, DialogTitle } from "./registry/ui/dialog";
import { ProjectPopulatedInbox } from "./project-populated-inbox";
import { ProjectInboxFrame } from "./project-support-pane";
import { enterProjectSupport, leaveProjectSupport, readProjectSupportVisit, type ProjectSupportView } from "./project-support-read";
import type { Owner } from "./owner";
import type { Lang } from "./locale";
import type { OrderDetail } from "./gateway/orders.ts";
import { orderUTXO } from "./gateway/orders.ts";

const countCopy={
 ru:["Бесед","Выбрать беседу"],en:["Conversations","Choose conversation"],"zh-Hans":["对话","选择对话"],
} as const;
const matching=(view:ProjectSupportView|undefined,trade:string)=>{
 if(view?.kind!=="populated"||view.page.before!==undefined)return 0;
 return view.page.items.filter(item=>item.trade_id===trade).length;
};
const showable=(view:ProjectSupportView|undefined,trade:string)=>view?.kind==="empty"||matching(view,trade)>1;

const copy = {
  ru:["Обращение по заказу","Поиск по счёту","Найти","Обращения","Закрыть"],
  en:["Order conversation","Invoice search","Search","Support inbox","Close"],
  "zh-Hans":["订单对话","账单搜索","搜索","客服收件箱","关闭"],
} as const;

export function OrderSupportEmpty({ owner, item, lang }: {owner:Owner; item:OrderDetail; lang:Lang}) {
  const session=useSyncExternalStore(owner.subscribe,owner.getSnapshot);
  const [openProof,setOpenProof]=useState<ProjectSupportView>();
  const [opening,setOpening]=useState<{session:typeof session;item:OrderDetail}>();
  const opened=opening?.session===session&&opening.item===item;
  const [refresh,setRefresh]=useState(0);
  const [proof,setProof]=useState<{session:typeof session; item:OrderDetail; view:ProjectSupportView}>();
  const eligible=!item.bnb&&!item.usdc&&!item.ton&&!item.tron&&!item.ethereum&&!orderUTXO(item);
  useEffect(()=>{
    if(!eligible)return;
    const visit=enterProjectSupport(owner,item.projectID,"inbox");
    if(!visit)return;
    const turn=new AbortController();
    void readProjectSupportVisit(owner,visit,turn.signal).then(view=>{
      if(!turn.signal.aborted&&owner.getSnapshot()===session)setProof({session,item,view});
    });
    return ()=>{turn.abort();leaveProjectSupport(owner,visit);};
  },[owner,item,session,eligible,refresh]);
  // The approved search action requires verified absence of a conversation.
  // Refusal, continuation, OFF or populated inbox never implies that fact.
  const view=proof?.item===item&&proof.session===session&&owner.getSnapshot()===session?proof.view:undefined;
  useEffect(()=>{
    if(!opened||!eligible)return;
    const visit=enterProjectSupport(owner,item.projectID,"inbox");
    if(!visit)return;
    const turn=new AbortController();
    void readProjectSupportVisit(owner,visit,turn.signal).then(value=>{
      if(!turn.signal.aborted&&owner.getSnapshot()===session){
        setProof({session,item,view:value});
        setOpenProof(value);
        if(!showable(value,item.tradeID))setOpening(undefined);
      }
    });
    return ()=>{turn.abort();leaveProjectSupport(owner,visit);};
  },[owner,item,session,opening,opened,eligible]);
  // Opening deliberately replaces the original visit. A new pane does not
  // render an empty state until its own fresh read returns.
  if(!view||!("current" in view)||!showable(view,item.tradeID)||(!opened&&!view.current()))return null;
  const name=session.kind==="authenticated"&&session.directory.kind==="ready"?
    session.directory.items.find(project=>project.id===item.projectID)?.name:undefined;
  if(!name)return null;
  const count=matching(view,item.tradeID);
  const [heading,status,action,title,close]=copy[lang];
  return <Card className="order-detail-card order-detail-ticket" data-order-support={item.projectID+"/"+item.tradeID}>
    <header className="order-detail-card-heading"><h2>{heading}</h2></header>
    <div className="order-detail-notice-row">
      <span>{count>1?countCopy[lang][0]+" · "+count:status}</span>
      <Button variant="outline" size="sm" onClick={()=>{if(view.current()){setOpenProof(undefined);setOpening({session,item})}}}><MessagesSquare/>{count>1?countCopy[lang][1]:action}</Button>
    </div>
    <Dialog open={opened&&proof?.session===session} onOpenChange={next=>{if(!next){setOpening(undefined);setRefresh(n=>n+1)}}}>
      <DialogPopup className="support-inbox-popup" closeProps={{"aria-label":close}}>
        <DialogTitle className="sr-only">{title}</DialogTitle>
        {opened&&<ProjectInboxFrame lang={lang} project={item.projectID} view={openProof&&showable(openProof,item.tradeID)?openProof:undefined} retry={()=>{}}
          populated={pane=><ProjectPopulatedInbox view={pane} trade={item.tradeID} projectLabel={name} lang={lang}/>} />}
      </DialogPopup>
    </Dialog>
  </Card>;
}
