import {useEffect,useMemo,useRef,useState,useSyncExternalStore} from 'react';
import {Clock3,RotateCcw} from 'lucide-react';
import {Popover,PopoverTrigger,PopoverPopup} from './registry/ui/popover';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {rateCurrencies} from './rate-rule-model';
import {dayKey,formatDate,formatTime,setOwnerTimePreferences,zoneLabel,type OwnerPreferences} from './owner-time';
import './clock-preferences.css';
import './owner-display.css';
import {ChoiceSelect} from './choice-select';
import coinIcons from './coin-icons';
import {RateFiatMark} from './rate-fiat-mark';

const dateOrders=['dmy','mdy','ymd'] as const;
const separators=['.','/','-'] as const;
type DateOrder=typeof dateOrders[number];
type Separator=typeof separators[number];
type ClockPreference=Readonly<OwnerPreferences>;
const defaults:ClockPreference=Object.freeze({zone:'UTC',currency:'USDT',dateOrder:'dmy',separator:'.',hour12:false,seconds:false});
const key='huetix.owner.clock.v2';
const browserZone=Intl.DateTimeFormat().resolvedOptions().timeZone;
const supportedZones=typeof Intl.supportedValuesOf==='function'?Intl.supportedValuesOf('timeZone'):[];
const zones=[...new Set(['UTC',...supportedZones,browserZone])];
const currencies=['USDT',...rateCurrencies];

function cleanPreference(raw:unknown):ClockPreference|undefined{
 if(typeof raw!=='object'||raw===null)return;
 const saved=raw as Partial<ClockPreference>;
 if(typeof saved.zone!=='string'||!currencies.includes(saved.currency??'')||
    !dateOrders.some(value=>value===saved.dateOrder)||!separators.some(value=>value===saved.separator)||
    typeof saved.hour12!=='boolean'||typeof saved.seconds!=='boolean')return;
 try{new Intl.DateTimeFormat('en',{timeZone:saved.zone});}catch{return}
 return {zone:saved.zone,currency:saved.currency!,dateOrder:saved.dateOrder!,separator:saved.separator!,hour12:saved.hour12,seconds:saved.seconds};
}

function readPreferences():ClockPreference{
 try{
  const raw=window.localStorage.getItem(key);
  if(!raw||raw.length>256)return defaults;
  return cleanPreference(JSON.parse(raw))??defaults;
 }catch{/* The server copy is read when settings open. */}
 return defaults;
}

let preferences=readPreferences();
setOwnerTimePreferences(preferences);
const subscribers=new Set<()=>void>();
function subscribe(listener:()=>void){
 subscribers.add(listener);
 return ()=>{subscribers.delete(listener)};
}
function snapshot(){return preferences}
function updatePreferences(next:ClockPreference,cache=true){
 preferences=next;
 setOwnerTimePreferences(next);
 if(cache)try{
  if(next===defaults)window.localStorage.removeItem(key);
  else window.localStorage.setItem(key,JSON.stringify(next));
 }catch{/* Keep the selection available in memory. */}
 subscribers.forEach(listener=>listener());
}
if(typeof window!=='undefined')window.addEventListener('storage',event=>{
 if(event.key===key||event.key===null)updatePreferences(readPreferences(),false);
});

function clockResponse(raw:unknown){
 const wire=raw as {revision?:number;settings?:Omit<ClockPreference,'dateOrder'>&{date_order?:DateOrder}}|null;
 if(!wire||!Number.isSafeInteger(wire.revision)||Number(wire.revision)<0||!wire.settings)return;
 const value=cleanPreference({...wire.settings,dateOrder:wire.settings.date_order});
 return value?{revision:wire.revision!,value}:undefined;
}

export function useSessionClock(owner:Owner,session:ReturnType<Owner['getSnapshot']>){
 useEffect(()=>{
  const controller=new AbortController(),initial=snapshot();
  void owner.workspace('clock',controller.signal).then(raw=>{
   const response=clockResponse(raw);
   if(response&&!controller.signal.aborted&&owner.getSnapshot()===session&&snapshot()===initial)updatePreferences(response.value);
  }).catch(()=>{/* Continue using the local copy while disconnected. */});
  return ()=>controller.abort();
 },[owner,session]);
}

