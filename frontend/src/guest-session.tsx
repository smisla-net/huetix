import {useEffect,useState,type ReactNode} from 'react';
import {ordinaryOwnerPage,type Owner} from './owner';
import {DataStateScreen} from './data-state-screen';
import {readOwnerAppearance} from './owner-appearance';
import {enterGuest,type GuestAccess} from './demo-transport';
import {guestWorkspace} from './demo-workspace';
import {readInvoiceDraft,retireInvoiceDraft} from './demo-invoice-draft';
import './guest-session.css';

function recipientDirectory(guest:GuestAccess){
 const wallet=guest.wallet;
 return [wallet.recipient_ref,wallet.example_receivers?.length?'examples':'',...Array.from(new Set(wallet.invoices.map(i=>i.recipient_ref))).filter(id=>id!==wallet.recipient_ref).sort()].join('/');
}

function guestPage(){
 return document.querySelector('meta[name="huetix-demo"]')?.getAttribute('content')==='guest'&&ordinaryOwnerPage();
}

export function GuestSession({children}:{children:(owner:Owner)=>ReactNode}){
 const [attempt,retry]=useState(0);
 const [owner,setWorkspace]=useState<Owner>();
 const [failed,fail]=useState(false);
 const {lang,dark}=readOwnerAppearance();
 useEffect(()=>{
  document.documentElement.lang=lang;
  document.documentElement.classList.toggle('dark',dark);
  const lifetime=new AbortController(),{signal}=lifetime;
  let channel:BroadcastChannel|undefined;
  let scope:string|undefined;
  const active=()=>!signal.aborted&&guestPage();
  const clear=()=>{
   lifetime.abort();
   setWorkspace(undefined);
  };
  const restore=()=>{clear();retry(n=>n+1)};
  const expired=()=>{
   const draft=scope&&readInvoiceDraft(scope);
   if(draft)retireInvoiceDraft(draft);
   restore();
  };
  const leave=()=>{
   try{channel?.postMessage('left')}catch{/* The current tab still discards the old guest session. */}
   expired();
  };
  const checkPage=()=>{if(!guestPage())clear()};
  const show=(event:PageTransitionEvent)=>{if(event.persisted&&guestPage())restore()};
  window.addEventListener('pagehide',clear);
  window.addEventListener('pageshow',show);
  window.addEventListener('hashchange',checkPage);
  window.addEventListener('popstate',checkPage);
  let timer:number|undefined,visibility:(()=>void)|undefined;
  let workspace:ReturnType<typeof guestWorkspace>|undefined;
  fail(false);
  let directory:string;
  const changed=()=>{
   const guest=workspace?.owner.guest?.access;
   if(!guest||!active())return;
   if(directory!==recipientDirectory(guest))restore();
   else workspace?.refresh();
  };
  if(active())void enterGuest(signal,expired,changed).then(guest=>{
   if(!active())return;
   scope=guest.scope;
   try{
    channel=new BroadcastChannel('huetix-demo-guest-session-'+scope);
    channel.onmessage=event=>{if(active()&&event.data==='left')expired()};
   }catch{/* Cross-tab updates are optional. */}
   directory=recipientDirectory(guest);
   workspace=guestWorkspace(guest,()=>readOwnerAppearance().lang,active,leave);
   setWorkspace(workspace.owner);
   let reading=false;
   const schedule=()=>{
    window.clearTimeout(timer);
    if(active()&&!document.hidden)timer=window.setTimeout(update,guest.wallet.invoices.some(row=>row.status==='pending')?8000:45000);
   };
   const update=async()=>{
    if(!active()||document.hidden||reading)return;
    reading=true;
    try{
     await guest.refresh(signal);
    }catch{/* Retain the last known state. Every checkout action rechecks access. */}
    finally{reading=false;schedule()}
   };
   visibility=()=>{if(document.hidden)window.clearTimeout(timer);else void update()};
   document.addEventListener('visibilitychange',visibility);
   window.addEventListener('focus',update,{signal});
   window.addEventListener('huetix-invoice-issued',update,{signal});
   schedule();
  }).catch(()=>{if(active())fail(true)});
  return ()=>{
   lifetime.abort();
   channel?.close();
   window.clearTimeout(timer);
   if(visibility)document.removeEventListener('visibilitychange',visibility);
   window.removeEventListener('pagehide',clear);
   window.removeEventListener('pageshow',show);
   window.removeEventListener('hashchange',checkPage);
   window.removeEventListener('popstate',checkPage);
  };
 },[attempt]);
 if(owner)return children(owner);
 if(!guestPage())return null;
 return <main className="main-content"><DataStateScreen screen="overview" lang={lang} state={failed?'error':'loading'} onReady={()=>retry(n=>n+1)}/></main>;
}
