import {useEffect,useRef,useState} from 'react';
import {Download} from 'lucide-react';
import {closedWeeks,type Audience} from './gateway/audience.ts';
import {reportedAssets as assets,lastWeek,compareCountry,ranked,validWeek,verifiedCountryCSV,type Asset,type Publication,type Selection} from './gateway/country-report.ts';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import {Box,DataRow,Tabs} from './operator-read-box';
import {Button} from './registry/ui/button';
import {OperationsPicker as Picker} from './operations-shared';
import {translate} from './project-config';
import {CheckoutRequestReport} from './checkout-request-report';
import {shiftReportDay} from './financial-day-range';
import './checkout-report-trend.css';

type Lease=NonNullable<ReturnType<Owner['checkoutAnalyticsReportLease']>>;
type Props={owner:Owner;projectID:string;page:'project'|'report';lang:Lang};

function weekLabel(week:string,lang:Lang){
 const date=new Intl.DateTimeFormat(lang,{day:'2-digit',month:'2-digit',timeZone:'UTC'});
 return date.format(new Date(week+'T00:00:00Z'))+' – '+date.format(new Date(shiftReportDay(week,6)+'T00:00:00Z'));
}

export function AudienceReport({owner,projectID,page,lang}:Props){
 const t=translate(lang);
 const [week,setWeek]=useState(()=>closedWeeks()[0]);
 const [loaded,setLoaded]=useState<{report:Audience;lease:Lease}>();
 const [failed,fail]=useState<string>();
 const [attempt,retry]=useState(0);
 useEffect(()=>{
  const request=new AbortController();
  const lease=owner.checkoutAnalyticsReportLease(projectID,page);
  if(!lease){fail(week);return}
  const current=()=>!request.signal.aborted&&lease.current();
  setLoaded(undefined);fail(undefined);
  void lease.audience(week,request.signal).then(result=>{
   if(current())setLoaded({report:result,lease});
  },()=>{if(current())fail(week)});
  return ()=>request.abort();
 },[attempt,owner,page,projectID,week]);
 const shown=loaded?.lease.current()&&loaded.report.week===week?loaded.report:undefined;
 const modeLabels={
  both:t('Страны и устройства','Countries and devices','国家和设备'),
  country:t('Только страны','Countries only','仅国家'),
  device:t('Только устройства','Devices only','仅设备'),
  off:t('Выключен','Off','已关闭'),
 };
 const locationNames=new Intl.DisplayNames([lang],{type:'region'});
 const deviceNames={
  mobile:t('Телефон','Phone','手机'),tablet:t('Планшет','Tablet','平板电脑'),
  desktop:t('Компьютер','Desktop','桌面设备'),unknown:t('Неизвестно','Unknown','未知'),
 };
 const number=new Intl.NumberFormat(lang);
 const state=failed===week?t('Не удалось загрузить опубликованные данные','Published data unavailable','已发布的数据暂不可用'):
  !shown?t('Загрузка…','Loading…','正在加载…'):
  shown.state==='off'?t('На этой неделе данные не собирались','Collection off for this week','该周未采集'):
  shown.state==='unpublished'?t('Неделя не опубликована','Week not published','周报尚未发布'):'';
 return <>
  <Box title={t('Показы страницы оплаты','Checkout page views','付款页展示次数')}>
   <Picker label={t('Неделя · UTC','Week · UTC','完整周 · UTC')} value={week}
    onChange={setWeek} options={closedWeeks().map(value=>({value,label:weekLabel(value,lang)}))}/>
   {shown&&<DataRow name={t('Сбор сейчас','Collection now','当前采集')} value={modeLabels[shown.mode]}/>}
   {state&&<p role={failed===week?'alert':'status'} className="op-empty">{state}</p>}
   {failed===week&&<Button variant="outline" size="sm" onClick={()=>{fail(undefined);retry(n=>n+1)}}>{t('Повторить','Retry','重试')}</Button>}
  </Box>
  {shown?.state==='available'&&<div className="op-grid" data-audience>
   {shown.countries.length>0&&<Box title={t('Страна','Country','国家')}><table className="op-table"><tbody>
    {shown.countries.map(([code,value])=><tr key={code}><td>{code==='unknown'?deviceNames.unknown:locationNames.of(code)??code}</td><td>{number.format(value)}</td></tr>)}
   </tbody></table></Box>}
   {shown.devices.length>0&&<Box title={t('Тип устройства','Device type','设备类型')}><table className="op-table"><tbody>
    {shown.devices.map(([code,value])=><tr key={code}><td>{deviceNames[code]}</td><td>{number.format(value)}</td></tr>)}
   </tbody></table></Box>}
  </div>}
  <CheckoutRequestReport owner={owner} projectID={projectID} lang={lang}/>
 </>;
}

