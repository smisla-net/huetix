import {useEffect,useId,useRef,useState} from 'react';
import {Database,Network,Store,Trash2} from 'lucide-react';
import {ProjectField} from './project-picker';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import {Card} from './registry/ui/card';
import {Dialog,DialogDescription,DialogTitle,DialogPopup} from './registry/ui/dialog';
import {Notice} from './operator-read-box';
import {OperationsPicker as Picker,useOperation,words} from './operations-shared';
import {type Owner} from './owner';
import type {Lang} from './i18n';
import './owner-workspace-styles.css';

type Installation={enabled:boolean;proxy:string;header:string;revision:number};
type Mode='off'|'country'|'device'|'both';
type Policy={mode:Mode;revision:number};

export const audienceTitle=(lang:Lang)=>words(lang)('Аудитория','Audience','受众');

export function AudienceSettings({owner,lang}:{owner:Owner;lang:Lang}){
 const t=words(lang),session=owner.getSnapshot();
 const directory=session.kind==='authenticated'?session.directory:undefined;
 const projects=directory?.kind==='ready'?directory.items.filter(p=>p.state==='active'):[];
 const [selected,setSelected]=useState('');
 const current=projects.find(p=>p.id===selected)??projects[0];
 const [install,setInstall]=useState<Installation>();
 const [draft,setDraft]=useState<Installation>();
 const [problem,showProblem]=useState(false);
 const [confirm,ask]=useState(false);
 const [manage,open]=useState(false);
 const [notice,setNotice]=useState(false);
 const {operation,busy,error}=useOperation();
 const id=useId();
 const installationTitle=useRef<HTMLHeadingElement>(null);
 const projectCard=useRef<HTMLDivElement>(null);
 const saveTrigger=useRef<HTMLButtonElement>(null);
 const cancelInstallation=useRef<HTMLButtonElement>(null);

 useEffect(()=>{
  if(manage)installationTitle.current?.focus();
 },[manage]);

 useEffect(()=>{
  const controller=new AbortController();
  owner.workspace('audience-policy',controller.signal).then(value=>{
   if(!controller.signal.aborted){const response=value as Installation;setInstall(response);setDraft(response)}
  }).catch(()=>{if(!controller.signal.aborted)showProblem(true)});
  return ()=>controller.abort();
 },[owner]);

 function saveInstallation(){
  if(!draft)return;
  void operation(async signal=>{
   const result=await owner.workspace('audience-policy',signal,draft) as Installation;
   if(signal.aborted)return;
   setInstall(result);setDraft(result);ask(false);setNotice(true);
  });
 }

 const changed=draft!==undefined&&JSON.stringify(draft)!==JSON.stringify(install);
 const collectionTitle=t('Сбор данных в установке','Installation collection','安装级采集');
 return <div className="op-work owner-settings-layout" data-audience-settings>
  <Card className="installation-card" ref={projectCard} aria-labelledby={id+'-project'}>
   <header className="installation-card-head"><h2 id={id+'-project'}><Store size={17} aria-hidden/>{audienceTitle(lang)}</h2></header>
   <div className="installation-body settings-body">
    {current?<>
     <ProjectField projects={projects} value={current.id} onChange={setSelected} lang={lang}/>
     {install&&<ProjectAudience key={current.id+':'+install.revision} project={current.id} owner={owner} lang={lang} install={install} configure={()=>open(true)}/>}
    </>:<p className="settings-help">{directory?.kind==='ready'?
     t('Создайте проект, чтобы настроить сбор для него.','Create a project to configure its collection policy.','创建项目后即可设置其采集策略。'):
     t('Список проектов недоступен.','The project list is unavailable.','项目列表不可用。')}</p>}
   </div>
  </Card>
  {(manage||problem||!current)&&<Card className="installation-card audience-installation" aria-labelledby={id+'-installation'}>
   <header className="installation-card-head"><h2 id={id+'-installation'} ref={installationTitle} tabIndex={-1}><Database size={17} aria-hidden/>{collectionTitle}</h2></header>
   <form className="installation-body settings-body" onSubmit={event=>{
    event.preventDefault();
    if(changed&&!busy)ask(true);
   }}>
    {problem?<Notice error>{t('Настройки сбора недоступны','Collection settings unavailable','采集设置不可用')}</Notice>:
     !draft?<p role="status">{t('Загрузка…','Loading…','正在加载…')}</p>:<>
      <div className="settings-option">
       <label className="settings-check"><input type="checkbox" checked={draft.enabled} disabled={busy} aria-describedby={id+'-consent'}
        onChange={e=>{setDraft({...draft,enabled:e.target.checked});setNotice(false)}}/>
        <span>{t('Разрешить сбор для проектов','Allow collection for projects','允许项目采集')}</span></label>
       <p className="settings-help" id={id+'-consent'}>{t('Сбор в проекте включается отдельно и требует согласия покупателя. Сохраняются только категории и счётчики.','Each project enables collection individually, with buyer consent. Only categories and counts are kept.','每个项目须单独开启，并征得买家同意。只保留类别和计数。')}</p>
      </div>
      <fieldset className="settings-fields">
       <legend><Network size={15} aria-hidden/>{t('Определение страны','Country detection','国家识别')}</legend>
       <div className="settings-grid">
        <label className="op-field"><span>{t('IP доверенного прокси','Trusted proxy IP','可信代理 IP')}</span>
         <Input className="audience-proxy" value={draft.proxy} placeholder="IPv4 / IPv6" maxLength={45} disabled={busy} aria-describedby={id+'-proxy-hint'}
          onChange={e=>{const value=e.target.value.trim();setNotice(false);setDraft({...draft,proxy:value,header:value?draft.header||'CF-IPCountry':''})}}/>
        </label>
        {draft.proxy&&<Picker label={t('Заголовок от прокси','Country header from proxy','代理国家标头')} value={draft.header}
         options={['CF-IPCountry','X-Huetix-Country'].map(value=>({label:value,value}))}
         disabled={busy} onChange={header=>{setDraft({...draft,header});setNotice(false)}}/>}
       </div>
       <p className="settings-help" id={id+'-proxy-hint'}>{t('Прокси должен удалять входящий заголовок страны и подставлять проверенный код. Оставьте поле пустым для сбора по устройствам.','The proxy must strip the incoming country header and replace it with a verified code. Leave this field empty for device collection.','代理须移除传入国家标头并写入已验证代码。仅采集设备时留空。')}</p>
      </fieldset>
      {notice&&<Notice>{t('Настройки сохранены','Settings saved','设置已保存')}</Notice>}
     </>}
    {(draft||current&&manage)&&<div className="settings-actions">
     {current&&manage&&<Button type="button" variant="outline" disabled={busy} onClick={()=>{
      projectCard.current?.querySelector<HTMLElement>('[role=combobox]')?.focus();
      open(false);setDraft(install);setNotice(false);
     }}>{t('Закрыть','Close','关闭')}</Button>}
     {draft&&!problem&&<Button ref={saveTrigger} type="submit" disabled={busy||!changed}>{t('Сохранить','Save','保存')}</Button>}
    </div>}
   </form>
  </Card>}
  <Dialog open={confirm} onOpenChange={open=>{if(!busy)ask(open)}}><DialogPopup className="op-dialog" initialFocus={cancelInstallation}
   finalFocus={()=>saveTrigger.current?.disabled?installationTitle.current:saveTrigger.current}>
   <DialogTitle>{t('Изменить политику сбора?','Change collection policy?','更改采集策略？')}</DialogTitle>
   <DialogDescription>{t('При изменении политики история аудитории и географии для всех проектов очищается.','Changing this policy clears audience and geography history for every project.','策略更改会清除所有项目的受众数据和地理历史。')}</DialogDescription>
   {error&&<Notice error>{t('Проверьте IP прокси и настройки установки. Если данные изменились, заново откройте раздел.','Check the proxy IP and installation settings. Reopen this section if the policy changed.','请检查代理 IP 和安装设置。策略改变后请重新打开。')}</Notice>}
   <div className="op-actions"><Button ref={cancelInstallation} variant="outline" disabled={busy} onClick={()=>ask(false)}>{t('Отмена','Cancel','取消')}</Button>
    <Button disabled={busy} onClick={saveInstallation}>{t('Сохранить','Save','保存')}</Button></div>
  </DialogPopup></Dialog>
 </div>;
}

