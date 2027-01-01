import {formatStamp,ownerDefaults} from './owner-time';
import {RateDateField} from './rate-date-field';
import {useEffect,useRef,useState} from 'react';
import {Archive,CalendarClock,Download,Upload} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import {Dialog,DialogPopup,DialogTitle,DialogDescription} from './registry/ui/dialog';
import {Card} from './registry/ui/card';
import {DataRow,Notice} from './operator-read-box';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import {OperationsToggle as Toggle,saveDownload,useOperation,words} from './operations-shared';

type Plan={id:string;at:number;state:'scheduled'|'dispatching'|'cancelled'|'sent'|'unknown'|'blocked'|'reconciled';target:{version:string;image:string;build:string}};
type Maintenance={status:'empty'|'running'|'ok'|'failed';created:number;source:string;backup:string;schedule?:Plan;runner:boolean};
type MaintenanceControl=ReturnType<typeof useMaintenance>;
export function useMaintenance(owner:Owner){
 const [data,setData]=useState<Maintenance>(),[busy,setBusy]=useState(false),[error,fail]=useState(false);
 const live=useRef<AbortController|null>(null);
 async function request(action?:object){
  if(live.current||owner.guest&&action)return false;
  const c=new AbortController();
  live.current=c;
  if(action)setBusy(true);
  try{
   const value=await owner.workspace('maintenance',c.signal,action) as Maintenance;
   if(c.signal.aborted||live.current!==c)return false;
   setData(value);fail(false);
   return true;
  }catch{if(!c.signal.aborted){fail(true);setData(undefined)}return false}
  finally{if(live.current===c){live.current=null;setBusy(false)}}
 }
 useEffect(()=>{
  void request();
  return ()=>{live.current?.abort();live.current=null};
 },[owner]);
 useEffect(()=>{
  const timer=window.setTimeout(()=>{if(!document.hidden)void request()},data?.status==='running'?1800:15000);
  const visible=()=>{if(!document.hidden)void request()};
  document.addEventListener('visibilitychange',visible);
  return ()=>{window.clearTimeout(timer);document.removeEventListener('visibilitychange',visible)};
 },[data,error,busy,owner]);
 return {data,busy,error,request};
}

type RestorePreview = {receipt:string;projects:{id:string;project:string}[];missing:string[]};
type Download = {backup:object;created:string};
type Verification = {created:string;restore:boolean;otherHost:boolean;rollback:boolean};
const blankVerification:Verification={created:'',restore:false,otherHost:false,rollback:false};
function readVerification(key:string):Verification{
 try {
  const v=JSON.parse(localStorage.getItem(key)??'null') as Verification|null;
  if(v&&typeof v.created==='string'&&typeof v.restore==='boolean'&&typeof v.otherHost==='boolean'&&typeof v.rollback==='boolean')return v;
 } catch {/* No saved backup review on this device. */}
 return blankVerification;
}
const localDateTime=(value:Date)=>new Date(value.getTime()-value.getTimezoneOffset()*60_000).toISOString().slice(0,16);

