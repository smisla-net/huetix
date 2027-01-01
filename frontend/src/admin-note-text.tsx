import {useState} from 'react';
import {Button} from './registry/ui/button';
import {Dialog,DialogTrigger,DialogPopup,DialogHeader,DialogTitle,DialogDescription,DialogFooter} from './registry/ui/dialog';
import {adminLabels} from './order-admin-i18n';
import type {Lang} from './i18n';
export function AdminNoteText({value,title,orderId,lang,className='',prefix=''}:{value:string;title:string;orderId:string;lang:Lang;className?:string;prefix?:string}){
 const t=adminLabels[lang],[open,setOpen]=useState(false);
 const lines=value.split('\n');
 const long=value.length>240||lines.length>5;
 const excerpt=lines.slice(0,5).join('\n').slice(0,240);
 const preview=long?excerpt.trimEnd()+'…':value;
 return <div className={'admin-note-text '+className} data-admin-text-length={value.length}>

 <p className="admin-note-preview" data-admin-text-preview>{prefix}{preview}</p>

 {long&&<Dialog open={open} onOpenChange={setOpen}><DialogTrigger render={<Button type="button" variant="outline" size="sm" className="admin-read-full" data-admin-read-full aria-label={t.readFull+': '+title}/>}>{t.readFull}</DialogTrigger><DialogPopup className="admin-full-note-dialog" closeProps={{'aria-label':t.close}}>

 <DialogHeader><DialogTitle>{title}</DialogTitle><DialogDescription>{orderId}</DialogDescription></DialogHeader>

 <div className="admin-full-note-body" data-admin-full-text tabIndex={0}>{value}</div>

 <DialogFooter variant="bare"><Button onClick={()=>setOpen(false)}>{t.close}</Button></DialogFooter>

 </DialogPopup></Dialog>}
 </div>
}
