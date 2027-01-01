import {useState,useEffect,useRef,type ReactNode} from 'react';
import {Archive,Bell,CheckCircle2,ChevronRight,Clock3,MessageCircle,MessagesSquare,Search,Store,X} from 'lucide-react';
import {Card} from './registry/ui/card';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import {useIsMobile} from './registry/hooks/use-media-query';
import {translate} from './project-config';
import {ProjectBadge} from './project-index';
import {Conversation,type History,type ConversationDraft} from './checkout-contact';
import {formatStamp} from './owner-time';
import {ProjectPicker,normalizeQuery} from './project-picker';
import {orderFromHash,ordinaryOwnerPage,type Owner} from './owner';
import type {Lang} from './i18n';
import type {Preferences} from './workspace';

type Props={owner:Owner;projectID?:string;lang:Lang};
type InboxCursor={before_id:string;before_touched:string};
export type InboxReturn={projectID:string;tradeID:string;threadID:string;page?:InboxCursor};
export type OpenOrder=(order:{projectID:string;tradeID:string},thread?:InboxReturn)=>void;
const threadKey=/^msg_[a-f0-9]{32}$/;
type Thread={project:string;id:string;name:string;trade:string;last:string;unread:number;closed:boolean;touched:string;opened?:string;waiting?:boolean};

function useChatSwitch({projectID,owner,lang}:Props,settings=false){
 const t=translate(lang);
 const [profile,setProfile]=useState<Preferences>(),[busy,setBusy]=useState(false),[error,fail]=useState(false);
 const [revision,reload]=useState(0);
 const task=useRef<AbortController|null>(null);
 const path='projects/'+projectID+'/profile';
 useEffect(()=>{
  if(!projectID)return;
  const read=new AbortController();
  void owner.workspace(path,read.signal).then(response=>{
   if(!read.signal.aborted){setProfile((response as {settings:Preferences}).settings);fail(false)}
  }).catch(()=>{if(!read.signal.aborted)fail(true)});
  return ()=>{read.abort();task.current?.abort()};
 },[owner,path,projectID,revision]);
 async function toggle(){
  if(owner.guest||!profile||!projectID||task.current||error)return;
  const ctl=new AbortController();task.current=ctl;
  setBusy(true);
  try{
   const response=await owner.workspace(path,ctl.signal,{...profile,support:!profile.support,previous:undefined});
   if(!ctl.signal.aborted)setProfile((response as {settings:Preferences}).settings);
  }catch{if(!ctl.signal.aborted)fail(true)}
  finally{if(!ctl.signal.aborted){task.current=null;setBusy(false)}}
 }
 const enabled=!!profile?.support;
 const label=t('Принимать обращения','Accept tickets','接受工单');
 const control=<Button role="switch" aria-checked={enabled} data-toggle-inbox={!settings||undefined} data-telegram-inbox-switch={settings||undefined}
   aria-label={label} className={owner.guest?"op-switch guest-locked":"op-switch"} variant={enabled?'secondary':'outline'} size="sm" disabled={!!owner.guest||busy||!profile||error} onClick={()=>void toggle()}>
   <span aria-hidden/></Button>;
 const warning=error&&<p role="alert">{t('Не удалось подтвердить настройки чата.','Could not confirm chat settings.','无法确认聊天设置。')} <Button size="sm" variant="outline" onClick={()=>reload(n=>n+1)}>{t('Обновить','Refresh','刷新')}</Button></p>;
 return {control,enabled,warning,label};
}

