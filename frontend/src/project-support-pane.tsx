import { useEffect, useState, useSyncExternalStore, type ReactNode } from "react";
import { ArrowLeft, ChevronRight, Headset, Inbox, LockKeyhole, MessageCircle, MessagesSquare, RefreshCw, TriangleAlert } from "lucide-react";
import { Button } from "./registry/ui/button";
import { Card } from "./registry/ui/card";
import type { Lang } from "./locale";
import type { Owner } from "./owner";
import { currentProjectSupportVisit, enterProjectSupport, leaveProjectSupport, readProjectSupportVisit,
  type ProjectSupportSection, type ProjectSupportView, type ProjectSupportVisit } from "./project-support-read";

const copy = {
  ru:{rowInbox:"Обращения",rowSupport:"Поддержка",title:"Обращения",support:"Поддержка",back:"К обзору проекта",
    refused:"Нет доступа к обращениям",off:"Чат отключён для установки",projectOff:"Поддержка проекта выключена",
    unavailable:"Не удалось загрузить обращения",retry:"Повторить",empty:"Обращений пока нет",
    chat:"Чат на странице оплаты",accept:"Принимать обращения",inbox:"Обращения",allOff:"Чат отключён для всех проектов"},
  en:{rowInbox:"Support inbox",rowSupport:"Support",title:"Support inbox",support:"Support",back:"Back to project overview",
    refused:"Support access denied",off:"Chat disabled for this installation",projectOff:"Project support is off",
    unavailable:"Could not load the inbox",retry:"Try again",empty:"No tickets yet",
    chat:"Checkout chat",accept:"Accept support requests",inbox:"Inbox",allOff:"Chat disabled for all projects"},
  "zh-Hans":{rowInbox:"买家会话",rowSupport:"客服设置",title:"客服收件箱",support:"客服",back:"返回项目概览",
    refused:"无权查看工单",off:"安装实例已禁用客服",projectOff:"项目客服已关闭",
    unavailable:"无法加载工单",retry:"重试",empty:"暂无工单",
    chat:"付款页客服",accept:"接受客服请求",inbox:"收件箱",allOff:"所有项目均已关闭聊天"},
} as const;

type OwnerSource = Pick<Owner, "getSnapshot" | "subscribe" | "supportConversations">;
type Populated = Extract<ProjectSupportView,{kind:"populated"}>;
type PaneData = ProjectSupportView | undefined;

/** Project settings own this support row. An unread badge needs separate evidence. */
export function ProjectSupportMenuRow({group,lang,onGroup}:{
  group:ProjectSupportSection; lang:Lang; onGroup:(group:ProjectSupportSection)=>void;
}) {
  const Icon=group==="support"?Headset:MessagesSquare, text=copy[lang];
  return <button type="button" className="project-setting-row" data-project-group={group} onClick={()=>onGroup(group)}>
    <Icon size={17}/><span>{group==="support"?text.rowSupport:text.rowInbox}</span><ChevronRight size={15} className="project-setting-chevron"/>
  </button>;
}

function EmptyState({icon:Icon=Inbox,title,children}:{icon?:typeof Inbox; title:string; children?:ReactNode}){
  return <div className="support-empty"><Icon size={23}/><strong>{title}</strong>{children}</div>;
}

export function ProjectInboxFrame({lang,project,view,retry,populated}:{
  lang:Lang; project:string; view:PaneData; retry:()=>void; populated:(value:Populated)=>ReactNode;
}){
  const t=copy[lang],kind=view&&(!("current" in view)||view.current())?view.kind:undefined;
  return <div className="support-support support-inbox inbox-inbox" data-support-inbox={project} aria-busy={kind==null||undefined}>
    <header className="support-page-head inbox-inbox-head"><h2>{t.title}</h2></header>
    {kind==="refused"||kind==="installation_off"||kind==="project_off"?<Card><EmptyState icon={LockKeyhole}
      title={kind==="refused"?t.refused:kind==="installation_off"?t.off:t.projectOff}/></Card>
      :kind==="unavailable"?<Card><EmptyState icon={TriangleAlert} title={t.unavailable}>
        <Button variant="outline" size="sm" onClick={retry}><RefreshCw/>{t.retry}</Button>
      </EmptyState></Card>:kind==="empty"?<Card><EmptyState title={t.empty}/></Card>
      :view?.kind==="populated"&&view.current()?populated(view):null}
  </div>;
}

