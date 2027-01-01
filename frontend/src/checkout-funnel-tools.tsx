import {useEffect,useState} from 'react';
import {ArrowLeftRight,Download,RefreshCw} from 'lucide-react';
import {
 checkoutAnalyticsRowsCSV,checkoutAnalyticsSnapshotCSV,compareAnalytics,comparisonCSV,methodLabels,
 precedingRange,reconcileServerCSV,type Analytics,type AnalyticsComparison,type AnalyticsRange,type CheckoutAnalyticsMethod,
} from './gateway/checkout-analytics-report.ts';
import {Button} from './registry/ui/button';
import {Dialog,DialogDescription,DialogPopup,DialogTitle} from './registry/ui/dialog';
import {DataRow,Notice} from './operator-read-box';
import {saveDownload,useOperation} from './operations-shared';
import {translate,type Setup} from './project-config';
import {shiftReportDay} from './financial-day-range';
import type {Lang} from './i18n';
import type {Owner} from './owner';

type Props={
 owner:Owner;api:Setup;projectID:string;lang:Lang;snapshot:Analytics;range:AnalyticsRange;
 method:CheckoutAnalyticsMethod|'';day:string;missingOnly:boolean;hasRows:boolean;onRefresh:()=>void;
};

export function CheckoutFunnelTools(props:Props){
 const {lang}=props,t=translate(lang);
 const [panel,setPanel]=useState<'compare'|'export'>();
 return <div className="op-actions hx-transfer-actions">
  <Button size="sm" variant="outline" disabled={!!props.owner.guest} data-compare onClick={()=>setPanel('compare')}>
   <ArrowLeftRight size={14}/>{t('Сравнить','Compare','对比')}
  </Button>
  <Button size="sm" variant="outline" disabled={!!props.owner.guest} data-export onClick={()=>setPanel('export')}><Download size={14}/>CSV</Button>
  <Dialog open={!!panel} onOpenChange={open=>{if(!open)setPanel(undefined)}}>
   <DialogPopup className="op-dialog hx-report-popup">
    {panel&&<FunnelDialog key={panel} {...props} panel={panel}
     onRefresh={()=>{setPanel(undefined);props.onRefresh()}}/>}
   </DialogPopup>
  </Dialog>
 </div>;
}

