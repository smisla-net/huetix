import type {Owner} from './owner';
import type {GuestAccess} from './demo-transport';
import {
 ProjectAPIError,type CoreSource,type NetworkSourceLease,type NetworkSources,type ProjectCredentialInfo,
} from './owner-cookie/project-api.ts';
import type {EthereumReadiness} from './owner-cookie/ethereum-project';
import type {TRONReadiness} from './owner-cookie/tron-project';
import type {InstallationUpdateStatus} from './gateway/update-status';
import type {TelegramOperatorRead,TelegramSettingsView} from './gateway/telegram-settings';
import {rateCurrencies,type RateMarket,type RateSettings} from './rate-rule-model.ts';
import {checkoutAnalyticsRange} from './gateway/checkout-analytics-report.ts';

type DemoProject = Readonly<{id:string;name:string;domain:string}>;
type DemoSettings = Pick<Owner,'projectSettings'|'networkSettings'|'installationUpdateStatusLease'|'publicReleasesLease'|'telegramBot'|'projectTelegram'> & {
 settingsRead(path:string,signal:AbortSignal,body?:object):Promise<unknown>;
};

const checked=new Date().toISOString();
const checkout='https://checkout.example.invalid';
const revision=2;
const sourceReady={revision,configured:true,state:'ready'} as const;
const unknownSource={revision:0,configured:false,state:'unavailable'} as const;
const recipientSources:NetworkSources={bsc:unknownSource,ton:unknownSource,tron:unknownSource,ethereum:unknownSource};
const sources:NetworkSources={
 bsc:sourceReady,ton:sourceReady,tron:sourceReady,ethereum:{revision:1,configured:true,state:'pending'},
};
const heights={bitcoin:926036,litecoin:3038281} as const;
const issuanceFlags={
 bsc:{'usdt.bep20':true,'usdc.bep20':false,'bsc.bnb':false},
 ton:{'usdt.ton':true,'ton.gram':false},
 tron:{'usdt.trc20':true,'tron.trx':false},
 ethereum:{'usdt.erc20':true,'usdc.erc20':false,'ethereum.eth':false},
};
const fixtureMethods=Object.values(issuanceFlags).flatMap(flags=>Object.entries(flags).filter(([,enabled])=>enabled).map(([method])=>method));
const unconfiguredRail={receiving_ready:false,issuance_enabled:false,quote_ready:false};
const unconfiguredTON={sourceState:'ready',receivingReady:false,issuanceEnabled:false,callbackCompatible:false} as const;
const credentials:readonly ProjectCredentialInfo[]=[
 {id:'key_'+'1'.repeat(32),label:'Store integration',state:'active',scopes:['orders:read','orders:create']},
 {id:'key_'+'2'.repeat(32),label:'Previous integration',state:'revoked',scopes:['orders:read']},
];
const callback={destination:'https://store.example.invalid/webhooks/huetix',version:revision};
const telegram:TelegramSettingsView={revision,bot_mode:'global',bot_configured:false,destinations:[]};
// Display quotes for the fixture portfolios only. Invoice pricing always
// goes through the server and never consumes these values.
function portfolioRates():RateMarket{
 const observations={
  'usdt.bep20':'1','usdt.bep20/EUR':'0.92','usdt.bep20/CNY':'7.25','usdc.bep20':'1',
  'usdt.trc20':'1','usdt.ton':'1','usdt.erc20':'1','usdc.erc20':'1',
  'bsc.bnb':'650','ethereum.eth':'3100','bitcoin.btc':'95000','litecoin.ltc':'85','ton.gram':'2.6','tron.trx':'0.28',
 };
 const observed=new Date().toISOString();
 return Object.fromEntries(Object.entries(observations).map(([method,rate])=>[method,{rate,source:'Huetix',observed}]));
}
const rateRules:RateSettings={
 revision,global_revision:1,rules:{},defaults:{},history:{},default_history:{},
 updated:Date.parse(checked)/1000,
};
const botChannel={
 revision,chat:'',enabled:false,created:false,paid:true,commands:false,links:false,
 down:true,partial:true,restored:true,delay:10,locale:'en',
};
const projectBrand={
 logo:'',accent:'#2563eb',language:'en',description:'',help_url:'',return_url:'',
 purpose:true,support:true,audience:false,
};
const release:InstallationUpdateStatus={state:'not_configured'};

function denied():never {
 throw new ProjectAPIError('denied');
}
async function refuse():Promise<never> {
 return denied();
}

/** Local read projections for the owner settings components in the guest workspace. */
export function guestRecipientMethods(wallet:GuestAccess['wallet'],projectID:string){
 return projectID===wallet.recipient_ref?[...new Set(wallet.methods.map(item=>item.method))]:[];
}

