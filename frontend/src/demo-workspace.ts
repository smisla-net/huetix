import type {Owner,OwnerSessionView} from './owner.ts';
import {normalizeSupportedLocale,type Lang} from './locale.ts';
import type {GuestAccess,GuestInvoice} from './demo-transport.ts';
import {demoCatalog,guestOrder,orderIndex} from './demo-catalog.ts';
import {demoProjectIndex,demoReports} from './demo-reports.ts';
import {demoSettingsData,guestRecipientMethods} from './demo-settings-data.ts';

function denied():never{throw new Error('Read-only workspace')}

function canOpen(invoice:GuestInvoice){
 return invoice.status==='paid'&&!!invoice.tx_hash||invoice.status==='pending'&&
   (invoice.last_eligible_height!==undefined||Date.parse(invoice.expires_at)>Date.now());
}

// The shell receives view data, never an owner transport, credential or
// privileged project lease. Only the separately bound guest API can issue.
export function guestWorkspace(guest:GuestAccess,language:()=>Lang,active:()=>boolean,leave:()=>void){
 const catalog=demoCatalog(guest,language);
 const {projects,rows}=catalog;
 const items=projects.map(({id,name})=>({id,name,state:'active' as const}));
 const listeners=new Set<()=>void>();
 let view:Extract<OwnerSessionView,{kind:'authenticated'}>={
  kind:'authenticated',canSetupProjects:true,canCreatePayment:true,
  directory:{kind:'ready',items,selected:items[0].id},
 };
 const selected=(id:string)=>active()&&view.directory.kind==='ready'&&view.directory.selected===id;
 const notify=()=>{for(const listener of listeners)listener()};
 function project(id:string){
  if(!active()||selected(id)||!items.some(item=>item.id===id))return;
  view={...view,directory:{kind:'ready',items,selected:id}};
  notify();
 }
 function refresh(){
  if(!active()||location.hash==='#/orders/create')return;
  view={...view};notify();
 }
 const {settingsRead,...settings}=demoSettingsData(projects,active,guest,catalog.liveProjects);
 const {overview,receiptTotals,...reports}=demoReports(projects,catalog.timeline,active);
 const owner:Owner={
  ...settings,...reports,
  projectSettings(id){
   const setup=settings.projectSettings(id);
   if(!setup||!id)return setup;
   return {...setup,checkoutAnalytics:reports.checkoutAnalyticsReportLease(id,'project')?.analytics};
  },
  guest:{access:guest,project:catalog.project,liveProjects:catalog.liveProjects},
  getSnapshot:()=>view,
  subscribe(listener){listeners.add(listener);return ()=>{listeners.delete(listener)}},
  selectProject:project,factorRequired:()=>false,limited:()=>false,
  restore:denied,login:denied,finishFactor:denied,cancelFactor:denied,retryProjects:denied,
  pause:leave,dispose:leave,
  async logout(){
   if(!active())return denied();
   await guest.logout();
   if(active())leave();
  },
  async workspace(path,signal,body){
   signal.throwIfAborted();
   if(!active())return denied();
   if(path==='overview')return overview(body??{},signal);
   if(path==='project-index'){
    const index=demoProjectIndex(catalog.timeline(),projects,body??{});
    return {projects:index.projects.map(row=>catalog.liveProjects.has(row.project)?
     {...row,methods:guestRecipientMethods(guest.wallet,row.project)}:row)};
   }
   if(path==='order-index')return orderIndex(rows(),body??{});
   if(path==='overview-activity')return catalog.activity();
   if(path==='inbox-count')return {unread:catalog.inbox().reduce((sum,r)=>sum+r.unread,0)};
   const parts=path.split('/');
   const id=parts[0]==='projects'?parts[1]:undefined;
   if(id&&!items.some(project=>project.id===id))return denied();
   const section=id?parts[2]:path;
   if(section==='balances'&&(!body||'read' in body&&body.read===true))return catalog.balances(id);
   if(id&&section==='wallets'){
    if(body||parts.length!==3)return denied();
    if(catalog.liveProjects.has(id))return [];
    // Only illustrated shops have fixture wallets. Do not attach a current
    // address to a different network or include pinned display examples.
    const {wallets}=catalog.balances(id);
    return (await receiptTotals(id,signal)).map(row=>({
     method:row.method,atomic:row.paid_atomic,count:row.payment_count,
     address:wallets.find(wallet=>wallet.network===row.network)?.address??'',
    }));
   }
   const localized=normalizeSupportedLocale(body&&'lang' in body?body.lang:undefined);
   if(section==='inbox'&&(!body||localized&&Object.keys(body).length===1))return catalog.inbox(id,localized);
   if(section==='reply')return catalog.reply(id,body,localized);
   if(id&&section==='order-facts')return catalog.facts(id,body);
   if(id&&section==='notifications'&&!body){
    const row=rows().find(r=>r.project===id&&r.trade===parts[3]);
    if(!row)return denied();
    return {trade_id:row.trade,items:row.invoice?[]:[
     {scope:'project',event:'created',state:'sent',attempts:1,sent:row.at},
     ...(row.included?[{scope:'project',event:'paid',state:'sent',attempts:1,sent:row.included}]:[]),
    ]};
   }
   if(path==='diagnostics'&&!body){
    const data=await settingsRead(path,signal) as object;
    return {...data,orders:rows().length,paid:rows().filter(r=>r.state==='paid').length};
   }
   return settingsRead(path,signal,body);
  },
  async list(id,cursor,signal){
   signal.throwIfAborted();
   if(!selected(id))return denied();
   const page=rows().filter(row=>row.project===id),offset=Number(cursor??0);
   return {orders:page.slice(offset,offset+6).map(catalog.detail),nextCursor:page.length>offset+6?String(offset+6):null};
  },
  async detail(id,trade,signal){
   signal.throwIfAborted();
   if(!selected(id))return denied();
   const row=rows().find(item=>item.project===id&&item.trade===trade);
   return row?catalog.detail(row):denied();
  },
  transferReviewLease(id){
   if(!selected(id))return;
   return {current:()=>selected(id),async transfer(){return {items:[],hasMore:false}},
    async order(reference,signal){
     signal.throwIfAborted();
     if(!selected(id))return denied();
     const row=rows().find(r=>r.project===id&&(r.external===reference||r.trade===reference));
     return row?catalog.detail(row):null;
    },
   };
  },
  paymentCasesLease(id){
   if(!selected(id))return;
   return {current:()=>selected(id),async read(){return {items:[],hasMore:false}}};
  },
  ordinaryInvoice:()=>undefined,
  async supportConversations(){return {kind:'refused'}},
  paidBSCReferenceForDetail:()=>undefined,
  async telegramForDetail(detail,event,signal){
   signal.throwIfAborted();
   const row=guestOrder(detail);
   if(!row||!selected(row.project))return denied();
   const sent=!row.invoice&&(event==='invoice.created'||row.state==='paid')?1:0;
   return {captured:sent,provider_acknowledged:sent,pending:0,retry:0,sending:0,unknown:0,revoked:0,
    intent_only:0,leased:0,failed:0,expired_leases:0};
  },
  async webhookRetryForDetail(){return undefined},
  checkoutForInvoiceDetail:()=>undefined,
  checkoutForDetail(detail){
   const original=guestOrder(detail)?.invoice;
   if(!original||!canOpen(original))return;
   const current=()=>{
    if(!selected(detail.projectID)||!canOpen(original))return false;
    const latest=guest.wallet.invoices.find(row=>row.id===original.id);
    return !!latest&&latest.status===original.status&&latest.address===original.address&&
      latest.amount===original.amount&&latest.amount_usd===original.amount_usd&&latest.method===original.method&&
      latest.recipient_ref===original.recipient_ref&&latest.recipient===original.recipient&&latest.memo===original.memo&&latest.tx_hash===original.tx_hash&&
      latest.expires_at===original.expires_at&&latest.last_eligible_height===original.last_eligible_height&&
      latest.created_at===original.created_at&&latest.checkout_url===original.checkout_url;
   };
   return {
    current,
    watchDeadline(signal,withdraw){
     if(original.status!=='pending'||original.last_eligible_height!==undefined||signal.aborted)return;
     const timer=setTimeout(withdraw,Math.max(0,Date.parse(original.expires_at)-Date.now()));
     signal.addEventListener('abort',()=>clearTimeout(timer),{once:true});
    },
    async read(signal){
     if(!current()||signal.aborted)return;
     try{
      await guest.refresh(signal);
      if(current()&&!signal.aborted)return original.checkout_url;
     }catch{/* A stale guest cannot open or copy this link. */}
    },
   };
  },
 };
 return {owner,refresh};
}
