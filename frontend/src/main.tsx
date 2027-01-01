import './product-version';
import {BetaTag,ProductLinks,ProjectCode} from './product-links';
import './owner-entry.css';
import {GuestSession} from './guest-session';
import {Badge} from './registry/ui/badge';
import {ProjectInbox,type InboxReturn} from './project-inbox';
import {useEffect,useLayoutEffect,useRef,useState,useSyncExternalStore} from 'react';
import {createRoot} from 'react-dom/client';
import {Dialog,DialogPopup,DialogTitle,DialogDescription} from './registry/ui/dialog';
import {CircleHelp,Check,ChevronRight,MessagesSquare,Languages,LayoutDashboard,Moon,ReceiptText,Settings2,Store,Sun} from 'lucide-react';
import {TooltipProvider} from './registry/ui/tooltip';
import {useMediaQuery} from './registry/hooks/use-media-query';
import {Button} from './registry/ui/button';
import {Menu, MenuTrigger, MenuPopup, MenuItem} from './registry/ui/menu';
import { SidebarProvider, Sidebar, SidebarHeader, SidebarContent, SidebarGroup, SidebarMenu, SidebarMenuItem, SidebarMenuButton, SidebarFooter, SidebarInset } from './registry/ui/sidebar';
import {labels,languageKeys,languageNames,type Lang} from './i18n';
import {installationLabels} from './installation-i18n';
import {BrandMark} from './brand-mark';
import {LoginScreen, type Appearance} from './login-screen';
import {SignOutCheck} from './sign-out-check';
import {SessionSettings} from './session-settings';
import {DataStateScreen} from './data-state-screen';
import {OrdersScreen,selectOrderProject} from './orders-screen';
import {OrdinaryInvoiceScreen,invoiceTitle} from './ordinary-invoice-screen';
import {ProjectFinancialReport,financialReportTitle} from './financial-report';
import {ProjectLifecycleInbox} from './project-lifecycle-inbox';
import {currentProjectSupportVisit,enterProjectSupport,leaveProjectSupport,selectedSupportProject,type ProjectSupportVisit} from './project-support-read';
import {ProjectPicker} from './project-picker';
import {translate} from './project-config';
import {ProjectHome,projectHomeTitle} from './project-home';
import {OverviewScreen,overviewTitles} from './overview-screen';
import {TransferReviewScreen,transferReviewTitle} from './transfer-review';
import {orderFromHash,createOwner,createInvoiceHash,financialReportHash,orderReviewHash,overviewHash,projectCasesHash,projectHomeHash,ordinaryOwnerPage,type Owner,type OwnerSessionView} from './owner';
import {changeOwnerLanguage,readOwnerAppearance,saveOwnerAppearance,type SavedAppearance} from './owner-appearance.ts';
import {OwnerClock,useSessionClock} from './clock-preferences';

function HeaderDate({lang}:{lang:Lang}){
 return <OwnerClock lang={lang} header/>;
}

type Screen = 'inbox'|'overview'|'orders'|'settings'|'report'|'create'|'projects'|'review'|'cases';
type OrderSource='orders'|'direct'|'projects'|'inbox'|'overview'|'review'|'cases';
type OrderScope=import('./orders-screen').OrderScope;
function current():{screen:Screen;filter?:OrderScope; linkedOrder?:{projectID:string;tradeID:string;source:OrderSource}} {
 const hash=location.hash;
 const link=orderFromHash(hash);
 if(link){
  const prior=history.state?.huetixLinkedOrder;
  const source=prior?.projectID===link.projectID&&prior.tradeID===link.tradeID&&
   ['orders','inbox','projects','overview','review','cases'].includes(prior.source)?prior.source:'direct';
  return {screen:'orders',linkedOrder:{...link,source}};
 }
 if(hash==='#/orders'){
   const order=history.state?.huetixLinkedOrder;
   if(typeof order?.projectID==='string'&&/^prj_[a-f0-9]{32}$/.test(order.projectID)&&
      typeof order.tradeID==='string'&&/^[A-Za-z0-9]{18}$/.test(order.tradeID)&&
      (order.source==='inbox'||order.source==='projects'||order.source==='overview'||order.source==='review'||order.source==='cases')){
     return {screen:'orders',linkedOrder:{projectID:order.projectID,tradeID:order.tradeID,source:order.source}};
   }
   const filter=history.state?.huetixOrderScope;
   if(filter&&typeof filter==='object')return {screen:'orders',filter:{project:typeof filter.project==='string'?filter.project:undefined,originalTrade:typeof filter.originalTrade==='string'&&/^[A-Za-z0-9]{18}$/.test(filter.originalTrade)?filter.originalTrade:undefined,allTime:filter.allTime===true,waiting:filter.waiting===true}};
   return {screen:'orders'};
 }
 return {screen:hash==='#/inbox'?'inbox':hash===createInvoiceHash?'create':hash===financialReportHash?'report':
  hash===projectHomeHash?'projects':hash==='#/settings'?'settings':hash===orderReviewHash?'review':
  hash===projectCasesHash?'cases':'overview'};
}

