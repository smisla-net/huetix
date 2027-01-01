import {useEffect,useRef,useState} from 'react';
import {formatStamp} from './owner-time';
import {currentZoneLabel} from './clock-preferences';
import type {Owner} from './owner';
import {Monitor,Smartphone,ShieldCheck,LogOut,RefreshCw,TriangleAlert,CheckCircle2} from 'lucide-react';
import {Card} from './registry/ui/card';
import {Button} from './registry/ui/button';
import {Dialog,DialogPopup,DialogTitle,DialogDescription,DialogHeader,DialogFooter} from './registry/ui/dialog';
import type {Lang} from './i18n';
type ActiveSession={id:string;device:string;ip:string;mobile:boolean;created:string;seen:string;current:boolean};
type Status='loading'|'ready'|'error'|'denied';

function readSessions(raw:unknown):ActiveSession[]{
 const rows=(raw as {sessions?:ActiveSession[]})?.sessions;
 if(!Array.isArray(rows)||!rows.length||rows.length>64||
  rows.some((row,i)=>!row||row.current!==(i===0)||typeof row.id!=='string'||
   (row.current?row.id!=='current':!/^[a-f0-9]{64}$/.test(row.id))||
   typeof row.device!=='string'||typeof row.mobile!=='boolean'||typeof row.ip!=='string'||
   !Number.isFinite(Date.parse(row.created))||!Number.isFinite(Date.parse(row.seen)))||
  new Set(rows.map(r=>r.id)).size!==rows.length)throw Error('invalid session list');
 return rows;
}

