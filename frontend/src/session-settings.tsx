import {ProductLinks} from './product-links';
import {useEffect,useRef,useState,type ReactNode} from 'react';
import {BookOpen,ExternalLink,Check,ChevronRight,Clock3,Database,Download,LogOut,Moon,Network,Palette,Settings2,Shield,Sun} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Select,SelectTrigger,SelectValue,SelectPopup,SelectItem} from './registry/ui/select';
import {Sheet,SheetTrigger,SheetPopup,SheetTitle,SheetDescription} from './registry/ui/sheet';
import {Dialog,DialogTitle,DialogDescription,DialogPopup} from './registry/ui/dialog';
import {useMediaQuery} from './registry/hooks/use-media-query';
import {labels,languageKeys,languageNames,type Lang} from './i18n';
import {installationLabels} from './installation-i18n';
import {demoOwnerPage,ordinaryOwnerPage,type Owner} from './owner';
import {InstallationVersion,updatesSectionTitle} from './installation-version';
import {NetworkSourcesPanel,networkSourcesTitle} from './network-sources';
import {ClockPreferences,clockSettingsTitle} from './clock-preferences';

import {Bell,TrendingUp,Activity,ArchiveRestore} from 'lucide-react';
import {Workspace,workspaceTitle} from './workspace';
import {SessionPanel} from './session-panel';
import {OwnerFactorPanel} from './owner-factor-panel';
import {StaffAccess} from './staff-desk';
import {SetupOwnerPanel} from './setup-owner';
import {DemoSettings,demoSettingsTitle} from './demo-settings';
import {AudienceSettings,audienceTitle} from './audience-settings';
const sections=['appearance','time','networks','rates','alerts','security','privacy','demo','updates','import','diagnostics','docs'] as const;
type Section=typeof sections[number];
const icons={docs:BookOpen,appearance:Palette,time:Clock3,security:Shield,privacy:Database,demo:Settings2,networks:Network,updates:Download,rates:TrendingUp,alerts:Bell,diagnostics:Activity,import:ArchiveRestore};
const paneKey='huetixOwnerSettingsPaneV1';
const guestReadSections:readonly Section[]=['docs','appearance','networks','rates','security','updates','import'];

function GuestSecurityControls({guest,className='',children}:{guest:boolean;className?:string;children:ReactNode}){
 return guest?<fieldset className={'guest-pane '+className} disabled>{children}</fieldset>:children;
}

function readSection():Section{
 const state:unknown=window.history.state;
 if(window.location.hash!=='#/settings'||state===null||typeof state!=='object'||Array.isArray(state)||!Object.hasOwn(state,paneKey))return 'networks';
 const pane=(state as Record<string,unknown>)[paneKey];
 return sections.find(section=>section===pane&&(section!=='demo'||demoOwnerPage()))??'networks';
}

