import {useEffect,useState} from 'react';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import {ChoiceSelect} from './choice-select';
import {ProjectPicker} from './project-picker';
import {Status,decimalText} from './orders-screen';
import {formatStamp} from './owner-time';
import {isInvoiceMethod} from './ordinary-invoice-wire';
import {translate} from './project-config';
import {createInvoiceHash,ordinaryOwnerPage,type Owner} from './owner';
import type {Lang} from './i18n';

// The marker only carries a project ID and supported locale for a one-shot view transition.
// Owner selection and API admission remain separate from navigation state.
const marker='huetixCommandPreviewProject';
export function commandPreviewRequested(projectID?:string|null){
 return !!projectID&&history.state?.[marker]?.project===projectID;
}
export function requestedCommandLanguage(projectID:string, fallback:Lang):Lang{
 const language=history.state?.[marker]?.lang;
 return commandPreviewRequested(projectID)&&(language==='ru'||language==='en'||language==='zh-Hans')?language:fallback;
}
export function clearCommandPreviewRequest(projectID:string){
 if(commandPreviewRequested(projectID)){
  const state={...history.state};
  delete state[marker];
  history.replaceState(state,'');
 }
}

const states=['waiting','paid','expired','cancelled'] as const;
type State=typeof states[number];
type Row={project:string;trade:string;external:string;original:string;currency:string;state:State;method:string;at:string};
type Counts={total:number;waiting:number;paid:number;expired:number;cancelled:number};
type Result={rows:Row[];total:number;counts?:Counts};
function count(value:unknown):value is number{
 return typeof value==='number'&&Number.isSafeInteger(value)&&value>=0;
}
function readResult(raw:unknown,projectID:string,wantCounts:boolean):Result{
 const data=raw as {orders:Row[];total:number;counts?:Counts};
 if(!data||!count(data.total)||!Array.isArray(data.orders)||data.orders.length>6||data.total<data.orders.length||
 data.orders.some(row=>!row||row.project!==projectID||typeof row.trade!=='string'||!/^[A-Za-z0-9]{18}$/.test(row.trade)||
 typeof row.external!=='string'||row.external.length>128||typeof row.original!=='string'||row.original.length>96||
 !/^(0|[1-9]\d*)(\.\d+)?$/.test(row.original)||typeof row.currency!=='string'||!/^[A-Z]{3}$/.test(row.currency)||
 !states.includes(row.state)||!isInvoiceMethod(row.method)||typeof row.at!=='string'||!Number.isFinite(Date.parse(row.at))))throw Error('order_preview');
 if(wantCounts){
  const c=data.counts;
  if(!c||!count(c.total)||c.total!==data.total||!states.every(s=>count(c[s]))||
   c.total!==states.reduce((sum,s)=>sum+c[s],0))throw Error('order_preview_counts');
 }
 return {rows:data.orders,total:data.total,counts:wantCounts?data.counts:undefined};
}

