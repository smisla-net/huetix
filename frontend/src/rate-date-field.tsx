import {useRef,useState} from 'react';
import {enUS,ru,zhCN} from 'date-fns/locale';
import {CalendarDays} from 'lucide-react';
import type {Lang} from './i18n';
import {formatDate} from './owner-time';
import {translate} from './project-config';
import {Button} from './registry/ui/button';
import {Calendar} from './registry/ui/calendar';
import {Input} from './registry/ui/input';
import {Popover,PopoverPopup,PopoverTitle,PopoverTrigger} from './registry/ui/popover';
import {Sheet,SheetDescription,SheetPopup,SheetTitle,SheetTrigger} from './registry/ui/sheet';
import {useMediaQuery} from './registry/hooks/use-media-query';
import './calendar-picker.css';

function isoDate(date:Date){
 return [date.getFullYear(),String(date.getMonth()+1).padStart(2,'0'),String(date.getDate()).padStart(2,'0')].join('-');
}
function calendarDate(raw:string){
 const [year,month,day]=raw.split('-').map(Number);
 const value=new Date(year,(month??1)-1,day??1,12);
 return isoDate(value)===raw?value:undefined;
}

// The date editor displays UTC explicitly. A day selected with the local
// calendar is converted by its calendar components, independent of browser TZ.
export function RateDateField({lang,title,value,onChange,disabled=false,dateOnly=false}:{
 lang:Lang;title:string;value?:string;onChange:(next:string)=>void;disabled?:boolean;dateOnly?:boolean;
}){
 const t=translate(lang);
 const [open,setOpen]=useState(false),[day,setDay]=useState(''),[clock,setClock]=useState('');
 const [month,setMonth]=useState(new Date());
 const heading=useRef<HTMLDivElement>(null);
 const mobile=useMediaQuery('max-md');
 const stamp=value?new Date(value):undefined;
 const shown=stamp&&Number.isFinite(+stamp)?stamp.toISOString().slice(0,16):'';
 const display=shown?formatDate(shown.slice(0,10),lang)+(dateOnly?'':' · '+shown.slice(11,16)):'—';
 const parsedDay=calendarDate(day);
 const valid=!!parsedDay&&/^(?:[01][0-9]|2[0-3]):[0-5][0-9]$/.test(clock);
 function changeOpen(next:boolean){
  if(next){
   const initial=shown||new Date().toISOString().slice(0,16);
   setDay(initial.slice(0,10));setClock(initial.slice(11,16));setMonth(calendarDate(initial.slice(0,10))??new Date());
  }
  setOpen(next);
 }
 function apply(){
  if(!valid)return;
  onChange(dateOnly?day:new Date(day+'T'+clock+'Z').toISOString());
  setOpen(false);
 }
 const trigger=<Button type="button" disabled={disabled} variant="outline" className="hx-date-trigger hx-date-control"
  aria-label={[title,'UTC',display].join(' · ')}><CalendarDays aria-hidden/><span>{display}</span></Button>;
 const body=<>
  <div className="hx-date-head" ref={heading} tabIndex={-1}>
   {mobile?<SheetTitle>{title}</SheetTitle>:<PopoverTitle>{title}</PopoverTitle>}<span>UTC</span>
  </div>
  <div className="hx-date-scroll">
   <div className="hx-date-fields">
    <label>{t('Дата','Date','日期')}<Input maxLength={10} placeholder="YYYY-MM-DD" value={day} onChange={event=>{
     const next=event.target.value;setDay(next);const parsed=calendarDate(next);if(parsed)setMonth(parsed);
    }}/></label>
    {!dateOnly&&<label>{t('Время','Time','时间')}<Input maxLength={5} inputMode="numeric" placeholder="HH:MM" value={clock}
     onChange={event=>setClock(event.target.value)}/></label>}
   </div>
   <Calendar className="hx-day-grid" mode="single" month={month} onMonthChange={setMonth} weekStartsOn={1}
    showOutsideDays={false} fixedWeeks={false} locale={{ru,en:enUS,'zh-Hans':zhCN}[lang]} selected={parsedDay}
    onSelect={(_,selected)=>setDay(isoDate(selected))}/>
  </div>
  <div className="hx-date-actions">
   <Button type="button" variant="outline" onClick={()=>setOpen(false)}>{t('Отмена','Cancel','取消')}</Button>
   <Button type="button" onClick={apply} disabled={!valid}>{t('Применить','Apply','应用')}</Button>
  </div>
 </>;
 return mobile?<Sheet open={open} onOpenChange={changeOpen}>
  <SheetTrigger render={trigger}/><SheetPopup side="bottom" className="hx-date-panel hx-date-sheet" initialFocus={heading}
   closeProps={{'aria-label':t('Закрыть','Close','关闭')}}><SheetDescription className="sr-only">UTC</SheetDescription>{body}</SheetPopup>
 </Sheet>:<Popover open={open} onOpenChange={changeOpen}>
  <PopoverTrigger render={trigger}/><PopoverPopup align="end" sideOffset={8} className="hx-date-panel hx-date-popup" initialFocus={heading}>
   {body}
  </PopoverPopup>
 </Popover>;
}