export function SessionSettings({owner,lang,dark,onTheme,onLanguage,onSignOut}:{
 owner:Owner;
 lang:Lang;dark:boolean;onTheme:(value:boolean)=>void;onLanguage:(value:Lang)=>void;onSignOut:()=>Promise<void>|void;
}){
 const t=installationLabels[lang],common=labels[lang];
 const compact=useMediaQuery('(max-width: 1099px)'),[drawer,setDrawer]=useState(false);
 const menuLabel=t.sections;
 const [signOut,setSignOut]=useState(false),[signingOut,setSigningOut]=useState(false),[signOutFailed,setSignOutFailed]=useState(false);
 const pendingSignOut=useRef(false);
 const showSignOut=(open:boolean)=>{
  if(pendingSignOut.current)return;
  setSignOutFailed(false);
  setSignOut(open);
 };
 async function confirmSignOut(){
  if(pendingSignOut.current)return;
  pendingSignOut.current=true;
  setSigningOut(true);
  setSignOutFailed(false);
  try{await onSignOut()}
  catch{setSignOutFailed(true)}
  finally{pendingSignOut.current=false;setSigningOut(false)}
 }
 const [section,setSection]=useState<Section>(readSection),active=true;
 const visibleSections=sections.filter(section=>section!=='demo'||demoOwnerPage());
 const sectionTitle=(s:Section)=>s==='demo'?demoSettingsTitle(lang):s==='alerts'?({ru:'Telegram и алерты',en:'Telegram & alerts','zh-Hans':'Telegram 与告警'})[lang]:
  s==='docs'?documentationTitle(lang):s==='diagnostics'?({ru:'Диагностика',en:'Diagnostics','zh-Hans':'诊断'})[lang]:
  s==='import'?({ru:'Перенос BEpusdt',en:'BEpusdt migration','zh-Hans':'BEpusdt 迁移'})[lang]:
  s==='time'?clockSettingsTitle(lang):s==='networks'?networkSourcesTitle(lang):s==='privacy'?audienceTitle(lang):s==='updates'?updatesSectionTitle(lang):s==='security'||s==='appearance'?t[s]:workspaceTitle(s,lang);
 function go(next:Section){
  setSection(next);
  setDrawer(false);
  if(next!=='security')setSignOut(false);
 }
 const selectSection=(next:Section)=>{
  if(!ordinaryOwnerPage()||window.location.hash!=='#/settings')return;
  if(next===section){setDrawer(false);return}
  // Only the pane is carried in this entry. The owner URL and its
  // admission stay unchanged; no authorization is kept in history.
  try{window.history.pushState({[paneKey]:next},'')}
  catch{/* In-page navigation remains available without history. */}
  go(next);
  window.scrollTo({top:0,behavior:'auto'});
 };
 useEffect(()=>{
  const restore=()=>{
   if(ordinaryOwnerPage()&&window.location.hash==='#/settings')go(readSection());
  };
  window.addEventListener('popstate',restore);
  return ()=>window.removeEventListener('popstate',restore);
 },[]);
 useEffect(()=>{if(!compact)setDrawer(false)},[compact]);
 return <section hidden={!active} className="installation-screen" aria-labelledby="settings-page-title">

 {compact?<Sheet open={active&&drawer} onOpenChange={setDrawer}>

 <div className="page-heading installation-heading installation-mobile-heading">

 <div className="installation-mobile-title"><span>{t.title}</span><h1 id="settings-page-title" tabIndex={-1}>{sectionTitle(section)}</h1></div>

 <SheetTrigger render={<Button variant="outline" className="installation-menu-trigger" data-installation-menu aria-label={menuLabel+' · '+t.title}/> }><Settings2 size={17}/><span>{menuLabel}</span></SheetTrigger>

 </div>

 <SheetPopup side="right" className="project-settings-drawer installation-settings-drawer" closeProps={{'aria-label':common.close}}>

 <div className="project-drawer-heading"><SheetTitle>{t.title}</SheetTitle><SheetDescription className="sr-only">{menuLabel}</SheetDescription></div>

 <div className="project-drawer-body" data-installation-drawer><div className="project-setting-rows" role="group" aria-label={t.title}>{visibleSections.map(s=>{const Icon=icons[s],selected=s===section;return <button key={s} type="button" className="project-setting-row installation-drawer-row" data-settings-tab={s} aria-current={selected?'page':undefined} onClick={()=>selectSection(s)}><Icon size={17}/><span>{sectionTitle(s)}</span>{selected?<Check size={15} className="installation-drawer-check"/>:<ChevronRight size={15} className="project-setting-chevron"/>}</button>})}</div></div>

 </SheetPopup>

 </Sheet>:<div className="page-heading installation-heading"><h1 id="settings-page-title" tabIndex={-1}>{t.title}</h1></div>}

 <div className="installation-layout">

 {!compact&&<div className="installation-nav" role="group" aria-label={t.title}>{visibleSections.map(s=>{const Icon=icons[s];return <Button key={s} type="button" variant={section===s?'secondary':'ghost'} className="installation-tab" data-settings-tab={s} aria-pressed={section===s} onClick={()=>selectSection(s)}><Icon size={16}/><span>{sectionTitle(s)}</span></Button>})}</div>}

 <fieldset className="installation-pane guest-pane" disabled={!!owner.guest&&!guestReadSections.includes(section)} data-installation-section={section}>
 {section==='docs'&&<><Documentation lang={lang}/><ProductLinks lang={lang} guest={!!owner.guest}/></>}
 {section==='appearance'&&<InstallationAppearance {...{lang,dark,onTheme,onLanguage}}/>}
 {section==='time'&&<ClockPreferences owner={owner} lang={lang} compact={compact}/>}
 {section==='networks'&&<NetworkSourcesPanel owner={owner} lang={lang}/>}
 {section==='privacy'&&<AudienceSettings owner={owner} lang={lang}/>}
 {section==='demo'&&demoOwnerPage()&&<DemoSettings owner={owner} lang={lang}/>}
 {section==='updates'&&<InstallationVersion owner={owner} lang={lang}/>}
 {(section==='rates'||section==='alerts'||section==='diagnostics'||section==='import')&&<Workspace key={section} owner={owner} lang={lang} section={section}/>}
 {section==='security'&&<div className="project-security-security"><Card className="installation-card"><header className="installation-card-head"><h2>{t.security}</h2></header><div className="installation-body">
 <div className="installation-field-row"><div><span>{t.session}</span><strong>{owner.guest?(lang==='ru'?'Демо':lang==='en'?'Demo':'演示'):t.admin}</strong></div><Button variant="outline" data-sign-out onClick={()=>showSignOut(true)}><LogOut size={15}/>{t.signOut}</Button></div>
 <GuestSecurityControls guest={!!owner.guest}><SetupOwnerPanel owner={owner} lang={lang}/></GuestSecurityControls>
 </div></Card>
 <GuestSecurityControls guest={!!owner.guest} className="project-security-security">
 <SessionPanel owner={owner} lang={lang}/>
 <OwnerFactorPanel owner={owner} lang={lang}/>
 <StaffAccess owner={owner} lang={lang}/>
 </GuestSecurityControls>
 </div>}
 </fieldset>

 </div>

 <Dialog open={signOut} onOpenChange={showSignOut}><DialogPopup>
  <div className="sheet-head"><DialogTitle>{t.signOutTitle}</DialogTitle><DialogDescription>{t.signOutHint}</DialogDescription></div>
  {signOutFailed&&<p role="alert">{lang==='ru'?'Не удалось подтвердить выход. Повторите попытку.':lang==='en'?'Sign-out could not be confirmed. Try again.':'无法确认退出。请重试。'}</p>}
  <div className="installation-dialog-actions">
   <Button variant="outline" disabled={signingOut} onClick={()=>showSignOut(false)}>{t.cancel}</Button>
   <Button data-confirm-signout loading={signingOut} disabled={signingOut} onClick={()=>void confirmSignOut()}>{t.signOut}</Button>
  </div>
 </DialogPopup></Dialog>
 </section>;
}

