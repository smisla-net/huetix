import {closedReportRange,type DayRange} from './financial-day-range.ts';
import type {Owner} from './owner.ts';

export function projectOverviewActivityLease(owner:Owner,projectID:string){
 const lease=owner.projectOverviewActivityRead(projectID)??owner.financialReportLease(projectID);
 if(!lease)return;
 return Object.freeze({
  current:lease.current,
  async read(dates:DayRange|null,signal:AbortSignal){
   const live=()=>!signal.aborted&&lease.current();
   if(!live())return {kind:'unavailable',reason:'scope'} as const;
   const range=dates&&closedReportRange(dates,new Date().toISOString().slice(0,10));
   if(!range)return {kind:'unavailable',reason:'range'} as const;
   try{
    const result=await lease.original(range,signal);
    if(!live())return {kind:'unavailable',reason:'scope'} as const;
    if(result.kind==='window-too-large')return result;
    const counts={total:0,waiting:0,paid:0,expired:0,cancelled:0,verifiedPaid:0,paidWithoutVerifiedEffect:0};
    for(const row of result.report.rows){
     counts.total+=row.invoiced.count;
     counts.waiting+=row.statuses.waiting;
     counts.expired+=row.statuses.expired;
     counts.cancelled+=row.statuses.cancelled;
     counts.verifiedPaid+=row.statuses.booked_verified;
     counts.paidWithoutVerifiedEffect+=row.statuses.paid_without_verified_effect;
    }
    counts.paid=counts.verifiedPaid+counts.paidWithoutVerifiedEffect;
    if(!Object.values(counts).every(Number.isSafeInteger))return {kind:'unavailable',reason:'read'} as const;
    return Object.freeze({kind:'issued-cohort' as const,projectID,range,asOf:result.report.asOf,
     basis:'created_at_utc_status_at_snapshot' as const,counts:Object.freeze(counts),
     otherFields:Object.freeze({completeAllRailRegistry:'not-proven' as const,paidIssueDayChart:'unavailable' as const})});
   }catch{
    return {kind:'unavailable',reason:live()?'read':'scope'} as const;
   }
  },
 });
}