function FunnelDialog({owner,api,projectID,lang,snapshot,range,method,day,missingOnly,hasRows,onRefresh,panel}:Props&{panel:'compare'|'export'}){
 const t=translate(lang),{busy,error,operation}=useOperation();
 const [comparison,setComparison]=useState<{report:AnalyticsComparison;previous:Analytics}>();
 const [matches,setMatches]=useState<boolean>();
 const previousRange=precedingRange(range);
 const from=previousRange?.from,to=previousRange?.to;
 const [attempt,retry]=useState(0);
 const [compareFailed,failComparison]=useState(false);
 useEffect(()=>{
  if(panel!=='compare'||!from||!to)return;
  const request=new AbortController();
  const lease=owner.checkoutAnalyticsReportLease(projectID,'project');
  const current=()=>!request.signal.aborted&&api.current()&&lease?.current();
  setComparison(undefined);failComparison(false);
  if(!lease){
   failComparison(true);return;
  }
  void lease.analytics({from,to},request.signal).then(previous=>{
   const report=compareAnalytics(previous,snapshot,projectID,method);
   if(current())setComparison({report,previous});
  }).catch(()=>{if(current())failComparison(true)});
  return ()=>request.abort();
 },[attempt,panel,owner,api,projectID,snapshot,method,from,to]);
 const date=new Intl.DateTimeFormat(lang,{day:'2-digit',month:'2-digit',timeZone:'UTC'});
 const dayLabel=(day:string)=>date.format(new Date(day+'T00:00:00Z'));
 const period=(value:AnalyticsRange)=>dayLabel(value.from)+' – '+dayLabel(shiftReportDay(value.to,-1));
 const rate=(value:number|null,delta=false)=>value===null?'—':
  (delta&&value>0?'+':'')+(value/100).toLocaleString(lang)+(delta?t(' п.п.',' pp',' 个百分点'):'%');

 function run(action:'comparison-csv'|'snapshot'|'filtered'|'reconcile'){
  void operation(async signal=>{
   const lease=owner.checkoutAnalyticsReportLease(projectID,'project');
   const current=()=>!signal.aborted&&api.current()&&lease?.current();
   if(!lease||!current())throw Error('report access');
   if(action==='reconcile'){
    setMatches(undefined);
    const csv=await lease.csv(range,signal);
    const result=reconcileServerCSV(snapshot,projectID,csv);
    if(current())setMatches(result.matches);
    return;
   }
   if(!await lease.confirm(signal)||!current())throw Error('report access');
   const file=action==='snapshot'?checkoutAnalyticsSnapshotCSV(snapshot,'',projectID):
    action==='filtered'?checkoutAnalyticsRowsCSV(snapshot,method,projectID,day,missingOnly):
    comparison?comparisonCSV(comparison.previous,snapshot,projectID,method):undefined;
   if(file&&current())saveDownload(file.fileName,file.body,'text/csv;charset=utf-8');
  });
 }

 return <>
  <DialogTitle>{panel==='compare'?t('Сравнение периодов','Compare periods','期间对比'):t('Выгрузка и сверка','Export and reconcile','导出和核对')}</DialogTitle>
  <DialogDescription className="sr-only">{period(range)} · UTC</DialogDescription>
  {panel==='compare'?<>
   {previousRange&&<div className="hx-report-note">{period(previousRange)} → {period(range)} · UTC</div>}
   {comparison?<><div className="hx-transfer-comparison">
    {[comparison.report.summary,...(!method?comparison.report.rows:[])].map(row=><section key={row.method||'total'}>
     <strong>{row.method?methodLabels[row.method]:t('Итого','Total','合计')}</strong>
     {([
      [t('Зачислено / выдано','Booked / issued','入账 / 签发'),row.booking],
      [t('Вебхук / зачислено','Ack / booked','确认 / 入账'),row.delivery],
     ] as const).map(([label,value])=><div key={label}><span>{label}</span>
      <b>{rate(value.previous)} → {rate(value.current)}</b><span>{rate(value.change,true)}</span>
     </div>)}
    </section>)}
   </div><Button disabled={busy} onClick={()=>run('comparison-csv')}><Download size={14}/>CSV</Button></>:
    !previousRange||compareFailed?<Notice error>{t('Предыдущий период недоступен.','Previous period unavailable.','前一时段暂不可用。')}</Notice>:
    <p role="status">{t('Загрузка…','Loading…','正在加载…')}</p>}
   {compareFailed&&<Button variant="outline" onClick={()=>retry(n=>n+1)}>{t('Повторить','Retry','重试')}</Button>}
  </>:<>
   <DataRow name={t('Все способы','All methods','全部方式')} value={period(range)+' UTC'}/>
   <Button disabled={busy||matches===false} variant="outline" onClick={()=>run('snapshot')}>{t('Полный снимок','Full snapshot','完整快照')}</Button>
   <Button disabled={busy||!hasRows} variant="outline" onClick={()=>run('filtered')}>{t('Отобранные строки','Filtered rows','筛选行')}</Button>
   {matches===false?<Button onClick={onRefresh}><RefreshCw size={14}/>{t('Обновить отчёт','Refresh report','刷新报告')}</Button>:
    <Button disabled={busy} data-reconcile onClick={()=>run('reconcile')}>{t('Сверить с CSV сервера','Check server CSV','核对服务器 CSV')}</Button>}
   {matches===true&&<Notice>{t('Снимки совпадают','Snapshots match','快照一致')}</Notice>}
   {matches===false&&<Notice error>{t('Данные изменились. Обновите отчёт.','Data changed. Refresh the report.','数据已更改，请刷新报告。')}</Notice>}
  </>}
  {busy&&<p role="status">{t('Загрузка…','Loading…','正在加载…')}</p>}
  {error&&<Notice error>{t('Не удалось подтвердить данные отчёта.','Could not verify the report.','无法核实报告数据。')}</Notice>}
 </>;
}
