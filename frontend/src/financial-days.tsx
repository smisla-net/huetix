import {useRef,useState} from 'react';
import {ru,enUS,zhCN} from 'date-fns/locale';
import {CalendarDays,ChevronDown} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import {Calendar} from './registry/ui/calendar';
import {Popover,PopoverTrigger,PopoverPopup,PopoverTitle} from './registry/ui/popover';
import {Sheet,SheetTrigger,SheetPopup,SheetTitle,SheetDescription} from './registry/ui/sheet';
import {useMediaQuery} from './registry/hooks/use-media-query';
import {labels,type Lang} from './i18n';
import {closedReportRange,knownReportDay as known,shiftReportDay,type DayRange} from './financial-day-range';
export {closedReportRange,defaultFinancialDays,shiftReportDay,type DayRange} from './financial-day-range';
const localDate=(s:string)=>new Date(s+'T12:00:00');
const isoDate=(d:Date)=>String(d.getFullYear()).padStart(4,'0')+'-'+String(d.getMonth()+1).padStart(2,'0')+'-'+String(d.getDate()).padStart(2,'0');
const format=(s:string)=>s.split('-').reverse().join('.');
const parse=(s:string)=>/^\d\d\.\d\d\.\d{4}$/.test(s)?s.split('.').reverse().join('-'):'';
function mask(s:string){
 if(known(s))return format(s);
 const n=s.replace(/\D/g,'').slice(0,8);
 return n.slice(0,2)+(n.length>2?'.'+n.slice(2,4):'')+(n.length>4?'.'+n.slice(4):'');
}

// Exact approved CalendarPicker range surface, deliberately UTC-only here.
export function FinancialDays({lang,today,earliest,value,onChange,orders,disabled=false,compact=false,includeToday=false,invoice=false,statistics=false}:{lang:Lang;earliest?:string;orders?:{all:boolean;allLabel:string;onAll:()=>void};today:string;value:DayRange;onChange:(v:DayRange)=>void;disabled?:boolean;compact?:boolean;includeToday?:boolean;invoice?:boolean;statistics?:boolean}){
 const common=labels[lang],t=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
 const title=invoice?t('Период выдачи счетов','Invoice period','账单期间'):t('Период','Period','日期范围'),latest=includeToday?today:shiftReportDay(today,-1);
 const mobile=useMediaQuery('max-md'),heading=useRef<HTMLDivElement>(null);
 const [open,setOpen]=useState(false),[month,setMonth]=useState(()=>localDate(value.to));
 const [pending,setPending]=useState(false),[draft,setDraft]=useState({from:'',to:''});
 const from=parse(draft.from),to=parse(draft.to),range={from,to};
 const valid=(!earliest||from>=earliest)&&closedReportRange(range,includeToday?shiftReportDay(today,1):today);
 function changeOpen(next:boolean){
  setOpen(next);
  if(next){setDraft({from:format(value.from),to:format(value.to)});setMonth(localDate(value.to));setPending(false)}
 }
 function apply(){
  if(valid&&!disabled){onChange(Object.freeze(range));setOpen(false)}
 }
 function choose(date:Date){
  const next=isoDate(date),start=pending&&known(from)?from:next;
  if((earliest&&next<earliest)||next>latest||!known(next)||disabled)return;
  setDraft({from:format(start<=next?start:next),to:format(start<=next?next:start)});setPending(!pending);
 }
 function field(key:'from'|'to',name:string){
  return <label><span>{name}</span><Input inputMode="numeric" autoComplete="off" placeholder={t('ДД.ММ.ГГГГ','DD.MM.YYYY','日.月.年')}
   aria-label={name} value={draft[key]} onFocus={e=>e.currentTarget.select()} onKeyDown={e=>{if(e.key==='Enter'){e.preventDefault();apply()}}}
   onChange={e=>{const raw=mask(e.target.value),iso=parse(raw);setDraft({...draft,[key]:raw});setPending(false);
    if(known(iso)&&iso<=latest&&(!earliest||iso>=earliest))setMonth(localDate(iso));}}/></label>;
 }
 const short=(date:string)=>date.startsWith(today.slice(0,4))?format(date).slice(0,5):format(date);
 const display=orders?.all?orders.allLabel:short(value.from)+(value.from===value.to?'':' – '+short(value.to));
 const trigger=<Button type="button" disabled={disabled} variant="outline" className={'hx-date-trigger '+(statistics?'an-date-button':compact?'period-trigger':'hx-period-field')} aria-label={title+' · UTC · '+display}><CalendarDays aria-hidden="true"/><span>{display}</span><ChevronDown aria-hidden="true"/></Button>;
 const selected={from:known(from)?localDate(from):undefined,to:known(to)&&from<=to?localDate(to):undefined};
 const body=<><div className="hx-date-head" ref={heading} tabIndex={-1}>{mobile?<SheetTitle>{title}</SheetTitle>:<PopoverTitle>{title}</PopoverTitle>}<span>UTC</span></div>
  {orders&&<div className="hx-date-actions">
   <Button type="button" size="sm" variant="ghost" onClick={()=>{onChange({from:today,to:today});setOpen(false)}}>{t('Сегодня','Today','今天')}</Button>
   <Button type="button" size="sm" variant="ghost" onClick={()=>{onChange({from:shiftReportDay(today,-6),to:today});setOpen(false)}}>{t('Неделя','Week','本周')}</Button>
   <Button type="button" size="sm" variant="ghost" data-orders-all-time onClick={()=>{orders.onAll();setOpen(false)}}>{orders.allLabel}</Button>
  </div>}
  <div className="hx-date-scroll"><div className="hx-date-fields">{field('from',t('С','From','开始'))}{field('to',t('По','To','结束'))}</div>
   {!valid&&draft.from.length===10&&draft.to.length===10&&<p className="hx-date-error" role="status">{earliest&&from<earliest?t('История с ','History starts on ','历史记录起始于 ')+format(earliest):t('Выберите до 31 полного дня по UTC.','Select up to 31 full UTC days.','请选择 1–31 天。')}</p>}
   <Calendar month={month} onMonthChange={setMonth} locale={{ru,en:enUS,'zh-Hans':zhCN}[lang]} today={localDate(today)} weekStartsOn={1}
    showOutsideDays={false} fixedWeeks={false} endMonth={localDate(latest)} startMonth={earliest?localDate(earliest):undefined} disabled={earliest?[{before:localDate(earliest)},{after:localDate(latest)}]:{after:localDate(latest)}} className="hx-day-grid"
    mode="range" selected={selected} onSelect={(_,d)=>choose(d)}/>
  </div>
  <div className="hx-date-actions"><Button type="button" variant="outline" onClick={()=>setOpen(false)}>{common.cancel}</Button><Button type="button" onClick={apply} disabled={!valid||disabled}>{common.apply}</Button></div></>;
 const picker=mobile?
  <Sheet open={open} onOpenChange={changeOpen}><SheetTrigger render={trigger}/><SheetPopup side="bottom" className="hx-date-panel hx-date-sheet" initialFocus={heading} closeProps={{'aria-label':common.close}}><SheetDescription className="sr-only">UTC</SheetDescription>{body}</SheetPopup></Sheet>:
  <Popover open={open} onOpenChange={changeOpen}><PopoverTrigger render={trigger}/><PopoverPopup align="end" sideOffset={8} className="hx-date-panel hx-date-popup" initialFocus={heading}>{body}</PopoverPopup></Popover>;
 return compact?picker:<div className="op-field"><span>{title} · UTC</span>{picker}</div>;
}