export function ProjectHelp({projectID,owner,lang,onInbox,onNotifications}:Required<Props>&{onInbox:()=>void;onNotifications:()=>void}){
 const t=translate(lang),chat=useChatSwitch({projectID,owner,lang},true);
 const [unread,setUnread]=useState(0);
 useEffect(()=>{
  const ctl=new AbortController();
  void owner.workspace('projects/'+projectID+'/inbox',ctl.signal).then(rows=>{
   if(!ctl.signal.aborted&&Array.isArray(rows))setUnread(rows.filter(row=>row.unread>0).length);
  }).catch(()=>{});
  return ()=>ctl.abort();
 },[owner,projectID]);
 return <div className="tg-page" data-project-support={projectID}>
  <header className="tg-page-head tg-project-head"><h2 id="project-section-title" tabIndex={-1}>{t('Поддержка','Support','客服')}</h2></header>
  <Card className="support-tool-card maintenance-support">
   <div className="support-setting-switch"><MessageCircle size={18}/><strong>{t('Чат на странице оплаты','Checkout chat','付款页客服')}</strong>{chat.control}</div>
   {chat.enabled&&<div className="maintenance-options">
    <Button size="sm" variant="outline" data-open-project-inbox onClick={onInbox}>
     <MessagesSquare/>{t('Обращения','Inbox','收件箱')}<ProjectBadge count={unread} lang={lang}/><ChevronRight/>
    </Button>
    <Button size="sm" variant="outline" data-open-alerts onClick={onNotifications}>
     <Bell/>{t('Уведомления Telegram','Telegram alerts','Telegram 通知')}<ChevronRight/>
    </Button>
   </div>}
   {chat.warning}
  </Card>
 </div>
}

// The owner inbox has its own route and access checks. Pass only the filter
// through history state. No message contents or account data belong in the URL.
export function OrderInboxSearch({owner,projectID,trade,lang}:Required<Props>&{trade:string}){
 const t=translate(lang);
 const session=owner.getSnapshot();
 function search(){
  if(!ordinaryOwnerPage()||(location.hash!=='#/orders'&&!orderFromHash(location.hash))||session!==owner.getSnapshot()||
   session.kind!=='authenticated'||session.directory.kind!=='ready'||session.directory.selected!==projectID)return;
  location.hash='/inbox';
  history.replaceState({huetixInboxSearch:{projectID,trade}},'','#/inbox');
 }
 return <Card className="order-detail-card order-detail-ticket" data-order-support={projectID+'/'+trade}>
  <header className="order-detail-card-heading"><h2>{t('Обращение по заказу','Order conversation','订单对话')}</h2></header>
  <div className="order-detail-notice-row">
   <span>{t('Поиск по счёту','Invoice search','账单搜索')}</span>
   <Button variant="outline" size="sm" onClick={search}><MessagesSquare/>{t('Найти','Search','搜索')}</Button>
  </div>
 </Card>;
}

function initialSearch(owner:Owner,global:boolean){
 const session=owner.getSnapshot(),filter=history.state?.huetixInboxSearch;
 if(global&&location.hash==='#/inbox'&&session.kind==='authenticated'&&session.directory.kind==='ready'&&
  typeof filter?.trade==='string'&&/^[A-Za-z0-9]{18}$/.test(filter.trade)&&
  session.directory.items.some(p=>p.id===filter.projectID&&p.state==='active')){
  return {scope:filter.projectID as string,query:filter.trade as string};
 }
 return {scope:'all',query:''};
}