// ISO 3166-1 alpha-2. Names follow the active interface language.
const countries='AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM US UY UZ VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW'.split(' ');
export function CountryReport({owner,projectID,page,lang}:Props){
 const t=translate(lang);
 const [week,setWeek]=useState(()=>lastWeek());
 const [asset,setAsset]=useState<Asset>('USDT');
 const [axis,setAxis]=useState<'country'|'asset'>('country');
 const [metric,setMetric]=useState<'count'|'share'>('count');
 const [country,setCountry]=useState('DE');
 const filter=axis==='country'?country:undefined;
 const share=metric==='share';
 const [result,setResult]=useState<{reports:Publication[];selection:Selection;lease:Lease}>();
 const [failed,fail]=useState(false);
 const [attempt,retry]=useState(0);
 const [exportState,setExport]=useState<'busy'|'error'>();
 const exporting=useRef<AbortController|undefined>(undefined);
 useEffect(()=>{
  const request=new AbortController();
  const lease=owner.checkoutAnalyticsReportLease(projectID,page);
  const selection={week,asset,country:filter};
  setResult(undefined);fail(false);setExport(undefined);
  if(!lease){fail(true);return}
  const current=()=>!request.signal.aborted&&lease.current();
  void compareCountry(lease,week,asset,filter,request.signal,assets).then(reports=>{
   if(current())setResult({reports,selection,lease});
  },()=>{if(current())fail(true)});
  return ()=>{request.abort();exporting.current?.abort();exporting.current=undefined};
 },[asset,attempt,filter,owner,page,projectID,week]);
 const shown=result?.lease.current()&&result.selection.week===week&&result.selection.asset===asset&&result.selection.country===filter?result:undefined;
 const fmt=new Intl.NumberFormat(lang);
 const names=new Intl.DisplayNames([lang],{type:'region'});
 const region=(code:string)=>code==='unknown'?t('Не определена','Unknown','未知'):names.of(code)??code;
 const regionLabel=(code:string)=>(code==='unknown'?'':code+' · ')+region(code);
 const coin=(code:Asset)=>code==='GRAM'?'TON':code;
 const rows=shown?ranked(shown.reports,share):[];
 const status=failed?t('Опубликованные данные недоступны.','Published data is unavailable.','已发布的数据暂不可用。'):
  !shown?t('Загрузка…','Loading…','正在加载…'):
  shown.reports.some(r=>r.state==='off')?t('Сбор выключен.','Collection is off.','收集已关闭。'):
  rows.length?'':
  shown.reports.some(r=>r.state==='unknown')?t('Данные недели недоступны.','Weekly data is unavailable.','周数据暂不可用。'):
  shown.reports.every(r=>r.state==='not_published')?t('Отчёт за эту неделю не опубликован.','The report has not been published for this week.','此周报告尚未发布。'):
  t('Нет опубликованных групп.','No published groups.','没有已发布的数据组。');
 const short=(day:string)=>new Intl.DateTimeFormat(lang,{day:'2-digit',month:'2-digit',timeZone:'UTC'}).format(new Date(day+'T00:00:00Z'));
 async function download(){
  if(exporting.current||!shown||!rows.length)return;
  const request=new AbortController();
  exporting.current=request;setExport('busy');
  try{
   const file=await verifiedCountryCSV(shown.lease,shown.selection,shown.reports,share,request.signal,assets);
   if(exporting.current!==request||request.signal.aborted||!shown.lease.current())return;
   const url=URL.createObjectURL(new Blob([file.csv],{type:'text/csv;charset=utf-8'}));
   const anchor=document.createElement('a');anchor.href=url;anchor.download=file.name;anchor.click();
   window.setTimeout(()=>URL.revokeObjectURL(url),1000);setExport(undefined);
  }catch{if(exporting.current===request)setExport('error')}
  finally{if(exporting.current===request)exporting.current=undefined}
 }
 const snapshot=rows.map(row=>row.snapshot).sort()[0];
 const evidenceCutoff=rows[0]?.cutoff;
 return <div className="op-work">
  <Box title={t('Оплаты по странам','Payments by country','按国家付款')}><div className="op-fields">
   <Picker label={t('Неделя UTC','UTC week','UTC 周')} value={week} onChange={setWeek}
    options={closedWeeks().filter(validWeek).map(value=>({value,label:short(value)+' – '+short(shiftReportDay(value,6))}))}/>
   <Picker label={t('Группировка','Group by','分组')} value={axis} onChange={setAxis}
    options={[{value:'country',label:t('Страна → монеты','Country → assets','国家 → 币种')},{value:'asset',label:t('Монета → страны','Asset → countries','币种 → 国家')}]}/>
   {axis==='country'?<Picker label={t('Страна','Country','国家')} value={country} onChange={setCountry}
     options={[...countries,'unknown',...(countries.includes(country)||country==='unknown'?[]:[country])].map(value=>({value,label:regionLabel(value)}))}/>:
    <Picker label={t('Монета','Asset','币种')} value={asset} onChange={setAsset} options={assets.map(value=>({value,label:coin(value)}))}/>}
  </div></Box>
  <Box title={axis==='country'?region(country):coin(asset)} action={<Tabs label={t('Показатель','Metric','指标')} value={metric}
   onChange={value=>{if(!exporting.current)setMetric(value)}}
   options={[{value:'count',label:t('Оплаты','Payments','付款')},{value:'share',label:t('Доля','Share','比例')}]}/>}>
   {status&&<p role={failed?'alert':'status'} className="op-empty">{status}</p>}
   {failed&&<Button variant="outline" size="sm" onClick={()=>retry(n=>n+1)}>{t('Повторить','Retry','重试')}</Button>}
   {rows.map(row=>{
    const percent=100*row.booked/row.ready;
    return <div className="op-bar-row" key={row.country+row.asset}>
     <DataRow name={<button type="button" className="hx-pivot" onClick={()=>{
      if(axis==='country'){setAsset(row.asset);setAxis('asset')}else{setCountry(row.country);setAxis('country')}
     }}>{axis==='country'?coin(row.asset):regionLabel(row.country)} →</button>} value={share?percent.toLocaleString(lang,{maximumFractionDigits:1})+'%':fmt.format(row.booked)}/>
     <div className="op-track" data-asset={row.asset}><span style={{width:(share?percent:100*row.booked/rows[0].booked)+'%'}}/></div>
     {share&&<small>{row.booked} / {row.ready} · {t('оплачено / показаны реквизиты','paid / details shown','已付 / 已显示付款信息')}</small>}
    </div>;
   })}
   {snapshot&&evidenceCutoff&&<>
    {shown?.reports.some(r=>r.state!=='available')&&<p className="op-muted">{t('Показаны только опубликованные данные','Published data only','仅显示已发布的数据')}</p>}
    <div className="hx-transfer-footer"><span>{t('Обновлено','Updated','更新于')} · {short(snapshot.slice(0,10))} {snapshot.slice(11,16)}<br/>
     {t('Учитываем оплаты до','Payment window ends','付款统计至')} {short(evidenceCutoff.slice(0,10))} {evidenceCutoff.slice(11,16)} UTC</span>
     <Button size="sm" variant="outline" disabled={exportState==='busy'} onClick={()=>void download()}><Download size={14}/>CSV</Button>
    </div>
   </>}
   {exportState==='error'&&<p role="alert">{t('Не удалось подтвердить данные для выгрузки.','Could not verify the report for export.','无法验证要导出的报告。')}</p>}
  </Box>
 </div>;
}

export function PublishedCheckoutReports(props:Props){
 const t=translate(props.lang);
 const [kind,setKind]=useState<'audience'|'country'>('audience');
 return <>
  <Tabs label={t('Разрез отчёта','Report breakdown','报告明细')} value={kind} onChange={setKind}
   options={[{value:'audience',label:t('Аудитория','Audience','受众')},{value:'country',label:t('Оплаты по странам','Payments by country','各国付款')}]}/>
  {kind==='audience'?<AudienceReport {...props}/>:<CountryReport {...props}/>}
 </>;
}