function ProjectAudience({project,owner,lang,install,configure}:{project:string;owner:Owner;lang:Lang;install:Installation;configure:()=>void}){
 const t=words(lang),endpoint='projects/'+project+'/audience-policy';
 const [policy,setPolicy]=useState<Policy>();
 const [unavailable,markUnavailable]=useState(false);
 const [confirm,ask]=useState<Mode|'clear'>();
 const [cleared,markCleared]=useState(false);
 const {operation,busy,error}=useOperation();
 useEffect(()=>{
  const controller=new AbortController();
  owner.workspace(endpoint,controller.signal).then(value=>{if(!controller.signal.aborted)setPolicy(value as Policy)})
   .catch(()=>{if(!controller.signal.aborted)markUnavailable(true)});
  return ()=>controller.abort();
 },[endpoint,owner]);
 const items:{value:Mode;label:string}[]=[
  {value:'off',label:t('Выключен','Off','已关闭')},
  {value:'country',label:t('Только страны','Countries only','仅国家')},
  {value:'device',label:t('Только устройства','Devices only','仅设备')},
  {value:'both',label:t('Страны и устройства','Countries and devices','国家和设备')}
 ];
 const options=items.filter(({value})=>value==='off'||value===policy?.mode||install.enabled&&(value==='device'||!!install.proxy));
 if(!policy)return <p role="status" className="op-empty">{unavailable?t('Настройки недоступны','Settings unavailable','设置不可用'):t('Загрузка…','Loading…','正在加载…')}</p>;
 function commit(){
  if(!policy||!confirm)return;
  const clear=confirm==='clear';
  void operation(async signal=>{
   const value=await owner.workspace(endpoint,signal,{revision:policy.revision,mode:clear?policy.mode:confirm,clear}) as Policy;
   if(signal.aborted)return;
   setPolicy(value);ask(undefined);markCleared(true);
  });
 }
 return <>
  <Picker label={t('Сбор данных','Collection','采集模式')} options={[...options,{value:'installation' as const,label:t('Настройки сбора в установке…','Installation collection settings…','实例采集设置…')}]} value={policy.mode} disabled={busy}
   onChange={mode=>{if(mode==='installation')configure();else if(mode!==policy.mode)ask(mode)}}/>
  <div className="op-actions"><Button variant="outline" size="sm" disabled={busy} onClick={()=>ask('clear')}><Trash2 size={14}/>
   {t('Очистить историю','Clear history','清除历史')}</Button></div>
  {cleared&&<Notice>{t('История очищена','History cleared','已清除历史')}</Notice>}
  <Dialog open={confirm!==undefined} onOpenChange={open=>{if(!open&&!busy)ask(undefined)}}><DialogPopup className="op-dialog">
   <DialogTitle>{confirm==='clear'?t('Очистить историю проекта?','Clear project history?','清除项目历史？'):
    t('Изменить сбор данных проекта?','Change project collection?','更改项目采集？')}</DialogTitle>
   {confirm!=='clear'&&<p>{t('Настройка применяется сразу. Прежняя история аудитории и географии будет очищена.','The policy takes effect immediately and clears existing audience and geography history.','策略立即生效并清除既有受众和地理历史。')}</p>}
   {error&&<Notice error>{t('Изменения не сохранены. Заново откройте раздел.','Changes could not be saved. Reopen this section.','更改保存失败。请重新打开。')}</Notice>}
   <div className="op-actions"><Button variant="outline" disabled={busy} onClick={()=>ask(undefined)}>{t('Отмена','Cancel','取消')}</Button>
    <Button disabled={busy} onClick={commit}>{confirm==='clear'?t('Очистить','Clear','清除'):t('Сохранить','Save','保存')}</Button></div>
  </DialogPopup></Dialog>
 </>;
}
