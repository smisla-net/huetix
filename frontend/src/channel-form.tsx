import {invoiceOnlyCheckout} from './owner';
import {useState} from 'react';
import {Bell,Plus,Send,Trash2} from 'lucide-react';
import {Button} from './registry/ui/button';
import {translate} from './project-config';
import type {Lang} from './i18n';

import type {ChannelOptions} from './channel-options';
export type {ChannelOptions} from './channel-options';

type Incident={network:string;state:string;since:string;sent?:string};
const validID=(v:string)=>/^-?[1-9][0-9]{0,18}$/.test(v);
export const needsChannelToken=(value:ChannelOptions,savedChat?:string)=>value.chat!==savedChat;

export function channelIssue(lang:Lang,value:ChannelOptions,savedChat:string|undefined,project=false){
 if(!value.enabled)return '';
 const t=translate(lang),ids=[value.chat,...(value.recipients??[])];
 if(ids.some(id=>!validID(id))||new Set(ids).size!==ids.length)
  return t('Укажите разные числовые ID чатов.','Use distinct numeric chat IDs.','请使用不同的数字聊天 ID。');
 if(value.commands&&value.chat.startsWith('-'))
  return t('Для команд укажите личный чат как основной. Группу можно добавить получателем уведомлений.','Use a private chat as the primary chat for commands. Add the group as a notification recipient.','启用指令时，请将私聊设为主聊天。群组可添加为通知收件人。');
 if(value.topic&&(!/^[1-9][0-9]{0,9}$/.test(value.topic)||Number(value.topic)>2147483647))
  return t('Укажите ID темы от 1 до 2147483647 или оставьте поле пустым.','Enter a topic ID from 1 to 2147483647 or leave it blank.','请输入 1 至 2147483647 之间的话题 ID，或留空。');
 if((needsChannelToken(value,savedChat)||value.token)&&!/^[1-9][0-9]{4,15}:[A-Za-z0-9_-]{30,100}$/.test(value.token??''))
  return t('Введите действительный токен бота для основного чата.','Enter a valid bot token for the primary chat.','请输入主聊天所用机器人的有效令牌。');
 if(!value.created&&!value.paid&&!value.commands&&!value.down&&!value.partial&&!value.restored)
  return project?t('Выберите хотя бы одно событие или включите команды.','Choose at least one event or enable commands.','请至少选择一个事件，或启用指令。'):
   t('Выберите хотя бы одно событие.','Choose at least one event.','请至少选择一个事件。');
 return '';
}

