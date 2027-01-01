import {useEffect,useRef,useState} from 'react';
import {ArrowDownUp,CheckCircle2,ChevronLeft,ChevronRight,History,ListFilter,Plus,RefreshCw,Search,SlidersHorizontal,X} from 'lucide-react';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Dialog,DialogDescription,DialogPopup,DialogTitle} from './registry/ui/dialog';
import {Input} from './registry/ui/input';
import {Popover,PopoverPopup,PopoverTitle,PopoverTrigger} from './registry/ui/popover';
import {ChoiceSelect} from './choice-select';
import {RateFiatMark} from './rate-fiat-mark';
import {RateDateField} from './rate-date-field';
import {CopyValue} from './copy-value';
import icons from './coin-icons';
import {CoinImage} from './orders-screen';
import {translate} from './project-config';
import {formatStamp,ownerZone} from './owner-time';
import {convertRate,effectiveRate,effectiveRule,fiatScale,freshMarket,marketForPair,matchesRatePair,rateCurrencies,rateNetworks,
 ratePairs,rateProviderLabels,rateStatus,rateBoundsAmounts,validRateDraft,validRateBounds,withRateProvider,type RateMarket,type RatePair,type RateRule,type RateSettings} from './rate-rule-model';
import './rate-rules-live.css';
import './project-guest-locks.css';

const pageSize=15;
type Editor={keys:string[];initial:RateRule;single?:RatePair;from:RateSettings};
type RatesProps={owner:Owner;lang:Lang;projectID?:string};
const labels=(lang:Lang)=>{
 const t=translate(lang);
 return {
  title:t('Курсы','Exchange rates','汇率'),projectTitle:t('Курсы проекта','Project rates','项目汇率'),
  mode:{auto:t('Автоматически','Automatic','自动'),inherit:t('Из Huetix','Inherited from Huetix','继承'),
   adjust:t('С поправкой','With adjustment','带调整'),manual:t('Вручную','Manual','手动')},
  modes:t('Виды правил','Rule views','规则视图'),all:t('Все пары','All pairs','全部交易对'),
  changed:t('Изменённые','Modified','已修改'),query:t('Поиск пары','Search pairs','搜索交易对'),
  fiat:t('Фиат','Fiat','法币'),network:t('Сеть','Network','网络'),rule:t('Правило','Rule','规则'),
  price:t('Цена за монету','Price per coin','单币价格'),pair:t('Пара','Pair','货币对'),
  noRate:t('Нет курса','No rate','暂无汇率'),refresh:t('Обновить курсы','Refresh rates','刷新汇率'),
  save:t('Сохранить','Save','保存'),cancel:t('Отмена','Cancel','取消'),compare:t('Сравнить курсы','Compare rates','比较汇率'),
  inactive:t('Запланировано','Scheduled','已计划'),expired:t('Срок истёк','Expired','已过期'),
  locked:t('Правило Huetix','Installation rule','默认规则'),
 };
};

