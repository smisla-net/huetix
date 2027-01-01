import {useEffect,useLayoutEffect,useMemo,useRef,useState} from 'react';
import {ArrowLeft,Download} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Box,Notice,Tabs} from './operator-read-box';
import {FinancialDays,closedReportRange,defaultFinancialDays,type DayRange} from './financial-days';
import coinIcons from './coin-icons';
import type {Owner,OwnerSessionView} from './owner';
import {DataStateScreen} from './data-state-screen';
import {ProjectField,pickerLabels} from './project-picker';
import type {Lang} from './i18n';
import type {OwnerProject} from './owner-cookie/transport.ts';
import type {AnalyticsRange} from './gateway/checkout-analytics-report.ts';
import {issuedRows,issuedStatusCSV,originalCurrencyCSVName,type OriginalCurrencyReport} from './gateway/original-currency-report.ts';
import {nativeReportCSVName,type FinancialReportLease} from './financial-report-wire';
import {ProjectCheckoutTrend} from './checkout-report-trend';
import {FinancialOverview} from './financial-overview';

type Kind='fiat'|'native';
type View=Readonly<{kind:'fiat';report:OriginalCurrencyReport}>|Readonly<{kind:'native';report:Awaited<ReturnType<FinancialReportLease['native']>>}>;
type Open=Readonly<{view:View;lease:FinancialReportLease;range:AnalyticsRange}>;
type State='loading'|'ready'|'unavailable'|'window-too-large';
const title=(lang:Lang)=>(r:string,e:string,z:string)=>lang==='ru'?r:lang==='en'?e:z;
export const financialReportTitle=(lang:Lang)=>title(lang)('Финансовый отчёт','Financial report','财务报告');
const statusKeys=['waiting','expired','cancelled','booked_verified','paid_without_verified_effect'] as const;
function save(name:string,body:string,type:string){
 const url=URL.createObjectURL(new Blob([body],{type}));
 try{
  const a=document.createElement('a');a.href=url;a.download=name;a.click();
 }finally{window.setTimeout(()=>URL.revokeObjectURL(url),1000)}
}
function totals(view:View){
 return view.kind==='fiat'?view.report.rows.map(x=>({key:x.currency,asset:x.currency,network:undefined,issued:x.invoiced.count,amount:x.invoiced.amount,booked:x.booked.count,paid:x.booked.amount})):
  view.report.totals.map(x=>({key:x.method,asset:x.asset==='GRAM'?'TON':x.asset,network:({bsc:'BNB Smart Chain',ethereum:'Ethereum',ton:'TON',tron:'TRON',btc:'Bitcoin',ltc:'Litecoin'} as const)[x.network],issued:x.invoice_count,amount:x.invoiced_amount,booked:x.payment_count,paid:x.paid_amount}));
}
export function FinancialReport({owner,project,lang}:{owner:Owner;project:OwnerProject;lang:Lang}){
 const t=title(lang),today=new Date().toISOString().slice(0,10);
 const [dates,setDates]=useState<DayRange>(()=>defaultFinancialDays(today)),[kind,setKind]=useState<Kind>('fiat'),[retry,setRetry]=useState(0);
 const [state,setState]=useState<State>('loading'),[checked,setChecked]=useState<Open>();
 const [section,setSection]=useState<'financial'|'overview'>('overview');
 const [settled,setSettled]=useState<{range:AnalyticsRange;kind:Kind}>();
 const [review,setReview]=useState(false),[exportError,setExportError]=useState<'window-too-large'|'unavailable'>(),[exportBusy,setExportBusy]=useState(false);
 const active=useRef<AbortController|undefined>(undefined);
 const range=useMemo(()=>closedReportRange(dates,today),[dates,today]);
 const withdraw=()=>{active.current?.abort();active.current=undefined};
 useLayoutEffect(()=>withdraw,[]);
 useEffect(()=>{
  const lease=owner.financialReportLease(project.id);
  const ctl=new AbortController(),signal=ctl.signal;
  active.current?.abort();active.current=undefined;
  setChecked(undefined);setExportBusy(false);setExportError(undefined);setReview(false);
  if(section!=='financial')return ()=>ctl.abort();
  if(!lease||!range){setState('unavailable');return ()=>ctl.abort()}
  setState('loading');
  const finish=(view:View)=>{if(!signal.aborted&&lease.current()){setChecked({view,lease,range});setSettled({range,kind});setState('ready')}};
  const stop=(cause:State)=>{if(!signal.aborted){setSettled({range,kind});setState(cause)}};
  if(kind==='fiat'){
   void lease.original(range,signal).then(result=>{
    if(result.kind==='window-too-large')stop('window-too-large');
    else finish({kind,report:result.report});
   },()=>stop('unavailable'));
  }else void lease.native(range,signal).then(report=>finish({kind,report}),()=>stop('unavailable'));
  return ()=>{ctl.abort();active.current?.abort();active.current=undefined};
 },[owner,project.id,range,kind,retry,section]);
 const source=checked?.lease.current()&&checked.lease.projectID===project.id&&checked.range===range&&checked.view.kind===kind?checked:undefined;
 const rows=source?totals(source.view):[];
 const fiat=source?.view.kind==='fiat'?source.view.report:undefined;
 const issued=fiat?issuedRows(fiat,review):[];
 const blocked=t('Доступ к отчёту закрыт','Report access denied','无权访问报告');
 const unavailable=t('Отчёт пока недоступен','Report unavailable','报告暂不可用');
 const tooLarge=t('Слишком много счетов. Выберите меньший период.','Too many invoices. Select a shorter period.','账单过多，请缩短时间范围。');
 const launch=async(format:'csv'|'json'|'status')=>{
   if(owner.guest)return;
  if(!source||active.current)return;
  const ctl=new AbortController(),signal=ctl.signal,scope=source.lease;
  active.current=ctl;setExportBusy(true);setExportError(undefined);
  const live=()=>active.current===ctl&&!signal.aborted&&scope.current();
  try{
   if(format!=='csv'&&(!await scope.confirmExport(signal)||!live()))throw Error('access');
   if(format==='json'){
    save('huetix-'+scope.projectID+'-'+source.view.kind+'-'+source.range.from+'.json',
     JSON.stringify({project:scope.projectID,range:source.range,group:source.view.kind,snapshot:source.view.report},null,2),'application/json');
    return;
   }
   if(format==='status'){
    if(source.view.kind!=='fiat')throw Error('scope');
    const data=issuedStatusCSV(source.view.report,scope.projectID,review);
    if(live())save(data.fileName,data.body,'text/csv;charset=utf-8');
    return;
   }
   if(source.view.kind==='fiat'){
    const data=await scope.originalCSV(source.range,signal);
    if(!live())return;
    if(data.kind==='window-too-large'){setExportError('window-too-large');return}
    save(originalCurrencyCSVName,data.csv,'text/csv;charset=utf-8');
   }else{
    const csv=await scope.nativeCSV(source.range,signal);
    if(live())save(nativeReportCSVName,csv,'text/csv;charset=utf-8');
   }
  }catch{if(active.current===ctl&&!signal.aborted)setExportError('unavailable')}
  finally{if(active.current===ctl){active.current=undefined;setExportBusy(false)}}
 };
 const rowTitles=[t('Ожидают','Waiting','等待'),t('Истекли','Expired','过期'),t('Отменены','Cancelled','取消'),t('Зачислены','Booked','入账'),t('Оплачены без зачисления','Paid without proof','已付待核实')];
 const text=(s:string)=>lang==='ru'?s.replace('.',','):s;
 const precision=Math.max(0,...rows.map(row=>Math.max(row.amount.length,row.paid.length)));
 return <div className="op-work">
  <Tabs label={t('Раздел отчёта','Report section','报告范围')} value={section} onChange={value=>{if(value!==section){withdraw();setSettled(undefined);setSection(value)}}}
   options={[{value:'overview',label:t('Обзор','Overview','概览')},{value:'financial',label:financialReportTitle(lang)}]}/>
  {section==='overview'?<FinancialOverview owner={owner} projectID={project.id} projectName={project.name} lang={lang}/>:<>
  <Box title={financialReportTitle(lang)}><FinancialDays lang={lang} today={today} value={dates} onChange={value=>{withdraw();setDates(value)}}/></Box>
  <Box title={t('Итоги по валютам','Totals by currency','按币种汇总')}>
   <Tabs label={t('Единицы отчёта','Report units','报告单位')} value={kind} onChange={value=>{if(value!==kind){withdraw();setKind(value)}}}
    options={[{value:'fiat',label:t('Исходная валюта','Invoice currency','账单币种')},{value:'native',label:t('Монета и сеть','Asset and network','币种和网络')}]}/>
   {!source?<><p className="op-empty" role="status">{state==='loading'?t('Загрузка…','Loading…','正在加载…'):
    state==='window-too-large'?tooLarge:state==='unavailable'?unavailable:blocked}</p>
    {state==='unavailable'&&<Button variant="outline" onClick={()=>setRetry(n=>n+1)}>{t('Повторить','Retry','重试')}</Button>}</>:<>
    <div className="hx-financial" data-wide={precision>11}>
     {rows.length>0&&<div className="hx-financial-head"><span>{kind==='fiat'?t('Валюта','Currency','币种'):t('Монета','Asset','币种')}</span><span>{t('Выставлено','Issued','已开账单')}</span><span>{t('Оплачено','Paid','已付')}</span></div>}
     {rows.map(row=><div className="hx-financial-row" key={row.key}>
      <div>{row.network&&<img className="order-coin" src={coinIcons[row.asset]} width={20} height={20} alt=""/>}<span>{row.asset}{row.network&&<small>{row.network}</small>}</span></div>
      <div><span>{text(row.amount)}</span><small>{t('Счета','Invoices','账单')} · {row.issued}</small></div>
      <div><strong>{text(row.paid)}</strong><small>{t('Оплаты','Payments','付款')} · {row.booked}</small></div>
     </div>)}
    </div>
    {!rows.length&&<p className="op-empty">{t('Нет данных за период','No data for period','此期间没有数据')}</p>}
    <div className="op-actions"><Button size="sm" variant="outline" disabled={!!owner.guest||!rows.length||exportBusy} onClick={()=>void launch('csv')}><Download size={14}/>CSV</Button><Button size="sm" variant="outline" disabled={!!owner.guest||!rows.length||exportBusy} onClick={()=>void launch('json')}><Download size={14}/>JSON</Button></div>
    {exportError&&<Notice error>{exportError==='window-too-large'?tooLarge:unavailable}</Notice>}
   </>}
  </Box>
  {fiat&&<Box title={t('Счета, выданные за период','Issued in the period','期间签发的账单')}
   action={<Button size="sm" variant="outline" disabled={!!owner.guest||!issued.length||exportBusy} onClick={()=>void launch('status')}><Download size={14}/>CSV</Button>}>
    <div className="op-row"><span>{t('Требуют сверки','Needs review','需要核对')}</span><Button type="button" role="switch" aria-checked={review} aria-label={t('Требуют сверки','Needs review','需要核对')} className="op-switch" variant="outline" disabled={exportBusy} onClick={()=>setReview(v=>!v)}><span/></Button></div>
    <div className="hx-transfer-states"><div aria-hidden="true"><strong>{t('Валюта','Currency','币种')}</strong>{rowTitles.map(label=><span key={label}>{label}</span>)}</div>
      {issued.map(row=><div key={row.currency}><strong>{row.currency}</strong>{statusKeys.map((key,i)=><span key={key} data-title={rowTitles[i]} data-alert={i===4&&row.statuses[key]>0}>{row.statuses[key]}</span>)}</div>)}
    </div>
    {!issued.length&&<p className="op-empty">{t('Нет подходящих счетов','No matching invoices','没有相符的账单')}</p>}
  </Box>}
  {settled?.range===range&&settled?.kind===kind&&state!=='loading'&&<Box><ProjectCheckoutTrend owner={owner} projectID={project.id} page="report" lang={lang} dates={dates} today={today}/></Box>}
  </>}
 </div>;
}