export function demoSettingsData(projects:readonly DemoProject[],current:()=>boolean,
 guest:GuestAccess,liveProjects:ReadonlySet<string>):DemoSettings {
 const catalogue=new Map(projects.map(project=>[project.id,{...project}]));
 const first=projects.find(project=>!liveProjects.has(project.id));
 function requireCurrent(signal:AbortSignal) {
  if(!current()||signal.aborted)denied();
 }
 async function read<T>(value:T,signal:AbortSignal):Promise<T> {
  requireCurrent(signal);
  await Promise.resolve();
  requireCurrent(signal);
  return structuredClone(value);
 }
 const networkLease:NetworkSourceLease={
  current,
  networkSources:signal=>read(sources,signal),
  coreSource(network,signal){
   if(!Object.hasOwn(heights,network))return refuse();
   const height=heights[network];
   const status:CoreSource={revision,primary_configured:true,reserve_configured:false,backup_enabled:false,
    issuance_enabled:false,state:'ready',active:'primary',height,tip:height,checked_at:checked,webhooks:'unknown'};
   return read(status,signal);
  },
  saveNetworkSource:refuse,checkNetworkSource:refuse,saveCoreSource:refuse,checkCoreSource:refuse,
 };

 return {
  networkSettings:()=>current()?networkLease:undefined,
  publicReleasesLease:()=>undefined,
  installationUpdateStatusLease:()=>current()?{current,read:signal=>read(release,signal)}:undefined,
  projectSettings(projectID){
   if(!current()||projectID!==null&&!catalogue.has(projectID))return;
   const project=projectID&&catalogue.get(projectID);
   const selected=projectID??'',live=liveProjects.has(selected);
   const ethereum:EthereumReadiness={projectID:selected,address:'',addressHex:'',callbackCompatible:false,
    usdt:unconfiguredRail,usdc:unconfiguredRail,eth:unconfiguredRail};
   const tron:TRONReadiness={projectID:selected,address:'',addressHex:'',callbackCompatible:false,
    usdt:unconfiguredRail,trx:unconfiguredRail};
   return {
    projectID,current,
    create:refuse,selectCreated:denied,
    address:signal=>read(null,signal),setAddress:refuse,
    bscObservation:signal=>read({address:null,prerequisites:live?null:false},signal),
    bscSettings:signal=>read(project&&!live?{
     projectID:project.id,revision,configured:true,usdtEnabled:true,bnbEnabled:false,bnbAvailable:false,bnbReady:false,
    }:null,signal),
    setBSCSettings:refuse,
    bscUSDC:signal=>read({address:'',enabled:false,enrolled:false,held:false,issuance_enabled:false,receiving_ready:false},signal),
    setBSCUSDC:refuse,
    tonReadiness:signal=>read({...unconfiguredTON,owner:null,...(live?{sourceState:'verifying' as const}:{sourceMode:'primary_only' as const})},signal),
    tonUSDTReadiness:signal=>read(live?{...unconfiguredTON,sourceState:'verifying' as const}:unconfiguredTON,signal),
    setTONAddress:refuse,
    tronReadiness:signal=>read(tron,signal),setTRONAddress:refuse,
    ethereumReadiness:signal=>read(ethereum,signal),setEthereumAddress:refuse,
    automaticReceiver:(_rail,signal)=>read(null,signal),setAutomaticReceiver:refuse,
    callback:signal=>read(project&&!live?callback:null,signal),saveCallback:refuse,
    credentials:signal=>read(project&&!live?credentials:[],signal),issue:refuse,revoke:refuse,
    networkSources:live?signal=>read(recipientSources,signal):networkLease.networkSources,saveNetworkSource:refuse,checkNetworkSource:refuse,
    checkoutAnalytics:undefined,confirmAnalyticsExport:async()=>false,
   };
  },
  async telegramBot(signal,request){
   if(request!==undefined)denied();
   return read({revision:String(revision),username:'',mode:'off',state:'off',
    inline:false,commands:false,received:'',delivery:'none'},signal);
  },
  projectTelegram(projectID){
   if(!current()||!catalogue.has(projectID))return;
   const operator:TelegramOperatorRead={settings:telegram,readiness:'ready',verificationAvailable:false};
   return {
    read:signal=>read(telegram,signal),
    readForOperator:signal=>read(operator,signal),
    test:refuse,save:refuse,
   };
  },
  async settingsRead(path,signal,body){
   requireCurrent(signal);
   const query=body as {action?:unknown;network?:unknown;offset?:unknown;before?:unknown;from?:unknown;to?:unknown}|undefined;
   // A few owner reads use a body. Admit only the exact read variants.
   if(path==='issuance'&&query?.action==='read'&&Object.keys(query).length===2&&
      typeof query.network==='string'&&Object.hasOwn(issuanceFlags,query.network)){
    const network=query.network as keyof typeof issuanceFlags;
    return read({network,enabled:issuanceFlags[network],revision,cursor:null,tip:null,checked_at:checked,webhooks:'unknown'},signal);
   }
   if(path==='archive-preview'&&Object.keys(query??{}).length===2&&typeof query?.before==='string'&&
      (query.before===''||/^[a-f0-9]{64}$/.test(query.before))){
    if(query.action==='batches')return read({batches:[],next:''},signal);
    if(query.action==='history')return read({history:[],next:''},signal);
   }
   const matched=/^projects\/([^/]+)\/(.+)$/.exec(path);
   const project=matched&&catalogue.get(matched[1]);
   const section=matched?.[2];
   if(project&&section==='recipient-history'&&Object.keys(query??{}).length===2&&typeof query?.network==='string'&&
      ['bsc','ton','tron','ethereum','bitcoin','litecoin'].includes(query.network)&&
      typeof query.offset==='number'&&Number.isSafeInteger(query.offset)&&query.offset>=0){
    if(liveProjects.has(project.id))return denied();
    return read({network:query.network,items:[],total:0},signal);
   }
   if(project&&section==='audience'&&Object.keys(query??{}).length===2){
    const range=checkoutAnalyticsRange(query?.from,query?.to);
    if(range&&range.to<=new Date().toISOString().slice(0,10))return read({project_id:project.id,enabled:false,...range,days:[]},signal);
   }
   if(body!==undefined)denied();

   switch(path){
    case 'clock':return read({revision,settings:{zone:'UTC',currency:'USDT',date_order:'dmy',
     separator:'.',seconds:false,hour12:false}},signal);
    case 'alerts':return read({settings:botChannel,configured:false,delivered:0,failed:0,
     incidents:[{network:'ethereum',state:'pending',since:checked}]},signal);
    case 'rates':return read({market:portfolioRates(),settings:{revision}},signal);
    case 'rate-rules':return read(rateRules,signal);
    case 'factor':return read({available:true,enabled:false,recovery_remaining:0},signal);
    case 'setup-owner':return read({configured:true,factor_enabled:false},signal);
    case 'staff':return read(first?[{id:'staff-demo',project_id:first.id,project:first.name,
     name:'Store support',role:'support',integration_read:false,access_revision:1,expires:'2026-12-04T11:32:00Z'}]:[],signal);
    case 'audience-policy':return read({enabled:true,proxy:'',header:'',revision},signal);
    case 'maintenance':return read({status:'empty',created:0,source:'',backup:'',runner:false},signal);
    case 'reserve':return read({bsc:{configured:false,revision}},signal);
    case 'diagnostics':return read({projects:catalogue.size,orders:0,paid:0,admin:'https://owner.example.invalid',
     checkout,time:checked,sources},signal);
    case 'demo':return read({origin:'https://demo.example.invalid',revision,project:'',enabled:false,methods:[],
     projects:[...catalogue.values()].map(({id,name})=>({id,name,options:[]}))},signal);
   }
   if(!project)denied();
   const live=liveProjects.has(project.id),origin=live?guest.wallet.checkout_origin:checkout;
   switch(section){
    case 'audience-policy':return read({mode:'device',revision},signal);
    case 'about':return read({name:project.name,domain:project.domain,checkout_origin:origin},signal);
    case 'profile':return read({settings:{...projectBrand,title:project.name,revision},checkout:origin,configured:!live},signal);
    case 'links':return read({methods:live?guestRecipientMethods(guest.wallet,project.id):fixtureMethods,host:new URL(origin).hostname},signal);
    case 'telegram':return read({settings:botChannel,configured:false,checkout:origin,delivered:0,failed:0},signal);
    case 'command-access':return read({channel:revision,revision,members:[]},signal);
    case 'rate-rules':return read(rateRules,signal);
    case 'rates':return read({market:live?{}:portfolioRates(),settings:{revision}},signal);
    case 'sdk-check':return read({items:live?[]:credentials,signing_version:live?0:revision,checkout_origin:origin},signal);
    case 'wallets':return read([],signal);
    case 'balances':return read({at:checked,more:false,wallets:[]},signal);
   }
   const fiat=rateCurrencies.find(value=>'sdk-manual/'+value===section);
   if(fiat)return read({fiat,active:false,current_signing_version:live?0:revision},signal);
   return denied();
  },
 };
}