function dateText(order:DateOrder,separator:Separator,parts:{d:string;m:string;y:string}){
 return Array.from(order,field=>parts[field as keyof typeof parts]).join(separator);
}

function useClock(override?:ClockPreference){
 const saved=useSyncExternalStore(subscribe,snapshot,snapshot);
 const prefs=override??saved;
 const [now,setNow]=useState(()=>new Date());
 useEffect(()=>{
  const step=prefs.seconds?1000:60_000;
  let timer:number|undefined;
  function tick(){
   window.clearTimeout(timer);
   if(document.hidden)return;
   const instant=new Date();
   setNow(instant);
   timer=window.setTimeout(tick,step-instant.getTime()%step);
  }
  tick();
  document.addEventListener('visibilitychange',tick);
  return ()=>{window.clearTimeout(timer);document.removeEventListener('visibilitychange',tick)};
 },[prefs.seconds]);
 const format=useMemo(()=>new Intl.DateTimeFormat('en-GB',{
  timeZone:prefs.zone,year:'numeric',month:'2-digit',day:'2-digit',
  hour:'2-digit',minute:'2-digit',second:'2-digit',hourCycle:'h23',timeZoneName:'longOffset',
 }),[prefs.zone]);
 const parts=Object.fromEntries(format.formatToParts(now).map(part=>[part.type,part.value]));
 const hour=prefs.hour12?String(Number(parts.hour)%12||12).padStart(2,'0'):parts.hour;
 const dayPeriod=prefs.hour12?(Number(parts.hour)<12?' AM':' PM'):'';
 const time=hour+':'+parts.minute+(prefs.seconds?':'+parts.second:'')+dayPeriod;
 const zone=prefs.zone==='UTC'?'UTC':parts.timeZoneName.replace(/^GMT/,'UTC');
 return {prefs,now,date:dateText(prefs.dateOrder,prefs.separator,{d:parts.day,m:parts.month,y:parts.year}),time,zone};
}

const text={
 ru:{title:'Время и валюта',zone:'Часовой пояс',currency:'Валюта текущей оценки',currencyHint:'В этой валюте показывается текущая оценка в заказе при наличии курса. Цена счёта сохраняется в исходной валюте.',
  date:'Формат даты',separator:'Разделитель',dot:'Точка',slash:'Косая черта',dash:'Дефис',hour:'Время',hour24:'24 часа',
  seconds:'Показывать секунды',reset:'Сбросить',clock:'Текущее время'},
 en:{title:'Time & currency',zone:'Time zone',currency:'Current valuation currency',currencyHint:'Use this currency for the current order valuation when a quote is available. The invoice retains its original currency.',
  date:'Date format',separator:'Separator',dot:'Dot',slash:'Slash',dash:'Hyphen',hour:'Time',hour24:'24 hours',
  seconds:'Show seconds',reset:'Reset',clock:'Current time'},
 'zh-Hans':{title:'时间与货币',zone:'时区',currency:'当前估值币种',currencyHint:'有报价时按此币种估算当前订单价值。账单保留原始币种。',
  date:'日期格式',separator:'分隔符',dot:'点号',slash:'斜杠',dash:'连字符',hour:'时间',hour24:'24 小时制',
  seconds:'显示秒',reset:'重置',clock:'当前时间'},
};

export const clockSettingsTitle=(lang:Lang)=>text[lang].title;

