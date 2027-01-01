import {InstallationAlerts} from './installation-alerts';
import {AppearancePanel} from './appearance-panel';
import {ProjectTelegram} from './project-telegram';
import {ProjectInfo} from './project-info';
import {ChannelForm,type ChannelOptions} from './channel-form';
import {ProjectWalletPanel} from './wallet-balances';
import {translate} from './project-config';
import {Rates} from './rates-panel';
import {Diagnostics,Integration,ImportPanel} from './operations';
import {useEffect,useState} from 'react';
import {ChevronRight,CodeXml,Coins,Palette,Send,Wallet,RefreshCw,Globe} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import type {Brand} from './checkout-contact';
import {ProjectInbox,type InboxReturn,type OpenOrder} from './project-inbox';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import './workspace.css';

const titles={
 profile:['Оформление страницы оплаты','Checkout appearance'],telegram:['Telegram проекта','Project Telegram'],
 alerts:['Оповещения Huetix','Huetix alerts'],inbox:['Обращения покупателей','Customer conversations'],rates:['Курсы','Rates'],
 diagnostics:['Диагностика установки','Installation diagnostics'],import:['Перенос BEpusdt','BEpusdt import'],
 wallets:['Балансы кошельков','Wallet balances'] as const,sdk:['SDK и подключение','API integration'],domain:['Домен страницы оплаты','Checkout domain']
};
type Section=keyof typeof titles;
export const workspaceTitle=(s:Section,l:Lang)=>s==='wallets'?translate(l)(...titles.wallets,'钱包余额'):titles[s][l==='ru'?0:1];
type Props={owner:Owner;lang:Lang;projectID?:string};
export type Preferences=Brand&{previous?:Brand}&ChannelOptions&{audience:boolean;revision:number;chat:string;commands:boolean;paid:boolean;created:boolean;enabled:boolean;token?:string;rules?:Record<string,number>};
export type Response={incidents?:{network:string;state:string;since:string;sent?:string}[];settings:Preferences;configured:boolean;checkout:string;delivered:number;failed:number;defaults?:Record<string,number>;market?:Record<string,{source:string;rate:string;observed:string}>};
export type Info={projects:number;orders:number;paid:number;admin:string;checkout:string;time:string;sources:Record<string,{configured:boolean;state:string}>};
const tools={profile:Palette,domain:Globe,telegram:Send,rates:Coins,wallets:Wallet,sdk:CodeXml};
export type ProjectTool=keyof typeof tools;
export function ProjectTools({select,...props}:Props&{select:(section:ProjectTool)=>void}){
 return <div className="hx-ws hx-project-tools"><Card>{(Object.keys(tools) as (keyof typeof tools)[]).map(id=>{
 const Icon=tools[id];return <Button variant="ghost" key={id} data-project-tool={id} onClick={()=>select(id)}><Icon/>{workspaceTitle(id,props.lang)}<ChevronRight/></Button>
 })}</Card></div>
}
export function Workspace({owner,lang,projectID,section,fallback,onOrder,returnThread}:Props&{section:Section;fallback?:React.ReactNode;onOrder?:OpenOrder;returnThread?:InboxReturn}){
 if(section==='inbox')return <ProjectInbox key={projectID??'all'} {...{owner,lang,projectID,fallback,onOrder,returnThread}}/>;
 if(section==='import')return <ImportPanel owner={owner} lang={lang}/>;
 if(section==='alerts')return <InstallationAlerts owner={owner} lang={lang}/>;
 if(section==='rates')return <Rates owner={owner} lang={lang} projectID={projectID}/>;
 if(section==='wallets'&&projectID)return <ProjectWalletPanel key={projectID} {...{owner,lang,projectID}}/>;
 return <WorkspaceSection key={section+projectID} {...{owner,lang,projectID,section,fallback}}/>
}
function WorkspaceSection({owner,lang,projectID,section,fallback}:Props&{section:Section;fallback?:React.ReactNode}){
 const ru=lang==='ru',t=(a:string,b:string)=>ru?a:b;
 const prefix=projectID?'projects/'+projectID+'/':'';
 const endpoint=prefix+(section==='domain'||section==='sdk'?'profile':section);
 const [data,setData]=useState<unknown>(),[draft,setDraft]=useState<Preferences>(),[version,reload]=useState(0);
 const [pending,setPending]=useState(false),[note,setNote]=useState(''),[error,fail]=useState(false);
 const [controller]=useState(()=>new AbortController());
 const guestProject=!!projectID&&!!owner.guest;
 const readOnly=['inbox','diagnostics','wallets','domain','sdk','import'].includes(section);
 const channel=section==='telegram'||section==='alerts';
 const result=data as Response|undefined;
 const change=(v:Partial<Preferences>)=>{if(guestProject)return;setDraft(d=>d&&({...d,...v}));setNote('');fail(false)};
 function apply(resp:unknown){setData(resp);setDraft((resp as Response)?.settings)}
 useEffect(()=>()=>controller.abort(),[controller]);
 useEffect(()=>{
  const c=new AbortController();fail(false);setPending(true);
  owner.workspace(endpoint,c.signal).then(x=>{if(!c.signal.aborted)apply(x)}).catch(()=>{if(!c.signal.aborted)fail(true)}).finally(()=>{if(!c.signal.aborted)setPending(false)});
  return ()=>c.abort()
 },[version,endpoint]);
 async function save(){
  if(guestProject||pending)return;
  setPending(true);fail(false);setNote('');
  try{
   const resp=await owner.workspace(endpoint,controller.signal,section==='profile'||section==='domain'?{...draft,previous:undefined}:draft);
   apply(resp);setNote(t('Сохранено','Saved'))
  }catch{fail(true)}finally{setPending(false)}
 }
 if((section==='domain'||section==='profile')&&projectID&&result&&draft)return <div data-workspace={section} data-ready="true" className="hx-appearance project-context-pane">
  <h2 className="project-view-title" id="project-section-title" tabIndex={-1}>{lang==='ru'?'О проекте':lang==='en'?'About the project':'项目简介'}</h2>
  <ProjectInfo owner={owner} projectID={projectID} lang={lang}
   support={result.settings.help_url??''}
   updateSupport={async help_url=>{
    if(guestProject)return;
    const payload={...result.settings,help_url,previous:undefined};
    const updated=await owner.workspace(prefix+'profile',controller.signal,payload) as Response;
    if(!controller.signal.aborted){
     setData(updated);
     setDraft(previous=>previous&&({...previous,help_url:updated.settings.help_url,previous:updated.settings.previous,revision:updated.settings.revision}));
    }
   }}/>
  <ProjectInfo owner={owner} projectID={projectID} lang={lang} domainOnly scroll={section==='domain'}/>
  <AppearancePanel {...{owner,projectID,lang,draft,change,note,error,pending,save}} saved={result.settings} reset={()=>{setDraft(result.settings);reload(x=>x+1);setNote('');fail(false)}}/>
 </div>;
 if(section==='telegram'&&result&&projectID&&draft)return <ProjectTelegram key={projectID} {...{owner,lang,projectID,result,draft,change,error,note,pending,save}}
  reset={()=>{setDraft(result.settings);setNote('');fail(false)}}/>;
 if(section==='sdk'&&result&&projectID)return <div data-workspace="sdk" data-ready="true">
  <Integration owner={owner} lang={lang} id={projectID} checkout={result.checkout}/>
 </div>;
 if(section==='diagnostics'&&data)return <Diagnostics owner={owner} lang={lang} info={data as Info}/>;
 if(error&&!data&&fallback)return <>{fallback}</>;
 return <Card data-workspace={section} data-ready={!!data} className="hx-ws hx-ws-card">
 <header className="hx-ws-line hx-ws-heading"><h2>{workspaceTitle(section,lang)}</h2>
 {section!=='import'&&section!=='sdk'&&(section!=='rates'||error)&&<Button size="icon" variant="ghost" aria-label={t('Обновить','Refresh')} disabled={pending} onClick={()=>{setNote('');reload(x=>x+1)}}><RefreshCw/></Button>}</header>
 {pending&&!data&&<p role="status">{t('Загрузка…','Loading…')}</p>}
 {error&&<p role="alert">{t('Действие не подтверждено. Проверьте значения и обновите данные.','Could not confirm this action. Check the values and refresh.')}</p>}
 {channel&&draft&&result&&<ChannelForm lang={lang} value={draft} change={change} project={!!projectID} configured={result.configured} incidents={result.incidents} counts={[result.delivered,result.failed]}/>}

 {!!note&&<p role="status" data-workspace-saved>{note}</p>}
 {!readOnly&&draft&&<footer><Button disabled={guestProject||pending} data-workspace-submit onClick={save}>{channel&&draft.enabled?t('Проверить и сохранить','Test and save'):section==='profile'?t('Опубликовать','Publish'):t('Сохранить','Save')}</Button>
 <Button variant="outline" disabled={pending} onClick={()=>{setDraft(result?.settings);setNote('');fail(false)}}>{t('Сбросить изменения','Reset changes')}</Button></footer>}
 </Card>
}
