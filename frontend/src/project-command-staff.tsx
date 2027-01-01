import {useEffect,useState} from 'react';
import {ChevronRight,KeyRound,Plus,Users} from 'lucide-react';
import {Input} from './registry/ui/input';
import {Card} from './registry/ui/card';
import {Button} from './registry/ui/button';
import {Dialog,DialogPopup,DialogTitle,DialogDescription} from './registry/ui/dialog';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import type {Preferences} from './workspace';
import {translate} from './project-config';

type Member={id:string;orders:boolean;stats:boolean;links:boolean};
type Staff={channel:number;revision:number;members:Member[]};
const empty={id:'',orders:false,stats:false,links:false};
const fields=['orders','stats','links'] as const;
function checked(raw:unknown,channel:number){
 const data=raw as Staff;
 if(data?.channel!==channel||!Number.isSafeInteger(data.revision)||!Array.isArray(data.members)||
  data.members.some(m=>typeof m.id!=='string'||fields.some(f=>typeof m[f]!=='boolean')))throw Error();
 return data;
}

export function CommandStaff({owner,projectID,saved,lang,configure}:{owner:Owner;projectID:string;saved:Preferences;lang:Lang;configure:()=>void}){
 const readOnly=!!owner.guest;
 const t=translate(lang);
 const labels={orders:t('Просмотр заказов','View orders','查看订单'),stats:t('Статистика','Statistics','统计'),links:t('Создание ссылок','Create links','创建链接')};
 const [data,set]=useState<Staff>(),[failed,fail]=useState(false),[reload,refresh]=useState(0);
 const [search,filter]=useState(''),[page,go]=useState(0),[dialog,edit]=useState<Member>();
 const [existing,lock]=useState(false),[pending,wait]=useState(false),[notice,tell]=useState('');
 const path='projects/'+projectID+'/command-access';
 const active=saved.enabled&&saved.commands&&!saved.paused;
 const [ctl]=useState(()=>new AbortController());
 useEffect(()=>()=>ctl.abort(),[ctl]);
 useEffect(()=>{
  if(!active)return;
  const c=new AbortController();fail(false);set(undefined);
  owner.workspace(path,c.signal).then(raw=>{if(!c.signal.aborted)set(checked(raw,saved.revision))})
   .catch(()=>{if(!c.signal.aborted)fail(true)});
  return ()=>c.abort();
 },[owner,path,active,reload,saved.revision]);
 const found=(data?.members??[]).filter(m=>m.id.includes(search.trim()));
 const primary={id:saved.chat,orders:true,stats:true,links:!!saved.links};
 const rights=(m:Member)=>fields.filter(f=>m[f]).map(f=>labels[f]).join(' · ')||t('Доступ отозван','Access revoked','访问已撤销');
 function open(m?:Member){lock(!!m);edit(m??empty);tell('')}
 const conflict=t('Не удалось подтвердить изменение. Обновите права перед повтором.','Change unconfirmed. Reload permissions before retrying.','更改未确认。请刷新权限。');
 async function save(revoke=false){
  if(readOnly||!data||pending||!dialog||notice===conflict)return;
  if(!/^[1-9][0-9]{0,15}$/.test(dialog.id)||BigInt(dialog.id)>=2n**52n||dialog.id===saved.chat||(!existing&&data.members.some(m=>m.id===dialog.id))){
   tell(t('Введите уникальный Telegram ID личного чата','Enter a unique private Telegram ID','请输入唯一的个人 Telegram ID'));return;
  }
  if(!revoke&&!fields.some(f=>dialog[f])){tell(t('Выберите права','Select permissions','请选择权限'));return}
  wait(true);
  try{
   const updated=checked(await owner.workspace(path,ctl.signal,{revision:data.revision,channel:data.channel,member:revoke?{...empty,id:dialog.id}:dialog,revoke}),saved.revision);
   if(updated.revision!==data.revision+1)throw Error();
   set(updated);edit(undefined);filter(dialog.id);go(0);
   tell(revoke?t('Доступ отозван','Access revoked','访问已撤销'):t('Права сохранены','Permissions saved','权限已保存'));
  }catch{tell(conflict)}finally{wait(false)}
 }
 const query=t('Поиск по Telegram ID','Search by Telegram ID','按 Telegram ID 搜索');
 return <Card className="support-tool-card operations-fields" data-command-staff>
  <header><h3><Users size={17}/>{t('Доступ сотрудников','Staff access','员工访问权限')}</h3>
   <Button size="sm" variant="outline" disabled={readOnly||active&&!data} onClick={()=>active?open():configure()}><Plus/>{active?t('Добавить','Add','添加'):t('Настроить','Configure','配置')}</Button></header>
  {active&&<>
   <button className="support-setting-row" disabled={readOnly} onClick={configure}><span className="support-symbol"><KeyRound size={16}/></span>
    <span><strong>{t('Основной чат','Primary chat','主聊天')} · {saved.chat}</strong><small>{rights(primary)}</small></span><ChevronRight size={16}/></button>
   <p className="operations-hint">{t('После сохранения настроек бота доступ сотрудникам нужно выдать заново.','Saving bot settings requires granting staff access again.','保存机器人设置后需重新授权员工。')}</p>
   {failed?<Button variant="outline" onClick={()=>refresh(n=>n+1)}>{t('Не удалось прочитать права. Повторить','Permissions unavailable. Retry','权限不可用。重试')}</Button>:!data?<p role="status">{t('Загрузка прав…','Loading permissions…','正在加载权限…')}</p>:<>
    {notice&&!dialog&&<p role="status">{notice}</p>}
    {(data.members.length>4||search)&&<Input nativeInput type="search" aria-label={query} placeholder={query} value={search} onChange={e=>{filter(e.target.value);go(0)}}/>}
    {!found.length&&<p className="support-inline-state">{t('Список пуст','No staff members','暂无员工')}</p>}
    {found.length>50&&<div className="operations-pager"><Button variant="outline" size="sm" disabled={!page} onClick={()=>go(page-50)}>{t('Назад','Previous','上一页')}</Button>
     <span>{page+1}–{Math.min(page+50,found.length)} / {found.length}</span>
     <Button size="sm" variant="outline" disabled={page+50>=found.length} onClick={()=>go(page+50)}>{t('Далее','Next','下一页')}</Button></div>}
    {found.slice(page,page+50).map(m=><button key={m.id} className="support-setting-row" onClick={()=>open(m)}><span className="support-symbol"><KeyRound size={16}/></span><span><strong>ID {m.id}</strong><small>{rights(m)}</small></span><ChevronRight size={16}/></button>)}
   </>}
  </>}
  <Dialog open={!!dialog} onOpenChange={v=>{if(!pending&&!v){if(notice===conflict){set(undefined);go(0);refresh(n=>n+1)}edit(undefined);tell('')}}}><DialogPopup className="support-form-popup project-tg-popup">
   <DialogTitle>{t('Права сотрудника','Staff permissions','员工权限')}</DialogTitle>
   <DialogDescription>{t('Только в личном чате с ботом этого проекта.','Only in private chat with this project bot.','仅限与本项目机器人的私聊。')}</DialogDescription>
   {dialog&&<form onSubmit={e=>{e.preventDefault();void save()}}>
    <label>Telegram ID<Input nativeInput inputMode="numeric" maxLength={16} value={dialog.id} disabled={readOnly||existing||pending} onChange={e=>edit({...dialog,id:e.target.value})}/></label>
    <fieldset disabled={readOnly||pending}>{fields.map(f=><label className="support-check" key={f}><input type="checkbox" disabled={f==='links'&&!saved.links} checked={dialog[f]} onChange={e=>edit({...dialog,[f]:e.target.checked})}/>{labels[f]}</label>)}</fieldset>
    {notice&&<p role="alert">{notice}</p>}
    {notice===conflict?<Button type="button" onClick={()=>{edit(undefined);tell('');go(0);refresh(n=>n+1)}}>{t('Обновить права','Reload permissions','刷新权限')}</Button>:
     <footer>{existing&&fields.some(f=>data?.members.find(m=>m.id===dialog.id)?.[f])&&<Button type="button" variant="outline" disabled={readOnly||pending} onClick={()=>void save(true)}>{t('Отозвать','Revoke','撤销')}</Button>}
     <Button type="submit" disabled={readOnly||pending}>{t('Сохранить','Save','保存')}</Button></footer>}
   </form>}
  </DialogPopup></Dialog>
 </Card>
}
