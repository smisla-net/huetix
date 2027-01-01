import {useEffect,useLayoutEffect,useRef,useState} from 'react';
import {Copy,ExternalLink} from 'lucide-react';
import {ownerPaymentCheckoutOrigin} from './api/modules/project/owner-payment-contract';
import type {Lang} from './i18n';
import {isInvoiceMethod,type InvoiceMethod} from './ordinary-invoice-wire';
import {rails,type OrderFilters} from './orders-screen';
import {invoiceOnlyCheckout,copyCurrentCheckoutHref,withCurrentCheckoutHref,type Owner,type OwnerSessionView} from './owner';
import {formatStamp} from './owner-time';
import {translate} from './project-config';
import {Button} from './registry/ui/button';
import './unselected-links.css';

type Session=Extract<OwnerSessionView,{kind:'authenticated'}>;
type Props={owner:Owner;session:Session;lang:Lang;filters:OrderFilters};
type LinkRow={
 project:string;request_id:string;reference:string;amount:string|null;methods:InvoiceMethod[];
 expires_at:string;state:'waiting'|'expired';can_confirm:boolean;
};
type LinkPage={items:LinkRow[];more:boolean};
type LinkState={kind:'loading'|'unavailable'}|{kind:'loaded';page:LinkPage};

const pageSize=20;
const endpoint='unselected-links';
const projectID=/^prj_[a-f0-9]{32}$/;
const requestID=/^[a-f0-9]{32}$/;
const exactUSD=/^(0|[1-9][0-9]{0,28})\.[0-9]{2}$/;
const testTime=(value:unknown):value is string=>typeof value==='string'&&
 /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z$/.test(value)&&Number.isFinite(Date.parse(value));
const asRecord=(value:unknown):Record<string,unknown>=>{
 if(!value||typeof value!=='object'||Array.isArray(value))throw Error('Invalid link response');
 return value as Record<string,unknown>;
};

function readLinkPage(value:unknown,projects:ReadonlyMap<string,string>):LinkPage{
 const data=asRecord(value);
 if(typeof data.more!=='boolean'||!Array.isArray(data.items)||data.items.length>pageSize)throw Error('Invalid link page');
 const keys=new Set<string>();
 const items=data.items.map((item:unknown):LinkRow=>{
  const {project,request_id,reference,amount,methods,expires_at,state,can_confirm}=asRecord(item);
  if(typeof project!=='string'||!projectID.test(project)||!projects.has(project)||
   typeof request_id!=='string'||!requestID.test(request_id)||
   typeof reference!=='string'||reference.length>256||
   !(amount===null||typeof amount==='string'&&exactUSD.test(amount)&&amount!=='0.00')||
   !Array.isArray(methods)||!methods.length||methods.length>12||!methods.every(isInvoiceMethod)||
   new Set(methods).size!==methods.length||!testTime(expires_at)||(state!=='waiting'&&state!=='expired')||
   typeof can_confirm!=='boolean'||state==='expired'&&can_confirm)throw Error('Invalid link');
  const key=project+request_id;
  if(keys.has(key))throw Error('Duplicate link');
  keys.add(key);
  return {project,request_id,reference,amount,methods,expires_at,state,can_confirm:can_confirm&&!invoiceOnlyCheckout()};
 });
 return {items,more:data.more};
}

function confirmedLink(value:unknown,row:LinkRow):string|undefined{
 const data=asRecord(value);
 const href=data.checkout_url;
 if(data.project!==row.project||data.request_id!==row.request_id||data.expires_at!==row.expires_at||
    typeof href!=='string'||href.length>335)return;
 try{
  const url=new URL(href);
  const origin=ownerPaymentCheckoutOrigin(url.origin);
  if(origin&&origin!==location.origin&&!url.port&&/^\/pay\/link\/[a-f0-9]{64}$/.test(url.pathname)&&
     href===origin+url.pathname)return href;
 }catch { return; }
}

