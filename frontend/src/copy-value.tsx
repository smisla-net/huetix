import {useEffect,useState} from 'react';
import {Check,Copy,TriangleAlert} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Tooltip,TooltipTrigger,TooltipPopup} from './registry/ui/tooltip';
import type {Lang} from './i18n';

export function CopyValue({value,lang,label,copy,disabled}:{value:string;lang:Lang;label?:string;copy?:()=>Promise<boolean>;disabled?:boolean}){
 const [result,setResult]=useState<'copied'|'error'>();
 const name=label??(lang==='ru'?'Скопировать хеш':lang==='en'?'Copy hash':'复制哈希');
 const success=lang==='ru'?'Скопировано':lang==='en'?'Copied':'已复制';
 const failure=lang==='ru'?'Не удалось скопировать':lang==='en'?'Copy failed':'复制失败';
 const text=result==='copied'?success:result==='error'?failure:name;
 useEffect(()=>{setResult(undefined)},[value]);
 useEffect(()=>{
  if(!result)return;
  const reset=window.setTimeout(()=>setResult(undefined),result==='error'?3000:1700);
  return ()=>window.clearTimeout(reset);
 },[result]);
 async function performCopy(){
  if(disabled)return;
  try{
   if(copy){setResult(await copy()?'copied':'error');return;}
   await navigator.clipboard.writeText(value);setResult('copied');
  }catch{setResult('error')}
 }
 return <Tooltip>
  <TooltipTrigger render={<Button type="button" className="pricing-copy" size="icon-sm" variant="ghost" aria-label={name} data-copy-state={result} disabled={disabled} onClick={performCopy}/>}>
   {result==='copied'?<Check size={16}/>:result==='error'?<TriangleAlert size={16}/>:<Copy size={16}/>}
   <span className="sr-only" role="status">{result?text:''}</span>
  </TooltipTrigger>
  <TooltipPopup>{text}</TooltipPopup>
 </Tooltip>;
}