export function OwnerClock({lang,header=false,value}:{lang:Lang;header?:boolean;value?:ClockPreference}){
 const {prefs,now,date,time,zone}=useClock(value);
 const description=[text[lang].clock,date,time,prefs.zone,zone===prefs.zone?'':zone].filter(Boolean).join(' · ');
 if(header)return <span className="snapshot-label" title={description} data-owner-clock="header">
  <span className="hx-full-stamp">{date+' '+time+' · '+zone}</span>
  <Popover>
   <PopoverTrigger className="hx-date-only" aria-label={description}><Clock3 size={13}/>{date}</PopoverTrigger>
   <PopoverPopup tooltipStyle className="tabular-nums" data-zone-time>{time} · {zone}</PopoverPopup>
  </Popover>
 </span>;
 return <time className={header?'hx-clock-header':'hx-clock-preview'} data-owner-clock={header?'header':'preview'}
  dateTime={now.toISOString()} title={description} aria-label={description}>
  <Clock3 size={header?13:16} aria-hidden="true"/>
  <span className="hx-clock-value"><span>{date}</span><span>{time}</span></span><span className="hx-clock-offset">{zone}</span>
 </time>;
}

export function currentZoneLabel(){return zoneLabel(new Date(),snapshot().zone)}
const cityNames:Record<string,[string,string]>={
 Kiritimati:['Киритимати','基里蒂马蒂'],Katmandu:['Катманду','加德满都'],Kathmandu:['Катманду','加德满都'],
 Calcutta:['Калькутта','加尔各答'],Kolkata:['Калькутта','加尔各答'],Bangkok:['Бангкок','曼谷'],Seoul:['Сеул','首尔'],
 Auckland:['Окленд','奥克兰'],Toronto:['Торонто','多伦多'],Vancouver:['Ванкувер','温哥华'],Dhaka:['Дакка','达卡'],
 Madrid:['Мадрид','马德里'],Rome:['Рим','罗马'],Warsaw:['Варшава','华沙'],Amsterdam:['Амстердам','阿姆斯特丹'],
 Prague:['Прага','布拉格'],Vienna:['Вена','维也纳'],Helsinki:['Хельсинки','赫尔辛基'],Lisbon:['Лиссабон','里斯本'],
 Chita:['Чита','赤塔'],Kirov:['Киров','基洛夫'],Tomsk:['Томск','托木斯克'],Saratov:['Саратов','萨拉托夫'],
 Astrakhan:['Астрахань','阿斯特拉罕'],Barnaul:['Барнаул','巴尔瑙尔'],Ulyanovsk:['Ульяновск','乌里扬诺夫斯克'],
 Moscow:['Москва','莫斯科'],London:['Лондон','伦敦'],Paris:['Париж','巴黎'],Dubai:['Дубай','迪拜'],
 'New York':['Нью-Йорк','纽约'],'Los Angeles':['Лос-Анджелес','洛杉矶'],Chicago:['Чикаго','芝加哥'],
 Shanghai:['Шанхай','上海'],Tokyo:['Токио','东京'],'Hong Kong':['Гонконг','香港'],Singapore:['Сингапур','新加坡'],
 Berlin:['Берлин','柏林'],Sydney:['Сидней','悉尼'],Istanbul:['Стамбул','伊斯坦布尔'],Almaty:['Алматы','阿拉木图'],
 Kiev:['Киев','基辅'],Kyiv:['Киев','基辅'],Minsk:['Минск','明斯克'],Yerevan:['Ереван','埃里温'],
 Tbilisi:['Тбилиси','第比利斯'],Baku:['Баку','巴库'],Tashkent:['Ташкент','塔什干'],Bishkek:['Бишкек','比什凯克'],
 Kaliningrad:['Калининград','加里宁格勒'],Samara:['Самара','萨马拉'],Yekaterinburg:['Екатеринбург','叶卡捷琳堡'],
 Omsk:['Омск','鄂木斯克'],Novosibirsk:['Новосибирск','新西伯利亚'],Krasnoyarsk:['Красноярск','克拉斯诺亚尔斯克'],
 Irkutsk:['Иркутск','伊尔库茨克'],Yakutsk:['Якутск','雅库茨克'],Vladivostok:['Владивосток','符拉迪沃斯托克'],
 Magadan:['Магадан','马加丹'],Kamchatka:['Камчатка','堪察加'],Anadyr:['Анадырь','阿纳德尔'],Volgograd:['Волгоград','伏尔加格勒'],
};
function zoneOptions(lang:Lang){
 const instant=new Date();
 const options=zones.map(value=>{
  const name=value.split('/').pop()!.replaceAll('_',' ');
  const city=lang==='en'?({Katmandu:'Kathmandu',Calcutta:'Kolkata',Kiev:'Kyiv'} as Record<string,string>)[name]??name:cityNames[name]?.[lang==='ru'?0:1]??name;
  return {value,label:city,detail:value==='UTC'?undefined:zoneLabel(instant,value)};
 });
 return [options[0],...options.slice(1).sort((a,b)=>a.label.localeCompare(b.label,lang))];
}