export function ProjectCommandPreview({owner,projectID,lang,links,close}:{owner:Owner;projectID:string;lang:Lang;links:boolean;close:()=>void}){
 const t=translate(lang);
 const session=owner.getSnapshot();
 const directory=session.kind==='authenticated'&&session.directory.kind==='ready'?session.directory:undefined;
 const projects=directory?.items.filter(item=>item.state==='active')??[];
 const project=projects.find(item=>item.id===projectID);
 const [view,setView]=useState<'menu'|'orders'|'stats'>('menu');
 const [search,query]=useState('');
 const [filter,setFilter]=useState<State|''>('');
 const [page,setPage]=useState(0),[attempt,retry]=useState(0);
 const [reading,setReading]=useState<{key:string;result?:Result;error?:boolean}>();
 const today=new Date().toISOString().slice(0,10);
 const key=[projectID,view,search,filter,page,attempt,today].join('|');
 const valid=!!project&&directory?.selected===projectID&&ordinaryOwnerPage();
 useEffect(()=>{
  if(!valid||view==='menu')return;
  const ctl=new AbortController();
  const isStats=view==='stats';
  const request=isStats?{project:projectID,from:today,to:today,include_counts:true}:
   {project:projectID,state:filter,query:search.trim(),offset:page*6};
  const timer=setTimeout(()=>{
   void owner.workspace('order-index',ctl.signal,request).then(raw=>{
    if(ctl.signal.aborted||owner.getSnapshot()!==session)return;
    setReading({key,result:readResult(raw,projectID,isStats)});
   }).catch(()=>{if(!ctl.signal.aborted&&owner.getSnapshot()===session)setReading({key,error:true})});
  },view==='orders'&&search?200:0);
  return ()=>{clearTimeout(timer);ctl.abort()};
 },[owner,key,valid,session,view,projectID,search,filter,page,today]);
 if(!valid)return <p role="status">{t('Проект недоступен','Project unavailable','项目不可用')}</p>;
 const live=()=>owner.getSnapshot()===session&&ordinaryOwnerPage();
 const data=reading?.key===key?reading:undefined;
 const opts=[{value:'',label:t('Все статусы','All statuses','所有状态')},
  {value:'waiting',label:t('Ожидает оплаты','Awaiting payment','等待付款')},
  {value:'paid',label:t('Оплачен','Paid','已付款')},
  {value:'expired',label:t('Истёк','Expired','已过期')},
  {value:'cancelled',label:t('Отменён','Cancelled','已取消')}];
 return <section className="operations-flow" data-command-preview={view}>
  <label>{t('Проект','Project','项目')}</label>
  <ProjectPicker projects={projects} value={projectID} lang={lang} onChange={id=>{
   if(!live()||id===projectID||!projects.some(item=>item.id===id))return;
   history.replaceState({...history.state,[marker]:{project:id,lang}},'');
   owner.selectProject(id);
  }}/>
  <p className="operations-hint">{t('Предпросмотр команд в кабинете. Данные выбранного проекта загружаются из Huetix. Сообщения в Telegram не отправляются.','Command preview in the admin console. Data comes from Huetix for the selected project. No Telegram messages are sent.','管理后台的指令预览。数据来自 Huetix 所选项目。不发送 Telegram 消息。')}</p>
  <div className="support-actions">
   <Button size="sm" variant={view==='orders'?'default':'outline'} onClick={()=>setView('orders')}>/orders</Button>
   <Button size="sm" variant={view==='stats'?'default':'outline'} onClick={()=>setView('stats')}>/stats</Button>
   {links&&session.kind==='authenticated'&&session.canCreatePayment&&
    <Button size="sm" variant="outline" onClick={()=>{if(live())window.location.hash=createInvoiceHash}}>/link</Button>}
  </div>
  {view==='orders'&&<>
   <Input nativeInput type="search" value={search} maxLength={128} aria-label={t('Поиск заказа','Search order','搜索订单')}
    placeholder={t('Номер заказа или ID Huetix','Store order number or Huetix ID','商店订单号或 Huetix ID')}
    onChange={e=>{query(e.target.value);setPage(0)}}/>
   <ChoiceSelect lang={lang} label={t('Статус заказа','Order status','订单状态')} value={filter} options={opts}
    onChange={value=>{setFilter(value as State|'');setPage(0)}}/>
  </>}
  {view!=='menu'&&(!data?<p role="status">{t('Загрузка…','Loading…','正在加载…')}</p>:data.error?
   <div role="alert"><p>{t('Не удалось загрузить данные','Could not load data','无法加载数据')}</p>
    <Button type="button" variant="outline" size="sm" onClick={()=>retry(n=>n+1)}>{t('Повторить','Retry','重试')}</Button></div>:
    data.result&&<>
    {view==='orders'&&<>
     {data.result.rows.length===0?<p role="status">{t('Заказы не найдены','No matching orders','未找到订单')}</p>:
      data.result.rows.map(row=><div key={row.trade} className="owner-line" data-command-order={row.trade}>
       <span><strong>{row.trade}</strong><br/>{row.external&&<small>{row.external} · </small>}<small>{formatStamp(row.at,lang)}</small></span>
       <span><strong>{decimalText(row.original)} {row.currency}</strong><br/><Status status={row.state} lang={lang}/></span>
      </div>)}
     {(page>0||data.result.total>6)&&<div className="support-actions">
       <Button variant="outline" size="sm" disabled={page===0} onClick={()=>setPage(n=>n-1)}>{t('Назад','Previous','上一页')}</Button>
       <span>{page*6+1}–{Math.min(page*6+6,data.result.total)} / {data.result.total}</span>
       <Button variant="outline" size="sm" disabled={(page+1)*6>=data.result.total} onClick={()=>setPage(n=>n+1)}>{t('Далее','Next','下一页')}</Button>
     </div>}
    </>}
    {view==='stats'&&data.result.counts&&<div className="operations-flow" data-command-stats>
     <h3>{t('Статистика · сегодня UTC','Statistics · today UTC','统计 · 今天 UTC')}</h3>
     <small>{t('В Telegram команда /stats показывает последние 24 часа.','In Telegram, /stats covers the last 24 hours.','Telegram 中的 /stats 显示过去 24 小时的统计。')}</small>
     <div className="owner-line"><span>{t('Все заказы','All orders','所有订单')}</span><strong>{data.result.counts.total}</strong></div>
     {states.map(state=><div className="owner-line" key={state}><Status status={state} lang={lang}/><strong>{data.result!.counts![state]}</strong></div>)}
    </div>}
   </>)}
  <Button variant="outline" type="button" size="sm" onClick={view==='menu'?close:()=>setView('menu')}>{view==='menu'?t('К проекту','Back to project','返回项目'):t('К командам','Back to commands','返回指令')}</Button>
 </section>;
}
