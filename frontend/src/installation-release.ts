import {composeUpdateCommand,type InstallationUpdateStatus,type InstallationUpdateStatusLease,type ReleaseDetails} from './gateway/update-status.ts';

export type CopyRelease = Readonly<{kind:'image'}|{kind:'command';service:string}>;
export type CopyReleaseResult = 'copied'|'manual'|'unavailable';
type CopyTarget = Readonly<{release:ReleaseDetails;text:string}>;
type ClipboardAccess=Partial<Pick<Clipboard,'write'|'writeText'>>;

function target(status:InstallationUpdateStatus,action:CopyRelease,now:number):CopyTarget|undefined {
 const r=status.release;
 if(status.state!=='available'||!status.buildSHA||!status.installedVersion||!status.candidateVersion||
    !r?.image||r.installedSchema!==r.targetSchema||!Number.isFinite(now)||
    now<r.publishedAt*1000||now>=r.expiresAt*1000)return;
 const text=action.kind==='image'?r.image:composeUpdateCommand(action.service);
 if(text)return {release:r,text};
}

export function releaseImage(status:InstallationUpdateStatus,now:number):string|undefined {
 return target(status,{kind:'image'},now)?.text;
}

export async function copyVerifiedRelease(
 status:InstallationUpdateStatus,action:CopyRelease,lease:InstallationUpdateStatusLease,
 signal:AbortSignal,selected:()=>boolean,clipboard:ClipboardAccess|undefined,
 Item:typeof ClipboardItem|undefined,clock:()=>number=Date.now,
):Promise<CopyReleaseResult> {
 const live=()=>!signal.aborted&&selected()&&lease.current();
 const old=target(status,action,clock());
 if(!old||!live())return 'unavailable';
 let checked:Promise<string|undefined>|undefined;
 const verified=()=>checked??=Promise.resolve().then(async()=>{
  try {
   if(!live())return;
   const fresh=await lease.read(signal),copy=target(fresh,action,clock());
   if(!live()||!copy||copy.text!==old.text||fresh.buildSHA!==status.buildSHA||
      fresh.installedVersion!==status.installedVersion||fresh.candidateVersion!==status.candidateVersion||
      copy.release.image!==old.release.image||copy.release.publishedAt!==old.release.publishedAt||
      copy.release.expiresAt!==old.release.expiresAt||copy.release.installedSchema!==old.release.installedSchema||
      copy.release.targetSchema!==old.release.targetSchema)return;
   return copy.text;
  }catch{return undefined;}
 });
 if(clipboard?.write&&Item){
  let written=false,offered=false;
  const data=verified().then(value=>{
   if(!value||!live()||!target(status,action,clock()))throw Error('installation_release_unavailable');
   offered=true;
   return new Blob([value],{type:'text/plain'});
  });
  void data.catch(()=>undefined);
  // The write starts during the user's activation. The promise never supplies
  // bytes before the original session and exact release are checked again.
  try{await clipboard.write([new Item({'text/plain':data})]);written=true}catch{/* handled below */}
  const value=await verified();
  if(!value||!live()||!target(status,action,clock()))return 'unavailable';
  return written&&offered?'copied':'manual';
 }
 const value=await verified();
 if(!value||!live()||!target(status,action,clock()))return 'unavailable';
 if(!clipboard?.writeText)return 'manual';
 try{await clipboard.writeText(value);return live()?'copied':'unavailable'}catch{return live()?'manual':'unavailable'}
}

export const releasePreferenceKey='huetix.owner.release-reminders.v1';
export type ReleasePreference=Readonly<{kind:'on'}|{kind:'muted'}|{kind:'snoozed';until:number}>;
const auto=Object.freeze({kind:'on'} as const);
export function readReleasePreference(raw:string|null,now:number):ReleasePreference {
 if(raw==='muted')return Object.freeze({kind:'muted'});
 if(raw&&/^day:[1-9][0-9]{10,15}$/.test(raw)){
  const until=Number(raw.slice(4));
  if(Number.isSafeInteger(until)&&until>now&&until-now<=36*60*60_000)return Object.freeze({kind:'snoozed',until});
 }
 return auto;
}
export function snoozeReleasePreference(now:number):ReleasePreference {
 const tomorrow=new Date(now);
 tomorrow.setHours(24,0,0,0);
 const until=tomorrow.valueOf();
 return Number.isSafeInteger(until)&&until>now?Object.freeze({kind:'snoozed',until}):auto;
}
export function writeReleasePreference(value:ReleasePreference):string|null {
 return value.kind==='on'?null:value.kind==='muted'?'muted':'day:'+value.until;
}