export function BackupSettings({owner,lang,build,control}:{owner:Owner;lang:Lang;build?:string;control:MaintenanceControl}){
 const readOnly=!!owner.guest;
 const server=control.data,plan=server?.schedule;
 const running=server?.status==='running';
 const local=server?.status==='ok';
 const locked=plan?.state==='scheduled'||plan?.state==='dispatching'||plan?.state==='sent'||plan?.state==='unknown';
 const t=words(lang), {error,busy,operation}=useOperation();
 const verificationKey='huetix.backup-review.'+(build??'unconfirmed')+'.'+(server?.backup||'external');
 const [verified,setVerified]=useState<Verification>(()=>readOnly?blankVerification:readVerification(verificationKey));
 const [verification,setVerification]=useState<Verification>(blankVerification);
 useEffect(()=>setVerified(readOnly?blankVerification:readVerification(verificationKey)),[readOnly,verificationKey]);
 const [created,setCreated]=useState('');
 const [file,setFile]=useState<File>();
 const [backup,setBackup]=useState<object>();
 const [preview,setPreview]=useState<RestorePreview>();
 const [restored,setRestored]=useState<number>();
 const [confirm,setConfirm]=useState(false);
 const [guide,setGuide]=useState(false);
 const [writeAttempted,setWriteAttempted]=useState(false);
 function downloadExport(){
  if(readOnly)return;
  void operation(async signal=>{
   const result=await owner.workspace('backup',signal) as Download;
   if(signal.aborted)return;
   saveDownload('huetix-checkout-settings-'+result.created.slice(0,10)+'.json',JSON.stringify(result.backup,null,2),'application/json');
   setCreated(result.created);
  });
 }
 function inspect(){
  if(readOnly || !file || file.size>8*1024**2)return;
  setWriteAttempted(false);
  void operation(async signal=>{
   const parsed:unknown=JSON.parse(await file.text());
   if(signal.aborted)return;
   if(!parsed || typeof parsed!=='object' || Array.isArray(parsed))throw new Error('invalid backup');
   const result=await owner.workspace('backup',signal,{action:'inspect',backup:parsed}) as RestorePreview;
   if(!signal.aborted){setBackup(parsed);setPreview(result);setConfirm(false);setRestored(undefined);}
  });
 }
 function restore(){
  if(readOnly || !backup || !preview || !confirm)return;
  setWriteAttempted(true);
  void operation(async signal=>{
   const result=await owner.workspace('backup',signal,{action:'restore',backup,receipt:preview.receipt}) as {restored:number};
   if(!signal.aborted){setRestored(result.restored);setConfirm(false);setPreview(undefined);}
  });
 }
 const title=t('Резервная копия','Backup','备份');
 const backupToolsTitle=t('Резервная копия и откат','Backup and rollback','备份与回滚');
 return <Card className="op-box">
  <header className="op-cardhead"><h3><button type="button" data-backup-tools className="cursor-pointer hover:underline focus-visible:underline" aria-haspopup="dialog" title={backupToolsTitle} onClick={()=>{setVerification(verified);setGuide(true);}}>{title}</button></h3></header>
  <DataRow name={t('Создана','Created','创建时间')} value={local?formatStamp(server.created*1000,lang,ownerDefaults)+' · UTC':verified.created?formatStamp(verified.created,lang,ownerDefaults)+' · UTC':t('Нет данных','No data','暂无数据')}/>
  <DataRow name={t('Восстановление','Restore','恢复')} value={local?t('Проверено локально','Verified locally','已在本地验证'):verified.restore?t('Подтверждено владельцем','Confirmed by owner','所有者已确认'):t('Нет данных','No data','暂无数据')}/>
  <DataRow name={t('На новом сервере','On another host','新服务器')} value={verified.otherHost?t('Подтверждено владельцем','Confirmed by owner','所有者已确认'):t('Нет данных','No data','暂无数据')}/>
  <DataRow name={t('Откат версии','Rollback','回退')} value={verified.rollback?t('Подтверждено владельцем','Confirmed by owner','所有者已确认'):t('Требует проверки','Needs review','需要检查')}/>
  <Dialog open={guide} onOpenChange={setGuide}><DialogPopup className={readOnly?"op-dialog guest-pane":"op-dialog"} data-guest-readonly={readOnly||undefined} closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
   <DialogTitle>{backupToolsTitle}</DialogTitle>
   <DialogDescription>{t('Проверьте совместимость схемы для нужного выпуска перед сменой образа.','Check schema compatibility for the target release before switching images.','切换镜像前，请检查目标版本的数据库架构兼容性。')}</DialogDescription>
   <div className="op-work operations-tools">
  <div className="op-actions" data-server-backup-state={server?.status}>
   <Button data-server-backup variant="outline" loading={running} disabled={readOnly||(!server&&!control.error)||control.busy||running||locked} onClick={()=>void control.request(server?{action:'backup',backup:server.backup}:undefined)}>
    <Archive size={15}/>{control.error?t('Повторить','Retry','重试'):running?t('Проверяем копию…','Verifying…','正在验证…'):t('Создать копию','Create backup','创建备份')}
   </Button>
   {local&&<Button data-backup-done variant="ghost" onClick={()=>setGuide(false)}>{t('Готово','Done','完成')}</Button>}
  </div>
  {server?.status==='failed'&&<Notice error>{t('Проверка копии не прошла. Предыдущая сохранена.','Backup verification failed. The previous archive was retained.','备份验证失败，已保留之前的备份。')}</Notice>}
  {control.error&&<Notice error>{t('Не удалось подтвердить состояние на сервере.','Server state could not be confirmed.','无法确认服务器状态。')}</Notice>}
  <details className="operations-details hx-backup-settings">
  <summary>{t('Копия настроек оформления','Checkout settings backup','收银台设置备份')}</summary>
  <DataRow name={t('Выгрузка настроек','Settings export','设置导出')} value={created
   ?new Date(created).toLocaleString(lang,{timeZone:'UTC'})+' · UTC'
   :t('Ещё не выгружалась','No export in this session','本次会话尚未导出')}/>
  <p className="op-muted">{t('В файле хранятся оформление, настройки чата и счётчика посещений страниц оплаты. Для восстановления всей установки сохраните согласованную копию PostgreSQL, всех томов установки и секретов.','The file contains checkout appearance, chat and visit counting settings. To restore the full installation, keep a consistent backup of PostgreSQL, all installation volumes and secrets.','文件包含付款页的外观、聊天及访问计数设置。要恢复整套安装，请保存 PostgreSQL、安装所用全部数据卷及密钥的一致性备份。')}</p>
  <div className="op-actions">
   <Button variant="outline" disabled={readOnly||busy} onClick={downloadExport}><Download size={15}/>{t('Скачать настройки','Export settings','导出设置')}</Button>
  </div>
  <section className="operations-details">
   <h4>{t('Восстановление настроек','Restore settings','恢复设置')}</h4>
   <label className="op-field"><span>{t('Файл настроек','Settings file','设置文件')}</span>
    <Input type="file" accept=".json,application/json" disabled={readOnly||busy} onChange={event=>{
     setFile(event.target.files?.[0]);setPreview(undefined);setRestored(undefined);setConfirm(false);setWriteAttempted(false);
    }}/>
   </label>
   {preview && <>
    <DataRow name={t('Будут обновлены','To update','将更新')} value={preview.projects.map(p=>p.project).join(', ') || '—'}/>
    <DataRow name={t('Проектов нет в этой установке','Projects absent from this installation','此安装中未找到的项目')} value={preview.missing.length}/>
    <label className="hx-ops-check"><input type="checkbox" checked={confirm} disabled={busy || !preview.projects.length} onChange={event=>setConfirm(event.target.checked)}/>
     {t('Заменить оформление, настройки чата и счётчика в перечисленных проектах','Replace appearance, chat and request counting settings in these projects','替换所列项目的界面与聊天设置')}</label>
   </>}
   <div className="op-actions"><Button variant="outline" loading={busy && !writeAttempted} disabled={readOnly || busy || !file || file.size>8*1024**2} onClick={inspect}>
    <Upload size={15}/>{t('Проверить файл','Check file','检查文件')}</Button>
    {preview && <Button disabled={busy || !confirm} loading={busy && writeAttempted} onClick={restore}>{t('Восстановить настройки','Restore settings','恢复设置')}</Button>}</div>
   {error && <Notice error>{writeAttempted?t('Изменение не подтверждено. Проверьте текущие настройки и снова откройте предпросмотр файла.','The change was not confirmed. Check the current settings and preview the file again.','变更未确认。请检查当前设置并重新预览文件。'):
    t('Не удалось прочитать настройки. Выберите JSON-файл, экспортированный Huetix.','Could not read settings. Select a JSON file exported by Huetix.','无法读取设置，请选择 Huetix 导出的 JSON 文件。')}</Notice>}
   {restored!==undefined && <Notice>{t('Проектов обновлено','Projects restored','已恢复项目')+' · '+restored}</Notice>}
  </section>
  </details>
   </div>
   {local&&<DataRow name={t('Архив на сервере','Server archive','服务器备份')} value={<code>verified-{server.backup}</code>}/>}
   <p className="hx-backup-links"><a href={`/docs/#${lang}/backup`} target="_blank" rel="noreferrer">{t('Восстановление на другом сервере','Restore on another host','在另一台服务器上恢复')}</a></p>
   <ol className="hx-backup-steps">
    <li>{t('Запишите текущий digest образа, SHA, настройки Compose и тома.','Record the current image digest, SHA, Compose settings and volumes.','记录当前镜像摘要、SHA、Compose 设置和卷。')}</li>
    <li>{t('Остановите запись приложения и сохраните согласованный снимок PostgreSQL и томов. Храните ключи и параметры подключения отдельно.','Stop application writes and back up PostgreSQL and the volumes consistently. Keep keys and connection settings separately.','停止应用写入并备份 PostgreSQL 和卷。单独保存密钥与连接设置。')}</li>
    <li>{t('Проверьте восстановление копии в отдельном сервисе до переключения рабочей установки.','Verify restore in a separate service before switching your active installation.','切换当前安装前，先在独立服务验证恢复。')}</li>
   </ol>
   <label className="op-field"><span>{t('Дата создания копии','Backup creation time','备份创建时间')}</span>
    <Input type="datetime-local" disabled={readOnly} value={verification.created?localDateTime(new Date(verification.created)):''}
     max={localDateTime(new Date())} onChange={event=>{
      const timestamp=Date.parse(event.target.value);
      setVerification({created:Number.isFinite(timestamp)?new Date(timestamp).toISOString():'',restore:false,otherHost:false,rollback:false});
     }}/>
   </label>
   <Toggle label={t('Проверил восстановление','I verified restore','我已验证恢复')} checked={verification.restore}
    disabled={readOnly||!verification.created} onChange={()=>setVerification({...verification,restore:!verification.restore})}/>
   <Toggle label={t('Проверил восстановление на другом сервере','I verified restore on another host','我已在另一台主机验证恢复')} checked={verification.otherHost}
    disabled={readOnly||!verification.created} onChange={()=>setVerification({...verification,otherHost:!verification.otherHost})}/>
   <Toggle label={t('Проверил возможность отката','I reviewed rollback','我已验证回滚方案')} checked={verification.rollback}
    disabled={readOnly||!verification.created} onChange={()=>setVerification({...verification,rollback:!verification.rollback})}/>
   <div className="op-actions">
    <Button disabled={readOnly||!build||!verification.created||Date.parse(verification.created)>Date.now()} onClick={()=>{
     if(readOnly)return;
     try{localStorage.setItem(verificationKey,JSON.stringify(verification));}catch{/* Local display is still useful. */}
     setVerified(verification);setGuide(false);
    }}>{t('Записать проверку','Record verification','记录验证')}</Button>
    {verified.created&&<Button variant="ghost" onClick={()=>{
     try{localStorage.removeItem(verificationKey);}catch{/* Clear only this view. */}
     setVerified(blankVerification);setGuide(false);
    }}>{t('Очистить запись','Clear record','清除记录')}</Button>}
   </div>
   <p className="hx-backup-links"><a href={`/docs/#${lang}/backup`} target="_blank" rel="noreferrer">{t('Инструкция по обновлению и откату','Update and rollback instructions','更新与回滚说明')}</a></p>
  </DialogPopup></Dialog>
 </Card>;
}

