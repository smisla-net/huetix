import {useEffect,useState,type KeyboardEvent,type MouseEvent} from 'react';
import {Copy,Check,ExternalLink,Expand} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Dialog,DialogTrigger,DialogPopup,DialogTitle,DialogHeader,DialogFooter,DialogClose} from './registry/ui/dialog';
import type {Lang} from './i18n';
import {explorerReference,splitReference,type ReferenceKind} from './explorers';
import {createCopyDialogLifetime} from './copy-dialog-lifetime';
import './chain-reference.css';
const labels={
 ru:{address:'Полный адрес',transaction:'Полный хеш',view:'Показать полностью',explorer:'Открыть в обозревателе',copy:'Копировать',copied:'Скопировано',close:'Закрыть',error:'Не удалось скопировать'},
 en:{address:'Full address',transaction:'Full transaction hash',view:'Show full value',explorer:'Open in explorer',copy:'Copy',copied:'Copied',close:'Close',error:'Could not copy'},
 'zh-Hans':{address:'完整地址',transaction:'完整交易哈希',view:'显示完整信息',explorer:'在区块浏览器中打开',copy:'复制',copied:'已复制',close:'关闭',error:'复制失败'}
};
type LiveChainExplorer=Readonly<{current():boolean;open():void}>;
export function ChainReference({value,network,kind='address',lang,explicitView=false,copyDisabled=false,hideExplorer=false,liveExplorer,beginCopy}:{value:string;network:string;kind?:ReferenceKind;lang:Lang;explicitView?:boolean;copyDisabled?:boolean;hideExplorer?:boolean;liveExplorer?:LiveChainExplorer;beginCopy?:()=>((()=>boolean)|undefined)}){
 const ref=hideExplorer?null:explorerReference(network,kind,value),parts=splitReference(value),t=labels[lang];
 const [lifetime]=useState(createCopyDialogLifetime);
 const [completion,setCompletion]=useState<{kind:'copied'|'error';valid?:()=>boolean}|null>(null);
 const feedback=completion&&(!beginCopy||completion.valid?.())?completion.kind:null;
 useEffect(()=>{if(feedback==='copied'){const timer=window.setTimeout(()=>setCompletion(null),1700);return ()=>clearTimeout(timer)}},[feedback]);
 const full=<><span className="chain-edge">{parts.start}</span>{parts.middle&&<span className="chain-middle">{parts.middle}</span>}{parts.end&&<span className="chain-edge">{parts.end}</span>}</>;
 const current=()=>liveExplorer?.current()??true;
 const open=(e:MouseEvent<HTMLAnchorElement>|KeyboardEvent<HTMLAnchorElement>)=>{
  e.preventDefault();
  if(liveExplorer?.current())liveExplorer.open();
 };
 // The protected inline link and dialog link never own a native destination.
 // They cannot leak a stale Copy Link/drag/context-menu URL before React renders.
 const explorerProps=liveExplorer?{
  role:'link' as const,tabIndex:0,
  onClick:open,
  onAuxClick:(e:MouseEvent<HTMLAnchorElement>)=>{if(e.button===1)open(e)},
  onKeyDown:(e:KeyboardEvent<HTMLAnchorElement>)=>{if(e.key==='Enter'&&!e.repeat)open(e)},
 }:ref?{href:ref.href,target:'_blank',rel:'noopener noreferrer'}:{};
 async function copy(){
  if(copyDisabled||!current()||(beginCopy&&!lifetime.isOpen()))return;
  const admitted=beginCopy?.();
  if(beginCopy&&!admitted)return;
  const valid=admitted?lifetime.guard(()=>current()&&admitted()):current;
  if(admitted)setCompletion(null);
  try{await navigator.clipboard.writeText(value);if(valid())setCompletion({kind:'copied',valid})}
  catch{if(valid())setCompletion({kind:'error',valid})}
 }
 return <Dialog onOpenChange={open=>{
  if(beginCopy)lifetime.changed(open);
  if(open||beginCopy)setCompletion(null);
 }}>

 <span className={'chain-reference'+(explicitView?' payment-details-chain-reference':'')} data-reference-kind={kind}>

 <DialogTrigger render={<button type="button" className="chain-value" title={t.view} aria-label={t.view+': '+value}/>}>{full}</DialogTrigger>

 {explicitView&&<DialogTrigger render={<button type="button" className="payment-details-chain-view" title={t.view} aria-label={t.view}/> }><Expand size={14} aria-hidden="true"/></DialogTrigger>}
 {ref&&<a className={liveExplorer?"chain-explorer cursor-pointer":"chain-explorer"} {...explorerProps} title={t.explorer+' · '+ref.name} aria-label={t.explorer+' · '+ref.name+': '+value}><ExternalLink size={12} aria-hidden="true"/></a>}

 </span>

 <DialogPopup className={'chain-full-dialog'+(explicitView?' payment-details-chain-full-dialog':'')} closeProps={{'aria-label':t.close}}>

 <DialogHeader><DialogTitle>{t[kind]}</DialogTitle></DialogHeader>

 <div className="chain-full-body"><code className="chain-full-value" dir="ltr">{full}</code><span className={feedback==='error'?'chain-full-feedback':'sr-only'} role="status">{feedback?t[feedback]:''}</span></div>

 <DialogFooter variant="bare" className="chain-full-actions">

 {ref&&<Button variant="outline" render={<a {...explorerProps}/>}>{ref.name}<ExternalLink/></Button>}

 <Button data-full-copy disabled={copyDisabled} onClick={copy}>{feedback==='copied'?<Check/>:<Copy/>}{feedback==='copied'?t.copied:t.copy}</Button>

 </DialogFooter>

 </DialogPopup>
 </Dialog>;
}