export function Rates({owner,lang,projectID}:RatesProps){
 const t=translate(lang),l=labels(lang),project=!!projectID;
 const readOnly=!!owner.guest;
 const path=(project?'projects/'+projectID+'/':'');
 const [data,setData]=useState<RateSettings>();
 const [market,setMarket]=useState<RateMarket>({});
 const [readError,setReadError]=useState(false);
 const [marketError,setMarketError]=useState(false);
 const [loading,setLoading]=useState(true);
 const [pending,setPending]=useState(false);
 const [editorError,setEditorError]=useState(false);
 const [notice,setNotice]=useState('');
 const [refresh,requestRefresh]=useState(0);
 const [search,setSearch]=useState('');
 const [fiat,setFiat]=useState(project?'USD':'');
 const [network,setNetwork]=useState('');
 const [tab,setTab]=useState('all');
 const [page,setPage]=useState(0);
 const [selected,setSelected]=useState<string[]>([]);
 const [editor,setEditor]=useState<Editor>();
 const [compare,setCompare]=useState(false);
 const [now,setNow]=useState(Date.now);
 const write=useRef<AbortController|undefined>(undefined);
 const focusReturn=useRef<HTMLElement|null>(null);
 const grid=useRef<HTMLDivElement>(null);

 useEffect(()=>{
  const request=new AbortController(),session=owner.getSnapshot();
  const active=()=>!request.signal.aborted&&owner.getSnapshot()===session;
  setLoading(true);
  setReadError(false);
  setMarketError(false);
  void owner.workspace(path+'rate-rules',request.signal).then(raw=>{
   if(active())setData(raw as RateSettings);
  }).catch(()=>{if(active())setReadError(true)}).finally(()=>{if(active())setLoading(false)});
  void owner.workspace(path+'rates',request.signal).then(raw=>{
   if(active()){setMarket((raw as {market:RateMarket|null}).market??{});setNow(Date.now())}
  }).catch(()=>{if(active())setMarketError(true)});
  return()=>request.abort();
 },[owner,path,refresh]);
 useEffect(()=>()=>write.current?.abort(),[owner,path]);
 useEffect(()=>{
  const timer=setInterval(()=>setNow(Date.now()),15_000);
  return ()=>clearInterval(timer);
 },[]);
 const currencies=new Intl.DisplayNames([lang],{type:'currency'});
 const marketFor=(row:RatePair,rule:RateRule|undefined)=>marketForPair(market,row.method,row.fiat,rule,now);
 const rows=data?ratePairs.filter(row=>{
  if((fiat&&row.fiat!==fiat)||(network&&row.network!==network)||!matchesRatePair(row,search,currencies))return false;
  if(tab==='changed')return !!data.rules[row.key]&&(!project||!data.defaults[row.key]?.project_locked);
  if(tab==='inherit')return !data.rules[row.key]||!!data.defaults[row.key]?.project_locked;
  return tab!=='auto'||effectiveRule(data,row,project)?.mode==='auto';
 }):[];
 const pages=Math.max(1,Math.ceil(rows.length/pageSize)),pageIndex=Math.min(page,pages-1);
 const visible=rows.slice(pageIndex*pageSize,(pageIndex+1)*pageSize);
 const selectedSet=new Set(selected);
 const rowSelection=rows.length>0&&rows.every(row=>selectedSet.has(row.key));
 const outside=selected.filter(key=>!rows.some(row=>row.key===key)).length;
 const views=[['all',l.all],['auto',t('Автоматические','Automatic','自动')],['changed',l.changed],...(project?[['inherit',l.mode.inherit]]:[])];
 const read=()=>requestRefresh(n=>n+1);
 function open(rows:string[],single?:RatePair){
  if(!data||loading||readError)return;
  focusReturn.current=document.activeElement instanceof HTMLElement?document.activeElement:null;
  const locked=single&&project&&data.defaults[single.key]?.project_locked;
  const initial:RateRule=single?(!locked&&data.rules[single.key]||{mode:project?'inherit':'auto'}):{mode:'adjust',correction:'percent'};
  setEditor({keys:rows,initial,from:data,single});
  setEditorError(false);
  setNotice('');
 }
 function close(){
  if(pending)return;
  setEditor(undefined);
  setEditorError(false);
 }
 async function publish(rule:RateRule,skipModified:boolean){
  if(readOnly||!editor||write.current||readError||!validRateDraft(rule))return;
  const request=new AbortController();
  const session=owner.getSnapshot();
  write.current=request;
  setPending(true);
  setEditorError(false);
  try{
   const result=await owner.workspace(path+'rate-rules',request.signal,{
    revision:editor.from.revision,global_revision:editor.from.global_revision,keys:editor.keys,rule,skip_modified:skipModified,
   }) as RateSettings;
   if(request.signal.aborted||owner.getSnapshot()!==session)return;
   setData(result);
   setEditor(undefined);
   setSelected([]);
   setNotice(t('Обновлено пар','Pairs updated','已更新交易对')+' · '+result.updated);
  }catch{
   if(!request.signal.aborted&&owner.getSnapshot()===session)setEditorError(true);
  }finally{
   if(write.current===request){
    write.current=undefined;
    if(!request.signal.aborted)setPending(false);
   }
  }
 }
 function showPage(next:number){
  setPage(next);
  grid.current?.focus({preventScroll:true});
  grid.current?.scrollIntoView({block:'start'});
 }
 return <section className="rates-workspace" data-workspace="rates" data-access-rate={project?'project':'installation'} data-ready={!!data&&!readError}>
  <div className="rates-heading"><h2>{project?l.projectTitle:l.title}</h2>
   <Button data-compare-rates disabled={!data||readError} size="sm" variant="outline" onClick={()=>{
    focusReturn.current=document.activeElement instanceof HTMLElement?document.activeElement:null;
    setCompare(true);
   }}><ListFilter size={15}/>{l.compare}</Button></div>
  <Card className="rates-card">
   <nav className="rates-tabs" aria-label={l.modes}>{views.map(([id,label])=><Button key={id} size="sm" variant={tab===id?'secondary':'ghost'}
    aria-pressed={tab===id} onClick={()=>{setTab(id);setPage(0)}}>{label}</Button>)}</nav>
   <div className="rates-filters">
    <label className="rates-search"><span className="pricing-field-label">{l.query}</span><span className="rates-query">
     <Search size={16} aria-hidden/><Input type="search" aria-label={l.query} placeholder={t('Например, BTC JPY','e.g. BTC JPY','例如 BTC JPY')}
      value={search} onChange={event=>{setSearch(event.target.value);setPage(0)}}/></span></label>
    <ChoiceSelect lang={lang} label={l.fiat} value={fiat} onChange={value=>{setFiat(value);setPage(0)}}
     options={[{value:'',label:t('Все валюты','All currencies','所有货币')},...rateCurrencies.map(value=>({value,label:value,detail:currencies.of(value),fiat:true,mark:<RateFiatMark code={value}/>}))]}/>
    <ChoiceSelect lang={lang} label={l.network} value={network} onChange={value=>{setNetwork(value);setPage(0)}}
     options={[{value:'',label:t('Все сети','All networks','所有网络')},...rateNetworks.map(value=>({value,label:value}))]}/>
   </div>
   <div className="rates-selection rates-toolbar" data-selecting={!!selected.length}>
    <Button variant="outline" size="sm" disabled={!rows.length||readError} onClick={()=>{
     const keys=new Set(rows.map(row=>row.key));
     setSelected(rowSelection?selected.filter(key=>!keys.has(key)):[...new Set([...selected,...keys])]);
    }}>{rowSelection?t('Снять по фильтру','Deselect filtered','取消筛选结果'):t('Выбрать по фильтру','Select filtered','选择筛选结果')} · {rows.length}</Button>
    {((fiat||network||search||tab!=='all'))&&<Button variant="ghost" size="sm" className="rates-reset" onClick={()=>{setFiat('');setNetwork('');setSearch('');setTab('all');setPage(0)}}>
     {t('Сбросить','Reset','重置')}
    </Button>}
    {!!selected.length&&<div className="rates-selected">
     <Button size="sm" disabled={readError||loading} onClick={()=>open(selected)}><SlidersHorizontal size={15}/>
      {t('Изменить правило','Change rule','修改规则')} · {selected.length}</Button>
     <Button variant="ghost" size="icon-sm" aria-label={t('Снять выбор','Clear selection','清除选择')}
      title={t('Снять выбор','Clear selection','清除选择')} onClick={()=>setSelected([])}><X size={16}/></Button>
    </div>}
   </div>
   {notice&&<div className="an-toast rates-confirm" role="status" data-workspace-saved><CheckCircle2 size={16}/>{notice}</div>}
   {readError&&!compare?<div className="payment-offer-rule-unavailable" role="alert">
    <h3>{t('Сохранённые правила недоступны','Saved rules unavailable','保存的规则不可用')}</h3>
    <Button type="button" variant="outline" onClick={read}><RefreshCw size={15}/>{l.refresh}</Button>
   </div>:
    !data?<p role="status">{t('Загружаем правила…','Loading rules…','正在加载规则…')}</p>:<>
    {marketError&&<p role="status">{t('Рыночные котировки недоступны.','Market quotes are unavailable.','市场报价不可用。')}
     <Button type="button" size="sm" variant="ghost" onClick={read}><RefreshCw size={15}/>{l.refresh}</Button></p>}
    <div className="rates-grid" role="table" aria-label={l.title} tabIndex={-1} ref={grid}>
     <div className="rates-row rates-table-head" role="row">
      <span role="columnheader" aria-label={t("Выбор","Selection","选择")}/><span role="columnheader">{l.pair}</span><span role="columnheader">{l.rule}</span><span role="columnheader">{l.price}</span>
      <span role="columnheader" aria-label={t("Действия","Actions","操作")}/>
     </div>
     {visible.map(row=>{
      const own=data.rules[row.key],base=data.defaults[row.key],rule=effectiveRule(data,row,project),quote=effectiveRate(rule,marketFor(row,rule),now);
      const status=rateStatus(rule,now);
      const sourceOff=rule.mode!=='manual'&&rule.primary==='off';
      return <div className="rates-row" data-rate-pair={row.key} role="row" key={row.key} onClick={event=>{
       if((event.target as Element).closest('button,[role=cell]:first-child')||window.getSelection()?.toString())return;
       open([row.key],row);
      }}>
       <span role="cell"><label className="rates-select-pair"><input type="checkbox" aria-label={row.coin+' / '+row.fiat+' · '+row.network} checked={selectedSet.has(row.key)}
        onChange={event=>setSelected(event.target.checked?[...selected,row.key]:selected.filter(key=>key!==row.key))}/></label></span>
       <span className="rates-pair" role="cell"><CoinImage coin={row.coin}/><span><strong>{row.coin} / {row.fiat}</strong><small>{row.network}</small></span></span>
       <span className="rates-rule" role="cell"><strong>{rule?l.mode[rule.mode]:t('Нет правила','No rule','无规则')}</strong>
        {(status!=='active'||project||sourceOff)&&<small>{status==='expired'?l.expired:status==='scheduled'?l.inactive:project?(base?.project_locked?l.locked:!own?l.mode.inherit:t('Правило проекта','Project rule','项目规则')):sourceOff?t('Источник отключён','Source disabled','来源已禁用'):undefined}</small>}</span>
       <span className="rates-price" role="cell">{quote?<><strong>{quote}</strong> {row.fiat}</>:<span className="no-price">{l.noRate}</span>}</span>
       <Button aria-label={t('Открыть пару','Open pair','打开货币对')+' '+row.coin+' / '+row.fiat+' · '+row.network}
        variant="ghost" size="icon-sm" disabled={loading} onClick={()=>open([row.key],row)}><ChevronRight size={17}/></Button>
      </div>;
     })}
    </div>
    {!rows.length&&<p className="rates-empty">{t('Подходящих пар нет','No matching pairs','没有符合条件的货币对')}</p>}
    {pages>1&&<footer className="rates-page">
     <output role="status">{t('Пары','Pairs','货币对')} {1+pageIndex*pageSize}–{Math.min((pageIndex+1)*pageSize,rows.length)} / {rows.length}</output>
     <div><Button size="icon-sm" variant="outline" disabled={pageIndex===0} onClick={()=>showPage(pageIndex-1)}
      aria-label={t('Предыдущая страница','Previous page','上一页')}><ChevronLeft/></Button>
      <Button size="icon-sm" variant="outline" disabled={pageIndex===pages-1} onClick={()=>showPage(pageIndex+1)}
       aria-label={t('Следующая страница','Next page','下一页')}><ChevronRight/></Button></div>
    </footer>}
   </>}
  </Card>
  <Dialog open={!!editor} onOpenChange={open=>{if(!open)close()}}>
   <DialogPopup className={editor?.single?'rates-edit':'rates-batch'} bottomStickOnMobile={false}
    finalFocus={focusReturn} showCloseButton={!pending} data-guest-project-lock={readOnly||undefined} data-scope={project?'project':'installation'}>
    {editor&&<RuleEditor edit={editor} lang={lang} project={project} readOnly={readOnly} pending={pending} error={editorError}
     outside={outside} clearOutside={()=>{
      const keys=editor.keys.filter(key=>rows.some(row=>row.key===key));
      setSelected(keys);
      setEditor(keys.length?{...editor,keys}:undefined);
     }}
     close={close} publish={publish} market={market} now={now} refresh={read}
     reloadRules={()=>{close();read()}}/>}
   </DialogPopup>
  </Dialog>
  <Dialog open={compare} onOpenChange={setCompare}>
   <DialogPopup initialFocus={false} className="payment-offer-payment-dialog rate-comparison" finalFocus={focusReturn}>
    <DialogTitle>{l.compare}</DialogTitle>
    <DialogDescription className="sr-only">{t('Сохранённые правила для одной монеты и сети в разных валютах.','Saved rules for one asset and network across currencies.','同一币种及网络在不同币种下的保存规则。')}</DialogDescription>
    {compare&&data&&<RateComparison lang={lang} project={project} data={data} failed={readError} market={market} now={now}
     method={ratePairs.find(row=>selected.includes(row.key))?.method??visible[0]?.method} reload={read}/>}
   </DialogPopup>
  </Dialog>
 </section>;
}

