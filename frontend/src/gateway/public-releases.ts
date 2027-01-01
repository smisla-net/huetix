export const publicReleasesPath='/api/admin/public-releases';
export const publicReleasesURL='https://github.com/smisla-net/huetix/releases';

type Release=Readonly<{tag:string;publishedAt:number;prerelease:boolean;commitSHA?:string}>;
export type PublicReleases=Readonly<{
 state:'pending'|'current'|'unavailable'|'disabled';syncedAt?:number;releases:readonly Release[];
}>;
export type PublicReleasesLease=Readonly<{
 current():boolean;
 read(refresh:boolean,signal:AbortSignal):Promise<PublicReleases>;
}>;

const states=new Set(['pending','current','unavailable','disabled']);
const tagPattern=/^v(?:0|[1-9][0-9]{0,8})\.(?:0|[1-9][0-9]{0,8})\.(?:0|[1-9][0-9]{0,8})$/;
const shaPattern=/^[a-f0-9]{40}$/;
const record=(value:unknown):value is Record<string,unknown>=>!!value&&typeof value==='object'&&!Array.isArray(value);
const stamp=(value:unknown):value is number=>typeof value==='number'&&Number.isSafeInteger(value)&&value>0&&value<=253402300799;
const sha=(value:unknown):value is string=>typeof value==='string'&&value.length===40&&shaPattern.test(value)&&value!=='0'.repeat(40);

export function parsePublicReleases(wire:unknown):PublicReleases|undefined {
 if(!record(wire)||Object.keys(wire).length!==2||wire.code!==200||!record(wire.data))return;
 const {state,synced_at,releases}=wire.data;
 if(typeof state!=='string'||!states.has(state)||Object.keys(wire.data).length!==(synced_at===undefined?2:3)||
    !Array.isArray(releases)||releases.length>30||synced_at!==undefined&&!stamp(synced_at))return;
 if(state==='current'&&synced_at===undefined||synced_at!==undefined&&(state==='pending'||state==='disabled')||
    releases.length>0&&synced_at===undefined)return;
 const seen=new Set<string>();
 const items:Release[]=[];
 for(const item of releases){
  if(!record(item))return;
  const {tag,published_at,prerelease,commit_sha}=item;
  if(typeof tag!=='string'||!tagPattern.test(tag)||tag.trim()!==tag||seen.has(tag)||!stamp(published_at)||typeof prerelease!=='boolean'||
     Object.keys(item).length!==(commit_sha===undefined?3:4)||commit_sha!==undefined&&!sha(commit_sha))return;
  seen.add(tag);
  items.push({tag,publishedAt:published_at,prerelease,...(commit_sha===undefined?{}:{commitSHA:commit_sha})});
 }
 return {state:state as PublicReleases['state'],syncedAt:synced_at,releases:items};
}

export function publicBuildURL(build:string,feed:PublicReleases|undefined):string|undefined {
 if(sha(build)&&feed?.releases.some(release=>release.commitSHA===build))return 'https://github.com/smisla-net/huetix/commit/'+build;
}
