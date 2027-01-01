import {checkoutAnalyticsRange} from './gateway/checkout-analytics-report.ts';

export type DayRange=Readonly<{from:string;to:string}>;
const unit=86_400_000;
const clock=(value:string)=>Date.parse(value+'T00:00:00Z');
const day=(timestamp:number)=>new Date(timestamp).toISOString().slice(0,10);

export function shiftReportDay(value:string,days:number){return day(clock(value)+days*unit)}

export function knownReportDay(value:string){
 return /^\d{4}-\d\d-\d\d$/.test(value)&&!value.startsWith('0000')&&Number.isFinite(clock(value))&&day(clock(value))===value;
}

export function closedReportRange(value:DayRange,today:string){
 if(!knownReportDay(value.from)||!knownReportDay(value.to)||!knownReportDay(today)||value.to>=today)return;
 return checkoutAnalyticsRange(value.from,shiftReportDay(value.to,1));
}

export function defaultFinancialDays(today:string):DayRange{
 return Object.freeze({from:shiftReportDay(today,-7),to:shiftReportDay(today,-1)});
}
