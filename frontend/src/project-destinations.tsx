import {useEffect,useRef,useState} from 'react';
import {ChevronRight,Plus} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Input} from './registry/ui/input';
import {Dialog,DialogPopup,DialogTitle,DialogDescription} from './registry/ui/dialog';
import {Select,SelectTrigger,SelectValue,SelectPopup,SelectItem} from './registry/ui/select';
import {translate} from './project-config';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {ProjectTelegramBotCard} from './project-telegram-bot-card';
import {
 editableTelegramRoute,maxTelegramRoutes,needsTelegramProjectBotToken,sameTelegramRoute,
 type TelegramBotMode,type TelegramDestination,type TelegramOperatorRead,type TelegramTestAccepted,
} from './gateway/telegram-settings.ts';

type Props={project:string;lang:Lang;readOnly?:boolean;api:NonNullable<ReturnType<Owner['projectTelegram']>>;
 initial:Extract<TelegramOperatorRead,{readiness:'ready'}>;update:(next:TelegramOperatorRead)=>void};
const languages={ru:'Русский',en:'English','zh-CN':'简体中文'};

// The stock notification service owns verification and the effective revision.
// The separate command channel can still be configured from this project.
export function ProjectDestinations({project,lang,api,initial,update,readOnly=false}:Props){
 const t=translate(lang),saved=initial.settings;
 const [mode,choose]=useState<TelegramBotMode>(saved.bot_mode);
 const [editor,edit]=useState<{index:number;row:TelegramDestination}>();
 const [challenge,accept]=useState<TelegramTestAccepted>();
 const [busy,lock]=useState(false),[message,report]=useState(''),[remove,ask]=useState(false);
 const token=useRef<HTMLInputElement>(null),code=useRef<HTMLInputElement>(null);
 const task=useRef<AbortController|null>(null);
 const modes={global:t('Общий бот','Shared bot','共用机器人'),project:t('Бот проекта','Project bot','项目机器人')};
 const bot=t('Бот для проекта','Project bot','项目机器人'),heading=t('Получатели','Recipients','接收者');
 const name=t('Имя','Name','名称'),chat=t('ID чата','Chat ID','聊天 ID'),topic=t('ID темы','Topic ID','话题 ID'),language=t('Язык','Language','语言');
 const add=t('Добавить','Add','添加'),save=t('Сохранить','Save','保存'),cancel=t('Отмена','Cancel','取消');
 const enabled=t('Подтверждён','Verified','已验证'),pending=t('Не подтверждён','Unverified','未验证');
 const routes=saved.destinations,old=editor&&routes[editor.index],row=editor?.row;
 const events={invoice_created:t('Счёт создан','Invoice created','已开账单'),payment_confirmed:t('Оплата подтверждена','Payment confirmed','付款已确认'),
  support_message:t('Обращение покупателя','Buyer message','买家留言')};
 const keys=Object.keys(events) as (keyof typeof events)[];
 const configured=saved.bot_mode===mode&&saved.bot_configured;
 const recipient=routes.find(route=>route.active)??routes[0];
 const same=old&&row&&sameTelegramRoute(old,row);
 const [hasToken,flag]=useState(false);
 const changed=mode!==saved.bot_mode||hasToken;
 useEffect(()=>()=>task.current?.abort(),[]);
 function clear(){accept(undefined);ask(false);report('');if(code.current)code.current.value=''}
 function reset(){clear();edit(undefined);flag(false);if(token.current)token.current.value=''}
 function select(next:TelegramBotMode){if(!readOnly&&!busy){reset();choose(next)}}
 function open(index:number){
  if(readOnly&&!routes[index])return;
  clear();
  edit({index,row:routes[index]?editableTelegramRoute(routes[index]):{
   id:'',chat_id:'',topic_id:'',locale:lang==='zh-Hans'?'zh-CN':lang,invoice_created:true,payment_confirmed:true,
  }});
 }
 function patch(data:Partial<TelegramDestination>){
  if(editor&&!busy&&!readOnly){clear();edit({...editor,row:{...editor.row,...data}})}
 }
 async function run(action:'save'|'read'|'test'|'confirm'|'remove'){
  if(task.current||readOnly&&action!=='read')return;
  const ctl=new AbortController();task.current=ctl;lock(true);report('');
  const active=()=>!ctl.signal.aborted;
  const end=window.setTimeout(()=>ctl.abort(),25_000);
  try{
   if(action==='read'){
    const read=await api.readForOperator(ctl.signal);
    if(read.readiness!=='ready')throw Error();
    if(active()){update(read);reset();choose(read.settings.bot_mode);report(read.settings.bot_configured?t('Бот настроен','Bot configured','机器人已配置'):t('Не настроен','Not configured','未配置'))}
    return;
   }
   if(action==='test'&&old&&same&&!old.active&&initial.verificationAvailable){
    const result=await api.test(saved,old.id,ctl.signal);
    if(active()&&result.state==='accepted')accept(result);
    else if(active())report(t('Доставка не подтверждена. Проверьте чат.','Delivery unconfirmed. Check the chat.','发送未确认，请检查聊天。'));
    return;
   }
   let next;
   if(action==='confirm'&&challenge&&code.current){
    const value=code.current.value;
    if(!/^[0-9a-f]{32}$/.test(value)){
     report(t('Введите 32 символа из сообщения Telegram. Допустимы цифры и буквы a–f.','Enter the 32 characters from Telegram using digits and a–f.','请输入 Telegram 消息中的 32 位数字和 a–f 字符。'));
     return;
    }
    code.current.value='';accept(undefined);
    next=await challenge.confirm(value,ctl.signal);
   }else if(action==='save'||action==='remove'){
    const destinations=routes.map(editableTelegramRoute);
    if(editor)destinations.splice(editor.index,old?1:0,...(action==='remove'?[]:[editor.row]));
    const value=token.current?.value??'';
    if(token.current)token.current.value='';flag(false);
    next=await api.save({expected_revision:saved.revision,bot_mode:mode,destinations},value,ctl.signal);
   }else return;
   if(active()){
    update({...initial,settings:next});reset();choose(next.bot_mode);
    report(t('Сохранено','Saved','已保存'));
   }
  }catch{
   if(task.current===ctl)report(t('Не удалось подтвердить результат. Проверьте данные и перечитайте настройки.','Result unconfirmed. Check the values and reload settings.','结果未确认，请检查并重新加载设置。'));
  }finally{
   clearTimeout(end);if(task.current===ctl){task.current=null;lock(false)}
  }
 }
 const status=message&&<p className="operations-hint" role="status">{message}</p>;
 return <>
  <Card className="tg-card">
   <section className="tg-section tg-bot">
    <div className="tg-heading"><h3>{bot}</h3><span className={'tg-status '+(configured?'tg-ok':'tg-muted')}><i/>
     {configured?t('Бот настроен','Bot configured','机器人已配置'):t('Не настроен','Not configured','未配置')}</span></div>
    <fieldset className="tg-mode tg-radio-mode" aria-label={bot} disabled={readOnly||busy}>
     {(['global','project'] as const).map(key=><label className="tg-radio-option" key={key} data-selected={mode===key}>
      <input type="radio" name={'telegram-bot-'+project} value={key} checked={mode===key} onChange={()=>select(key)}/><span>{modes[key]}</span>
     </label>)}
    </fieldset>
    <div className="tg-mobile-mode"><Select items={modes} value={mode} disabled={readOnly||busy} onValueChange={v=>{if(v)select(v)}}>
     <SelectTrigger aria-label={bot}><SelectValue/></SelectTrigger>
     <SelectPopup alignItemWithTrigger={false}><SelectItem value="global">{modes.global}</SelectItem><SelectItem value="project">{modes.project}</SelectItem></SelectPopup>
    </Select></div>
    {configured&&<ProjectTelegramBotCard lang={lang} mode={mode} title={modes[mode]} chatID={recipient?.chat_id}
     recipient={recipient?t('Получатель','Recipient','接收者')+' · '+recipient.id:undefined}/>}
    {mode==='project'&&<div className="tg-field tg-token">
     <label htmlFor="telegram-token">{configured?t('Заменить токен','Replace token','替换令牌'):t('Токен бота','Bot token','机器人令牌')}</label>
     <Input id="telegram-token" ref={token} type="password" autoComplete="off" disabled={readOnly||busy} onChange={e=>flag(!!e.target.value)}/>
    </div>}
    <div className="support-actions tg-token-actions">
     {changed?<><Button size="sm" variant="outline" disabled={busy} onClick={()=>select(saved.bot_mode)}>{cancel}</Button>
      <Button size="sm" disabled={readOnly||busy||needsTelegramProjectBotToken(mode,saved)&&!hasToken} onClick={()=>run('save')}>{save}</Button></>:
      <Button size="sm" variant="outline" disabled={busy} onClick={()=>run('read')}>{t('Проверить бота','Check bot','检查机器人')}</Button>}
    </div>
    {!editor&&status}
   </section>
   <section className="tg-section tg-recipients">
    <div className="tg-heading"><div className="tg-title-count"><h3>{heading}</h3><span>{routes.length}</span></div>
     <Button size="sm" variant="outline" data-tg-add disabled={readOnly||busy||changed||routes.length>=maxTelegramRoutes} onClick={()=>open(routes.length)}><Plus/>{add}</Button>
    </div>
    {routes.length>0&&<div className="tg-list">
     <div className="tg-columns" aria-hidden><span>{name}</span><div className="tg-column-meta"><span>{chat}</span><span>{topic}</span><span>{language}</span></div><span/></div>
     {routes.map((r,i)=><article className="tg-recipient" key={r.id} data-tg-row={r.id} data-state={r.active?'verified':'pending'}>
      <div className="tg-row-name"><strong>{r.id}</strong><span className={'tg-status '+(r.active?'tg-ok':'tg-warn')}><i/>{r.active?enabled:pending}</span>
       {r.active&&<span className="operations-hint">{keys.filter(k=>r[k]).map(k=>events[k]).join(' · ')||t('События не выбраны','No events selected','未选择事件')}</span>}
      </div>
      <dl className="tg-details">
       <div><dt>{chat}</dt><dd><code>{r.chat_id}</code></dd></div>
       <div><dt>{topic}</dt><dd><code>{r.topic_id||'—'}</code></dd></div>
       <div><dt>{language}</dt><dd>{languages[r.locale]}</dd></div>
      </dl>
      <button type="button" className="tg-open-recipient" data-tg-open disabled={busy||changed} aria-label={r.id} onClick={()=>open(i)}><ChevronRight size={18}/></button>
     </article>)}
    </div>}
   </section>
  </Card>
  <Dialog open={!!editor} onOpenChange={v=>{if(!v&&!busy)reset()}}>
   <DialogPopup className="tg-dialog tg-recipient-dialog" closeProps={{'aria-label':cancel}}>
    <DialogTitle>{old?.id??add}</DialogTitle><DialogDescription className="sr-only">{heading}</DialogDescription>
    {row&&<fieldset disabled={busy} className="operations-flow">
     <label>{name}<Input disabled={readOnly} value={row.id} maxLength={48} placeholder="orders" onChange={e=>patch({id:e.target.value})}/></label>
     <label>{chat}<Input disabled={readOnly} value={row.chat_id} maxLength={17} onChange={e=>patch({chat_id:e.target.value.trim()})}/></label>
     <label>{topic}<Input disabled={readOnly} value={row.topic_id} inputMode="numeric" maxLength={10} onChange={e=>patch({topic_id:e.target.value.trim()})}/></label>
     <label>{language}<select disabled={readOnly} value={row.locale} onChange={e=>patch({locale:e.target.value as TelegramDestination['locale']})}>
      {Object.entries(languages).map(([iso,label])=><option key={iso} value={iso}>{label}</option>)}
     </select></label>
     {keys.filter(k=>k!=='support_message'||initial.supportAvailable||old?.support_message).map(key=><label key={key} className="hx-ws-check"><input type="checkbox" disabled={readOnly} checked={!!row[key]} onChange={e=>patch({[key]:e.target.checked})}/>{events[key]}</label>)}
     {old&&same&&!old.active&&initial.verificationAvailable&&configured&&(challenge?
      <form onSubmit={e=>{e.preventDefault();void run('confirm')}}><label>{t('Код из Telegram','Telegram code','Telegram 验证码')}<Input type="password" autoComplete="off" ref={code} maxLength={32} spellCheck={false}/></label>
       <Button type="submit" disabled={busy}>{t('Подтвердить','Confirm','确认')}</Button></form>:
      <Button variant="outline" disabled={readOnly} onClick={()=>run('test')}>{t('Отправить проверку','Send test','发送验证')}</Button>)}
     {status}
     <div className="support-actions">
      {old&&<Button variant="ghost" disabled={readOnly||busy} onClick={()=>remove?run('remove'):ask(true)}>{remove?t('Подтвердить удаление','Confirm removal','确认删除'):t('Удалить','Remove','删除')}</Button>}
      <Button variant="outline" onClick={reset}>{cancel}</Button>
      <Button disabled={readOnly||busy||same||!row.id||!row.chat_id} onClick={()=>run('save')}>{save}</Button>
     </div>
    </fieldset>}
   </DialogPopup>
  </Dialog>
 </>;
}
