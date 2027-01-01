import {useEffect,useLayoutEffect,useRef,useState} from 'react';
import {Bell,BellOff,ClipboardCopy,Info,RefreshCw} from 'lucide-react';
import {Button} from './registry/ui/button';
import {CopyValue} from './copy-value';
import {Input} from './registry/ui/input';
import {Dialog,DialogPopup,DialogTitle} from './registry/ui/dialog';
import {Box,DataRow} from './operator-read-box';
import {BackupSettings,UpdateSchedule,useMaintenance} from './operations-backup';
import './operations.css';
import {formatStamp,ownerDefaults} from './owner-time';
import {copyVerifiedRelease,readReleasePreference,releaseImage,releasePreferenceKey,snoozeReleasePreference,writeReleasePreference,
 type CopyRelease,type CopyReleaseResult,type ReleasePreference} from './installation-release';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {composeUpdateCommand,type InstallationUpdateStatus,type InstallationUpdateStatusLease,type ReleaseNote} from './gateway/update-status.ts';
import {publicBuildURL,publicReleasesURL,type PublicReleases,type PublicReleasesLease} from './gateway/public-releases.ts';

const words=(lang:Lang)=>(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
const productVersion='0.0.1';
export const updatesSectionTitle=(lang:Lang)=>words(lang)('Обновления и копии','Updates & backups','更新与备份');
type PublicSnapshot=Readonly<{status:PublicReleases;lease:PublicReleasesLease}>;
type Snapshot=Readonly<{status:InstallationUpdateStatus;checked:number;lease:InstallationUpdateStatusLease}>;

function preference():ReleasePreference {
 try{return readReleasePreference(window.localStorage.getItem(releasePreferenceKey),Date.now());}
 catch{return {kind:'on'};}
}

function useReleaseReminder(){
 const [value,setValue]=useState<ReleasePreference>(preference);
 function set(next:ReleasePreference){
  setValue(next);
  try{
   const record=writeReleasePreference(next);
   if(record===null)window.localStorage.removeItem(releasePreferenceKey);
   else window.localStorage.setItem(releasePreferenceKey,record);
  }catch{/* Still a local preference for this open panel. */}
 }
 useEffect(()=>{
  const sync=(e:StorageEvent)=>{if(e.key===releasePreferenceKey||e.key===null)setValue(preference());};
  window.addEventListener('storage',sync);
  return ()=>window.removeEventListener('storage',sync);
 },[]);
 useEffect(()=>{
  if(value.kind!=='snoozed')return;
  const wake=()=>{if(Date.now()>=value.until)setValue(current=>current===value?{kind:'on'}:current);};
  const timer=window.setTimeout(wake,Math.max(0,value.until-Date.now())+1);
  window.addEventListener('focus',wake);
  return ()=>{window.clearTimeout(timer);window.removeEventListener('focus',wake);};
 },[value]);
 return {value,set};
}

function History({notes}:{notes:readonly ReleaseNote[]}){
 return <div className="operations-history">{notes.map(note=><DataRow key={note.version} name={note.version} value={note.summary}/>)}</div>;
}

function ReleasePrompt({version,notes,lang,reminder}:{version:string;notes:readonly ReleaseNote[];lang:Lang;reminder:ReturnType<typeof useReleaseReminder>}){
 const t=words(lang),[expanded,setExpanded]=useState(false);
 return <div className="operations-release" data-release-notice>
  <div className="operations-banner"><strong><Bell size={16}/>{t('Доступно обновление','New release','可用版本')} {version}</strong>
   {notes.length>0&&<Button variant="outline" size="sm" aria-expanded={expanded} onClick={()=>setExpanded(!expanded)}>{t('Что нового','What’s new','更新内容')}</Button>}
   <Button variant="ghost" size="sm" onClick={()=>reminder.set(snoozeReleasePreference(Date.now()))}>{t('Напомнить завтра','Remind me tomorrow','明天提醒')}</Button>
   <Button variant="ghost" size="icon-sm" className="maintenance-mute" aria-label={t('Не напоминать','Mute on this device','在此设备静音')} title={t('Не напоминать','Mute on this device','在此设备静音')} onClick={()=>reminder.set({kind:'muted'})}><BellOff size={16}/></Button>
  </div>
  {expanded&&notes.length>0&&<History notes={notes}/>}
 </div>;
}

function CopyText({lang,title,value,shown,action,current,refuse}:{lang:Lang;title:string;value:string;shown:Snapshot;action:CopyRelease;current:()=>boolean;refuse:()=>void}){
 const t=words(lang),[result,setResult]=useState<CopyReleaseResult>(),[copying,setCopying]=useState(false);
 const request=useRef<AbortController|undefined>(undefined);
 useLayoutEffect(()=>()=>{request.current?.abort();request.current=undefined;},[]);
 async function copy(){
  if(!current()||request.current)return;
  const ctl=new AbortController();
  request.current=ctl;setCopying(true);setResult(undefined);
  const isCurrent=()=>request.current===ctl&&!ctl.signal.aborted&&current();
  try{
   let clipboard:Clipboard|undefined;
   try{clipboard=navigator.clipboard}catch{/* A verified value can still be selected manually. */}
   const outcome=await copyVerifiedRelease(shown.status,action,shown.lease,ctl.signal,isCurrent,clipboard,globalThis.ClipboardItem);
   if(isCurrent()){if(outcome==='unavailable')refuse();else setResult(outcome);}
  }catch{if(isCurrent())refuse();}
  finally{if(request.current===ctl){request.current=undefined;setCopying(false);}}
 }
 return <div className="operations-copy">
  <code dir="ltr" tabIndex={0}>{value}</code>
  <Button size="sm" variant="outline" disabled={copying} onClick={()=>void copy()}><ClipboardCopy size={15}/>{result==='copied'?t('Скопировано','Copied','已复制'):title}</Button>
  {result==='manual'&&<span role="status">{t('Выделите текст и скопируйте вручную.','Select the text and copy manually.','请选中文本并手动复制。')}</span>}
 </div>;
}

function ImagePin({lang,image,shown,current,refuse}:{lang:Lang;image:string;shown:Snapshot;current:()=>boolean;refuse:()=>void}){
 const t=words(lang),[service,setService]=useState('');
 const selectedService=useRef('');
 const command=composeUpdateCommand(service);
 return <Box title={t('Образ приложения','Container image','运维镜像')}>
  <CopyText lang={lang} value={image} title={t('Копировать образ','Copy image','复制镜像')} shown={shown} action={{kind:'image'}} current={current} refuse={refuse}/>
  <section className="operations-details">
   <h4>{t('Docker Compose','Compose instructions','Compose 说明')}</h4>
   <p>{t('После закрепления образа укажите имя существующего сервиса.','After pinning the image, enter the existing service name.','固定镜像后输入现有服务名称。')}</p>
   <label className="op-field"><span>{t('Сервис Compose','Compose service','Compose 服务')}</span>
    <Input value={service} placeholder="gateway" autoComplete="off" spellCheck={false} maxLength={63} aria-invalid={!!service&&!command}
     onChange={e=>{selectedService.current=e.target.value;setService(e.target.value);}}/>
   </label>
   {command?<CopyText key={service} lang={lang} value={command} shown={shown} action={{kind:'command',service}}
    current={()=>current()&&selectedService.current===service} refuse={refuse} title={t('Копировать команду','Copy command','复制命令')}/>:
    service&&<p role="alert">{t('Начните с латинской буквы или цифры. Допустимы точка, дефис и подчёркивание.','Start with a letter or digit. Only ASCII letters, digits, dots, hyphens and underscores are allowed.','请以英文字母或数字开头，仅允许英文字母、数字、点、连字符及下划线。')}</p>}
  </section>
 </Box>;
}

export function InstallationVersion({owner,lang}:{owner:Owner;lang:Lang}){
 const t=words(lang),[snapshot,setSnapshot]=useState<Snapshot>(),[busy,setBusy]=useState(false),[failed,setFailed]=useState(false);
 const [publicSnapshot,setPublicSnapshot]=useState<PublicSnapshot>(),[publicFailed,setPublicFailed]=useState(false);
 const [details,setDetails]=useState(false),active=useRef<AbortController|undefined>(undefined);
 const liveSnapshot=useRef<Snapshot|undefined>(undefined),dialog=useRef(false);
 const reminder=useReleaseReminder();
 const maintenance=useMaintenance(owner);
 const open=(value:boolean)=>{dialog.current=value;setDetails(value);};
 useLayoutEffect(()=>()=>{
  active.current?.abort();active.current=undefined;liveSnapshot.current=undefined;dialog.current=false;
 },[]);
 useEffect(()=>{
  const release=snapshot?.status.release;
  if(!snapshot||!release)return;
  const expire=()=>{
   if(Date.now()<release.expiresAt*1000||liveSnapshot.current!==snapshot)return;
   liveSnapshot.current=undefined;
   setSnapshot(now=>now===snapshot?{...snapshot,status:{state:'stale',buildSHA:snapshot.status.buildSHA}}:now);
  };
  const left=release.expiresAt*1000-Date.now();
  if(left<=0){expire();return}
  const timer=window.setTimeout(expire,left+1);
  window.addEventListener('focus',expire);
  document.addEventListener('visibilitychange',expire);
  return ()=>{window.clearTimeout(timer);window.removeEventListener('focus',expire);document.removeEventListener('visibilitychange',expire);};
 },[snapshot]);
 const shown=snapshot?.lease.current()?snapshot:undefined;
 const status=shown?.status;
 const release=status?.release&&Date.now()<status.release.expiresAt*1000?status.release:undefined;
 const schema=release&&status?.state==='available'&&release.installedSchema!==release.targetSchema;
 const labels:Record<InstallationUpdateStatus['state'],string>={
  not_configured:t('Ручная установка','Manual installation','手动安装'),
  unavailable:t('Проверка недоступна','Check unavailable','检查不可用'),
  unverified:t('Подпись не подтверждена','Signature unverified','签名未验证'),
  stale:t('Данные устарели','Release data expired','信息已过期'),
  downgrade_or_conflict:t('Конфликт истории выпусков','Release history conflict','版本记录冲突'),
  artifact_mismatch:t('Образ не совпадает','Image mismatch','镜像不匹配'),
  verified_pending_record:t('Завершается проверка','Verification record pending','等待保存验证记录'),
  current:t('Совпадает с проверенным выпуском','Matches the verified release','与已验证的版本一致'),
  available:t('Доступно обновление','Update available','有新版本'),
  incompatible:t('Несовместимая версия базы данных','Incompatible schema','架构不兼容'),
 };
 const stamp=(at:number)=>formatStamp(at,lang,ownerDefaults)+' · UTC';
 const check=async(refresh=false)=>{
  if(active.current)return;
  liveSnapshot.current=undefined;
  const lease=owner.installationUpdateStatusLease();
  const publicLease=owner.guest?undefined:owner.publicReleasesLease();
  const ctl=new AbortController();active.current=ctl;
  setBusy(true);setFailed(false);setSnapshot(undefined);setPublicFailed(false);
  const current=()=>active.current===ctl&&!ctl.signal.aborted;
  async function checkSigned(){
   try{
    if(!lease?.current())throw new Error('Owner session required');
    const value=await lease.read(ctl.signal);
    if(current()&&lease.current()){
     const exact={status:value,checked:Date.now(),lease};
     liveSnapshot.current=exact;setSnapshot(exact);
    }
   }catch{if(current())setFailed(true);}
  }
  async function checkPublic(){
   if(!publicLease?.current()){
    if(!owner.guest)setPublicFailed(true);
    return;
   }
   try{
    let value=await publicLease.read(refresh,ctl.signal);
    if(!current()||!publicLease.current())return;
    setPublicSnapshot({status:value,lease:publicLease});
    if(!refresh&&value.state==='pending'){
     await new Promise<void>(resolve=>{
      const stop=()=>{window.clearTimeout(timer);resolve();};
      const timer=window.setTimeout(()=>{
       ctl.signal.removeEventListener('abort',stop);resolve();
      },5500);
      ctl.signal.addEventListener('abort',stop,{once:true});
     });
     if(!current()||!publicLease.current())return;
     value=await publicLease.read(false,ctl.signal);
     if(current()&&publicLease.current())setPublicSnapshot({status:value,lease:publicLease});
    }
   }catch{if(current())setPublicFailed(true);}
  }
  try{await Promise.all([checkSigned(),checkPublic()]);}
  finally{if(active.current===ctl){active.current=undefined;setBusy(false)}}
 };
 useEffect(()=>{
  setPublicSnapshot(undefined);
  void check();
  return ()=>{active.current?.abort();active.current=undefined;};
 },[owner]);
 const expired=!!status?.release&&!release;
 const currentState=busy?'loading':failed?'unavailable':expired?'stale':schema?'schema':status?.state??'unknown';
 const build=status?.buildSHA;
 const feed=publicSnapshot?.lease.current()?publicSnapshot.status:undefined;
 const publicState=publicFailed?'unavailable':feed?.state??'pending';
 const buildURL=build&&publicBuildURL(build,feed);
 const newest=(prerelease:boolean)=>feed?.releases.filter(item=>item.prerelease===prerelease)
  .sort((left,right)=>right.publishedAt-left.publishedAt)[0];
 const stable=newest(false),beta=newest(true);
 const publicLabel=publicState==='disabled'?t('Выключено','Disabled','已关闭'):
  publicState==='unavailable'?t('GitHub недоступен','GitHub unavailable','GitHub 不可用'):
  publicState==='pending'?t('Ожидается первая проверка','Waiting for the first check','等待首次检查'):
  stable||beta?t('Список получен','Release list retrieved','已获取发布列表'):
  t('Выпусков Huetix пока нет','No Huetix releases yet','暂无 Huetix 版本');
 const candidate=release&&(status?.state==='available'||status?.state==='incompatible')?status.candidateVersion:undefined;
 const statusLabel=busy?t('Проверка…','Checking…','正在检查…'):failed?labels.unavailable:expired?labels.stale:
  schema?t('Нужно обновить базу данных','Schema migration required','需要迁移架构'):status?labels[status.state]:'—';
 const notes=release?.history??[];
 const showNotice=maintenance.data?.schedule?.state!=='scheduled'&&!!candidate&&status?.state==='available'&&reminder.value.kind==='on';
 const image=status&&details?releaseImage(status,Date.now()):undefined;
 const canCopy=()=>!!shown&&dialog.current&&liveSnapshot.current===shown&&shown.lease.current()&&!!release&&Date.now()<release.expiresAt*1000;
 const refuseRelease=()=>{
  if(!shown||liveSnapshot.current!==shown)return;
  liveSnapshot.current=undefined;
  setSnapshot({...shown,status:{state:'unavailable',buildSHA:shown.status.buildSHA}});
 };
 const notifications=t('Уведомления о выпусках','Release notifications','发布通知');
 const showReminders=t('Напоминать на этом устройстве','Show reminders on this device','在此设备显示提醒');
 return <section className={owner.guest?"op-work op-updates operations-tools guest-pane":"op-work op-updates operations-tools"} data-guest-readonly={!!owner.guest||undefined} data-release-state={currentState}>
  <h2>{updatesSectionTitle(lang)}</h2>
  {showNotice&&candidate&&<ReleasePrompt key={candidate+':'+release?.publishedAt} version={candidate} notes={notes} lang={lang} reminder={reminder}/>}
  <div className="op-grid">
   <Box title="Huetix" action={<Button size="icon-sm" variant="ghost" aria-label={t('О сборке','Build details','构建信息')} title={t('О сборке','Build details','构建信息')} onClick={()=>open(true)}><Info size={16}/></Button>}>
    <DataRow name={t('Версия','Version','版本')} value={productVersion+' '+t('Бета','Beta','测试版')}/>
    <DataRow name={t('Подписанное обновление','Signed update','签名更新')} value={<span role="status">{statusLabel}</span>}/>
    {candidate&&<DataRow name={t('Новая версия','New version','新版本')} value={candidate}/>}
    {shown&&shown.status.state!=='not_configured'&&<DataRow name={t('Подписанный канал проверен','Signed channel checked','已检查签名渠道')} value={stamp(shown.checked)}/>}
    {!owner.guest&&<section className="operations-details">
     <h4>{t('Публичные выпуски','Public releases','公开发布')}</h4>
     <DataRow name="GitHub" value={<span role="status">{publicLabel}</span>}/>
     {stable&&<DataRow name={t('Последний выпуск','Latest release','最新版本')} value={stable.tag+' · '+stamp(stable.publishedAt*1000)}/>}
     {beta&&<DataRow name={t('Предварительный выпуск','Prerelease','预发布版本')} value={beta.tag+' · '+stamp(beta.publishedAt*1000)}/>}
     {feed?.syncedAt&&<DataRow name={t('Успешная синхронизация','Last successful sync','上次成功同步')} value={stamp(feed.syncedAt*1000)}/>}
     <p className="hx-backup-links"><a href={publicReleasesURL} target="_blank" rel="noreferrer">{t('Выпуски на GitHub','Releases on GitHub','GitHub 发布列表')}</a></p>
     {status?.state==='not_configured'&&<>
      <p>{t('Для установки из кабинета нужны подписанный канал и контроллер обновлений.',
      'To install from the dashboard, connect a signed channel and an update controller.',
      '如需在管理面板中安装，请配置签名渠道和更新控制器。')}</p>
      <p className="hx-backup-links"><a href={`/docs/#${lang}/backup`} target="_blank" rel="noreferrer">{t('Резервное копирование, обновление и откат','Backup, update and rollback','备份、更新与回滚')}</a></p>
     </>}
    </section>}
    <div className="op-actions"><Button variant="outline" loading={busy} disabled={busy} onClick={()=>void check(true)}><RefreshCw size={15}/>{t('Проверить версию','Check version','检查版本')}</Button></div>
   </Box>
   <BackupSettings control={maintenance} owner={owner} lang={lang} build={build}/>
  </div>
  <UpdateSchedule key={JSON.stringify([build,candidate,release?.image,release?.expiresAt,maintenance.data?.backup,maintenance.data?.schedule?.id,maintenance.data?.schedule?.state])} readOnly={!!owner.guest} lang={lang} control={maintenance} build={build} version={status?.state==='available'&&!schema?candidate:undefined} image={release?.image} expires={release?.expiresAt}/>
  <Dialog open={details} onOpenChange={open}><DialogPopup initialFocus={false} className="op-dialog maintenance-details-popup" closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
   <DialogTitle>{t('О сборке','Build details','构建信息')}</DialogTitle>
   <div className="op-work operations-tools">
    <DataRow name="SHA" value={build?<span className="operations-copy">{buildURL?<a href={buildURL} target="_blank" rel="noreferrer"><code dir="ltr">{build}</code></a>:<code dir="ltr">{build}</code>}<CopyValue value={build} lang={lang}/></span>:'—'}/>
    {!owner.guest&&<DataRow name={t('Синхронизация с GitHub','GitHub sync','GitHub 同步')} value={feed?.syncedAt?stamp(feed.syncedAt*1000):publicLabel}/>}
    {release?.syncedAt&&<DataRow name={t('Синхронизация подписанного канала','Signed channel sync','签名渠道同步')} value={stamp(release.syncedAt*1000)}/>}
    {release&&<DataRow name={t('Схема БД','Database schema','数据库架构')} value={release.installedSchema===release.targetSchema?release.installedSchema:release.installedSchema+' → '+release.targetSchema}/>}
    {image&&shown&&<ImagePin key={image+':'+release?.publishedAt} lang={lang} image={image} shown={shown} current={canCopy} refuse={refuseRelease}/>}
   </div>
  </DialogPopup></Dialog>
  <Box title={notifications}>
   {!showNotice&&notes.length>0&&<section className="operations-details"><h4>{t('История выпусков','Release history','发布记录')}</h4><History notes={notes}/></section>}
   <div className="op-row"><span>{showReminders}</span><Button type="button" role="switch" aria-checked={reminder.value.kind!=='muted'}
    aria-label={showReminders} disabled={!!owner.guest} className="op-switch" variant="outline" onClick={()=>reminder.set({kind:reminder.value.kind==='muted'?'on':'muted'})}><span/></Button></div>
   {reminder.value.kind==='snoozed'&&<DataRow name={t('Отложено до местной полуночи','Snoozed until local midnight','已推迟至当地午夜')}
    value={<Button size="sm" variant="outline" disabled={!!owner.guest} onClick={()=>reminder.set({kind:'on'})}>{t('Отменить','Undo','撤销')}</Button>}/>}
  </Box>
 </section>;
}
