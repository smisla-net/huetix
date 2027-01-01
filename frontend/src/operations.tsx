import type {Lang} from './i18n';
import {Button} from './registry/ui/button';
import type {Info} from './workspace';
import type {Owner} from './owner';
import {saveDownload, words} from './operations-shared';
import './operations.css';

export {ImportPanel} from './operations-migration';
export {Integration} from './operations-sdk';

import {useEffect,useState,type FormEvent} from 'react';
import {Search} from 'lucide-react';
import {Box,DataRow,Notice,Tabs} from './operator-read-box';
import {OperationsPicker as Picker,useOperation} from './operations-shared';
import {Input} from './registry/ui/input';
import {RateDateField} from './rate-date-field';
import {ProjectField} from './project-picker';
import {orderRail} from './orders-screen';
import type {OrderHistoryPage} from './gateway/orders';
import {formatTime,formatDate} from './owner-time';
import {ownerDefaults} from './owner-time';

type Receipt={at:string;status:number;elapsed_ms:number};
function LocalLookup({lang,owner}: {lang:Lang;owner:Owner}){
 const t=words(lang);
 const today=()=>new Date().toISOString().slice(0,10);
 const [id,setId]=useState(''),[day,setDay]=useState(today);
 const [result,setResult]=useState<'none'|'invalid'|'missing'|'found'>('none');
 const [receipt,show]=useState<Receipt>();
 const {operation,busy,error}=useOperation();
 function lookup(e:FormEvent){
  e.preventDefault();
  if(!/^[0-9a-f]{32}$/.test(id)){setResult('invalid');return}
  setResult('none');
  void operation(async signal=>{
   const {result}=await owner.workspace('diagnostics',signal,{id,day}) as {result:Receipt|null};
   if(signal.aborted)return;
   if(!result){setResult('missing');return}
   if(!Number.isFinite(Date.parse(result.at))||!Number.isInteger(result.status)||!Number.isInteger(result.elapsed_ms))throw Error();
   show(result);setResult('found');
  });
 }
 return <Box title={t('Поиск по ID запроса','Request ID lookup','按请求 ID 查询')}>
  <form className="op-work" onSubmit={lookup}>
   <div className="op-fields operations-lookup">
    <label className="op-field"><span>{t('ID запроса','Request ID','请求 ID')}</span>
     <Input disabled={busy} maxLength={32} value={id} required aria-invalid={result==='invalid'} autoComplete="off" spellCheck={false} placeholder={t('Введите код','Enter ID','输入 ID')} onChange={e=>{setId(e.target.value);setResult('none')}}/>
    </label>
    <div className="op-field"><span>{t('День','Day','日期')} · UTC</span>
     <RateDateField dateOnly disabled={busy} lang={lang} title={t('День','Day','日期')} value={day} onChange={v=>{setDay(v);setResult('none')}}/>
    </div>
   </div>
   <div className="op-actions">
    <Button type="submit" disabled={!id||busy}><Search size={15}/>{t('Найти','Search','搜索')}</Button>
    <Button type="button" variant="ghost" disabled={busy||!id&&day===today()} onClick={()=>{setId('');setDay(today());setResult('none')}}>{t('Очистить','Clear','清空')}</Button>
   </div>
  </form>
  {result==='invalid'&&<Notice error>{t('Введите 32 символа, только 0–9 и a–f.','Use exactly 32 characters, 0–9 and a–f.','请输入 32 个字符，仅限 0–9 和 a–f。')}</Notice>}
  {error&&<Notice error>{t('Журнал временно недоступен.','Could not read the record. Contact the operator.','无法读取记录，请联系运维人员。')}</Notice>}
  {result==='missing'&&<p role="status">{t('Записи нет среди последних 512 ошибок с момента запуска.','No match among the last 512 errors since startup.','启动以来最近的 512 次错误中无匹配记录。')}</p>}
  {result==='found'&&receipt&&<div data-request-result>
   <h4>{t('Сведения о запросе','Request details','请求详情')}</h4>
   <DataRow name={t('Время','Time','时间')+' · UTC'} value={formatDate(receipt.at,lang,true,ownerDefaults)+' '+formatTime(receipt.at,lang,ownerDefaults)}/>
   <DataRow name={t('Результат','Outcome','结果')} value={receipt.status===503?t('Сервис недоступен','Service unavailable','服务不可用')+' · 503':receipt.status?'HTTP '+receipt.status:t('Соединение прервано','Connection aborted','连接中断')}/>
   <DataRow name={t('Длительность','Duration','耗时')} value={receipt.elapsed_ms+t(' мс',' ms',' 毫秒')}/>
  </div>}
 </Box>;
}

function Report({lang,body,name}:{lang:Lang;body:object;name:string}){
 const t=words(lang),[preview,show]=useState(false);
 const json=JSON.stringify(body,null,2);
 return <><div className="op-actions">
  <Button variant="outline" aria-expanded={preview} onClick={()=>show(!preview)}>{preview?t('Скрыть JSON','Hide JSON','隐藏 JSON'):t('Посмотреть JSON','Preview JSON','预览 JSON')}</Button>
  <Button onClick={()=>saveDownload('huetix-'+name+'.json',json,'application/json')}>{t('Скачать JSON','Download JSON','下载 JSON')}</Button>
 </div>{preview&&<pre className="op-code operations-json">{json}</pre>}</>;
}

