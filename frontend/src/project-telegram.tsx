import {CommandStaff} from './project-command-staff';
import {ProjectCommandPreview,commandPreviewRequested,clearCommandPreviewRequest,requestedCommandLanguage} from './project-command-preview';
import {useEffect,useMemo,useRef,useState} from 'react';
import {Bell,BookOpen,Bot,ChevronRight,ChevronsUpDown,Languages,MessageCircle,Plus} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Dialog,DialogPopup,DialogTitle,DialogDescription} from './registry/ui/dialog';
import type {Lang} from './i18n';
import {translate} from './project-config';
import {CopyButton} from './project-settings';
import {ProjectDestinations} from './project-destinations';
import {ProjectTelegramBotCard} from './project-telegram-bot-card';
import {invoiceOnlyCheckout,type Owner} from './owner';
import type {TelegramOperatorRead} from './gateway/telegram-settings.ts';
import {ChannelForm,channelIssue} from './channel-form';
import {channelChanged} from './channel-options';
import type {Response,Preferences} from './workspace';

type Tab='notifications'|'commands';
type Panel='guide'|'editor'|'chat';
type Props={owner:Owner;lang:Lang;projectID:string;result:Response;draft:Preferences;pending:boolean;error:boolean;note:string;
 change:(patch:Partial<Preferences>)=>void;save:()=>Promise<void>;reset:()=>void};

