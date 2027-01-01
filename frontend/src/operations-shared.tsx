import {useId} from 'react';
import {Button} from './registry/ui/button';
import {Select,SelectTrigger,SelectValue,SelectPopup,SelectItem} from './registry/ui/select';
import {useEffect, useRef, useState} from 'react';
import type {Lang} from './i18n';

export const words = (lang: Lang) => (ru: string, en: string, zh: string) => lang === 'ru' ? ru : lang === 'en' ? en : zh;

export function useOperation() {
 const pending = useRef<AbortController>(undefined);
 const [busy, setBusy] = useState(false);
 const [error, setError] = useState(false);
 useEffect(() => () => {pending.current?.abort();pending.current=undefined;}, []);
 async function operation(run: (signal: AbortSignal) => Promise<void>) {
  if (pending.current) return;
  const request = new AbortController();
  pending.current = request;
  setBusy(true); setError(false);
  try { await run(request.signal); }
  catch { if (!request.signal.aborted) setError(true); }
  finally {
   if (pending.current === request) { pending.current = undefined; setBusy(false); }
  }
 }
 return {busy,error,operation};
}
export function saveDownload(name: string, text: string, type: string) {
 const url = URL.createObjectURL(new Blob([text], {type}));
 const link = document.createElement('a');
 link.download = name;
 link.href = url;
 link.click();
 window.setTimeout(()=>URL.revokeObjectURL(url),1000);
}

export function OperationsPicker<T extends string>({label,value,options,onChange,disabled=false}:{label:string;value:T;options:{value:T;label:string}[];onChange:(value:T)=>void;disabled?:boolean}){
 const id=useId();
 return <div className="op-field"><span id={id}>{label}</span><Select items={options} value={value} disabled={disabled}
  onValueChange={next=>{if(next!==null)onChange(next as T);}}>
  <SelectTrigger aria-labelledby={id}><SelectValue/></SelectTrigger>
  <SelectPopup>{options.map(item=><SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}</SelectPopup>
 </Select></div>;
}
export function OperationsToggle({checked,label,onChange,disabled=false}:{checked:boolean;label:string;onChange:()=>void;disabled?:boolean}){
 return <div className="op-row"><span>{label}</span><Button type="button" role="switch" aria-checked={checked} aria-label={label}
  className="op-switch" variant="outline" disabled={disabled} onClick={onChange}><span/></Button></div>;
}