function InvoiceDiagnostics({lang,owner}:{lang:Lang;owner:Owner}){
 const t=words(lang),session=owner.getSnapshot();
 const directory=session.kind==='authenticated'&&session.directory.kind==='ready'?session.directory:undefined;
 const projects=directory?.items.filter(project=>project.state==='active')??[];
 const selected=projects.find(p=>p.id===directory?.selected);
 const [history,setHistory]=useState<OrderHistoryPage>();
 const [trade,choose]=useState(''),[cursor,next]=useState<string>(),[failed,fail]=useState(false);
 useEffect(()=>{
  setHistory(undefined);fail(false);
  const signal=new AbortController();
  if(selected)void owner.list(selected.id,cursor,signal.signal).then(page=>{
   if(!signal.signal.aborted){choose('');setHistory(page)}
  }).catch(()=>{if(!signal.signal.aborted)fail(true)});
  return()=>signal.abort();
 },[owner,selected?.id,cursor]);
 const items=history?.orders.filter(row=>row.projectID===selected?.id)??[];
 const invoice=items.find(row=>row.tradeID===trade)??items[0];
 return <Box title={t('Сведения о счёте','Invoice details','账单详情')}>
  {projects.length?<div className="op-fields">
   <ProjectField lang={lang} projects={projects} value={selected?.id??''} onChange={id=>{next(undefined);owner.selectProject(id)}}/>
   {invoice&&<Picker label={t('Счёт','Invoice','账单')} value={invoice.tradeID} options={items.map(i=>({value:i.tradeID,label:i.externalOrderID||i.tradeID}))} onChange={choose}/>}
  </div>:<p className="op-empty">{t('Нет проектов','No projects','没有项目')}</p>}
  {failed&&<Notice error>{t('Счета недоступны','Invoices unavailable','账单不可用')}</Notice>}
  {history&&!invoice&&<p className="op-empty">{t('В проекте нет счетов','No invoices for this project','该项目没有账单')}</p>}
  {invoice&&<>
   <DataRow name={t('Способ оплаты','Payment method','支付方式')} value={orderRail(invoice).coin+' · '+orderRail(invoice).network.toUpperCase()}/>
   <DataRow name={t('Статус счёта','Invoice status','账单状态')} value={invoice.payment}/>
   <DataRow name={t('Вебхук','Webhook','回调')} value={invoice.delivery}/>
   <Report key={invoice.tradeID} lang={lang} name="invoice" body={{kind:'invoice',...orderRail(invoice),status:invoice.payment,delivery:invoice.delivery}}/>
  </>}
  {(cursor||history?.nextCursor)&&<div className="op-actions">
   {cursor&&<Button variant="outline" onClick={()=>next(undefined)}>{t('В начало','First page','首页')}</Button>}
   {history?.nextCursor&&<Button variant="outline" onClick={()=>next(history.nextCursor!)}>{t('Далее','Next','下一页')}</Button>}
  </div>}
 </Box>;
}

function InstallationReport({lang,info}:{lang:Lang;info:Info}){
 const t=words(lang);
 const checks=[[t('Админка','Admin','管理后台'),info.admin],
  [t('Оплата','Checkout','收银台'),info.checkout],
  ['PostgreSQL',new Date(info.time).toLocaleString(lang)],
  [t('Проекты','Projects','项目'),info.projects],
  [t('Заказы','Orders','订单'),info.orders],
  [t('Оплачено','Paid','已付款'),info.paid],
  ...Object.entries(info.sources).map(([name,item])=>[name.toUpperCase(),item.configured?item.state:t('Не настроено','Missing','未设置')])];
 return <Box title={t('Состояние установки','Instance status','实例状态')}>
  {checks.map(([name,value])=><DataRow key={name} name={name} value={value}/>)}
  <Report lang={lang} name="instance" body={{kind:'instance',projects:info.projects,orders:info.orders,paid:info.paid,time:info.time,sources:Object.entries(info.sources).map(([network,item])=>({network,configured:item.configured,state:item.state}))}}/>
  <Button variant="outline" onClick={()=>saveDownload('huetix-diagnostics.txt',checks.map(row=>row.join(' · ')).join('\n'),'text/plain')}>
   {t('Скачать отчёт','Download report','下载报告')}
  </Button>
 </Box>;
}

export function Diagnostics({owner,lang,info}: {lang:Lang;owner:Owner;info:Info}){
 const t=words(lang);
 const [view,setView]=useState<'request'|'instance'|'invoice'>('request');
 return <section className="op-work operations-tools" data-workspace="diagnostics" data-ready="true">
  <h2>{t('Диагностика','Diagnostics','诊断')}</h2>
  <Tabs label={t('Область','Scope','类型')} value={view} onChange={setView} options={[
   {value:'request',label:t('Запрос','Request','请求')},
   {value:'instance',label:t('Установка','Installation','部署')},
   {value:'invoice',label:t('Счёт','Invoice','账单')}
  ]}/>
  {view==='request'?<LocalLookup owner={owner} lang={lang}/>:view==='instance'?<InstallationReport info={info} lang={lang}/>:<InvoiceDiagnostics owner={owner} lang={lang}/>}
 </section>;
}