function RuleEditor({edit,project,readOnly,lang,pending,error,outside,clearOutside,close,publish,market,now,refresh,reloadRules}:{
 edit:Editor;project:boolean;readOnly:boolean;lang:Lang;pending:boolean;error:boolean;outside:number;clearOutside:()=>void;close:()=>void;reloadRules:()=>void;
 publish:(rule:RateRule,skip:boolean)=>Promise<void>;market:RateMarket;now:number;refresh:()=>void;
}){
 const t=translate(lang),l=labels(lang),row=edit.single;
 const [draft,setDraft]=useState<RateRule>({
  mode:edit.initial.mode,value:edit.initial.value,correction:edit.initial.correction,bounds:edit.initial.bounds,start:edit.initial.start,end:edit.initial.end,
  project_locked:edit.initial.project_locked,primary:edit.initial.primary,reserve:edit.initial.reserve,
 });
 const [skip,setSkip]=useState(!row);
 const [amount,setAmount]=useState('');
 const [checked,setChecked]=useState(false);
 const [reverse,setReverse]=useState(false);
 const change=(patch:Partial<RateRule>)=>{if(readOnly)return;setChecked(false);setDraft(value=>({...value,...patch}))};
 const mode=draft.mode;
 const manual=mode==='manual';
 const allowed:RateRule['mode'][]=[...(project?['inherit' as const]:[]),'auto','manual','adjust'];
 const record=row?edit.from.rules[row.key]:undefined;
 const defaultRule=row?edit.from.defaults[row.key]:undefined;
 const locked=row&&project&&defaultRule?.project_locked;
 const affected=ratePairs.filter(pair=>edit.keys.includes(pair.key));
 const ownCount=affected.filter(({key})=>!!edit.from.rules[key]&&(!project||!edit.from.defaults[key]?.project_locked)).length;
 const lockedCount=project?affected.filter(({key})=>!!edit.from.defaults[key]?.project_locked).length:0;
 const eligibleRows=affected.filter(({key})=>mode==='inherit'?!!edit.from.rules[key]:
  ((!project||!edit.from.defaults[key]?.project_locked)&&(!skip||!edit.from.rules[key])));
 const eligible=eligibleRows.length;
 const effective=locked||mode==='inherit'?defaultRule??{mode:'auto' as const}:project?withRateProvider(draft,defaultRule):draft;
 const recent=row?freshMarket(marketForPair(market,row.method,row.fiat,effective,now),now):undefined;
 const price=effectiveRate(effective,recent,now);
 const status=effective?rateStatus(effective,now):undefined;
 const result=row?convertRate(price,amount,reverse?fiatScale(row.fiat):row.assetDecimals,reverse):undefined;
 const correctionValid=mode!=='adjust'||!recent||!!effectiveRate(draft,recent,now);
 const inherited=project&&(locked||mode==='inherit');
 const activeRecord=inherited?defaultRule:record;
 const history=row?(inherited?edit.from.default_history?.[row.key]:edit.from.history?.[row.key])??[]:[];
 const dirty=JSON.stringify(draft)!==JSON.stringify({
  mode:edit.initial.mode,value:edit.initial.value,correction:edit.initial.correction,bounds:edit.initial.bounds,
  start:edit.initial.start,end:edit.initial.end,project_locked:edit.initial.project_locked,primary:edit.initial.primary,reserve:edit.initial.reserve,
 });
 const manualPair=manual&&row?.method==='usdt.bep20'&&row.fiat!=='USD';
 const bounds=draft.bounds;
 const removeBounds=manualPair&&bounds&&!locked&&<Button type="button" variant="ghost" size="sm"
  disabled={readOnly||pending} onClick={()=>change({bounds:undefined})}>{t('Убрать границы','Remove limits','移除范围')}</Button>;
 const fields={minimum:t('Цена от','Min price','最低价格'),maximum:t('Цена до','Max price','最高价格'),low:t('Курс от','Min rate','最低汇率'),high:t('Курс до','Max rate','最高汇率')};
 const validLimits=!bounds||!!row&&manualPair&&validRateBounds(draft,row.fiat);
 const boundsAmounts=checked&&validLimits&&validRateDraft(draft,now)?rateBoundsAmounts(draft):undefined;
 const valid=validLimits&&validRateDraft(draft,now)&&correctionValid&&eligible>0&&(!row||dirty);
 function selectMode(value:RateRule['mode']){
  if(readOnly||value===mode)return;
  setChecked(false);
  const next:RateRule={mode:value,project_locked:draft.project_locked};
  if(value==='adjust'){next.correction='percent';next.value='0'}
  if(value==='auto'||value==='adjust'){
   next.primary=draft.primary;
   next.reserve=draft.reserve;
  }
  if(value==='manual'){
   next.value=price??'';
   next.start=new Date(now-60_000).toISOString();
   next.end=new Date(now+24*3600_000).toISOString();
  }
  setDraft(next);
 }
 const ruleFields=<>
  {manual&&<div className="pricing-manual-rate">
   <label>{row?row.fiat+t(' за 1 ',' per 1 ',' 每 1 ')+row.coin:t('Цена за монету в валюте пары','Price per coin in the pair’s currency','每个货币对的价格')}
    <Input data-fx-rate disabled={readOnly} inputMode="decimal" maxLength={78} value={draft.value??''} onChange={event=>change({value:event.target.value.replace(',','.')})}/>
   </label>
   <div className={row?"pricing-rate-dates":"rates-dates"}>
    <div className="rate-time-field"><span>{t('Начало','Start','开始')} · UTC</span>
     <RateDateField lang={lang} title={t('Начало','Start','开始')} value={draft.start} disabled={readOnly||pending} onChange={start=>change({start})}/></div>
    <div className="rate-time-field"><span>{t('Окончание','End','结束')} · UTC</span>
     <RateDateField lang={lang} title={t('Окончание','End','结束')} value={draft.end} disabled={readOnly||pending} onChange={end=>change({end})}/></div>
   </div>
   {!validRateDraft(draft,now)&&<p className="pricing-rate-error" role="alert">{t('Укажите положительный курс и корректный срок действия.','Enter a positive rate and a valid time window.','输入正汇率和有效时间段。')}</p>}
  </div>}
  {mode==='adjust'&&!row&&<label>{draft.correction==='factor'?t('Коэффициент','Multiplier','乘数'):draft.correction==='offset'?t('Смещение в фиате','Fiat offset','法币偏移'):t('Поправка к цене, %','Price adjustment, %','价格调整，%')}
   <Input data-rate-adjust disabled={readOnly} inputMode="decimal" maxLength={78} value={draft.value??''} onChange={event=>change({value:event.target.value.replace(',','.')})}/>
  </label>}
  {mode==='adjust'&&row&&<div className="pricing-adjust-field">
   <ChoiceSelect lang={lang} disabled={readOnly} label={t('Вид поправки','Correction type','调整方式')} value={draft.correction??'percent'} onChange={value=>{
    const correction=value as RateRule['correction'];
    change({correction,value:correction==='factor'?'1':'0'});
   }} options={[{value:'percent',label:t('Процент к курсу','Percent of quote','汇率百分比')},
    {value:'factor',label:t('Коэффициент','Multiplier','乘数')},{value:'offset',label:t('Смещение в фиате','Fiat offset','法币偏移')}]}/>
   <label>{t('Поправка','Adjustment','调整')}{draft.correction==='percent'?', %':''}<Input data-rate-adjust disabled={readOnly} inputMode="decimal" maxLength={78} value={draft.value??''}
    onChange={event=>change({value:event.target.value.replace(',','.')})}/></label>
   {!correctionValid&&<p className="pricing-rate-error" role="alert">{t('Итоговый курс должен быть положительным','Effective rate must be positive','最终汇率必须大于零')}</p>}
  </div>}
  {!project&&row&&<label className={row?"pricing-rate-permission":"rates-check"}><input type="checkbox" disabled={readOnly} checked={!draft.project_locked} onChange={event=>change({project_locked:!event.target.checked})}/>
   {t('Разрешить свои курсы в проектах','Allow project overrides','允许项目覆盖')}
  </label>}
  {!row&&mode!=='inherit'&&ownCount>0&&<label className="rates-check"><input type="checkbox" disabled={readOnly} checked={skip} onChange={event=>setSkip(event.target.checked)}/>
   {t('Пропустить изменённые','Skip modified pairs','跳过已修改的货币对')} · {ownCount}</label>}
  {!row&&outside>0&&<div className="rates-outside"><span role="status">{t('Выбрано вне текущего фильтра','Selected outside this filter','本次筛选外已选择')} · {outside}</span>
   <Button size="sm" type="button" variant="outline" onClick={clearOutside}>{t('Убрать из выбора','Deselect these','取消选择这些')}</Button>
  </div>}
  {locked&&<p role="status">{t('Для этой пары используются настройки Huetix.','This pair uses the installation rule.','此交易对使用默认规则。')}</p>}
  {error&&<div className="payment-offer-rule-unavailable" role="alert">
   <p>{t('Сохранение не подтверждено. Перечитайте правила перед повтором.','Save could not be confirmed. Reload the rules before retrying.','无法确认保存。请重新加载规则。')}</p>
   <Button size="sm" variant="outline" type="button" data-refresh-batch onClick={reloadRules}><RefreshCw size={15}/>
    {t('Обновить правила','Refresh rules','刷新规则')}</Button>
  </div>}
 </>;
 return <>
  <DialogTitle>{row?<>{row.coin} / {row.fiat} · <span className="rate-network-name">{row.network}</span><span className="rate-network-short">{row.networkShort}</span></>:t('Правило для выбранных пар','Rule for selected pairs','所选货币对的规则')}</DialogTitle>
  <DialogDescription className={row?'sr-only':undefined}>{row?t('Настройки пары','Pair settings','货币对设置'):
   t('Пары обновятся для новых счетов.','The rule applies when calculating new invoice prices.','规则适用于新账单的价格计算。')}</DialogDescription>
  {row?<div className="pricing-rate-grid payment-details-rate-grid hx-rates-edit-grid" data-manual-pair={manualPair}>
   <Card className="pricing-rate-editor">
    <header><span className="pricing-rate-icon"><SlidersHorizontal size={18}/></span><h3>{t('Правило расчёта','Calculation rule','计算规则')}</h3>
     <span className="pricing-rate-state">{status==='expired'?l.expired:status==='scheduled'?l.inactive:dirty?t('Не сохранено','Unsaved','未保存'):
      t('Сохранено','Saved','已保存')}</span>
    </header>
    <fieldset disabled={pending} className="pricing-rate-body">
     {manualPair&&!freshMarket(market[row.method],now)&&<section className="detail-group" data-rate-access="inactive">
      <div className="detail-group-heading"><strong>{t('Новые счета приостановлены','New invoices paused','暂停新账单')}</strong>
       <Button type="button" variant="ghost" size="icon-sm" aria-label={l.refresh} onClick={refresh}><RefreshCw size={14}/></Button></div>
     </section>}
     <div className="pricing-rate-modes" role="group" aria-label={l.rule}>{allowed.map(value=><button type="button" key={value} aria-pressed={value===mode}
      data-rate-mode={value} aria-label={l.mode[value]} disabled={readOnly||locked&&value!=='inherit'} onClick={()=>selectMode(value)}>
       <span className="rate-mode-full">{l.mode[value]}</span>
       <span className="rate-mode-short" aria-hidden="true">{value==='auto'?t('Авто','Auto','自动'):value==='adjust'?t('Поправка','Adjust','调整'):l.mode[value]}</span>
      </button>)}</div>
     {mode==='inherit'&&<div className="pricing-inherited-rule"><span>{l.locked}</span><strong>{defaultRule&&defaultRule.mode!=='auto'?l.mode[defaultRule.mode]:t('Автоматический курс','Automatic rate','自动汇率')}</strong></div>}
     {!manual&&<div className="pricing-live-quote" data-pair-quote role="status">
      <span>{t('Котировка','Quote','报价')}</span>
      <strong>{recent?'1 '+row.coin+' = '+recent.rate+' '+row.fiat:l.noRate}</strong>
      {recent&&<time dateTime={recent.observed}>{formatStamp(recent.observed,lang)} {ownerZone()}</time>}
      <Button type="button" variant="outline" size="icon" aria-label={l.refresh} onClick={refresh}><RefreshCw size={15}/></Button>
     </div>}
     {ruleFields}
     {manualPair&&(bounds?<section className="detail-group" data-draft-bounds>
      <h3>{t('Границы правила','Rule limits','规则范围')} · {row.fiat}</h3>
      <div className="detail-group-fields">{(Object.keys(fields) as (keyof typeof fields)[]).map(key=><label key={key}>{fields[key]}
       <Input value={bounds[key]} inputMode="decimal" maxLength={78} data-bound={key} disabled={readOnly||locked}
        onChange={event=>change({bounds:{...bounds,[key]:event.target.value.replace(',','.')}})}/></label>)}</div>
      <ChoiceSelect label={t('Максимальная прибавка','Maximum invoice adjustment','最大增量')} lang={lang} disabled={readOnly||locked}
       value={bounds.max_adjustment_cents?.toString()??'default'}
       onChange={value=>change({bounds:{...bounds,max_adjustment_cents:value==='default'?undefined:Number(value)}})}
       options={[
        ...[0,1,2,3,4].map(cents=>({value:String(cents),label:'0'+(lang==='ru'?',':'.')+'0'+cents+' USDT'})),
        {value:'default',label:t('По умолчанию','Default','默认')},
       ]}/>
      <Button type="button" size="sm" variant="outline" disabled={readOnly||locked} data-draft-check onClick={()=>setChecked(true)}>{t('Проверить черновик','Check draft','检查草稿')}</Button>
      {checked&&(boundsAmounts?<div className="detail-group-result" role="status" data-bounds-result>
       <strong>{t('Базовые суммы','Base amounts','基础金额')}</strong>
       {[bounds.minimum,bounds.maximum].map((value,i)=><span key={i}>{value} {row.fiat} → {boundsAmounts[i]} USDT</span>)}
      </div>:<p role="alert">{t('Проверьте границы, срок и курс. Обе суммы должны дать хотя бы 0,01 USDT.','Check limits, dates and rate. Each amount must yield at least 0.01 USDT.','请检查范围、期限和汇率。两端金额均须至少为 0.01 USDT。')}</p>)}
     </section>:<Button type="button" variant="outline" size="sm" disabled={readOnly||locked}
      onClick={()=>change({bounds:{minimum:row.fiat==='JPY'?'150':'10',maximum:'100000',low:'0.01',high:'100000',max_adjustment_cents:4}})}>
      {t('Задать границы правила','Set rule limits','设置规则范围')}</Button>)}
     {!project&&mode!=='manual'&&<div className="pricing-rate-sources">
      <h4>{t('Источники','Sources','来源')}</h4>
      <ChoiceSelect lang={lang} label={t('Основной','Primary','主要')} disabled={readOnly} value={draft.primary??'auto'}
       onChange={primary=>change({primary,reserve:undefined})} options={[
        {value:'auto',label:t('По умолчанию','Default','默认')},
        ...(edit.from.providers?.[row.method]??[]).map(value=>({value,label:rateProviderLabels[value]??value})),
        {value:'off',label:t('Отключён','Disabled','禁用')},
       ]}/>
      <ChoiceSelect lang={lang} label={t('Резервный','Backup','备用')} value={draft.reserve??''}
       disabled={readOnly||!draft.primary||draft.primary==='auto'||draft.primary==='off'}
       onChange={value=>change({reserve:value||undefined})} options={[
        {value:'',label:t('Без резерва','No backup','无备用')},
        ...(edit.from.providers?.[row.method]??[]).filter(value=>value!==draft.primary)
         .map(value=>({value,label:rateProviderLabels[value]??value})),
       ]}/>
     </div>}
    </fieldset>
   </Card>
   <aside className="payment-details-rate-sidebar">
    <Card className="pricing-rate-preview">
     <h3>{t('Расчёт счёта','Invoice calculation','账单计算')}</h3>
     <label>{reverse?t('Сумма в монете','Crypto amount','币种金额'):t('Сумма счёта','Invoice amount','账单金额')}
      <div><Input data-rate-invoice inputMode="decimal" value={amount} maxLength={78}
       onChange={event=>setAmount(event.target.value.replace(',','.'))}/>
       <span className="overview-rate-unit">{reverse?<><CoinImage coin={row.coin}/>{row.coin}</>:row.fiat}</span></div>
     </label>
     <button type="button" className="overview-rate-swap" data-rate-swap aria-label={t('Поменять направление расчёта','Reverse calculation direction','切换计算方向')} onClick={()=>{
      setReverse(!reverse);if(result)setAmount(result);
     }}><ArrowDownUp size={19}/></button>
     <div className="pricing-rate-result"><span>{reverse?t('Сумма счёта','Invoice amount','账单金额'):t('Оценка к оплате','Estimated payment','预计应付')}</span>
      <strong data-preview-amount>{!amount?'—':result===undefined?t('Расчёт недоступен','Calculation unavailable','无法计算'):<>{lang==='ru'?result.replace('.',','):result} <span>{reverse?row.fiat:row.coin}</span></>}</strong>
      {effective?.mode==='adjust'&&price&&<span className="pricing-rate-adjustment">1 {row.coin} = {price} {row.fiat}</span>}
     </div>
     {result!==undefined&&!reverse&&<p className="pricing-preview-reason">{t('Точная сумма появится в счёте после округления и резервирования.','The invoice shows the exact amount after rounding and reservation.','最终金额以舍入和预留后的账单为准。')}</p>}
     {result===undefined&&<p className="pricing-preview-reason">{status==='expired'?l.expired:status==='scheduled'?l.inactive:
      !price?t('Нужен действующий курс','An active quote is required','需要有效汇率'):t('Укажите сумму','Enter an amount','输入金额')}</p>}
    </Card>
    {manualPair?<section className="detail-group-panel" data-latest-auto={recent?'available':'not_observed'}>
     <div className="detail-group-heading"><h3>{t('Последняя котировка','Last accepted quote','最新已接受报价')}</h3>
      <Button variant="ghost" size="sm" type="button" onClick={refresh}><RefreshCw size={14}/>{t('Обновить','Refresh','更新')}</Button></div>
     <dl className="detail-group-rows">
      {draft.value&&<div><dt>{t('Вручную','Manual','手动')} · 1 {row.coin}</dt><dd>{draft.value} {row.fiat}</dd></div>}
      <div><dt>{t('Авто','Auto','自动')} · 1 {row.coin}</dt><dd>{recent?recent.rate+' '+row.fiat:'—'}</dd></div>
      {recent?<><div><dt>{t('Источник','Source','来源')}</dt><dd>{recent.source}</dd></div>
       {[[t('Обновлена','Updated','观测时间'),recent.observed],[t('Действует до','Valid until','有效期至'),new Date(Date.parse(recent.observed)+300000).toISOString()]].map(([label,at])=><div key={at}><dt>{label}</dt><dd><time dateTime={at}>{formatStamp(at,lang)} {ownerZone()}</time></dd></div>)}</>:
       <div><dt>{t('Статус','Status','状态')}</dt><dd data-warning>{l.noRate}</dd></div>}
     </dl>
    </section>:manual&&<Card className="pricing-rate-preview">
     <h3>{t('Рыночная котировка','Market quote','市场报价')}</h3>
     <div className="pricing-live-quote" data-pair-quote role="status">
      <span>{recent?.source??t('Источник недоступен','Source unavailable','来源不可用')}</span>
      <strong>{recent?'1 '+row.coin+' = '+recent.rate+' '+row.fiat:l.noRate}</strong>
      {recent&&<time dateTime={recent.observed}>{formatStamp(recent.observed,lang)} {ownerZone()}</time>}
      <Button type="button" variant="outline" size="icon" aria-label={l.refresh} onClick={refresh}><RefreshCw size={15}/></Button>
     </div>
    </Card>}
   </aside>
  </div>:<div className="rates-batch-fields" inert={pending}>
   <ChoiceSelect lang={lang} label={t('Тип правила','Rule type','规则类型')} disabled={readOnly} value={mode}
    options={allowed.map(value=>({value,label:l.mode[value]}))} onChange={value=>selectMode(value as RateRule['mode'])}/>
   {ruleFields}
   {mode!=='inherit'&&lockedCount>0&&<p className="rates-reason">{t('Заблокировано в Huetix','Locked by installation','实例已锁定')} · {lockedCount}</p>}
   <section className="detail-group" data-batch-preview>
    <div className="detail-group-heading"><h3>{t('Проверка изменений','Review changes','检查更改')}</h3>
     {(!project||mode==='adjust')&&<Popover>
      <PopoverTrigger render={<Button type="button" variant="ghost" size="xs" disabled={readOnly||pending}/>}>
       <SlidersHorizontal size={14}/>{draft.project_locked?t('Переопределение запрещено','Overrides disabled','禁止覆盖'):t('Другие настройки','Additional settings','更多设置')}
      </PopoverTrigger>
      <PopoverPopup className="rate-options" align="end">
       <PopoverTitle>{t('Другие настройки','Additional settings','更多设置')}</PopoverTitle>
       {mode==='adjust'&&<ChoiceSelect lang={lang} label={t('Вид поправки','Correction type','调整方式')} value={draft.correction??'percent'} onChange={value=>change({correction:value as RateRule['correction'],value:''})}
     options={[{value:'percent',label:t('Процент к курсу','Percent of quote','汇率百分比')},{value:'factor',label:t('Коэффициент','Multiplier','乘数')},{value:'offset',label:t('Смещение в фиате','Fiat offset','法币偏移')}]}/>}
    {!project&&<label className="rates-check"><input type="checkbox" checked={!draft.project_locked} onChange={event=>change({project_locked:!event.target.checked})}/>
     {t('Разрешить свои курсы в проектах','Allow project overrides','允许项目覆盖')}
    </label>}

      </PopoverPopup>
     </Popover>}
    </div>
    <dl className="detail-group-rows">{affected.slice(0,6).map(pair=><div key={pair.key}>
     <dt>{pair.coin} / {pair.fiat} · {pair.networkShort}</dt>
     <dd data-warning={error}>{error?t('Правила могли измениться','Rules may have changed','规则可能已更改'):
      edit.from.rules[pair.key]?t('Исключение','Override','例外'):project?l.mode.inherit:l.mode.auto}</dd>
    </div>)}</dl>
   </section>
   <section className="rate-targets"><h3>{t('Будет обновлено','To update','将更新')} · {eligible} / {affected.length}</h3>
    {eligible>0?<ul tabIndex={0} aria-label={t('Выбранные пары','Selected pairs','已选货币对')}>{eligibleRows.map(pair=><li key={pair.key}>
     <CoinImage coin={pair.coin}/><span>{pair.coin} / {pair.fiat}</span><span>{pair.network}</span></li>)}</ul>:
     <p>{t('Нет доступных для изменения пар','No eligible pairs','没有可更改的货币对')}</p>}
   </section>

  </div>}
  <footer className={row?'rate-editor-actions':'rates-selection'}>
   {row&&(!activeRecord||!activeRecord.revision)&&<Popover><PopoverTrigger render={<Button className="hx-history-button" type="button" variant="ghost" size="sm"/>}><History size={16}/>{t('История','History','历史')}</PopoverTrigger>
    <PopoverPopup className="hx-rate-history" align="start" side="top"><PopoverTitle>{t('История правила','Rule history','规则历史')}</PopoverTitle><p>{t('Нет сохранённых изменений','No saved changes','没有保存的更改')}</p>{removeBounds}</PopoverPopup></Popover>}
   {row&&activeRecord&&activeRecord.revision>0&&<Popover>
    <PopoverTrigger render={<Button type="button" className="hx-history-button" variant="ghost" size="sm"
     aria-label={t('История правила','Rule history','规则历史')}/>}>
     <History size={16}/>{t('История','History','历史')}
    </PopoverTrigger>
    <PopoverPopup className="hx-rate-history" align="start" side="top" sideOffset={8}>
     <PopoverTitle>{t('История правила','Rule history','规则历史')}</PopoverTitle>
     <dl className="payment-offer-facts">
      <div><dt>{t('Пара','Pair','交易对')}</dt><dd>{row.coin} / {row.fiat} · {row.network}</dd></div>
      {[...history,activeRecord].reverse().map(version=><div key={version.revision}>
       <dt>{t('Версия','Revision','版本')} {version.revision}</dt><dd>{l.mode[version.mode]}{version.value?' · '+version.value:''}
        <small> · {version.changed_by} · {formatStamp(version.changed_at,lang)}</small></dd>
      </div>)}
     </dl>
     {removeBounds}
    </PopoverPopup>
   </Popover>}
   {!row&&<Button disabled={readOnly||!valid||pending||error} type="button" data-workspace-submit onClick={()=>void publish(draft,skip)}>
    {pending?t('Сохраняем…','Saving…','正在保存…'):t('Применить','Apply','应用')+' · '+eligible}
   </Button>}
   {!row&&<Button variant="outline" disabled={pending} type="button" onClick={close}>{l.cancel}</Button>}
   {row&&<Button disabled={readOnly||!valid||pending||error} type="button" data-workspace-submit onClick={()=>void publish(draft,skip)}>
    {pending?t('Сохраняем…','Saving…','正在保存…'):l.save}
   </Button>}
  </footer>
 </>;
}

