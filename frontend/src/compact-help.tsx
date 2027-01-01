import {useState} from 'react';
import {Info} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Dialog,DialogPopup,DialogTitle,DialogDescription} from './registry/ui/dialog';
import type {Lang} from './i18n';
export function CompactHelp({title,body,lang}:{title:string;body:string[];lang:Lang}){
 const [open,setOpen]=useState(false),close=lang==='ru'?'Закрыть':lang==='en'?'Close':'关闭';
 return <><Button type="button" size="icon-sm" variant="ghost" className="payment-help" aria-label={title} title={title} onClick={()=>setOpen(true)}><Info size={16}/></Button><Dialog open={open} onOpenChange={setOpen}><DialogPopup className="compact-help-popup" closeProps={{'aria-label':close}}><div className="sheet-head"><DialogTitle>{title}</DialogTitle><DialogDescription className="sr-only">{title}</DialogDescription></div><div className="payment-help-body">{body.map((s,i)=><p key={i}>{s}</p>)}<Button variant="outline" size="sm" onClick={()=>setOpen(false)}>{close}</Button></div></DialogPopup></Dialog></>
}