export function UnselectedLinks(props:Props){
 const {session,filters}=props;
 if(document.querySelector('meta[name="huetix-demo"][content="guest"]')||
    session.directory.kind!=='ready'||!['all','waiting','expired'].includes(filters.payment)||
    !['all','not_sent'].includes(filters.hook))return null;
 const projects=session.directory.items.filter(p=>p.state==='active'&&(filters.project==='all'||p.id===filters.project));
 const methods=Object.keys(rails).filter(method=>{
  const [network,coin]=rails[method];
  return (filters.network==='all'||filters.network===network)&&(filters.coin==='all'||filters.coin===coin);
 });
 if(!projects.length||!methods.length)return null;
 const project=filters.project==='all'?'':filters.project;
 const query=filters.query.trim();
 const state=filters.payment==='all'?'':filters.payment;
 const oldest=filters.oldestFirst;
 const key=JSON.stringify([project,query,state,oldest,methods,projects.map(p=>[p.id,p.name])]);
 return <LinkList key={key} {...props} names={new Map(projects.map(p=>[p.id,p.name]))}
  search={{project,query,state,methods,oldest}}/>;
}

function LinkList({owner,session,lang,names,search}:Pick<Props,'owner'|'session'|'lang'>&{
 names:ReadonlyMap<string,string>;search:{project:string;query:string;state:string;methods:string[];oldest:boolean};
}){
 const t=translate(lang);
 const [offset,setOffset]=useState(0),[attempt,retry]=useState(0);
 const [revision,refresh]=useState(0);
 const [result,setResult]=useState<LinkState>({kind:'loading'});
 const [notice,setNotice]=useState<'copied'|'failed'>();
 const [working,setWorking]=useState<string>();
 const operation=useRef<AbortController|undefined>(undefined);
 const searchKey=JSON.stringify(search);
 const bindings=useRef({names,search});
 bindings.current={names,search};
 useLayoutEffect(()=>{
  setResult({kind:'loading'});
  setNotice(undefined);
  setWorking(undefined);
  return ()=>{operation.current?.abort();operation.current=undefined};
 },[owner,session,offset,attempt,searchKey]);
 useEffect(()=>{
  const controller=new AbortController();
  const {names,search}=bindings.current;
  const current=()=>!controller.signal.aborted&&owner.getSnapshot()===session;
  owner.workspace(endpoint,controller.signal,{...search,offset}).then(data=>{
   if(!current())return;
   const page=readLinkPage(data,names);
   if(offset&&!page.items.length){setOffset(n=>Math.max(0,n-pageSize));return}
   setResult({kind:'loaded',page});
  }).catch(()=>{if(current())setResult({kind:'unavailable'})});
  return ()=>controller.abort();
 },[owner,session,offset,attempt,searchKey,revision]);
 useEffect(()=>{
  if(result.kind!=='loaded'||!result.page.items.some(row=>row.state==='waiting'))return;
  const controller=new AbortController();
  const check=()=>{
   if(!operation.current&&!document.hidden&&owner.getSnapshot()===session)refresh(n=>n+1);
  };
  window.addEventListener('focus',check,{signal:controller.signal});
  document.addEventListener('visibilitychange',check,{signal:controller.signal});
  // The local clock can retire a control, but only the server assigns the state.
  const now=Date.now();
  const next=Math.min(...result.page.items.filter(row=>row.state==='waiting')
   .map(row=>Date.parse(row.expires_at)).filter(at=>at>now));
  const timer=Number.isFinite(next)?setTimeout(()=>{
   setResult(previous=>previous===result?{kind:'loaded',page:{...result.page,
    items:result.page.items.map(row=>Date.parse(row.expires_at)<=Date.now()?{...row,can_confirm:false}:row)}}:previous);
   check();
  },Math.min(next-now+1,2_147_483_647)):undefined;
  return ()=>{controller.abort();clearTimeout(timer)};
 },[owner,session,result]);
 const act=async(row:LinkRow,copy:boolean)=>{
  if(invoiceOnlyCheckout()||!row.can_confirm||operation.current||owner.getSnapshot()!==session||location.hash!=='#/orders')return;
  if(Date.parse(row.expires_at)<=Date.now()){refresh(n=>n+1);return}
  const popup=copy?null:window.open('about:blank','_blank');
  if(!copy&&!popup){setNotice('failed');return}
  if(popup)popup.opener=null;
  const controller=new AbortController();
  operation.current=controller;
  const current=()=>operation.current===controller&&!controller.signal.aborted&&
   owner.getSnapshot()===session&&location.hash==='#/orders'&&!popup?.closed;
  const access={current:()=>current()&&Date.parse(row.expires_at)>Date.now(),read:async(signal:AbortSignal)=>{
   const response=await owner.workspace(endpoint+'/confirm',signal,{project:row.project,request_id:row.request_id});
   return current()?confirmedLink(response,row):undefined;
  }};
  setNotice(undefined);setWorking(row.project+row.request_id);
  let applied=false;
  try{
   applied=copy?await copyCurrentCheckoutHref(access,controller.signal,current,navigator.clipboard,globalThis.ClipboardItem):
    await withCurrentCheckoutHref(access,controller.signal,current,href=>{popup!.location.replace(href)});
   if(current())setNotice(applied?(copy?'copied':undefined):'failed');
  }catch{
   if(current())setNotice('failed');
  }finally{
   if(!applied)popup?.close();
   if(operation.current===controller){
    operation.current=undefined;setWorking(undefined);
    if(!applied)refresh(n=>n+1);
   }
  }
 };
 const pending=result.kind==='loaded'?result.page.items:[];
 if(result.kind==='loading'||result.kind==='loaded'&&!pending.length&&offset===0)return null;
 const title=t('Ссылки без выбранного способа','Links awaiting a payment method','尚未选择支付方式的链接');
 return <section className="unselected-links" aria-label={title}>
  <h3>{title}</h3>
  <p>{t('Отдельный список по сроку действия ссылок.','A separate list sorted by link expiration.','此列表按链接到期时间单独排序。')}</p>
  {result.kind==='unavailable'&&<div className="unselected-links-feedback" role="alert">
   {t('Не удалось загрузить ссылки.','Could not load links.','无法加载链接。')}
   <Button type="button" variant="outline" size="sm" onClick={()=>retry(n=>n+1)}>{t('Повторить','Retry','重试')}</Button>
  </div>}
  {pending.length>0&&<ul>
   {pending.map(row=>{
    const key=row.project+row.request_id;
    const expired=row.state==='expired';
    return <li key={key} data-unselected-link-state={row.state}>
     <div><strong>{row.reference||names.get(row.project)}</strong>{row.reference&&<span>{names.get(row.project)}</span>}</div>
     <div><strong>{row.amount?row.amount+' USD':t('Свободная сумма','Open amount','自定金额')}</strong>
      <span>{expired?t('Срок истёк','Expired','已过期'):t('Действует до','Expires','到期时间')}{' · '}
       <time dateTime={row.expires_at}>{formatStamp(row.expires_at,lang)}</time></span>
      {!expired&&!row.can_confirm&&<span>{t('Ссылка недоступна','Link unavailable','链接不可用')}</span>}</div>
     {row.can_confirm&&Date.parse(row.expires_at)>Date.now()&&<div className="unselected-link-actions" aria-busy={working===key||undefined}>
      <Button type="button" size="sm" variant="outline" disabled={!!working} onClick={()=>void act(row,false)}>
       <ExternalLink size={14}/>{t('Открыть','Open','打开')}
      </Button>
      <Button type="button" size="sm" variant="outline" disabled={!!working} onClick={()=>void act(row,true)}>
       <Copy size={14}/>{t('Копировать','Copy','复制')}
      </Button>
     </div>}
    </li>;
   })}
  </ul>}
  {notice&&<div className="unselected-links-feedback" role={notice==='failed'?'alert':'status'}>
   {notice==='copied'?t('Ссылка скопирована.','Link copied.','链接已复制。'):
    <>{t('Не удалось подтвердить ссылку.','Could not confirm the link.','无法确认链接。')}
     <Button type="button" variant="outline" size="sm" onClick={()=>retry(n=>n+1)}>{t('Обновить список','Refresh links','刷新链接')}</Button></>}
  </div>}
  {result.kind==='loaded'&&(offset>0||result.page.more)&&<nav aria-label={title}>
   <Button type="button" variant="outline" size="sm" disabled={offset===0} onClick={()=>setOffset(n=>n-pageSize)}>{t('Назад','Previous','上一页')}</Button>
   <Button type="button" variant="outline" size="sm" disabled={!result.page.more} onClick={()=>setOffset(n=>n+pageSize)}>{t('Ещё','Next','下一页')}</Button>
  </nav>}
 </section>;
}
