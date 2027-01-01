import {useId} from 'react';
import {Select,SelectTrigger,SelectValue,SelectPopup,SelectItem} from './registry/ui/select';
type Option<T extends string>={value:T;label:string};

export function AlertChoice<T extends string>({label,value,options,onChange,disabled=false}:{label:string;value:T;options:Option<T>[];onChange:(v:T)=>void;disabled?:boolean}){
 const id=useId();
 return <div className="op-field"><span id={id}>{label}</span><Select items={options} value={value} onValueChange={v=>{if(v!==null)onChange(v as T)}} disabled={disabled}><SelectTrigger aria-labelledby={id}><SelectValue/></SelectTrigger><SelectPopup>{options.map(o=><SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}</SelectPopup></Select></div>;
}