export function SessionPanel({owner,lang}:{owner:Owner;lang:Lang}){
 const t=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
 const [rows,setRows]=useState<ActiveSession[]>([]),[state,setState]=useState<Status>('loading');
 const [target,setTarget]=useState<string|null>(null),[notice,setNotice]=useState('');
 const [unconfirmed,setUnconfirmed]=useState(false),[busy,setBusy]=useState(false);
 const [expanded,setExpanded]=useState(false);
 const request=useRef<AbortController>(null);
 const others=rows.filter(x=>!x.current),readable=state==='ready',locked=busy||unconfirmed;
 const fmt=(value:string)=>formatStamp(value,lang);
 useEffect(()=>{
  void load();
  return()=>{request.current?.abort();request.current=null};
 },[owner]);
 async function load(end?:string[],message=''){
  if(request.current)return;
  const active=new AbortController();
  request.current=active;
  setBusy(true);
  try{
   // The guest API confirms only the current browser. No owner session data
   // or connection metadata is available on the public origin.
   if(owner.guest){
    setRows([{id:'current',current:true,device:'',mobile:matchMedia('(pointer: coarse)').matches,ip:'',created:'',seen:''}]);
    setState('ready');
    return;
   }
   const reply=await owner.workspace('sessions',active.signal,end?{end}:undefined);
   if(active.signal.aborted)return;
   const next=readSessions(reply);
   if(end&&next.some(row=>end.includes(row.id)))throw Error('session still active');
   setRows(next);setState('ready');setUnconfirmed(false);setNotice(message);
  }catch{
   if(active.signal.aborted)return;
   if(end){
    setUnconfirmed(true);setNotice(t('Завершение не подтверждено','Revocation not confirmed','结束操作未确认'));
   }else{
    setRows([]);setState(owner.getSnapshot().kind==='authenticated'?'error':'denied');
   }
  }finally{
   if(request.current===active){request.current=null;setBusy(false)}
  }
 }
 function end(id:string){
  if(locked||!readable||id==='current')return;
  const selected=others.filter(row=>id==='all'||row.id===id).map(row=>row.id);
  setTarget(null);
  if(selected.length)void load(selected,id==='all'?t('Другие сессии завершены','Other sessions ended','其他会话已结束'):t('Сессия завершена','Session ended','会话已结束'));
 }
 function refresh(){void load(undefined,t("Список обновлён","List refreshed","列表已刷新"))}
 return <Card className="project-security-session-panel" data-session-state={state}><header className="project-security-session-heading"><div><h2>{t('Активные сессии','Active sessions','活动会话')}</h2>{readable&&<span className="project-security-session-count">{rows.length}</span>}</div><Button size="icon-sm" variant="ghost" title={t('Обновить','Refresh','刷新')} aria-label={t('Обновить','Refresh','刷新')} disabled={!!owner.guest||busy||state==='denied'} onClick={refresh}><RefreshCw size={16}/></Button></header>
 {!readable?<div className="project-security-session-empty" role="status"><TriangleAlert size={21}/><strong>{state==='loading'?t('Загрузка…','Loading…','加载中…'):state==='denied'?t('Нет доступа','Access denied','无权访问'):t('Не удалось загрузить сессии','Unable to load sessions','无法加载会话')}</strong>{state==='error'&&<Button variant="outline" size="sm" onClick={refresh}>{t('Повторить','Retry','重试')}</Button>}</div>:<>
 <div className="project-security-session-list" id="owner-session-list">{(expanded?rows:rows.slice(0,3)).map(r=>{const Icon=r.mobile?Smartphone:Monitor;return <article className="project-security-session-row" key={r.id} data-session-id={r.id}><div className="project-security-session-device"><span className="project-security-device-icon"><Icon size={20}/></span><div><strong>{owner.guest?t('Этот браузер','This browser','当前浏览器'):r.device||'—'}</strong><code title={t('Адрес подключения к серверу. Через прокси здесь отображается его адрес.','Server peer address. Behind a proxy this is the proxy address.','服务器连接地址。在代理后显示代理地址。')}>{r.ip||'—'}</code></div></div><dl><div><dt>{t('Вход','Signed in','登录时间')}</dt><dd>{r.created?<time dateTime={r.created}>{fmt(r.created)}</time>:'—'}</dd></div><div><dt>{t('Активность','Last active','最后活动')}</dt><dd>{r.seen?<time dateTime={r.seen}>{fmt(r.seen)}</time>:'—'}</dd></div></dl><div className="sessions-session-action" data-session-action>{r.current?<span className="project-security-current-session"><ShieldCheck size={15}/>{t('Текущая','Current','当前')}</span>:<Button variant="outline" size="sm" data-end-session={r.id} disabled={locked} onClick={()=>setTarget(r.id)}><LogOut size={14}/>{t('Завершить','End session','结束')}</Button>}</div></article>})}</div>
 <footer className="project-security-session-footer"><span>{currentZoneLabel()}</span>{rows.length>3&&<Button variant="ghost" size="sm" aria-controls="owner-session-list" aria-expanded={expanded} onClick={()=>setExpanded(!expanded)}>{expanded?t('Свернуть','Show fewer','收起'):t('Показать ещё','Show more','显示更多')+' · '+(rows.length-3)}</Button>}{others.length>0?<Button variant="outline" size="sm" data-end-other-sessions disabled={locked} onClick={()=>setTarget('all')}>{t('Завершить остальные','End other sessions','结束其他会话')}</Button>:owner.guest?null:<span>{t('Других активных сессий нет','No other active sessions','没有其他活动会话')}</span>}</footer></>}
 {notice&&<div className={'project-security-session-notice'+(unconfirmed?' warning':'')} role="status">{unconfirmed?<TriangleAlert size={16}/>:<CheckCircle2 size={16}/>}<span>{notice}</span>{unconfirmed&&<Button size="sm" variant="outline" onClick={refresh}>{t('Проверить список','Refresh list','刷新列表')}</Button>}</div>}
 <Dialog open={target!==null} onOpenChange={open=>{if(!open)setTarget(null)}}><DialogPopup className="session-confirm" closeProps={{'aria-label':t('Закрыть','Close','关闭')}}><DialogHeader><DialogTitle>{target==='all'?t('Завершить остальные сессии?','End other sessions?','结束其他会话？'):t('Завершить сессию?','End this session?','结束此会话？')}</DialogTitle><DialogDescription>{target&&target!=='all'&&<><strong>{others.find(row=>row.id===target)?.device}</strong><br/></>}{t("Текущая сессия останется активной.","Your current session stays active.","当前会话保持活动。")}</DialogDescription></DialogHeader><DialogFooter variant="bare"><Button variant="outline" onClick={()=>setTarget(null)}>{t('Отмена','Cancel','取消')}</Button><Button onClick={()=>target&&end(target)} data-confirm-session>{t('Завершить','End','结束')}</Button></DialogFooter></DialogPopup></Dialog>
 </Card>
}