// The approved Financial report subsection belongs to one real selected project.
export function ProjectFinancialReport({owner,session,lang}:{owner:Owner;session:Extract<OwnerSessionView,{kind:'authenticated'}>;lang:Lang}){
 const directory=session.directory;
 if(directory.kind!=='ready')return <DataStateScreen screen="projects" state={directory.kind==='loading'?'loading':'error'} lang={lang} onReady={owner.retryProjects}/>;
 const projects=directory.items.filter(item=>item.state==='active');
 const selected=projects.find(project=>project.id===directory.selected);
 if(!selected)return <div className="op-work">
  <Box title={financialReportTitle(lang)}>
   {projects.length?<ProjectField projects={projects} value="" lang={lang} onChange={owner.selectProject}/>:<p role="status" className="op-empty">{pickerLabels[lang].noProjects}</p>}
  </Box>
 </div>;
 return <section className="project-context-page" data-project-view="report" data-project-id={selected.id} aria-labelledby="project-context-heading">
  <header className="project-context-header">
   <button type="button" className="project-context-back" data-project-back onClick={()=>{location.hash='#/projects'}}><ArrowLeft size={19}/><span>{selected.name}</span></button>
   <h1 id="project-context-heading" className="sr-only">{selected.name}</h1>
  </header>
  <div className="project-context-pane"><div className="project-report-view"><FinancialReport key={selected.id} owner={owner} project={selected} lang={lang}/></div></div>
 </section>;
}
