import type {ReactNode} from 'react';
import {Check} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';

export function Box({title,action,children}:{title?:string;action?:ReactNode;children:ReactNode}){
 return <Card className="op-box">{title&&<header className="op-cardhead"><h3>{title}</h3>{action}</header>}{children}</Card>;
}
export function DataRow({name,value}:{name:ReactNode;value:ReactNode}){
 return <div className="op-row"><span>{name}</span><strong>{value}</strong></div>;
}
export function Tabs<T extends string>({label,value,options,onChange}:{label:string;value:T;options:{value:T;label:string}[];onChange:(next:T)=>void}){
 return <div className="op-tabs" role="group" aria-label={label}>{options.map(o=><Button key={o.value} data-tab={o.value} variant={o.value===value?'secondary':'ghost'} size="sm" aria-pressed={o.value===value} onClick={()=>onChange(o.value)}>{o.label}</Button>)}</div>;
}
export function Notice({children,error=false}:{children:ReactNode;error?:boolean}){
 return <p role={error?'alert':'status'} className={'op-notice'+(error?' is-error':'')}>{!error&&<Check aria-hidden size={15}/>}<span>{children}</span></p>;
}