type Filter='all'|'unread'|'waiting'|'closed';
export function ProjectInbox({owner,lang,projectID,fallback,onOrder,returnThread}:Props&{fallback?:ReactNode;onOrder?:OpenOrder;returnThread?:InboxReturn}){
 const t=translate(lang),mobile=useIsMobile(),global=!projectID;
 const chat=useChatSwitch({owner,projectID,lang});
 const guestLang=owner.guest?lang:undefined;
 const [threads,setThreads]=useState<Thread[]>(),[error,fail]=useState(false),[revision,reload]=useState(0);
 const [initial]=useState(()=>initialSearch(owner,global));
 const [selected,select]=useState(''),[scope,setScope]=useState(initial.scope),[filter,setFilter]=useState<Filter>('all'),[query,setQuery]=useState(initial.query);
 const [limit,setLimit]=useState(24);
 const [cursor,setCursor]=useState<InboxCursor>();
 const restored=useRef(global||returnThread?.projectID===projectID?returnThread:undefined);
 const restoredSelection=useRef<string|undefined>(undefined);
 const cursors=useRef(new Map<string,InboxCursor>());
 const [paging,setPaging]=useState(false),[pageError,setPageError]=useState(false);
 const pageTask=useRef<AbortController|null>(null);
 const drafts=useRef(new Map<string,ConversationDraft>());
 const prefix=projectID?'projects/'+projectID+'/':'';
 const state=owner.getSnapshot();
 const directory=state.kind==='authenticated'?state.directory:undefined;
 useEffect(()=>{
  drafts.current.clear();
  setThreads(undefined);
  cursors.current.clear();
  select('');
  return()=>{drafts.current.clear()};
 },[owner,prefix]);
 function checkedRows(data:unknown):Thread[]{
  if(!Array.isArray(data)||data.some(row=>!row||typeof row.id!=='string'||projectID&&row.project!==projectID||!Number.isFinite(Date.parse(row.touched))))throw Error();
  return data;
 }
 function nextCursor(rows:Thread[]){
  const last=rows.at(-1);
  return rows.length===100&&last?{before_id:last.id,before_touched:last.touched}:undefined;
 }
 const projects=state.kind==='authenticated'&&state.directory.kind==='ready'?state.directory.items.filter(p=>p.state==='active'):[];
 useEffect(()=>{
  const ctl=new AbortController();
  pageTask.current?.abort();pageTask.current=null;setPaging(false);setPageError(false);setCursor(undefined);
  if(directory?.kind!=='ready'){
   restored.current=undefined;setThreads(undefined);select('');
   return;
  }
  const activeProject=(id:string)=>directory.items.some(project=>project.id===id&&project.state==='active');
  const target=restored.current;
  const find=(rows:Thread[])=>target&&threadKey.test(target.threadID)&&activeProject(target.projectID)&&
   rows.find(row=>row.id===target.threadID&&row.project===target.projectID&&row.trade===target.tradeID);
  void owner.workspace(prefix+'inbox',ctl.signal,guestLang?{lang:guestLang}:undefined).then(async data=>{
   const rows=checkedRows(data);
   if(ctl.signal.aborted)return;
   cursors.current.clear();
   let match=find(rows);
   let listed=rows;
   // A paginated conversation is admitted again by the same inbox API.
   if(!match&&target?.page&&restored.current===target&&activeProject(target.projectID)){
    try{
     const page=checkedRows(await owner.workspace(prefix+'inbox',ctl.signal,target.page));
     if(ctl.signal.aborted)return;
     match=find(page);
     if(match){cursors.current.set(match.id,target.page);listed=[match,...rows];}
    }catch{ /* Keep the fresh first page when the previous page is unavailable. */ }
   }
   if(ctl.signal.aborted)return;
   if(restored.current===target&&target){
    restored.current=undefined;
    if(match){restoredSelection.current=match.id;select(match.id);}
   }
   setThreads(listed);setCursor(nextCursor(rows));fail(false);
  }).catch(()=>{
   if(!ctl.signal.aborted){restored.current=undefined;fail(true);setThreads(undefined);select('');}
  });
  return ()=>{ctl.abort();pageTask.current?.abort();pageTask.current=null};
 },[owner,prefix,projectID,revision,directory,guestLang]);
 async function loadMore(){
  if(!cursor||pageTask.current)return;
  const ctl=new AbortController();
  pageTask.current=ctl;setPaging(true);setPageError(false);
  try{
   const rows=checkedRows(await owner.workspace(prefix+'inbox',ctl.signal,cursor));
   if(ctl.signal.aborted)return;
   for(const row of rows)if(!threads?.some(known=>known.id===row.id))cursors.current.set(row.id,cursor);
   setThreads(current=>{const known=new Set(current?.map(row=>row.id));return [...(current??[]),...rows.filter(row=>!known.has(row.id))]});
   setCursor(nextCursor(rows));
  }catch{if(!ctl.signal.aborted)setPageError(true)}
  finally{if(pageTask.current===ctl){pageTask.current=null;setPaging(false)}}
 }
 function update(q:string,f:Filter,s=scope){restored.current=undefined;setQuery(q);setFilter(f);setScope(s);select('');setLimit(24)}
 const scoped=(threads??[]).filter(row=>scope==='all'||scope===row.project);
 const tabs:[Filter,string][]=[
  ['all',t('Все','All','全部')],['unread',t('Непрочитанные','Unread','未读')],
  ['waiting',t('Ждут ответа','Awaiting reply','等待回复')],['closed',t('Закрытые','Closed','已关闭')],
 ];
 const matches=(row:Thread,id:Filter)=>id==='all'||(id==='unread'?row.unread>0:id==='waiting'?row.waiting&&!row.closed:row.closed);
 const needle=normalizeQuery(query);
 const visible=scoped.filter(row=>(matches(row,filter)||row.id===selected)&&normalizeQuery([row.trade,row.name,row.last,row.id].join(' ')).includes(needle));
 const active=scoped.find(row=>row.id===selected&&projects.some(project=>project.id===row.project));
 useEffect(()=>{if(selected&&!active)select('')},[selected,active]);
 const inThread=mobile&&!!active;
 const title=t('Обращения','Support inbox','买家会话');
 function read(history:History){
  if(active&&restoredSelection.current===active.id)restoredSelection.current=undefined;
  const last=history.messages.at(-1);
  if(!active||!last)return;
  setThreads(current=>current?.map(row=>row.id!==active.id?row:{
   ...row,unread:0,closed:history.closed,last:last.text,touched:last.sent,waiting:!history.closed&&last.buyer,
  }));
 }
 if(error&&!threads&&fallback)return <>{fallback}</>;
 return <div className="support-support support-inbox inbox-inbox" data-global-inbox={global||undefined} data-support-inbox={projectID??'all'} data-workspace="inbox" data-ready={!!threads}>
  {!inThread&&<>
   <header className={'support-page-head inbox-inbox-head'+(global?' page-heading':'')}>
    {global?<h1>{title}</h1>:<h2>{title}</h2>}
    {!global&&<label className="inbox-project-switch"><span>{chat.label}</span>{chat.control}</label>}
    {global&&projects.length>1&&<div className="inbox-project-filter">
     <ProjectPicker allowAll projects={projects} value={scope} lang={lang} onChange={v=>update(query,filter,v)}/>
    </div>}
   </header>
   {chat.warning}
   {error&&<p role="alert">{t('Не удалось обновить список','Could not refresh inbox','无法刷新列表')} <Button variant="outline" size="sm" onClick={()=>reload(n=>n+1)}>{t('Повторить','Retry','重试')}</Button></p>}
   {cursor&&<small>{t('Счётчики и поиск учитывают только загруженные обращения','Counts and search cover loaded tickets only','计数和搜索仅涵盖已加载的工单')}</small>}
   {!!threads?.length&&<div className="inbox-inbox-tabs"  role="group" aria-label={t('Статус обращения','Ticket status','工单状态')}>
    {tabs.map(([id,label])=>{
     const count=scoped.filter(row=>matches(row,id)).length;
     return <Button key={id} size="sm" variant="ghost" data-ticket-filter={id} data-counted={count>0} aria-pressed={filter===id}
       aria-label={label+' · '+count} onClick={()=>update(query,id)}>{label}<span>{count}</span></Button>
    })}
   </div>}
  </>}
  {threads&&<Card className={'support-inbox-grid '+(active?'with-ticket':'')}>
   {!inThread&&<div className="support-ticket-list">
    <div className="support-list-search"><div className="ticket-query"><Search size={16} aria-hidden="true"/>
     <Input nativeInput type="search" value={query} aria-label={t('Поиск по обращениям','Search tickets','搜索工单')}
      placeholder={global?t('Проект, заказ, код или текст','Project, order, code or text','项目、订单、编号或消息'):t('Счёт, код или текст','Invoice, code or text','账单号、编号或消息')} onChange={e=>update(e.target.value,filter)}/>
     {query&&<Button variant="ghost" size="icon-sm" aria-label={t('Очистить поиск','Clear search','清除搜索')} onClick={()=>update('',filter)}><X/></Button>}
    </div></div>
    {!visible.length&&<div className="support-empty"><MessagesSquare size={23}/><strong>{cursor?t('Нет совпадений среди загруженных','No matches in loaded tickets','已加载的工单中无匹配结果'):needle?t('Совпадений нет','No matches','无匹配结果'):t('Обращений нет','No tickets','暂无工单')}</strong>
     {!!threads.length&&<Button size="sm" variant="outline" onClick={()=>update('','all','all')}>{t('Все обращения','All tickets','全部工单')}</Button>}
    </div>}
    {visible.slice(0,limit).map(item=>{
     const unread=item.unread>0,chosen=active?.id===item.id,text=item.last||'JPEG';
     return <button type="button" className="support-ticket" key={item.id} data-ticket-key={item.id} data-ticket={item.trade}
       data-ticket-project={item.project} data-active={chosen} aria-pressed={chosen} data-unread={unread} onClick={()=>{restored.current=undefined;select(item.id)}}>
      {global&&<span className="inbox-ticket-store" title={item.name}><Store size={14}/><span>{item.name}</span></span>}
      <span className="support-ticket-id"><strong>{unread&&<span className="inbox-unread-dot" role="img" aria-label={t('Не прочитано','Unread','未读')}/>}{item.trade}</strong></span>
      {item.opened&&scoped.some(other=>other.trade===item.trade&&other.project===item.project&&other.id!==item.id)&&<time className="support-state">
       {t('Открыто','Opened','开启于')} · {formatStamp(item.opened,lang)}:{new Date(item.opened).toISOString().slice(17,19)}</time>}
      <span className="support-preview" title={text}>{text}</span>
      <span className="inbox-ticket-bottom">
       <span className={'support-ticket-state '+(item.closed?'closed':item.waiting?'waiting':'answered')}>
        {item.closed?<Archive size={13}/>:item.waiting?<Clock3 size={13}/>:<CheckCircle2 size={13}/>}
        {item.closed?t('Закрыто','Closed','已关闭'):item.waiting?t('Ожидает ответа','Awaiting reply','等待回复'):item.waiting===false?t('Ответ отправлен','Replied','已回复'):t('Открыто','Open','开启')}
       </span>
       <time dateTime={item.touched}>{formatStamp(item.touched,lang)}</time>
      </span>
      {mobile&&<ChevronRight size={15} className="support-ticket-next"/>}
     </button>
    })}
    {pageError&&<p role="alert">{t('Не удалось продолжить поиск','Could not search further','无法继续搜索')}</p>}
    {cursor&&<Button data-next-inbox-page size="sm" variant="outline" disabled={paging} onClick={()=>void loadMore()}>{query?t('Искать дальше','Search further','继续搜索'):t('Загрузить ещё','Load more','加载更多')}</Button>}
    {limit<visible.length&&<Button size="sm" variant="ghost" onClick={()=>setLimit(n=>n+24)}>{t('Показать ещё','Show more','显示更多')}</Button>}
   </div>}
   {active?<Conversation key={guestLang?active.id+'/'+guestLang:active.id} buyer={false} lang={lang}
    inbox={{name:active.name,trade:active.trade,readOnly:!!owner.guest,back:mobile?()=>select(''):undefined,
      draft:owner.guest?undefined:drafts.current.get(active.id),onDraft:owner.guest?undefined:draft=>{if(draft.text||draft.photo||draft.pending)drafts.current.set(active.id,draft);else drafts.current.delete(active.id)},
      onOrder:onOrder?()=>onOrder({projectID:active.project,tradeID:active.trade},{
        projectID:active.project,tradeID:active.trade,threadID:active.id,page:cursors.current.get(active.id),
      }):undefined,onRead:read}}
    call={async(m,s)=>{
     try{return await owner.workspace(prefix+'reply',s,{id:active.id,...m,...(guestLang?{lang:guestLang}:{})}) as History}
     catch(error){
      if(!s.aborted&&m.action==='read'&&restoredSelection.current===active.id){
       restoredSelection.current=undefined;
       setThreads(rows=>rows?.filter(row=>row.id!==active.id));
       select('');
      }
      throw error;
     }
    }}/>:
    !mobile&&<div className="support-empty"><MessagesSquare size={23}/><strong>{t('Выберите обращение','Select a conversation','选择工单')}</strong></div>}
  </Card>}
 </div>
}
