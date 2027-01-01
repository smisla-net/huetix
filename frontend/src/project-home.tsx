import {ArrowLeft} from 'lucide-react';
import {useEffect,useState,useMemo} from 'react';
import type {Lang} from './i18n';
import {CreateProject,ProjectCatalog} from './project-catalog';
import {DataStateScreen} from './data-state-screen';
import {PaymentSettings} from './project-settings';
import {Workspace,type ProjectTool} from './workspace';
import {createInvoiceHash,financialReportHash,projectCasesHash,ordinaryOwnerPage,type Owner,type OwnerSessionView} from './owner';
import {ProjectLifecycleInbox} from './project-lifecycle-inbox';
import {currentProjectSupportVisit,enterProjectSupport,leaveProjectSupport,type ProjectSupportVisit} from './project-support-read';
import {PaymentAnalytics} from './project-checkout-analytics';
import {translate} from './project-config';
import {ProjectDashboard} from './project-dashboard';
import {ProjectHelp,type InboxReturn,type OpenOrder} from './project-inbox';
import './project-home.css';
import {commandPreviewRequested} from './project-command-preview';

export const projectHomeTitle=(lang:Lang)=>translate(lang)('Обзор проекта','Project overview','项目概览');
type Group=ProjectTool|'payments'|'connection'|'support'|'report'|'funnel'|'inbox'|'cases';
export function ProjectHome({owner,session,lang,setupFor,showSetup,onOrder,onOrders:filterOrders,returnThread,paymentsFor}:{returnThread?:InboxReturn&{visit?:ProjectSupportVisit};paymentsFor?:string;setupFor?:string;showSetup:(id?:string)=>void;onOrders:(scope:{project:string})=>void;owner:Owner;session:Extract<OwnerSessionView,{kind:'authenticated'}>;lang:Lang;onOrder?:OpenOrder}){
 const [panel,setPanel]=useState<'auto'|'catalog'|'create'>('auto');
 const resume=returnThread?.visit&&currentProjectSupportVisit(owner,returnThread.visit,session)?returnThread.visit:undefined;
 const [tool,selectTool]=useState<Group|undefined>(()=>{
  if(resume)return 'inbox';
  if(session.directory.kind!=='ready')return;
  if(paymentsFor&&session.directory.selected===paymentsFor)return 'payments';
  if(commandPreviewRequested(session.directory.selected))return 'telegram';
 });
 useEffect(()=>{if(tool!=='domain'){window.scrollTo(0,0);document.getElementById('main-content')?.scrollTo(0,0)}},[tool,panel]);
 const label=translate(lang);
 const [entered,setEntered]=useState<Readonly<{session:typeof session;visit:ProjectSupportVisit}>|null>(()=>resume?{session,visit:resume}:null);
 const activeVisit=entered?.session===session&&currentProjectSupportVisit(owner,entered.visit,session)?entered.visit:null;
 useEffect(()=>()=>{if(activeVisit)leaveProjectSupport(owner,activeVisit);},[owner,activeVisit]);
 const directory=session.directory;
 const api=useMemo(()=>directory.kind==='ready'?owner.projectSettings(directory.selected):undefined,[owner,directory]);
 if(directory.kind!=='ready'||!api)return <DataStateScreen screen="projects" state={directory.kind==='loading'?'loading':'error'} lang={lang} onReady={owner.retryProjects}/>;
 const projects=directory.items.filter(item=>item.state==='active');
 const project=projects.find(item=>item.id===directory.selected);
 const current=()=>ordinaryOwnerPage()&&owner.getSnapshot()===session;
 const navigate=(hash:string)=>{if(project&&current())window.location.hash=hash;};
 const switchPanel=(page:typeof panel)=>{if(current())setPanel(page)};
 if(panel==='create'||(panel==='auto'&&!projects.length))return <CreateProject
   api={api} lang={lang} readOnly={!!owner.guest} onCreated={showSetup} cancel={()=>switchPanel('catalog')} reload={()=>{if(current())window.location.reload()}}/>;
 if(panel==='catalog'||!project)return <ProjectCatalog items={projects} lang={lang} owner={owner}
   create={()=>switchPanel('create')} select={id=>{
    if(!current()||!projects.some(p=>p.id===id))return;
    switchPanel('auto');
    if(id!==directory.selected)owner.selectProject(id);
   }}/>;
 const steps=setupFor===project.id;
 const open=(group:Group)=>{
  if(!current())return;
  if(group==='report')return navigate(financialReportHash);
  if(group==='cases')return navigate(projectCasesHash);
  if(group==='inbox'){
   const visit=enterProjectSupport(owner,project.id,'inbox');
   if(!visit)return;
   setEntered({session,visit});
  }
  selectTool(group);
 };
 const back=()=>{
  if(activeVisit)leaveProjectSupport(owner,activeVisit);
  setEntered(null);selectTool(undefined);
 };
 const onReport=()=>navigate(financialReportHash),onOrders=()=>{if(current())filterOrders({project:project.id})};
 const props={owner,lang,projectID:project.id};
 if(tool==='payments'||tool==='connection')return <section className="projects-screen">
  <PaymentSettings {...props} api={api} projectName={project.name} back={back} initial={tool==='connection'?'store':'networks'} {...{onReport,onOrders}}/>
 </section>;
 if(tool==='funnel'&&api.checkoutAnalytics&&current())return <section className="projects-screen">
  <PaymentAnalytics {...props} onReport={onReport} api={api} project={project.name} back={back}/>
 </section>;
 const content=tool==='support'?<ProjectHelp {...props} onInbox={()=>open('inbox')} onNotifications={()=>open('telegram')}/>:
  tool==='inbox'&&activeVisit&&activeVisit.projectID===project.id&&current()?
   <Workspace {...props} onOrder={onOrder} returnThread={resume===activeVisit?returnThread:undefined} section="inbox" fallback={<ProjectLifecycleInbox owner={owner} visit={activeVisit} lang={lang} onBack={back}/>}/>:
  tool&&tool!=='report'&&tool!=='cases'&&tool!=='inbox'&&tool!=='funnel'?<Workspace {...props} section={tool}/>:null;
 return <section className="projects-screen" aria-labelledby="project-context-heading">
  <div className="project-context-page" data-project-view={tool==='profile'||tool==='domain'?'about':tool??(steps?'setup':'home')} data-project-id={project.id}>
   <header className="project-context-header">
    <button type="button" className="project-context-back" data-project-back data-tools-back={!!tool||undefined} data-all-projects={!tool&&!steps||undefined}
     onClick={tool?back:steps?()=>showSetup():()=>switchPanel('catalog')}>
     <ArrowLeft size={19}/><span>{tool||steps?project.name:label('Все проекты','All projects','全部项目')}</span>
    </button>
   </header>
   {tool?<><h1 className="sr-only" id="project-context-heading" tabIndex={-1}>{project.name}</h1><div className="project-context-pane">{content}</div></>:
    <ProjectDashboard key={project.id} steps={steps} onSetup={()=>showSetup(project.id)}
     onLater={()=>{showSetup();switchPanel('catalog')}} {...{owner,lang,project,api,onOrders,onReport}} index={projects.indexOf(project)} onGroup={open}
     onCreate={session.canCreatePayment?()=>navigate(createInvoiceHash):undefined}
     onOrder={onOrder?tradeID=>{if(current())onOrder({projectID:project.id,tradeID})}:undefined}/>}
  </div>
 </section>;
}
