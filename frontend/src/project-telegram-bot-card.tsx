import {useEffect,useState} from 'react';
import {Check,Copy,TriangleAlert} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Tooltip,TooltipPopup,TooltipTrigger} from './registry/ui/tooltip';
import {translate} from './project-config';
import type {Lang} from './i18n';
import type {TelegramBotMode} from './gateway/telegram-settings.ts';

function TelegramMark(){
 return <svg viewBox="0 0 24 24" width="24" height="24" fill="currentColor" aria-hidden="true">
  <path d="M21.5 3.8 18.2 20c-.2 1.1-.9 1.4-1.8.9l-5-3.7-2.4 2.3c-.3.3-.5.5-1 .5l.4-5.2 9.4-8.5c.4-.4-.1-.6-.6-.2L5.6 13.4.7 11.8c-1.1-.4-1.1-1.1.2-1.6L20 2.8c.9-.3 1.7.2 1.5 1Z"/>
 </svg>;
}

function CopyChatID({value,lang}:{value:string;lang:Lang}){
 const t=translate(lang);
 const [status,setStatus]=useState<'copied'|'failed'>();
 const label=t('Скопировать ID чата','Copy chat ID','复制聊天 ID');
 const feedback=status==='copied'?t('Скопировано','Copied','已复制'):status==='failed'?
  t('Не удалось скопировать','Copy failed','复制失败'):label;
 useEffect(()=>{
  if(!status)return;
  const timer=window.setTimeout(()=>setStatus(undefined),status==='failed'?3000:1700);
  return ()=>window.clearTimeout(timer);
 },[status]);
 async function copy(){
  try{await navigator.clipboard.writeText(value);setStatus('copied')}
  catch{setStatus('failed')}
 }
 return <Tooltip>
  <TooltipTrigger render={<Button type="button" className="pricing-copy" size="icon-sm" variant="ghost"
   aria-label={label} data-copy-state={status} onClick={()=>void copy()}/>}>
   {status==='copied'?<Check size={16}/>:status==='failed'?<TriangleAlert size={16}/>:<Copy size={16}/>}
   <span className="sr-only" role="status">{status?feedback:''}</span>
  </TooltipTrigger>
  <TooltipPopup>{feedback}</TooltipPopup>
 </Tooltip>;
}

// The notification API reports bot configuration and destinations.
// A recipient chat identifier is different from the bot's own identity.
export function ProjectTelegramBotCard({lang,mode,title,recipient,chatID}:
 {lang:Lang;mode:TelegramBotMode;title:string;recipient?:string;chatID?:string}){
 const t=translate(lang);
 return <div className="project-security-shared-bot pricing-bot-identity" data-bot-identity={mode}>
  <span className="project-security-bot-avatar" aria-hidden="true"><TelegramMark/></span>
  <div>
   <strong>{title}</strong>
   <span>{recipient||t('Нет получателей','No recipients','暂无接收者')}</span>
   {chatID&&<small>{t('ID чата','Chat ID','聊天 ID')} {chatID}</small>}
  </div>
  {chatID&&<CopyChatID key={chatID} lang={lang} value={chatID}/>}
 </div>;
}
