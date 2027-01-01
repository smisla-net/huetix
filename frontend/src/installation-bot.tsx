import {useEffect,useRef,useState} from 'react';
import {Bot,RefreshCw,Settings2} from 'lucide-react';
import {Dialog,DialogPopup,DialogTitle} from './registry/ui/dialog';
import {Card} from './registry/ui/card';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import {AlertChoice} from './alert-choices';
import {formatStamp} from './owner-time';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {translate} from './project-config';

type Mode='off'|'polling'|'webhook';
type Receiver={revision:string;username:string;mode:Mode;state:string;inline:boolean;commands:boolean;received:string;delivery:string};
type Preview={username:string;mode:Mode;approval:string;change:'connect'|'mode'|'rotate'|'replace'};
function receiver(value:unknown){
 const row=value as Receiver;
 if(!row||typeof row.revision!=='string'||!['off','polling','webhook'].includes(row.mode)||typeof row.username!=='string')throw Error();
 return row;
}

// The receiver signs the server's own public origin. A different destination
// would invalidate Telegram's incoming request guard, so it is read-only.
export function InstallationBot({owner,lang}:{owner:Owner;lang:Lang}){
 const t=translate(lang);
 const [data,set]=useState<Receiver>(),[availability,setAvailability]=useState<'loading'|'absent'|'error'|'ready'>('loading'),[pending,wait]=useState(false);
 const [editing,open]=useState(false),[mode,setMode]=useState<Mode>('polling');
 const [input,edit]=useState(''),[preview,show]=useState<Preview>(),[error,fail]=useState('');
 const [now,tick]=useState(Date.now);
 const request=useRef<AbortController|null>(null);
 const origin=window.location.origin;
 const reset=()=>{edit('');show(undefined);fail('')};
 const title=t('Общий бот Telegram','Shared Telegram bot','公共 Telegram 机器人');
 const configure=t('Настроить','Configure','配置');
 const addressLabel=t('Адрес Huetix для Webhook','Huetix address for webhook','Huetix Webhook 地址');
 const refresh=t('Обновить','Refresh','刷新');
  const states:Record<string,string>={
    off:t('Выключен','Off','关闭'),waiting:t('Ожидает команды','Waiting','等待中'),ready:t('Готов','Ready','就绪'),
    switching:t('Переключение','Switching','切换中'),backoff:t('Пауза · 429','Paused · 429','暂停 · 429'),
    interrupted:t('Приём прерван','Interrupted','接收中断'),conflict:t('Конфликт приёмников','Receiver conflict','接收器冲突'),
    hold:t('Не подтверждён','Unconfirmed','未确认')
  };
  const replies:Record<string,string>={
    none:t('Ещё нет','None yet','暂无'),paused:t('Пауза','Paused','暂停'),accepted:t('Принят Telegram','Accepted by Telegram','Telegram 已接收'),
    rejected:t('Отклонён','Rejected','已拒绝'),unknown:t('Результат неизвестен','Outcome unknown','结果未知')
  };
  const modeLabel=t('Получение команд','Command transport','接收指令');
  const modes=[{value:'off',label:states.off},{value:'polling',label:t('Опрос','Polling','轮询')},{value:'webhook',label:'Webhook'}];
  const changes={
    connect:t('Первое подключение','First connection','首次连接'),
    mode:t('Смена режима. Очередь команд сохранится.','Change mode and keep the queue.','更改模式，保留指令队列。'),
    rotate:t('Смена токена','Replace token','更换令牌'),
    replace:t('Замена бота. Сотрудникам нужно повторить /start. Заново подтвердите получателей.','Replace bot. Staff must send /start again. Reverify recipients.','替换机器人。员工需要重新发送 /start。请重新验证收件人。')
  };

 async function run(operation:'read'|'preview'|'apply'){
  if(request.current)return;
  if(operation!=='read'&&(!data||operation==='apply'&&!preview))return;
  const ctl=new AbortController();
  request.current=ctl;wait(true);fail('');
  try{
   const result=await owner.telegramBot(ctl.signal,operation==='read'?undefined:{
    revision:data!.revision,mode,token:mode==='off'?'':input,approval:operation==='apply'?preview!.approval:undefined
   });
   if(ctl.signal.aborted)return;
   if(operation==='read'&&result===null&&availability!=='ready'&&availability!=='error'){
    setAvailability('absent');return;
   }
   if(operation==='preview'){
    const next=result as Preview;
    if(next.mode!==mode||typeof next.approval!=='string'||!/^\d+\.[A-Za-z0-9_-]+$/.test(next.approval)||!Object.hasOwn(changes,next.change))throw Error();
    tick(Date.now());show(next);
   }else{
    set(receiver(result));setAvailability('ready');reset();open(false);
   }
  }catch(reason){
   if(ctl.signal.aborted)return;
   if(operation==='read'){setAvailability('error');set(undefined);return}
   show(undefined);
   fail(reason instanceof Error&&reason.message==='foreign_webhook'?t('У бота уже есть другой Webhook. Настройки не изменены.','The bot already has another webhook. No settings changed.','机器人已有其他 Webhook，设置未修改。'):
     reason instanceof Error&&reason.message==='bot_conflict'?t('Настройки изменились или приёмник занят. Обновите статус.','Configuration changed or receiver busy. Refresh the status.','配置已更改或接收器忙。请刷新。'):
     reason instanceof Error&&reason.message==='invalid_bot'?t('Проверьте токен бота и повторите проверку.','Check the bot token and try again.','请检查机器人令牌后重试。'):
     t('Не удалось подтвердить результат. Проверьте токен и обновите статус.','Result unconfirmed. Check the token and refresh the status.','无法确认结果。请检查令牌并刷新状态。'));
  }finally{if(request.current===ctl){request.current=null;wait(false)}}
 }
 useEffect(()=>{
  void run('read');
  return()=>{request.current?.abort();request.current=null};
 },[owner]);
 useEffect(()=>{
  if(!preview)return;
  const timer=setInterval(()=>tick(Date.now()),1000);
  return()=>clearInterval(timer);
 },[preview]);
 const fresh=!data||data.revision==='0',remaining=preview?Math.ceil(Number(preview.approval.split('.')[0])-now/1000):0;
 const close=()=>{if(!pending){reset();open(false)}};
 if(availability==='loading'||availability==='absent')return null;
 return <Card className="support-support support-tool-card bot-summary" data-telegram-receiver>
  <header><h3><Bot size={17}/>{title}</h3>{data&&<Button data-edit-command-bot variant="outline" size="sm" aria-label={configure} disabled={!data||pending} onClick={()=>{reset();setMode(fresh?'polling':data!.mode);open(true)}}><Settings2/><span>{configure}</span></Button>}</header>
  {availability==='error'&&<p role="alert">{t('Не удалось прочитать статус общего бота. Обновите данные.','Could not read the shared bot status. Refresh to try again.','无法读取共用机器人的状态，请刷新重试。')}</p>}
  {data&&<dl className="integration-settings-facts">
   {data.username&&<div><dt>Telegram</dt><dd>@{data.username}</dd></div>}
   <div><dt>{modeLabel}</dt><dd>{modes.find(m=>m.value===data.mode)?.label}</dd></div>
   {data.mode==='webhook'&&<div><dt>{t('Адрес Huetix','Huetix address','Huetix 地址')}</dt><dd className="hx-webhook-origin">{origin}</dd></div>}
   <div><dt>{t('Приёмник','Receiver','接收器')}</dt><dd data-bot-state={data.state} className={data.state==='ready'?'contract-ok':data.state==='off'?'':'contract-warn'}>{states[data.state]??'—'}</dd></div>
   <div><dt>{t('Последняя команда','Last command','上次指令')}</dt><dd>{data.received?formatStamp(data.received,lang):'—'}</dd></div>
   <div><dt>{t('Ответ бота','Bot reply','机器人回复')}</dt><dd>{replies[data.delivery]??replies.unknown}</dd></div>
   {!fresh&&<div><dt>{t('Меню команд','Command menu','指令菜单')}</dt><dd>{data.commands?states.ready:states.hold}</dd></div>}
  </dl>}
  <div className="support-actions"><Button variant="outline" size="sm" disabled={pending} onClick={()=>void run('read')}><RefreshCw/>{refresh}</Button></div>
  {data&&<Dialog open={editing} onOpenChange={v=>{if(!v)close()}}><DialogPopup className="support-form-popup bot-editor" closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
   <DialogTitle>{title}</DialogTitle>
   <form className="operations-flow" onSubmit={e=>{e.preventDefault();if(!preview)void run('preview')}}>
    <AlertChoice label={modeLabel} value={mode} disabled={pending||!!preview} options={modes.filter(m=>!fresh||m.value!=='off')} onChange={value=>{setMode(value as Mode);fail('');if(value==='off')edit('')}}/>
    {mode==='webhook'&&!preview&&<label>{addressLabel}
     <Input nativeInput type="url" inputMode="url" autoComplete="off" dir="ltr" spellCheck={false} data-hook-origin readOnly value={origin}/>
    </label>}
    {!preview&&mode!=='off'&&<label>{t('Токен бота','Bot token','机器人令牌')}<Input nativeInput type="password" autoComplete="new-password" placeholder={fresh?'':t('Сохранён · введите для замены','Saved · enter to replace','已保存，输入以替换')} maxLength={145} value={input} disabled={pending} onChange={e=>{edit(e.target.value);fail('')}}/></label>}
    {preview&&<div role="status" className="operations-flow">
     <strong>@{preview.username}</strong>
     {mode==='webhook'&&<div className="hx-webhook-origin">Webhook · {origin}</div>}
     <span>{changes[preview.change]}</span>
     <span className="operations-hint">{remaining<=0?t('Проверка устарела','Check expired','检查已过期'):t('Применить за 3 минуты · осталось ','Apply within 3 minutes · remaining ','请在 3 分钟内应用 · 剩余 ')+remaining+t(' с',' s',' 秒')}</span>
    </div>}
    {error&&<p role="alert">{error}</p>}
    <footer>
     <Button type="button" variant="outline" disabled={pending} onClick={()=>preview?show(undefined):close()}>{preview?t('Назад','Back','返回'):t('Отмена','Cancel','取消')}</Button>
     {preview?<Button type="button" loading={pending} onClick={()=>{if(remaining>0)void run('apply');else show(undefined)}}>{remaining<=0?t('Проверить заново','Check again','重新检查'):t('Применить','Apply','应用')}</Button>:<Button type="submit" loading={pending} disabled={fresh?!input:!input&&mode===data.mode}>{t('Проверить','Check','检查')}</Button>}
    </footer>
   </form>
  </DialogPopup></Dialog>}
 </Card>;
}