export function ProjectTelegram({owner,lang,projectID,result,draft,pending,error,note,change,save,reset}:Props){
 const t=translate(lang);
 const api=useMemo(()=>owner.projectTelegram(projectID),[owner,projectID]);
 const [read,apply]=useState<TelegramOperatorRead>();
 useEffect(()=>{
  const ctl=new AbortController();
  void api?.readForOperator(ctl.signal).then(value=>{if(!ctl.signal.aborted)apply(value)}).catch(()=>{});
  return ()=>ctl.abort();
 },[api]);
 const readOnly=!!owner.guest;
 const [requested]=useState(()=>commandPreviewRequested(projectID));
 const [tab,select]=useState<Tab>(requested?'commands':'notifications'),[panel,show]=useState<Panel|undefined>(requested?'chat':undefined);
 useEffect(()=>clearCommandPreviewRequest(projectID),[projectID]);
 const commandLanguageRef=useRef<HTMLButtonElement>(null);
 const commandDialogTrigger=useRef<HTMLButtonElement>(null);
 const [language,setLanguage]=useState(()=>requestedCommandLanguage(projectID,lang)),[id,showID]=useState(false),[started,start]=useState(requested);
 const saved=result.settings,configured=result.configured&&saved.enabled;
 const destinations=configured?[saved.chat,...(saved.recipients??[])]:[];
 const notifications=tab==='notifications';
 const [validation,setValidation]=useState('');
 const links=!!saved.links&&!invoiceOnlyCheckout();
 const changed=channelChanged(draft,saved);
 const commandsActive=saved.commands&&configured&&!saved.paused;
 const guide=t('Инструкция','Guide','指南'),add=t('Добавить','Add','添加');
 const bot=t('Бот для проекта','Project bot','项目机器人');
 const events=[saved.created?t('Счёт создан','Invoice created','已开出账单'):'',saved.paid?t('Оплата подтверждена','Payment confirmed','付款已确认'):''].filter(Boolean).join(' · ');
 const edit=(recipient=false)=>{
  if(readOnly||pending)return;
  setValidation('');
  if(!draft.enabled)change({enabled:true,paid:true,created:true});
  else if(recipient)change({recipients:[...(draft.recipients??[]),'']});
  show('editor');
 };
 const submit=()=>{
  if(pending||!changed)return;
  const issue=channelIssue(lang,draft,configured?saved.chat:undefined,true);
  setValidation(issue);
  if(!issue)void save();
 };
 const close=()=>{if(!pending){if(panel==='editor')reset();show(undefined)}};
 const title=panel==='guide'?guide:panel==='chat'?t('Личный чат с ботом','Private bot chat','机器人私聊'):bot;
 const copy=translate(language);
 return <div className="tg-page" data-workspace="telegram" data-ready="true" data-telegram-project={projectID}>
  <header className="tg-page-head tg-project-head">
   <h2 id="project-section-title" tabIndex={-1}>Telegram</h2>
   {notifications&&<Button type="button" variant="outline" size="sm" data-tg-guide onClick={()=>show('guide')}><BookOpen/>{guide}</Button>}
  </header>
  <div className="support-section-tabs" role="group" aria-label="Telegram">
   {([['notifications',t('Уведомления','Notifications','通知'),Bell],['commands',t('Команды','Commands','指令'),Bot]] as const).map(([key,label,Icon])=>
    <Button key={key} variant={tab===key?'secondary':'ghost'} aria-pressed={tab===key} size="sm" onClick={()=>select(key)}><Icon size={15}/>{label}</Button>)}
  </div>
  {notifications?<>
   <div className="integration-settings-tg-boundary">{read?.readiness!=='ready'&&configured&&saved.paused&&<strong>{t('Уведомления выключены','Notifications disabled','通知已关闭')}</strong>}</div>
   {api&&read?.readiness==='ready'?<ProjectDestinations lang={lang} project={projectID} api={api} initial={read} readOnly={readOnly}
    update={apply}/>:<Card className="tg-card">
    <section className="tg-section tg-bot">
     <div className="tg-heading"><h3>{bot}</h3><span className={'tg-status '+(configured?'tg-ok':'tg-muted')}><i/>
      {configured?t('Бот настроен','Bot configured','机器人已配置'):t('Не настроен','Not configured','未设置')}</span>
     </div>
     <div className="tg-mobile-mode"><Button className="w-full min-h-11 justify-between" variant="outline" aria-label={bot} disabled={readOnly} onClick={()=>edit()}>{t('Бот проекта','Project bot','项目机器人')}<ChevronsUpDown/></Button></div>
     <div className="tg-mode tg-radio-mode"><Button variant="outline" disabled={readOnly} onClick={()=>edit()}>{t('Бот проекта','Project bot','项目机器人')}<ChevronRight/></Button></div>
     {configured&&saved.chat&&<ProjectTelegramBotCard lang={lang} mode="project" title="Telegram"
      recipient={t('Основной чат','Primary chat','主聊天')} chatID={saved.chat}/>}
     <div className="support-actions tg-token-actions"><Button size="sm" variant="outline" disabled={readOnly} onClick={()=>edit()}>
      {configured?t('Настроить бота','Configure bot','配置机器人'):t('Подключить бота','Connect bot','连接机器人')}
     </Button></div>
    </section>
    <section className="tg-section tg-recipients">
     <div className="tg-heading"><div className="tg-title-count"><h3>{t('Получатели','Recipients','接收者')}</h3><span>{destinations.length}</span></div>
      <Button type="button" size="sm" variant="outline" data-tg-add disabled={readOnly||destinations.length>=9} onClick={()=>edit(true)}><Plus/>{add}</Button>
     </div>
     {!!destinations.length&&<div className="tg-list">
      <div className="tg-columns" aria-hidden="true"><span>{t('Имя','Name','名称')}</span><div className="tg-column-meta"><span>{t('ID чата','Chat ID','聊天 ID')}</span><span>{t('Тема','Topic','主题')}</span><span>{t('Язык','Language','语言')}</span></div><span/></div>
      {destinations.map((chat,i)=><article className="tg-recipient" key={chat} data-tg-row={chat} data-state={saved.paused?"paused":"verified"}>
       <div className="tg-row-name"><strong>{chat}</strong><span className={saved.paused?"tg-status tg-muted":"tg-status tg-ok"}><i/>{saved.paused?t("Приостановлен","Paused","已暂停"):t('Подтверждён','Verified','已验证')}</span>
        <span className="operations-hint">{events||t('События не выбраны','No events selected','未选择事件')}</span>
       </div>
       <dl className="tg-details">
        <div><dt>{t('ID чата','Chat ID','聊天 ID')}</dt><dd><code>{chat}</code></dd></div><div><dt>{t('Тема','Topic','主题')}</dt><dd><code>{!i&&saved.topic||'—'}</code></dd></div>
        <div><dt>{t('Язык','Language','语言')}</dt><dd>{{ru:'Русский',en:'English',zh:'简体中文'}[saved.locale||'ru']}</dd></div>
       </dl>
       <button type="button" className="tg-open-recipient" data-tg-open aria-label={chat} disabled={readOnly} onClick={()=>edit()}><ChevronRight size={18}/></button>
      </article>)}
     </div>}
    </section>
   </Card>}
  </>:<div className="support-support support-tool-stack">
   <Card className="support-tool-card"><header><span className="support-symbol"><Bot/></span>
    <div><h3>{t('Бот команд проекта','Project command bot','项目指令机器人')}</h3>
     <span className="support-subline">Huetix · {commandsActive?t('Личный чат','Private chat','私聊'):t('Выключен','Off','已关闭')}</span>
    </div>
    <Button size="sm" variant="outline" ref={commandDialogTrigger} onClick={()=>{setLanguage(lang);showID(false);start(false);show('chat')}} data-open-command-chat><MessageCircle/>{t('Открыть диалог','Open dialog','打开对话')}</Button>
   </header></Card>
   <CommandStaff key={saved.revision} {...{owner,lang,projectID,saved}} configure={()=>edit()}/>
  </div>}
  <Dialog open={!!panel} onOpenChange={open=>{if(!open)close()}}>
   <DialogPopup className="support-form-popup project-tg-popup"
    initialFocus={panel==='chat'?commandLanguageRef:undefined} finalFocus={panel==='chat'?commandDialogTrigger:undefined}
    closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
    <DialogTitle>{title}</DialogTitle><DialogDescription className="sr-only">{title}</DialogDescription>
    {panel==='guide'&&<div className="operations-flow">{read?.readiness==='ready'?<>
     <p>{t('Выберите бота в разделе уведомлений. Укажите ID чата и при необходимости ID темы. Для нового маршрута используйте доступную проверку доставки.','Choose a bot in Notifications. Enter a chat ID and an optional topic ID. Use the available delivery verification for a new destination.','在“通知”中选择机器人，填写聊天 ID 和可选的话题 ID。请使用可用的发送验证功能验证新目的地。')}</p>
     <Button variant="outline" onClick={close}>{t('К уведомлениям','Go to notifications','转到通知')}</Button>
    </>:<>
     <p>{t('Создайте отдельного бота через @BotFather и начните диалог командой /start. Для приёма команд отключите вебхук у этого бота.','Create a dedicated bot in @BotFather and start a conversation with /start. Disable webhooks on this bot to receive commands.','在 @BotFather 中创建专用机器人，用 /start 开始聊天。要接收指令，请关闭此机器人的 Webhook。')}</p>
     <p>{t('Укажите токен и ID основного чата. При активной отправке сохранение запускает проверку для каждого получателя. ID темы применяется к основному чату.','Enter the token and primary chat ID. When delivery is active, saving sends a test to each recipient. The topic ID applies to the primary chat.','输入令牌和主聊天 ID。发送功能启用时，保存会向每位收件人发送测试。话题 ID 仅用于主聊天。')}</p>
     <Button variant="outline" disabled={readOnly} onClick={()=>edit()}>{bot}</Button>
    </>}</div>}
    {panel==='chat'&&<div className="operations-flow maintenance-chat" lang={language}>
     <div className="support-chat-identity"><Bot size={18}/><strong>Huetix</strong>
      <div className="maintenance-filter" title="/language" aria-label={t('Язык бота','Bot language','机器人语言')} role="group">
       <Languages size={15}/>{(['ru','en','zh-Hans'] as const).map(value=><Button key={value} ref={language===value?commandLanguageRef:undefined} size="sm" variant={language===value?'secondary':'ghost'} aria-pressed={language===value} onClick={()=>setLanguage(value)}>{value==='zh-Hans'?'中文':value.toUpperCase()}</Button>)}
      </div>
     </div>
     {!commandsActive?<p>{copy('Команды недоступны','Commands unavailable','指令不可用')}</p>:<>
     <div className="support-actions maintenance-menu"><Button size="sm" onClick={()=>start(true)}>/start</Button><Button variant="outline" size="sm" aria-pressed={id} onClick={()=>showID(!id)}>/id</Button></div>
     {id&&<div className="maintenance-copy"><code>ID {saved.chat||'—'}</code>{saved.chat&&<CopyButton lang={language} value={saved.chat}/>}</div>}
     {started&&<div className="operations-flow"><p>{copy('Отправьте команду в личном чате Telegram.','Send a command in your private Telegram chat.','请在 Telegram 私聊中发送以下指令。')}</p>
      {['/start','/orders','/stats'].map(cmd=><div className="maintenance-copy" key={cmd}><code>{cmd}</code><CopyButton lang={language} value={cmd}/></div>)}
      {links&&<p><code>{'/link <USD> <method>'}</code> · {copy('Подставьте сумму в USD и способ оплаты проекта.','Enter the USD amount and the project payment method.','请填写美元金额和项目的支付方式。')}</p>}
      <ProjectCommandPreview {...{owner,projectID}} lang={language} links={links} close={close}/>
     </div>}
     </>}
    </div>}
    {panel==='editor'&&!readOnly&&<div className="hx-ws hx-ws-card">
     {saved.commands&&<p className="operations-hint">{t('После сохранения заново выдайте сотрудникам доступ к командам.','Grant staff access again after saving.','保存后请重新授权员工。')}</p>}
     <ChannelForm project lang={lang} value={draft} change={value=>{setValidation('');change(value)}} configured={configured} savedChat={configured?saved.chat:undefined} pending={pending} counts={[result.delivered,result.failed]} initialCommands={!notifications}/>
     {(validation||error)&&<p role="alert">{validation||t('Не удалось подтвердить настройки. Проверьте чат и токен.','Could not confirm settings. Check the chat and token.','无法确认设置，请检查聊天和令牌。')}</p>}
     {note&&<p role="status" data-workspace-saved>{t('Сохранено','Saved','已保存')}</p>}
     <footer><Button data-workspace-submit disabled={pending||!changed} onClick={submit}>{draft.enabled&&!draft.paused?t('Проверить и сохранить','Test and save','验证并保存'):t('Сохранить','Save','保存')}</Button>
      <Button variant="outline" disabled={pending} onClick={close}>{t('Закрыть','Close','关闭')}</Button></footer>
    </div>}
   </DialogPopup>
  </Dialog>
 </div>;
}
