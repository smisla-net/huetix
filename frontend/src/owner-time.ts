import type {Lang} from './i18n';
export type OwnerPreferences={
 zone:string;
 currency:string;
 dateOrder:'dmy'|'mdy'|'ymd';
 separator:'.'|'/'|'-';
 hour12:boolean;
 seconds:boolean;
};
export const ownerDefaults:OwnerPreferences={zone:'UTC',currency:'USDT',dateOrder:'dmy',separator:'.',hour12:false,seconds:false};
let preferences=ownerDefaults;

export function setOwnerTimePreferences(next:OwnerPreferences){
 preferences=next;
}
export function ownerZone(){return preferences.zone}
export function displayCurrency(){
 return preferences.currency;
}

type Stamp=string|number|Date;
const clocks=new Map<string,Intl.DateTimeFormat>();
const plainDay=/^\d{4}-\d{2}-\d{2}$/;
const instant=(s:Stamp)=>{
 if(typeof s!=='string')return new Date(s);
 return new Date(s);
};
function parts(value:Stamp,zone:string){
 const date=instant(value);
 if(!Number.isFinite(+date))return null;
 if(zone==='UTC'){const iso=date.toISOString();return {day:iso.slice(0,10),time:iso.slice(11,19)}}
 if(!clocks.has(zone))clocks.set(zone,new Intl.DateTimeFormat('en-CA',{
   timeZone:zone,hourCycle:'h23',year:'numeric',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit'
 }));
 const fields=Object.fromEntries(clocks.get(zone)!.formatToParts(date).map(p=>[p.type,p.value]));
 return {day:fields.year+'-'+fields.month+'-'+fields.day,time:fields.hour+':'+fields.minute+':'+fields.second};
}
export function dayKey(value:Stamp,zone=preferences.zone){
 if(typeof value==='string'&&plainDay.test(value))return value;
 return parts(value,zone)?.day??'';
}
export function formatDate(value:Stamp,_lang:Lang='ru',year=true,p=preferences){
 const key=dayKey(value,p.zone);
 if(!key)return '—';
 const [y,m,d]=key.split('-'),dict:Record<string,string>={d,m,y};
 return [...p.dateOrder].filter(i=>year||i!=='y').map(i=>dict[i]).join(p.separator);
}
export function formatTime(value:Stamp,_lang:Lang='ru',p=preferences){
 const local=parts(value,p.zone);
 if(!local)return '—';
 const [h,m,s]=local.time.split(':');
 return (p.hour12?String(+h%12||12):h)+':'+m+(p.seconds?':'+s:'')+(p.hour12?(+h<12?'\u00a0AM':'\u00a0PM'):'');
}
// Compare calendar years in the same time zone as the displayed timestamp.
export function formatDay(value:Stamp,lang:Lang='ru',p=preferences){
 const pastYear=dayKey(value,p.zone).slice(0,4)!==dayKey(new Date(),p.zone).slice(0,4);
 return formatDate(value,lang,pastYear,p);
}
export function formatStamp(value:Stamp,lang:Lang='ru',p=preferences){
 if(typeof value==='string'&&plainDay.test(value))return formatDate(value,lang,true,p);
 if(!Number.isFinite(+instant(value)))return '—';
 return formatDay(value,lang,p)+' '+formatTime(value,lang,p);
}

export function zoneLabel(at:Date,zone:string){
 if(zone==='UTC')return zone;
 const offset=new Intl.DateTimeFormat('en-US',{timeZone:zone,timeZoneName:'longOffset'}).formatToParts(at).find(x=>x.type==='timeZoneName')?.value??zone;
 return offset.replace(/^GMT/,'UTC').replace(/^UTC([+-])0?(\d+):(\d\d)$/,(_,sign,h,m)=>'UTC'+sign+h+(m==='00'?'':':'+m));
}
// Use the offset at the invoice instant, including a possible daylight-saving change.
export function formatZonedStamp(value:Stamp,lang:Lang='ru',p=preferences){
 if(typeof value==='string'&&plainDay.test(value))return formatDate(value,lang,true,p);
 const at=instant(value);
 if(!Number.isFinite(+at))return '—';
 return formatDate(at,lang,true,p)+' '+formatTime(at,lang,p)+' · '+zoneLabel(at,p.zone);
}