export function UpdateSchedule({lang,version,image,expires,control,build,readOnly=false}:{lang:Lang;readOnly?:boolean;version?:string;image?:string;expires?:number;control:MaintenanceControl;build?:string}){
 const t=words(lang),{data,busy,request,error}=control;
 const [immediate,setImmediate]=useState(false);
 const [when,setWhen]=useState('');
 const [confirmed,setConfirmed]=useState(false);
 const [open,setOpen]=useState(false);
 const job=data?.schedule;
 const active=job?.state==='scheduled';
 const timestamp=immediate?Date.now()+1000:Date.parse(when);
 const eligible=!!version&&!!image&&!!expires&&expires*1000>Date.now();
 const valid=eligible&&Number.isFinite(timestamp)&&timestamp>Date.now()&&timestamp<expires!*1000;
 const backupOK=data?.status==='ok'&&data.source===build&&timestamp<=1000*(data.created+86400);
 const installTitle=t('Установить сейчас','Install now','立即安装');
 const title=t('Запланировать обновление','Schedule update','安排更新');
 const dateLabel=t('Дата и время','Date and time','日期和时间');
 const launched=job&&(job.state==='dispatching'||job.state==='unknown'||job.state==='sent');
 const runningBuild=launched&&job.target.build===build;
 const showJob=job&&job.state!=='cancelled'&&job.state!=='reconciled';
 if(!eligible&&!showJob&&!open)return null;
 const reset=(now:boolean)=>{
  setImmediate(now);
  const suggested=Math.min(Date.now()+3600000,(expires! -60)*1000);
  setWhen(new Date(active&&job.at*1000>Date.now()?job.at*1000:suggested).toISOString());
  setConfirmed(false);setOpen(true);
 };
 async function schedule(){
  if(readOnly||busy||!valid||!confirmed||!backupOK||!data?.runner||launched||immediate&&active)return;
  const approved={schedule:job?.id??'',backup:data.backup,version,image,verified:true};
  if(await request(immediate?{...approved,action:'install'}:{...approved,action:'schedule',at:Math.floor(timestamp/1000)}))setOpen(false);
 }
 return <section className="maintenance-schedule">
  {showJob&&<DataRow name={active?t('Запланировано','Scheduled','已安排'):runningBuild?t('Запущено','Running','正在运行'):job.state==='blocked'?t('Обновление заблокировано','Update blocked','更新已被阻止'):t('Проверьте версию','Check version','检查版本')} value={job.target.version+' · '+new Date(job.at*1000).toLocaleString(lang,{timeZone:'UTC'})+' UTC'}/>}
  <div className="op-actions">
   {eligible&&!active&&!launched&&data?.runner&&<Button disabled={readOnly||busy} onClick={()=>reset(true)}><Download size={16}/>{installTitle}</Button>}
   {eligible&&!launched&&<Button variant="outline" disabled={readOnly||busy} onClick={()=>reset(false)}><CalendarClock size={16}/>{active?t('Изменить время','Reschedule','更改时间'):title}</Button>}
   {job&&(job.state==='unknown'||job.state==='sent')&&<Button variant="outline" disabled={readOnly||busy} onClick={()=>void request({action:'reconcile',verified:true,schedule:job.id})}>{t('Результат обновления проверен','Update outcome verified','已核对更新结果')}</Button>}
   {active&&<Button variant="ghost" disabled={readOnly||busy} onClick={()=>void request({action:'cancel',schedule:job.id})}>{t('Отменить','Cancel','取消')}</Button>}
  </div>
  <Dialog open={open} onOpenChange={setOpen}><DialogPopup initialFocus={false} className="op-dialog maintenance-schedule-popup" closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
   <DialogTitle>{immediate?installTitle:title}</DialogTitle>
   <DialogDescription>{t('Переход на Huetix','Updating Huetix to','更新到 Huetix')} {version} {t('потребует перезапуска.','will restart the service.','将重启服务。')}</DialogDescription>
   <div className="op-work">
    {immediate?<p>{t('При ближайшей проверке контроллер ещё раз сверит выпуск и копию. Если всё в порядке, начнётся установка.','At its next check the controller will verify the release and backup again before starting installation.','下次检查时，控制器将再次验证版本与备份，验证通过后开始安装。')}</p>:<div className="op-field"><span>{dateLabel} · UTC</span>
     <RateDateField title={dateLabel} lang={lang} value={when} onChange={v=>{setWhen(v);setConfirmed(false)}}/>
    </div>}
    {!valid&&!immediate&&<p role="alert">{t('Выберите будущее время до истечения подписи выпуска.','Choose a future time before the signed notice expires.','请选择版本签名过期前的未来时间。')}</p>}
    {!data?.runner&&<Notice error>{t('Для обновления по расписанию нужен настроенный исполнитель обновлений.','Scheduled updates require a configured update runner.','安排更新前需配置更新执行器。')}</Notice>}
    {!backupOK&&<Notice error>{t('К моменту запуска нужна проверенная копия не старше суток.','A verified backup less than 24 hours old is required at launch.','启动时需要 24 小时内验证的备份。')}</Notice>}
    {error&&<Notice error>{t('Обновите сведения и повторите.','Refresh and try again.','请刷新后重试。')}</Notice>}
    <Toggle label={t('Резервная копия проверена','Backup verified','备份已验证')} checked={confirmed} onChange={()=>setConfirmed(!confirmed)} disabled={!backupOK}/>
    <Button disabled={busy||!valid||!eligible||!confirmed||!backupOK||!data?.runner} onClick={()=>void schedule()}>{immediate?t('Подтвердить установку','Confirm installation','确认安装'):active?t('Сохранить','Save','保存'):t('Запланировать','Schedule','安排')}</Button>
   </div>
  </DialogPopup></Dialog>
 </section>;
}