function Shell({lang,dark,setDark,setLang,owner,session,signOut}: Appearance & {
  owner:Owner; session:Extract<OwnerSessionView,{kind:'authenticated'}>; signOut:()=>Promise<void>;
}) {
 useSessionClock(owner,session);
 const mobile=useMediaQuery('max-md'), t=labels[lang];
 const [route,setRoute]=useState(current),{screen}=route;
 type ReturnThread=InboxReturn&{visit?:ProjectSupportVisit};
 const [inboxReturn,setInboxReturn]=useState<ReturnThread>();
 const pendingInboxReturn=useRef<{destination:string;thread:InboxReturn;resume?:()=>ProjectSupportVisit|undefined}|undefined>(undefined);
 const [paymentsFor,showPayments]=useState<string>();
 useEffect(()=>{
   if(screen!=='projects'||session.directory.kind!=='ready'||session.directory.selected!==paymentsFor)showPayments(undefined);
 },[screen,session.directory,paymentsFor]);
 const [setupFor,showSetup]=useState<string>();
 useEffect(()=>{
   if(screen!=='projects'||session.directory.kind!=='ready'||session.directory.selected!==setupFor)showSetup(undefined);
 },[session.directory,screen,setupFor]);
 useEffect(()=>{
   const changed=()=>{
     if(!ordinaryOwnerPage())return;
     const next=current(),pending=pendingInboxReturn.current;
     if(pending&&location.hash!==pending.destination){
       pendingInboxReturn.current=undefined;
       const {thread,resume}=pending;
       if(!resume&&next.screen==='inbox')setInboxReturn(thread);
       if(resume&&next.screen==='projects'){
        const visit=resume();
        if(visit)setInboxReturn({...thread,visit});
       }
     }
     setRoute(next);
   };
   window.addEventListener('hashchange',changed);
   window.addEventListener('popstate',changed);
   return ()=>{
     window.removeEventListener('hashchange',changed);
     window.removeEventListener('popstate',changed);
   };
 },[owner]);
 useEffect(()=>{
   const dir=session.directory;
   if(dir.kind!=='ready'||!ordinaryOwnerPage()||owner.getSnapshot()!==session)return;
   const active=dir.items.filter(project=>project.state==='active');
   if(active.length===0&&!location.hash)location.replace(projectHomeHash);
   if(active.length===1&&dir.selected===null)owner.selectProject(active[0].id);
 },[owner,session]);
 const label=translate(lang);
 const [about,setAbout]=useState(false);
 const aboutTitle=label('О Huetix','About Huetix','关于 Huetix');
 const [count,setCount]=useState(0);
 useEffect(()=>{
  setCount(0);
  const ctl=new AbortController();
  let reading=false;
  async function update(){
   if(reading||document.hidden||ctl.signal.aborted)return;
   reading=true;
   try{
    const value=await owner.workspace('inbox-count',ctl.signal) as {unread:number};
    if(!ctl.signal.aborted&&owner.getSnapshot()===session&&Number.isSafeInteger(value?.unread))setCount(value.unread);
   }catch{/* No badge until a current count is available. */}
   finally{reading=false}
  }
  void update();
  const timer=setInterval(update,30000);
  document.addEventListener('visibilitychange',update);
  window.addEventListener('huetix-inbox-read',update);
  return ()=>{ctl.abort();clearInterval(timer);document.removeEventListener('visibilitychange',update);window.removeEventListener('huetix-inbox-read',update)};
 },[owner,session,screen]);
 const unreadTitle=label('Непрочитанные обращения','Unread tickets','未读工单')+' · '+count;
 const inboxBadge=count>0?<Badge size="sm" className="inbox-unread-count" aria-label={unreadTitle} title={unreadTitle} data-unread-count={count}>{count>99?'99+':count}</Badge>:null;
 const inboxTitle=label('Обращения','Inbox','买家会话');
 const [visit,setVisit]=useState<ProjectSupportVisit>();
 const selected=selectedSupportProject(session);
 const projects=session.directory.kind==='ready'?session.directory.items.filter(p=>p.state==='active'):[];
 useLayoutEffect(()=>{
   const target=route.linkedOrder?.projectID??(route.filter?.originalTrade?route.filter.project:undefined);
   if(target&&session.directory.kind==='ready'&&session.directory.selected!==target)selectOrderProject(owner,session,target);
 },[owner,session,route.linkedOrder,route.filter]);
 useEffect(()=>{
   const active=(thread:InboxReturn)=>projects.some(project=>project.id===thread.projectID);
   if(pendingInboxReturn.current&&!active(pendingInboxReturn.current.thread))pendingInboxReturn.current=undefined;
   if(inboxReturn&&(screen!==(inboxReturn.visit?'projects':'inbox')||!active(inboxReturn)))setInboxReturn(undefined);
 },[session.directory,inboxReturn,screen]);
 const showInbox=()=>{
   if(!ordinaryOwnerPage()||owner.getSnapshot()!==session)return;
   pendingInboxReturn.current=undefined;
   setInboxReturn(undefined);
   const next=selected?enterProjectSupport(owner,selected.id,'inbox'):undefined;
   setVisit(next);
   if(location.hash!=='#/inbox'){
    history.pushState(null,'','#/inbox');
    setRoute(current());
   }
 };
 const activeVisit=screen==='inbox'&&visit&&currentProjectSupportVisit(owner,visit,session)?visit:undefined;
 useEffect(()=>{
  if(visit&&!activeVisit)setVisit(undefined);
  return ()=>{if(visit)leaveProjectSupport(owner,visit)};
 },[owner,visit,activeVisit]);
 const title=screen==='inbox'?inboxTitle:screen==='overview'?overviewTitles[lang]:screen==='report'?financialReportTitle(lang):screen==='create'?invoiceTitle(lang):
  screen==='projects'?projectHomeTitle(lang):screen==='review'||screen==='cases'?transferReviewTitle(lang,screen):t[screen];
 useEffect(()=>{document.title='Huetix · '+title},[title]);
 const navigate=(next:Exclude<Screen,'report'|'create'|'review'|'cases'>)=>{
   if(!ordinaryOwnerPage())return;
   if(next==='inbox'){showInbox();return}
   if(next==='orders'&&(route.linkedOrder||route.filter?.originalTrade)){
     history.replaceState(null,'','#/orders');setRoute(current());
   }else location.hash='/'+next;
 };
 const activeNav=screen==='create'||screen==='review'?'orders':screen==='report'||screen==='cases'?'projects':screen;
 const openOrders=(filter?:OrderScope)=>{
   if(!ordinaryOwnerPage()||owner.getSnapshot()!==session)return;
   if(filter?.project&&!projects.some(p=>p.id===filter.project))return;
   if(filter?.originalTrade&&(!filter.project||!selectOrderProject(owner,session,filter.project)))return;
   history.pushState({huetixOrderScope:filter},'','#/orders');
   setRoute(current());
 };
 const openLinkedOrder=(order:{projectID:string;tradeID:string},source:OrderSource,thread?:InboxReturn)=>{
   const destination='#/orders/'+order.projectID+'/'+order.tradeID;
   if(!orderFromHash(destination)||!selectOrderProject(owner,session,order.projectID))return;
   setInboxReturn(undefined);
   pendingInboxReturn.current=undefined;
   if(thread&&thread.projectID===order.projectID&&thread.tradeID===order.tradeID){
    if(source==='inbox'&&location.hash==='#/inbox')pendingInboxReturn.current={destination,thread};
    if(source==='projects'&&location.hash===projectHomeHash){
     // Order details perform their own support reads. Resume this click only
     // in its original directory and re-read the conversation on return.
     const resume=()=>owner.getSnapshot()===session?enterProjectSupport(owner,order.projectID,'inbox'):undefined;
     pendingInboxReturn.current={destination,thread,resume};
    }
   }
   history.pushState({huetixLinkedOrder:{projectID:order.projectID,tradeID:order.tradeID,source}},'',destination);
   setRoute(current());
 };
 const navs=[
    {key:'overview' as const,icon:LayoutDashboard,label:overviewTitles[lang]},
    {key:'orders' as const,icon:ReceiptText,label:t.orders},
    {key:'projects' as const,icon:Store,label:t.projects},
    {key:'inbox' as const,icon:MessagesSquare,label:inboxTitle},
    {key:'settings' as const,icon:Settings2,label:t.settings},
 ];
 const selectLanguage=setLang;
  return <TooltipProvider>
 <a className="skip-link" href="#main-content" onClick={e=>{e.preventDefault();document.getElementById("main-content")?.focus()}}>{t.skip}</a>
 <SidebarProvider style={{'--sidebar-width':'14rem'} as React.CSSProperties}>
 {!mobile&&<Sidebar collapsible="none" className="app-sidebar">
 <SidebarHeader className="brand-header"><a href={overviewHash} className="brand" aria-label="Huetix"><BrandMark/><span>Huetix</span></a><BetaTag lang={lang}/></SidebarHeader>
 <SidebarContent><SidebarGroup><span className="sidebar-section-label">{t.workspace}</span><SidebarMenu>{navs.map(nav=><SidebarMenuItem key={nav.key}><SidebarMenuButton isActive={nav.key===activeNav} aria-current={nav.key===activeNav?'page':undefined} data-owner-nav={nav.key} onClick={()=>navigate(nav.key)} className="app-nav-button"><nav.icon/><span>{nav.label}</span>{nav.key==='inbox'&&inboxBadge}</SidebarMenuButton></SidebarMenuItem>)}</SidebarMenu></SidebarGroup></SidebarContent>
 <SidebarFooter className="sidebar-footer"><div className="profile"><span className="profile-avatar">A</span><span>{t.admin}</span><ProjectCode/></div></SidebarFooter>
 </Sidebar>}
 <SidebarInset className="app-inset">
 <header className="app-topbar">
 {owner.guest&&<span className="guest-label">{label('Демо','Demo','演示')}</span>}
 <div className="desktop-context"><span>{screen==='settings'?'Huetix':screen==='overview'?label('Все проекты','All projects','全部项目'):t.workspace}</span><ChevronRight size={14}/><span className="text-foreground">{screen==='settings'?installationLabels[lang].title:screen==='projects'||screen==='report'||screen==='cases'?t.projects:screen==='review'?t.orders:title}</span></div>
 <a className="mobile-brand brand" href={overviewHash}><BrandMark/><span>Huetix</span><BetaTag lang={lang}/></a>
 <div className="topbar-actions">{projects.length>0&&<HeaderDate lang={lang}/>}
 <Button variant="ghost" size="icon" aria-label={dark?t.light:t.dark} title={dark?t.light:t.dark} onClick={()=>setDark(!dark)}>{dark?<Sun/>:<Moon/>}</Button>
 <Menu><MenuTrigger render={<Button variant="ghost" size="icon" aria-label={t.language} title={t.language}/> }><Languages/></MenuTrigger><MenuPopup align="end">{languageKeys.map(code=><MenuItem key={code} onClick={()=>selectLanguage(code)}><span className="flex-1">{languageNames[code]}</span>{lang===code&&<Check/>}</MenuItem>)}</MenuPopup></Menu>
 <Button className="help-button" variant="ghost" size="icon" aria-label={aboutTitle} title={aboutTitle} onClick={()=>setAbout(true)}><CircleHelp/></Button>
 <Dialog open={about} onOpenChange={setAbout}><DialogPopup closeProps={{'aria-label':t.close}}><div className="sheet-head"><DialogTitle>{aboutTitle} <BetaTag lang={lang}/></DialogTitle><DialogDescription>{label('Поступления пересчитаны по курсам на дату среза. Оценка не отражает баланс кошелька или прибыль.','Receipts use exchange rates at the snapshot date. Valuation does not represent wallet balances or profit.','收款按快照日期的汇率估值，不代表钱包余额或利润。')}</DialogDescription><ProductLinks lang={lang} guest={!!owner.guest}/></div>
 <div className="sheet-bottom">
   <Button className="w-full" render={<a href={`/docs/#${lang}/overview`} target="_blank" rel="noopener noreferrer"/>}>{label('Документация','Documentation','使用文档')}</Button>
   <Button variant="outline" className="w-full" onClick={()=>setAbout(false)}>{t.close}</Button></div></DialogPopup></Dialog>
 </div>
 </header>
 <div id="main-content" className="main-content" tabIndex={-1}>
  {screen==='overview'?<OverviewScreen owner={owner} lang={lang} session={session}
    onProject={()=>navigate('projects')} onPayments={id=>{
      if(!ordinaryOwnerPage()||session!==owner.getSnapshot()||session.directory.kind!=='ready'||session.directory.selected!==id)return;
      showPayments(id);history.pushState(null,'',projectHomeHash);setRoute(current());
    }} onOrders={openOrders} onReport={()=>{if(ordinaryOwnerPage())location.hash=financialReportHash}}
    onCreate={session.canCreatePayment?()=>{if(ordinaryOwnerPage())location.hash=createInvoiceHash}:undefined} onOrder={order=>order.originalCurrency?openOrders({project:order.projectID,originalTrade:order.tradeID}):openLinkedOrder(order,'overview')}/>
   :screen==='inbox'?<section className="hx-owner-inbox" aria-label={inboxTitle} data-owner-inbox>
    <ProjectInbox onOrder={(order,thread)=>openLinkedOrder(order,screen,thread)} owner={owner} lang={lang}
     returnThread={inboxReturn&&!inboxReturn.visit&&projects.some(p=>p.id===inboxReturn.projectID)?inboxReturn:undefined} fallback={<>
    <div className="page-heading">{!activeVisit&&<h1>{inboxTitle}</h1>}
     {!!projects.length&&<ProjectPicker lang={lang} projects={projects} value={selected?.id??''} onChange={id=>owner.selectProject(id)} allowAll={false}/>}
    </div>
    {activeVisit?<ProjectLifecycleInbox key={activeVisit.projectID} owner={owner} visit={activeVisit} lang={lang} onBack={()=>navigate('projects')}/>:
     <div><Button onClick={projects.length?showInbox:()=>navigate('projects')} disabled={!!projects.length&&!selected}>
      {projects.length?label('Открыть обращения проекта','Open project inbox','打开项目会话'):t.projects}
     </Button></div>}
    </>}/>
   </section>
   :screen==='settings'?<SessionSettings owner={owner} lang={lang} dark={dark} onTheme={setDark} onLanguage={setLang} onSignOut={signOut}/>
   :screen==='projects'?<ProjectHome {...{setupFor,showSetup,paymentsFor}} returnThread={inboxReturn?.visit?inboxReturn:undefined} onOrders={openOrders} onOrder={(order,thread)=>openLinkedOrder(order,screen,thread)} key={session.directory.kind==='ready'?session.directory.selected??'none':'loading'} owner={owner} session={session} lang={lang}/>
   :screen==='report'?<ProjectFinancialReport owner={owner} session={session} lang={lang}/>
   :screen==='create'?<OrdinaryInvoiceScreen owner={owner} session={session} lang={lang} back={()=>navigate('orders')}/>
   :screen==='review'||screen==='cases'?<TransferReviewScreen owner={owner} session={session} lang={lang} mode={screen}
     onBack={()=>navigate(screen==='review'?'orders':'projects')} onOrder={order=>openLinkedOrder(order,screen)}/>
   :<OrdersScreen initialFilter={route.filter} owner={owner} session={session} lang={lang} initialOrder={route.linkedOrder}
     onOpen={order=>openLinkedOrder(order,'orders')}
     onReturnToSource={route.linkedOrder?()=>route.linkedOrder?.source==='direct'?navigate('orders'):history.back():undefined}
     sourceTitle={route.linkedOrder?.source==='inbox'?inboxTitle:route.linkedOrder?.source==='projects'?t.projects:route.linkedOrder?.source==='overview'?overviewTitles[lang]:route.linkedOrder?.source==='review'||route.linkedOrder?.source==='cases'?transferReviewTitle(lang,route.linkedOrder.source):undefined}
     onReview={()=>{if(ordinaryOwnerPage())location.hash=orderReviewHash;}}
     onCreate={()=>{if(ordinaryOwnerPage())location.hash=createInvoiceHash;}}/>}
 </div>
 <nav className="mobile-nav owner-mobile-nav" aria-label={t.menu}>{navs.map(nav=><Button key={nav.key} variant="ghost" className={'mobile-nav-button '+(nav.key===activeNav?'active':'')} aria-current={nav.key===activeNav?'page':undefined} data-owner-nav={nav.key} onClick={()=>navigate(nav.key)}><nav.icon/><span>{nav.label}</span>{nav.key==='inbox'&&inboxBadge}</Button>)}</nav>
 </SidebarInset>
 </SidebarProvider>
 </TooltipProvider>;
}