export function ChannelForm({lang,value:v,change,project,configured,savedChat,pending,incidents,counts,initialCommands=false}:{
 initialCommands?:boolean;lang:Lang;value:ChannelOptions;change:(p:Partial<ChannelOptions>)=>void;project:boolean;configured:boolean;
 savedChat?:string;pending?:boolean;incidents?:Incident[];counts:number[];
}){
 const [commands,tab]=useState(initialCommands),[network,choose]=useState('bsc');
 const t=translate(lang),links=!invoiceOnlyCheckout();
 const tokenRequired=needsChannelToken(v,savedChat);
 const token=t('Токен бота','Bot token','机器人令牌'),chat=t('ID чата','Chat ID','聊天 ID');
 const check=(key:keyof ChannelOptions,title:string,extra?:Partial<ChannelOptions>)=><label className="hx-ws-check"><input type="checkbox" checked={!!v[key]} onChange={e=>change({[key]:e.target.checked,...(e.target.checked?extra:{})})}/>{title}</label>;
 const destinations=v.recipients??[],status=incidents?.find(x=>x.network===network);
 return <fieldset disabled={pending} className="min-w-0 space-y-3">
 {project&&<div className="hx-ws-tabs" role="group" aria-label="Telegram">{[t('Уведомления','Notifications','通知'),t('Команды','Commands','指令')].map((s,i)=><Button key={i} type="button" aria-pressed={commands===(i===1)} variant={commands===(i===1)?'secondary':'ghost'} onClick={()=>tab(i===1)}>{s}</Button>)}</div>}
 <div className="hx-ws-line"><strong className="flex items-center gap-2">{project?<Send size={17}/>:<Bell size={17}/>}{project?t('Бот для проекта','Project bot','项目机器人'):t('Канал дежурного','Operator channel','运维通知渠道')}</strong><small>{configured?t('Настроен','Configured','已配置'):t('Не подключён','Not connected','未连接')}</small></div>
 {commands?<><p>{t('Укажите в разделе уведомлений токен отдельного бота без вебхука и личный ID основного чата. Команды доступны там и в личных чатах сотрудников с выданными правами.','In Notifications, enter the token for a dedicated bot without a webhook and the primary private chat ID. Commands are available there and in private chats with authorized staff.','在“通知”中输入未配置 Webhook 的专用机器人令牌和主私聊 ID。指令可在该私聊及已授权员工的私聊中使用。')}</p>
 {check('commands',t('Личные команды бота','Private bot commands','机器人私聊指令'),{enabled:true})}
 {v.commands&&<><code>/orders · /stats</code>{links&&check('links',t('Разрешить создание ссылок','Allow payment links','允许创建支付链接'))}
 {links&&v.links&&<><code>{'/link <USD> <method>'}</code><p>{t('Укажите сумму в USD и идентификатор способа оплаты проекта. Ссылка действует 24 часа до выбора.','Use a USD amount and project method ID. The selection window is 24 hours.','请输入美元金额和项目的支付方式 ID。选择支付方式的时限为 24 小时。')}</p></>}</>}</>:<>
 {check('enabled',project?t('Включить бота проекта','Enable project bot','启用项目机器人'):t('Отправлять уведомления в Telegram','Send Telegram notifications','发送 Telegram 通知'),project?{paid:true,created:true}:{down:true,restored:true,partial:true,delay:5})}
 {v.enabled?<><p>{t('Создайте бота через @BotFather и добавьте его в нужный чат. Если отправка активна, при сохранении каждому получателю уйдёт проверка.','Create a bot with @BotFather and add it to the destination chat. When delivery is active, saving sends a test to every recipient.','通过 @BotFather 创建机器人并添加到目标聊天。发送功能启用时，保存会向每位收件人发送测试。')}</p>
 <label>{token}<input type="password" autoComplete="new-password" maxLength={117} aria-required={tokenRequired} placeholder={tokenRequired?token:t('Сохранён · введите для замены','Saved · enter to replace','已保存，输入以替换')} value={v.token??''} onChange={e=>change({token:e.target.value})}/></label>
 {configured&&tokenRequired&&<p className="operations-hint">{t('При смене основного чата введите токен снова.','Re-enter the token when changing the primary chat.','更改主聊天时，请重新输入令牌。')}</p>}
 <label>{t('ID основного чата','Primary chat ID','主聊天 ID')}<input inputMode="text" maxLength={20} value={v.chat} onChange={e=>change({chat:e.target.value.trim()})}/></label>
 <label>{t('ID темы основного чата (необязательно)','Primary chat topic ID (optional)','主聊天话题 ID（可选）')}<input inputMode="numeric" maxLength={10} value={v.topic??''} onChange={e=>change({topic:e.target.value.trim()})}/></label>
 <div className="hx-ws-line">{!project&&<label>{t('Задержка, мин','Delay, min','延迟（分钟）')}<input type="number" min={0} max={1440} value={v.delay??0} onChange={e=>change({delay:Number(e.target.value)})}/></label>}
 <label>{t('Язык оповещений','Alert language','通知语言')}<select value={v.locale||'ru'} onChange={e=>change({locale:e.target.value})}><option value="ru">Русский</option><option value="en">English</option><option value="zh">简体中文</option></select></label></div>
 <div className="hx-ws-line"><strong>{t('Получатели','Recipients','收件人')} · {destinations.length+1}</strong><Button size="sm" variant="outline" disabled={destinations.length>=8} onClick={()=>change({recipients:[...destinations,'']})}><Plus/>{t('Добавить','Add','添加')}</Button></div>
 {destinations.map((id,i)=><div className="hx-ws-line" key={i}><input className="basis-0 flex-1" aria-label={chat+' '+(i+1)} value={id} maxLength={20} placeholder={chat} onChange={e=>change({recipients:destinations.map((x,j)=>i===j?e.target.value.trim():x)})}/><Button variant="ghost" size="icon" aria-label={t('Удалить','Remove','删除')+' '+(i+1)} onClick={()=>change({recipients:destinations.filter((_,j)=>j!==i)})}><Trash2/></Button></div>)}
 <strong>{t('События','Events','事件')}</strong>
 {!project&&<>{check('down',t('Недоступен','Down','不可用'))}{check('partial',t('Частично доступен','Degraded','部分可用'))}{check('restored',t('Работа восстановлена','Recovered','已恢复'))}</>}
 {check('created',t('Счёт создан','Invoice created','已开出账单'))}{check('paid',t('Оплата подтверждена','Payment confirmed','付款已确认'))}
 {check('paused',t('Приостановить отправку и команды','Pause delivery and commands','暂停发送和指令'))}
 <p>{t('Доставлено','Sent','已发送')} · {counts[0]}　{t('Ошибки','Failed','失败')} · {counts[1]}</p>
 </>:configured&&<p>{t('Сохранение удалит привязку и токен.','Saving removes this channel and token.','保存将移除此渠道和令牌。')}</p>}
 {!project&&<><strong>{t('Уведомления о сбоях','Network incidents','故障通知')}</strong>
 <div className="grid grid-cols-3 gap-1">{['bsc','ton','tron','ethereum','bitcoin','litecoin'].map((n,i)=><Button key={n} size="sm" variant={network===n?'secondary':'ghost'} onClick={()=>choose(n)}>{['BSC','TON','TRON','ETH','BTC','LTC'][i]}</Button>)}</div>
 <p>{status?[status.state,new Date(status.since).toLocaleString(lang),status.sent?t('Telegram принял сообщение','Accepted by Telegram','Telegram 已接收'):t('Нет подтверждения','Unconfirmed','未确认')].join(' · '):t('Пока нет наблюдений','No observations yet','暂无观测记录')}</p></>}
 </>}
 </fieldset>
}