export function InstallationAppearance({lang,dark,onTheme,onLanguage}:{
 lang:Lang;dark:boolean;onTheme:(value:boolean)=>void;onLanguage:(value:Lang)=>void
}){
 const t=installationLabels[lang],common=labels[lang];
 return <Card className="installation-card installation-appearance"><header className="installation-card-head"><h2>{t.appearance}</h2></header><div className="installation-body">

 <div className="installation-preference"><label>{t.theme}</label><div className="installation-theme-options" role="group" aria-label={t.theme}><Button data-theme="light" variant={!dark?'default':'outline'} aria-pressed={!dark} onClick={()=>onTheme(false)}><Sun/>{common.light}</Button><Button data-theme="dark" variant={dark?'default':'outline'} aria-pressed={dark} onClick={()=>onTheme(true)}><Moon/>{common.dark}</Button></div></div>

 <div className="installation-preference"><label htmlFor="installation-language">{t.language}</label><Select items={languageKeys.map(value=>({value,label:languageNames[value]}))} value={lang} onValueChange={v=>{if(v)onLanguage(v)}}>
 <SelectTrigger id="installation-language"><SelectValue/></SelectTrigger>
 <SelectPopup>{languageKeys.map(key=><SelectItem value={key} key={key}>{languageNames[key]}</SelectItem>)}</SelectPopup></Select></div>

 </div></Card>;
}

const documentationTitle = (lang:Lang) => ({ru:'Документация',en:'Documentation','zh-Hans':'使用文档'})[lang];
const guideTopics = [
 ['overview','Знакомство','Meet Huetix','认识 Huetix'],
 ['install','Установка Huetix','Install Huetix','安装 Huetix'],
 ['start','Первый платёж','Your first payment','第一笔收款'],
 ['demo','Гостевое демо','Guest demo','访客演示'],
 ['project','Проект и реквизиты','Project setup','项目设置'],
 ['networks','Сети и валюты','Networks and assets','网络和币种'],
 ['orders','Счета и ссылки','Invoices and links','账单与链接'],
 ['staff','Доступ команды','Team access','团队权限'],
 ['support','Обращения покупателей','Customer conversations','买家对话'],
 ['telegram','Telegram и алерты','Telegram and alerts','Telegram 与告警'],
 ['reports','Заказы и статистика','Orders and statistics','订单与统计'],
 ['diagnostics','Платёж не найден','Missing payments','未找到付款'],
 ['backup','Копии и обновления','Backups and updates','备份与更新'],
 ['api','API и вебхуки','API and webhooks','API 与回调'],
 ['sdk','Установка SDK','Install the SDK','安装 SDK'],
 ['delivery','Проверка вебхука','Verify a webhook','验证回调'],
 ['architecture','Как устроен Huetix','How Huetix works','Huetix 工作原理'],
 ['faq','Частые вопросы','Frequently asked questions','常见问题'],
] as const;

function Documentation({lang}:{lang:Lang}){
 const column=lang==='ru'?1:lang==='en'?2:3;
 return <Card className="installation-card installation-docs">
  <header className="installation-card-head"><h2>{documentationTitle(lang)}</h2></header>
  <nav aria-label={documentationTitle(lang)}>
   {guideTopics.map(topic=><a key={topic[0]} href={'/docs/#'+lang+'/'+topic[0]} target="_blank" rel="noopener noreferrer">
    {topic[column]}<ExternalLink size={15} aria-hidden="true"/>
   </a>)}
  </nav>
 </Card>;
}