/** Read-only view of the project help settings.
 * A failure or missing evidence cannot turn the switch visually OFF. */
export function ProjectSupportSettingsFrame({lang,project,view,onInbox}:{
  lang:Lang; project:string; view:PaneData; onInbox:()=>void;
}){
  const t=copy[lang],kind=view&&(!("current" in view)||view.current())?view.kind:undefined,globalOff=kind==="installation_off",enabled=kind==="enabled";
  const confirmed=enabled||globalOff||kind==="project_off";
  return <div className="tg-page" data-project-support={project}>
    <header className="tg-page-head tg-project-head"><h2 id="project-section-title" tabIndex={-1}>{t.support}</h2></header>
    {confirmed&&<Card className="support-tool-card maintenance-support">
      <div className="support-setting-switch">
        <MessageCircle size={18}/><strong>{t.chat}</strong>
        <Button className="op-switch" role="switch" size="sm" variant={enabled?"secondary":"outline"} aria-checked={enabled}
          disabled aria-label={t.accept} data-telegram-inbox-switch><span aria-hidden/></Button>
      </div>
      {enabled&&<div className="maintenance-options">
        <Button size="sm" variant="outline" data-open-project-inbox onClick={onInbox}>
          <MessagesSquare/>{t.inbox}<ChevronRight/>
        </Button>
      </div>}
      {globalOff&&<p role="status">{t.allOff}</p>}
    </Card>}
  </div>;
}

/** Compose at the approved Project shell's active section after its real menu
 * click. Back and onVisit are in-shell actions, never URL readers or write APIs.
 * The shell must leave the visit when exiting and must not carry it across
 * project selections. A separate approved view supplies the populated slot. */
export function ProjectSupportPane({owner,lang,visit,onBack,onVisit,renderPopulated}:{
  owner:OwnerSource; lang:Lang; visit:ProjectSupportVisit; onBack:()=>void;
  onVisit:(visit:ProjectSupportVisit)=>void; renderPopulated:(value:Populated)=>ReactNode;
}) {
  const session=useSyncExternalStore(owner.subscribe,owner.getSnapshot);
  const project=currentProjectSupportVisit(owner,visit,session),section=visit.section;
  const [attempt,retry]=useState(0);
  const [result,setResult]=useState<{owner:OwnerSource; visit:ProjectSupportVisit;
    attempt:number; view:ProjectSupportView}>();
  useEffect(()=>{
    if(!project)return;
    const turn=new AbortController();
    void readProjectSupportVisit(owner,visit,turn.signal).then(view=>{
      if(!turn.signal.aborted&&currentProjectSupportVisit(owner,visit,session))
        setResult({owner,visit,attempt,view});
    });
    return ()=>turn.abort();
  },[owner,session,project,visit,attempt]);

  if(!project)return null;
  const current=()=>!!currentProjectSupportVisit(owner,visit,session);
  const view=result?.owner===owner&&result.visit===visit&&result.attempt===attempt&&current()?result.view:undefined;
  const back=()=>{if(current()){leaveProjectSupport(owner,visit);onBack();}};
  const inbox=()=>{
    if(!current())return;
    const next=enterProjectSupport(owner,project.id,"inbox");
    if(next)onVisit(next);
  };
  return <div className="project-context-page" data-project-view={section} data-project-id={project.id}>
    <header className="project-context-header">
      <button type="button" className="project-context-back" data-project-back onClick={back} aria-label={copy[lang].back}>
        <ArrowLeft size={19}/><span>{project.name}</span>
      </button>
    </header>
    <h1 className="sr-only" id="project-context-heading" tabIndex={-1}>{project.name}</h1>
    <div className="project-context-pane">
      {section==="inbox"?<ProjectInboxFrame lang={lang} project={project.id} view={view}
        retry={()=>{if(current())retry(old=>old+1)}} populated={renderPopulated}/>
        :<ProjectSupportSettingsFrame lang={lang} project={project.id} view={view} onInbox={inbox}/>}
    </div>
  </div>;
}