function App({owner}:{owner:Owner}){
 const [{lang,dark},setAppearance]=useState<SavedAppearance>(()=>readOwnerAppearance());
 const setLang=(next:Lang)=>setAppearance(current=>changeOwnerLanguage(current,next));
 const setDark=(next:boolean)=>{ if(typeof next==='boolean')setAppearance(current=>({...current,dark:next})); };
 const [uncertain,setUncertain]=useState(false);
 const [loginAttempt,setLoginAttempt]=useState(false);
 const session=useSyncExternalStore(owner.subscribe,owner.getSnapshot);
 useEffect(()=>{
   document.documentElement.lang=lang;
   document.documentElement.classList.toggle('dark',dark);
   document.documentElement.style.colorScheme=dark?'dark':'light';
   document.querySelector('meta[name=theme-color]')?.setAttribute('content',dark?'#171717':'#fafafa');
   saveOwnerAppearance({lang,dark});
 },[lang,dark]);
 const appearance={lang,dark,setLang,setDark};
 async function signOut(){
   await owner.logout();
   if(!owner.guest&&owner.getSnapshot().kind!=='anonymous')setUncertain(true);
 }
 useEffect(()=>{if(session.kind==='authenticated'||session.kind==='anonymous')setLoginAttempt(false)},[session.kind]);
 if(uncertain)return <SignOutCheck lang={lang} owner={owner} onResume={()=>setUncertain(false)} onConfirmed={()=>setUncertain(false)}/>;
 if(session.kind==='authenticated')return <Shell {...appearance} owner={owner} session={session} signOut={signOut}/>;
 if(session.kind==='unavailable'&&!owner.limited()&&!loginAttempt)return <DataStateScreen screen="orders" state="error" lang={lang} onReady={()=>void owner.restore()}/>;
 return <LoginScreen {...appearance} onAttempt={()=>setLoginAttempt(true)} owner={owner} session={session}/>;
}

// Base UI's pinned scrollbar rule is included by Vite as a same-origin CSS asset.
import {CSPProvider} from '@base-ui/react/csp-provider';
import './base-ui-1.9-scrollbar.css';

const mount=document.getElementById('root');
if(mount && document.querySelector('meta[name="huetix-demo"]')?.getAttribute('content')==='guest'){
 createRoot(mount).render(<CSPProvider disableStyleElements><GuestSession>{guest=><App owner={guest}/>}</GuestSession></CSPProvider>);
}else if(mount && ordinaryOwnerPage()){
 const owner=createOwner({ownerOrigin:window.location.origin});
 const root=createRoot(mount);
 const invalidate=()=>{
   if(!ordinaryOwnerPage()){ owner.pause(); root.render(null); }
 };
 const restore=()=>{
   if(!ordinaryOwnerPage())return invalidate();
   root.render(<CSPProvider disableStyleElements><App owner={owner}/></CSPProvider>);
   void owner.restore();
 };
 window.addEventListener('hashchange',invalidate);
 window.addEventListener('popstate',invalidate);
 window.addEventListener('pagehide',()=>{owner.pause();root.render(null)});
 window.addEventListener('pageshow',e=>{if(e.persisted)restore()});
 restore();
}
