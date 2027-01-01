import {useEffect,useId,useRef,useState} from 'react';
import {Activity,Bell,CheckCircle2,Plus,Send,Settings2,Trash2} from 'lucide-react';
import {Dialog,DialogPopup,DialogDescription,DialogTitle,DialogHeader,DialogPanel,DialogFooter} from './registry/ui/dialog';
import {Card} from './registry/ui/card';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import {CompactHelp} from './compact-help';
import {AlertChoice} from './alert-choices';
import {InstallationBot} from './installation-bot';
import {channelIssue,needsChannelToken} from './channel-form';
import {channelChanged} from './channel-options';
import {formatStamp} from './owner-time';
import type {Response,Preferences,Info} from './workspace';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import {translate} from './project-config';

function TelegramMark(){return <svg viewBox="0 0 24 24" width="24" height="24" fill="currentColor" aria-hidden="true"><path d="M21.5 3.8 18.2 20c-.2 1.1-.9 1.4-1.8.9l-5-3.7-2.4 2.3c-.3.3-.5.5-1 .5l.4-5.2 9.4-8.5c.4-.4-.1-.6-.6-.2L5.6 13.4.7 11.8c-1.1-.4-1.1-1.1.2-1.6L20 2.8c.9-.3 1.7.2 1.5 1Z"/></svg>}
type Incident=NonNullable<Response['incidents']>[number];
type History={alarm?:Incident;recovery?:Incident};
const networks=[['bsc','BSC'],['ton','TON'],['tron','TRON'],['ethereum','ETH'],['bitcoin','BTC'],['litecoin','LTC']];
function retain(previous:Record<string,History>,observations:Incident[]){
 const next={...previous};
 for(const row of observations){
  if(!networks.some(([name])=>name===row.network)||!Number.isFinite(Date.parse(row.since)))continue;
  const last=next[row.network];
  // A ready baseline alone is not a recovery notification. Keep the
  // previous alarm only within this settings view and the same revision.
  if(row.state==='ready')next[row.network]=row.sent||last?.alarm?{alarm:last?.alarm,recovery:row}:{};
  else next[row.network]={alarm:row};
 }
 return next;
}
export function InstallationAlerts({owner,lang}:{owner:Owner;lang:Lang}){
 const t=translate(lang),form=useId();
 const [data,set]=useState<Response>(),[health,setHealth]=useState<string>(),[now,tick]=useState(Date.now);
 const [history,keep]=useState<Record<string,History>>({}),[network,select]=useState('bsc');
 const [editor,open]=useState<'duty'|'extra'>(),[draft,edit]=useState<Preferences>();
 const [pending,setPending]=useState<'read'|'test'|'save'>(),[error,fail]=useState(''),[saved,note]=useState(false);
 const [tested,setTested]=useState(false),[confirmed,confirm]=useState(false);
 const version=useRef<number>(-1),request=useRef<AbortController|null>(null);
 const access=data?.settings,configured=!!(data?.configured&&access?.enabled);
 const active=configured&&!access?.paused;
 // A sealed token is not delivery evidence. The queue count applies
 // only to this revision. With additional recipients it cannot identify
 // which chat received the message, so require an explicit test.
 const accepted=active&&(tested||saved||(!access?.recipients?.length&&(data?.delivered??0)>0));
 const title=t('Канал дежурного','Operator channel','运维通知渠道');
 const unavailable=t('Действие не подтверждено. Проверьте значения и обновите данные.','Could not confirm the action. Check the values and refresh.','无法确认操作。请检查输入并刷新。');
 const refresh=t('Обновить','Refresh','刷新');
 const coverage=t('Наблюдение за установкой','Installation observation','实例监测');
 const signals=t('Уведомления о сбоях','Outage notifications','故障通知');
 const ack=t('Принято Telegram','Accepted by Telegram','Telegram 已接收');
 const unknown=t('Нет подтверждения','Unconfirmed','未确认');
 const ago=(s:string)=>new Intl.RelativeTimeFormat(lang).format(-Math.max(0,Math.floor((now-Date.parse(s))/60000)),'minute');
 const {alarm,recovery}=history[network]??{};
 const events=[['down',t('Недоступен','Unavailable','不可用')],['partial',t('Частично доступен','Partially available','部分可用')],['restored',t('Работа восстановлена','Recovered','已恢复')]] as const;
 const orders=[['created',t('Счёт создан','Invoice created','已开出账单')],['paid',t('Оплата подтверждена','Payment confirmed','付款已确认')]] as const;
 const extras=t('Получатели и уведомления о заказах','Recipients and order notifications','收件人与订单通知');
 const fresh=!!health&&Math.abs(Date.parse(health)-now)<150000;
 async function run(operation:'read'|'test'|'save',changes?:Preferences){
  if(request.current)return;
  const ctl=new AbortController(),signal=ctl.signal;
  request.current=ctl;setPending(operation);fail('');note(false);
  try{
   if(operation==='test'){
    if(!active||!access)return;
    const result=await owner.workspace('alerts/test',signal,{revision:access.revision}) as {accepted?:boolean};
    if(result?.accepted!==true)throw Error();
    if(!signal.aborted){setTested(true);confirm(false)}
    return;
   }
   if(operation==='read'){
    const status=await owner.workspace('diagnostics',signal).catch(()=>undefined) as Info|undefined;
    if(signal.aborted)return;
    setHealth(status?.time);
   }
   const result=await owner.workspace('alerts',signal,changes) as Response;
   if(signal.aborted)return;
   if(!result?.settings||!Number.isSafeInteger(result.settings.revision)||typeof result.configured!=='boolean')throw Error();
   const changed=version.current!==result.settings.revision;
   if(changed){setTested(false);confirm(false)}
   version.current=result.settings.revision;
   keep(rows=>retain(changed?{}:rows,result.incidents??[]));
   set(result);edit(undefined);open(undefined);tick(Date.now());
   if(operation==='save')note(true);
  }catch{
   if(!signal.aborted){fail(unavailable);setTested(false);confirm(false)}
  }finally{if(request.current===ctl){request.current=null;setPending(undefined)}}
 }
 useEffect(()=>{
  void run('read');
  const timer=setInterval(()=>tick(Date.now()),30000);
  return()=>{request.current?.abort();request.current=null;clearInterval(timer)};
 },[owner]);
 function start(panel:'duty'|'extra'){
  if(!access||pending)return;
  edit(configured?{...access,token:''}:{...access,token:'',enabled:true,chat:'',delay:5,locale:lang==='zh-Hans'?'zh':lang,down:true,partial:true,restored:true});
  open(panel);fail('');note(false);
 }
 function change(fields:Partial<Preferences>){edit(prev=>prev&&({...prev,...fields}));fail('')}
 function close(){if(!pending){edit(undefined);open(undefined);fail('')}}
 const recipients=draft?.recipients??[];
 const tokenRequired=draft&&needsChannelToken(draft,configured?access?.chat:undefined);
 const changed=!!draft&&!!access&&channelChanged(draft,access);
 function submit(){
  if(!draft||!changed||pending)return;
  const issue=channelIssue(lang,draft,configured?access?.chat:undefined);
  if(issue){fail(issue);return}
  void run('save',draft);
 }
 if(!data||!access)return <Card data-workspace="alerts" data-ready="false" className="integration-settings-card">{error?<><p role="alert">{error}</p><Button variant="outline" onClick={()=>void run('read')}>{refresh}</Button></>:<p role="status">{t('Загрузка…','Loading…','加载中…')}</p>}</Card>;
 return <div className="integration-settings-page tg-system" data-workspace="alerts" data-ready="true">
  <header className="integration-settings-heading"><h2>{t('Состояние установки','Installation status','实例状态')}</h2></header>
  <Card className="integration-settings-card support-channel-channel" data-operator-channel>
   <header><Bell size={18}/><h3>{title}</h3><Button size="sm" variant="outline" disabled={!!pending} title={title} aria-label={t('Настроить','Configure','配置')} onClick={()=>start('duty')}><Settings2 size={15}/><span>{t('Настроить','Configure','配置')}</span></Button></header>
   <dl className="integration-settings-facts"><div><dt className="telegram-identity"><TelegramMark/>Telegram</dt><dd>{configured?(active?t('Настроен','Configured','已配置'):t('Оповещения приостановлены','Alerts paused','告警已暂停')):t('Не настроен','Not configured','未配置')}</dd></div>
    {access.chat&&<div><dt>{t('Чат','Chat','聊天')}</dt><dd>{access.chat}{access.topic&&' · #'+access.topic}</dd></div>}
    <div><dt>{t('Проверка доставки','Delivery check','投递检查')}</dt><dd className={accepted&&!error?'contract-ok':''} data-system-delivery={accepted&&!error?'apiAck':'unknown'}>{pending==='test'?t('Отправляем…','Sending…','正在发送…'):accepted&&!error?t('Telegram принял сообщение','Telegram accepted message','Telegram 已接受消息'):unknown}</dd></div>
    {accepted&&<div><dt>{t('Подтверждение дежурным','Operator confirmation','运维人员确认')}</dt><dd>{confirmed?t('Получение подтверждено','Receipt confirmed','已确认收到'):unknown}</dd></div>}
   </dl>
   <div className="support-channel-channel-actions">
    <Button variant="outline" size="sm" disabled={!active||!!pending} loading={pending==='test'} onClick={()=>void run('test')}><Send size={15}/>{t('Отправить проверку','Send test','发送测试')}</Button>
    {tested&&!confirmed&&<Button size="sm" variant="ghost" disabled={!!pending} onClick={()=>confirm(true)}><CheckCircle2 size={15}/>{t('Подтвердить получение','Confirm receipt','确认收到')}</Button>}
    {configured&&<Button size="sm" variant="ghost" disabled={!!pending} onClick={()=>void run('save',{...access,paused:active})}>{active?t('Приостановить','Pause','暂停'):t('Возобновить','Resume','恢复')}</Button>}
   </div>
   {!!error&&!editor&&<p role="alert">{error}</p>}
   {saved&&<p data-workspace-saved role="status">{t('Сохранено','Saved','已保存')}</p>}
   <Dialog open={!!editor} onOpenChange={v=>{if(!v)close()}}><DialogPopup className="support-channel-channel-dialog" closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
    <DialogHeader><DialogTitle>{editor==='extra'?extras:title}</DialogTitle><DialogDescription className="sr-only">{t('Telegram для уведомлений об установке','Telegram for installation alerts','实例告警 Telegram')}</DialogDescription></DialogHeader>
    {draft&&<DialogPanel><form id={form} onSubmit={e=>{e.preventDefault();submit()}}>
     {editor==='duty'?<>
      <div className="support-channel-channel-input"><label>{t('Токен бота','Bot token','机器人令牌')}<Input name="bot" type="password" value={draft.token??''} maxLength={117} aria-required={draft.enabled&&tokenRequired} disabled={!!pending} autoComplete="new-password" placeholder={tokenRequired?'':t('Сохранён · введите для замены','Saved · enter to replace','已保存，输入以替换')} onChange={e=>change({token:e.target.value})}/></label></div>
      {configured&&tokenRequired&&<p className="operations-hint">{t('При смене основного чата введите токен снова.','Re-enter the token when changing the primary chat.','更改主聊天时，请重新输入令牌。')}</p>}
      <div className="support-channel-channel-fields"><div className="support-channel-channel-input"><label>{t('ID чата','Chat ID','聊天 ID')}<Input name="chat" inputMode="text" maxLength={20} disabled={!!pending} value={draft.chat} onChange={e=>change({chat:e.target.value.trim()})}/></label></div>
       <div className="support-channel-channel-input"><label>{t('ID темы (необязательно)','Topic ID (optional)','话题 ID（可选）')}<Input name="topic" maxLength={10} inputMode="numeric" disabled={!!pending} value={draft.topic??''} onChange={e=>change({topic:e.target.value.trim()})}/></label></div></div>
      <div className="support-channel-channel-fields">
       <div className="support-channel-channel-input"><label>{t('Задержка, мин','Delay, min','延迟（分钟）')}<Input name="minutes" type="number" min={0} max={1440} required value={draft.delay??0} disabled={!!pending} inputMode="numeric" onChange={e=>change({delay:Number(e.target.value)})}/></label></div>
       <AlertChoice label={t('Язык оповещений','Alert language','告警语言')} value={draft.locale||'ru'} disabled={!!pending} options={[{value:'ru',label:'Русский'},{value:'en',label:'English'},{value:'zh',label:'简体中文'}]} onChange={locale=>change({locale})}/>
      </div>
      <fieldset disabled={!!pending}><legend>{t('События','Events','事件')}</legend>{events.map(([id,label])=><label key={id}><input name="events" type="checkbox" checked={!!draft[id]} onChange={e=>change({[id]:e.target.checked})}/>{label}</label>)}</fieldset>
     </>:<>
      <fieldset disabled={!!pending}><legend>{t('События','Events','事件')}</legend>{orders.map(([id,label])=><label key={id}><input type="checkbox" checked={!!draft[id]} onChange={e=>change({[id]:e.target.checked})}/>{label}</label>)}</fieldset>
      <p>{t('Дополнительные получатели получают уведомления о заказах. ID темы относится к основному чату.','Extra recipients receive order notifications. The topic ID applies to the primary chat.','额外收件人会收到订单通知。话题 ID 仅用于主聊天。')}</p>
      {recipients.map((id,i)=><div className="integration-settings-input-line" key={i}><Input aria-label={t('ID чата','Chat ID','聊天 ID')+' '+(i+1)} maxLength={20} value={id} disabled={!!pending} onChange={e=>change({recipients:recipients.map((v,j)=>j===i?e.target.value.trim():v)})}/><Button type="button" variant="ghost" size="icon" disabled={!!pending} aria-label={t('Удалить','Remove','删除')} onClick={()=>change({recipients:recipients.filter((_,j)=>j!==i)})}><Trash2/></Button></div>)}
      <Button type="button" variant="outline" disabled={!!pending||recipients.length>=8} onClick={()=>change({recipients:[...recipients,'']})}><Plus/>{t('Добавить получателя','Add recipient','添加收件人')}</Button>
      <fieldset disabled={!!pending}><label><input type="checkbox" checked={!draft.enabled} onChange={e=>change({enabled:!e.target.checked})}/>{t('При сохранении удалить канал и токен','Remove channel and token when saved','保存时删除渠道及令牌')}</label></fieldset>
     </>}
     {changed&&draft.enabled&&!draft.paused&&<p>{t('При сохранении каждому получателю уйдёт проверка.','Saving sends a test to every recipient.','保存后会向每位收件人发送测试。')}</p>}
    </form></DialogPanel>}
    {error&&<p role="alert">{error}</p>}
    <DialogFooter variant="bare"><Button variant="outline" disabled={!!pending} onClick={close}>{t('Отмена','Cancel','取消')}</Button>
     <Button form={form} type="submit" data-workspace-submit disabled={!changed||!!pending} loading={pending==='save'}>{t('Сохранить','Save','保存')}</Button></DialogFooter>
   </DialogPopup></Dialog>
  </Card>
  <Card className="integration-settings-card" data-source-signals>
   <header><Bell size={18}/><h3>{signals}</h3></header>
   <div className="maintenance-sources" role="group" aria-label={signals}>
    {networks.map(([id,short])=><Button key={id} size="sm" variant={network===id?'secondary':'ghost'} aria-pressed={network===id} onClick={()=>select(id)}>{short}</Button>)}
   </div>
   <dl className="integration-settings-facts">
    {!alarm&&!recovery&&<div><dt>{signals}</dt><dd>{data.incidents?.some(row=>row.network===network&&row.state==='ready')?t('Сбоев нет','No incidents','无故障'):t('Нет данных','No data','暂无数据')}</dd></div>}
    {alarm&&<div><dt>{t('Тревога','Alarm','告警')} · {ago(alarm.since)}</dt><dd>{alarm.sent?ack:unknown}</dd></div>}
    {recovery&&<div><dt>{t('Восстановление','Recovery','恢复')} · {ago(recovery.since)}</dt><dd className={recovery.sent?'contract-ok':'contract-warn'}>{recovery.sent?ack:unknown}</dd></div>}
   </dl>
  </Card>
  <Card className="integration-settings-card"><header><button type="button" className="cursor-pointer" title={refresh} aria-label={refresh} data-refresh-alerts disabled={!!pending} onClick={()=>void run('read')}><Activity size={18}/></button><h3>{coverage}</h3><CompactHelp lang={lang} title={coverage} body={[t('Здесь видна доступность Huetix. Проверка доставки в Telegram и состояние платёжных сетей показаны отдельно.','This is the availability of Huetix. Telegram delivery and payment networks are checked separately.','这里显示 Huetix 的可用性。Telegram 送达情况和支付网络状态单独检查。')]}/></header>
   <div className="integration-settings-health" data-system-health={fresh?'ok':'unknown'}><strong className={fresh?'contract-ok':''}>{fresh?t('Доступен','Available','可用'):t('Неизвестно','Unknown','未知')}</strong><span>{fresh?t('Свежие данные','Fresh data','最新数据'):t('Данные устарели','Stale data','数据已过期')}</span></div>
   <dl className="integration-settings-facts"><div><dt>{t('Последняя проверка','Last check','上次检查')}</dt><dd>{health?formatStamp(health,lang):'—'}</dd></div></dl>
  </Card>
  <InstallationBot owner={owner} lang={lang}/>
  {configured&&<Card className="integration-settings-card"><header><Bell size={18}/><h3>{extras}</h3></header>
   <p>{t('Доставлено','Sent','已发送')} · {data.delivered}　{t('Ошибки','Failed','失败')} · {data.failed}</p>
   <Button size="sm" variant="outline" disabled={!!pending} onClick={()=>start('extra')}>{t('Настроить','Configure','配置')}</Button>
  </Card>}
 </div>;
}