export function ClockPreferences({lang,compact,owner}:{lang:Lang;compact:boolean;owner?:Owner}){
 const saved=useSyncExternalStore(subscribe,snapshot,snapshot);
 const [draft,setDraft]=useState<ClockPreference>();
 const [revision,setRevision]=useState<number>();
 const [attempt,retry]=useState(0);
 const [failed,setFailed]=useState(false);
 const [pending,setPending]=useState(false);
 const request=useRef<AbortController|undefined>(undefined);
 const prefs=draft??saved;
 const language=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
 const changed=JSON.stringify(prefs)!==JSON.stringify(saved);
 useEffect(()=>{
  if(!owner)return;
  const controller=new AbortController(),session=owner.getSnapshot();
  const active=()=>!controller.signal.aborted&&owner.getSnapshot()===session;
  setFailed(false);setRevision(undefined);
  void owner.workspace('clock',controller.signal).then(raw=>{
   if(!active())return;
   const response=clockResponse(raw);
   if(!response)throw new Error('invalid_clock_settings');
   setRevision(response.revision);setDraft(undefined);updatePreferences(response.value);
  }).catch(()=>{if(active())setFailed(true)});
  return()=>{controller.abort();request.current?.abort();request.current=undefined};
 },[owner,attempt]);
 async function save(){
  if(!owner){updatePreferences(prefs);setDraft(undefined);return;}
  if(revision===undefined||request.current)return;
  const controller=new AbortController(),session=owner.getSnapshot();
  request.current=controller;
  setPending(true);setFailed(false);
  const {dateOrder,...rest}=prefs;
  try{
   const response=clockResponse(await owner.workspace('clock',controller.signal,{...rest,date_order:dateOrder,revision}));
   if(!response)throw new Error('invalid_clock_settings');
   if(!controller.signal.aborted&&owner.getSnapshot()===session){
    setRevision(response.revision);setDraft(undefined);updatePreferences(response.value);
   }
  }catch{if(!controller.signal.aborted&&owner.getSnapshot()===session)setFailed(true)}
  finally{if(request.current===controller){request.current=undefined;setPending(false)}}
 }
 const change=(patch:Partial<ClockPreference>)=>setDraft(old=>({...(old??saved),...patch}));
 const disabled=pending||!!owner&&revision===undefined;
 const p=prefs,t=language,{now}=useClock(prefs);
 // A day above twelve distinguishes month-first and day-first formats.
 const dateExample=dayKey(now,p.zone).slice(0,4)+'-12-31';
 const update=(patch:Partial<OwnerPreferences>)=>{if(!disabled)change(patch)};
 const timeZones=useMemo(()=>zoneOptions(lang),[lang]);
 const currencyOptions=useMemo(()=>{
  const names=new Intl.DisplayNames([lang],{type:'currency'});
  return currencies.map(value=>value==='USDT'?{value,label:value,icon:coinIcons.USDT}:{value,label:value,fiat:true,mark:<RateFiatMark code={value}/>,detail:names.of(value)});
 },[lang]);
 const clockLabel=t('Время','Time','时间');
 const secondsLabel=t('Показывать секунды','Show seconds','显示秒');
 const sepLabel=t('Разделитель','Separator','日期分隔符');
 const reset=t('Сбросить','Reset','重置');
 const separators={'.':t('Точка','Dot','点号'),'/':t('Косая черта','Slash','斜线'),'-':t('Дефис','Dash','连字符')};
 const unchanged=Object.entries(defaults).every(([key,value])=>p[key as keyof OwnerPreferences]===value);
 return <Card className="installation-card inbox-display" data-owner-preferences data-clock-settings data-clock-ready={!owner||revision!==undefined}>
  <header className="installation-card-head">
   <h2>{t('Время и валюта','Time & currency','时间与货币')}</h2>
   <Button size="sm" variant="ghost" data-clock-reset={compact?undefined:true} data-owner-reset disabled={unchanged||disabled} onClick={()=>update(defaults)}><RotateCcw/>{reset}</Button>
  </header>
  <div className="installation-body">
   <div className="inbox-preview" role="timer" aria-label={t('Местное время','Local time','本地时间')}><Clock3 size={17}/><time dateTime={now.toISOString()}>{formatDate(now,lang,true,p)} {formatTime(now,lang,p)}</time><span>{zoneLabel(now,p.zone)}</span></div>
   <div className="inbox-display-grid">
    <div data-owner-zone>
     <select className="sr-only" tabIndex={-1} name="timezone" aria-label={t('Часовой пояс','Time zone','时区')} data-clock-zone disabled={disabled} value={p.zone} onChange={event=>update({zone:event.target.value})}>
      {timeZones.map(option=><option key={option.value} value={option.value}>{option.label}</option>)}
     </select><ChoiceSelect disabled={disabled} label={t('Часовой пояс','Time zone','时区')} lang={lang} value={p.zone} options={timeZones} onChange={zone=>update({zone})}/></div>
    <div data-owner-currency><ChoiceSelect disabled={disabled} label={t('Валюта кабинета','Display currency','显示货币')} lang={lang} value={p.currency} options={currencyOptions} onChange={currency=>update({currency})}/></div>
    <div data-owner-date><ChoiceSelect disabled={disabled} label={t('Формат даты','Date format','日期格式')} lang={lang} value={p.dateOrder}
      options={(['dmy','mdy','ymd'] as const).map(value=>({value,label:formatDate(dateExample,lang,true,{...p,dateOrder:value})}))}
      onChange={value=>update({dateOrder:value as OwnerPreferences['dateOrder']})}/></div>
    <div className="inbox-option"><span>{sepLabel}</span><div role="group" aria-label={sepLabel} data-owner-separator>
     {(['.','/','-'] as const).map(separator=><Button disabled={disabled} variant={p.separator===separator?'secondary':'ghost'} key={separator} aria-label={separators[separator]} title={formatDate(dateExample,lang,true,{...p,separator})} aria-pressed={separator===p.separator} onClick={()=>update({separator})}>{separator}</Button>)}
    </div></div>
    <div className="inbox-option"><span>{clockLabel}</span><div role="group" aria-label={clockLabel} data-owner-hours>
     <Button disabled={disabled} variant={!p.hour12?'secondary':'ghost'} aria-pressed={!p.hour12} onClick={()=>update({hour12:false})}>{t('24 часа','24 hours','24 小时')}</Button>
     <Button disabled={disabled} variant={p.hour12?'secondary':'ghost'} aria-pressed={p.hour12} onClick={()=>update({hour12:true})}>AM / PM</Button>
    </div></div>
    <div className="inbox-seconds"><span>{secondsLabel}</span>
     <button className="installation-toggle" type="button" role="switch" aria-label={secondsLabel} aria-checked={p.seconds} disabled={disabled} data-owner-seconds data-clock-seconds onClick={()=>update({seconds:!p.seconds})}><span/></button>
    </div>
   </div>
   <Button size="sm" variant="ghost" className="inbox-reset" data-clock-reset={compact?true:undefined} data-owner-reset disabled={unchanged||disabled} onClick={()=>update(defaults)}><RotateCcw/>{reset}</Button>
   {failed&&<p role="alert">{language('Настройки недоступны или изменились.','Settings are unavailable or changed.','设置不可用或已更改。')}
    <Button variant="ghost" type="button" onClick={()=>retry(count=>count+1)}>{language('Перечитать','Reload','重新加载')}</Button>
   </p>}
   {changed&&<Button type="button" data-clock-save disabled={disabled||failed}
    onClick={()=>void save()}>{language('Сохранить','Save','保存')}</Button>}
  </div>
 </Card>;
}