function RateComparison({data,failed,lang,project,market,now,method,reload}:{
 data:RateSettings;failed:boolean;lang:Lang;project:boolean;market:RateMarket;now:number;method?:string;reload:()=>void;
}){
 const t=translate(lang),l=labels(lang);
 const [selected,setSelected]=useState(method??'usdt.bep20');
 const [currencies,setCurrencies]=useState<string[]>(['JPY','KWD','RUB']);
 const candidates=ratePairs.filter(row=>row.method===selected);
 const names=new Intl.DisplayNames([lang],{type:'currency'});
 return <div className="payment-offer-rate-compare">
  <ChoiceSelect lang={lang} label={t('Способ оплаты','Payment method','支付方式')} value={selected} onChange={setSelected}
   options={ratePairs.filter(row=>row.fiat==='USD').map(row=>({value:row.method,label:row.coin,detail:row.network,icon:icons[row.coin==='GRAM'?'TON':row.coin]}))}/>
  <section className="compare-currencies">
   <div className="compare-total">{t('Валюты','Currencies','币种')}<span>{currencies.length}</span></div>
   <div className="compare-code-list">{currencies.map((code,index)=><div key={code} className="payment-offer-compare-row">
    <ChoiceSelect lang={lang} showMark value={code} label={t('Валюта','Currency','币种')+' '+(index+1)}
     options={rateCurrencies.filter(value=>value===code||!currencies.includes(value)).map(value=>({
      value,label:value,detail:names.of(value),fiat:true,mark:<RateFiatMark code={value}/>}))}
     onChange={value=>setCurrencies(current=>current.map(existing=>existing===code?value:existing))}/>
    <Button size="icon" variant="ghost" disabled={currencies.length<=2}
     aria-label={t('Убрать','Remove','移除')+' '+code} onClick={()=>setCurrencies(current=>current.filter(value=>value!==code))}><X size={16}/></Button>
   </div>)}</div>
   <div className="nr-actions"><Button variant="outline" disabled={currencies.length>=rateCurrencies.length}
    onClick={()=>setCurrencies(current=>{
     const next=rateCurrencies.find(code=>!current.includes(code));return next?[...current,next]:current;
    })}><Plus size={15}/>{t('Добавить','Add','添加')}</Button>
    <Button onClick={reload}><RefreshCw size={15}/>{failed?t('Повторить','Retry','重试'):t('Обновить','Refresh','刷新')}</Button></div>
  </section>
  <div className="compare-results" role="status" aria-live="polite">
   {failed?<p>{t('Не удалось загрузить курсы','Could not load rates','无法加载汇率')}</p>:currencies.map(code=>{
    const row=candidates.find(pair=>pair.fiat===code);
    if(!row)return null;
    const rule=effectiveRule(data,row,project);
    const value=effectiveRate(rule,marketForPair(market,row.method,code,rule,now),now);
    const status=rule?rateStatus(rule,now):undefined;
    return <div className="payment-offer-compare-summary" key={code} data-compared-currency={code}>
     <strong>{value?<><span>1 {row.coin} = {value} {code}</span><CopyValue value={value} lang={lang}
      label={t('Скопировать курс','Copy rate','复制汇率')+' '+code}/></>:code+' · '+l.noRate}</strong>
     <span>{rule?l.mode[rule.mode]:t('Нет правила','No rule','无规则')}
      {project&&data.defaults[row.key]&&(data.defaults[row.key].project_locked||!data.rules[row.key])&&' · '+l.mode.inherit}
      {status&&status!=='active'&&' · '+(status==='scheduled'?l.inactive:l.expired)}</span>
     {rule?.mode==='manual'&&rule.start&&rule.end&&<time>{formatStamp(rule.start,lang)} – {formatStamp(rule.end,lang)} {ownerZone()}</time>}
    </div>;
   })}
  </div>
 </div>;
}
