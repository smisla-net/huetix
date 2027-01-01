import {useId,useLayoutEffect,useRef,useState,type KeyboardEvent} from 'react';
import {Check,ChevronDown,Search,X} from 'lucide-react';
import {Popover,PopoverTrigger,PopoverPopup} from './registry/ui/popover';
import {Sheet,SheetTrigger,SheetPopup,SheetTitle,SheetDescription} from './registry/ui/sheet';
import {useMediaQuery} from './registry/hooks/use-media-query';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import type {ReactNode} from 'react';
import {fiatSymbol} from './fiat-symbols';
import type {Lang} from './i18n';

export type Choice={value:string;label:string;detail?:string;icon?:string;fiat?:boolean;mark?:ReactNode};
type Props={value:string;options:Choice[];onChange:(value:string)=>void;label:string;placeholder?:string;lang:Lang;disabled?:boolean;showMark?:boolean};

export function ChoiceSelect({value,options,onChange,label,placeholder,lang,disabled=false,showMark=false}:Props){
 const id=useId(),input=useRef<HTMLInputElement>(null),[list,setList]=useState<HTMLDivElement|null>(null);
 const [open,setOpen]=useState(false),[search,setSearch]=useState(''),[active,setActive]=useState(0);
 const selected=options.find(o=>o.value===value);
 const term=search.trim().toLocaleLowerCase();
 const found=options.filter(o=>[o.label,o.detail,o.value,o.value.replaceAll('_',' '),o.fiat?fiatSymbol(o.value):''].join(' ').toLocaleLowerCase().includes(term));
 const searchable=options.length>5;
 const mobile=useMediaQuery('max-md');
 const inSheet=mobile&&searchable;
 const heading=useRef<HTMLSpanElement>(null);
 const close=lang==='ru'?'Закрыть':lang==='en'?'Close':'关闭';
 const current=selected?.value;
 // The portal can mount later than the trigger. Bind to the list itself.
 useLayoutEffect(()=>{
  if(!open||!list)return;
  const row=list.querySelector<HTMLElement>('[aria-selected="true"]')??list.querySelector<HTMLElement>('[role=option]');
  if(!row)return;
  if(!searchable)row.focus({preventScroll:true});
  const offset=row.getBoundingClientRect().top-list.getBoundingClientRect().top;
  list.scrollTop+=offset-(list.clientHeight-row.clientHeight)/2;
 },[list,open,searchable]);
 useLayoutEffect(()=>{
  if(!open||!list)return;
  const node=list;
  const edges=()=>{
   node.dataset.above=String(node.scrollTop>2);
   node.dataset.below=String(node.scrollHeight-node.scrollTop-node.clientHeight>2);
  };
  const observer=new ResizeObserver(edges);
  observer.observe(node);
  edges();node.addEventListener('scroll',edges,{passive:true});
  return ()=>{observer.disconnect();node.removeEventListener('scroll',edges)};
 },[open,list,term,current]);
 const lookup=(lang==='ru'?'Поиск':lang==='en'?'Search':'搜索');
 function choose(option:Choice){
  onChange(option.value);setOpen(false);setSearch('');
 }
 function move(i:number){
  if(!found.length)return;
  const next=Math.max(0,Math.min(i,found.length-1));
  setActive(next);
  const option=list?.children[next] as HTMLElement|undefined;
  if(!searchable)option?.focus({preventScroll:true});
  const box=list;
  if(box&&option){
   const delta=option.getBoundingClientRect().top-box.getBoundingClientRect().top;
   if(delta<0)box.scrollTop+=delta;
   else if(delta+option.offsetHeight>box.clientHeight)box.scrollTop+=delta+option.offsetHeight-box.clientHeight;
  }
 }
 function changeOpen(next:boolean){
  setOpen(next);setSearch('');
  const pos=Math.max(0,options.findIndex(o=>o.value===value));
  setActive(pos);
 }
 function keys(e:KeyboardEvent){
  if(e.nativeEvent.isComposing)return;
  if(e.key==='ArrowDown'||e.key==='ArrowUp'){
   e.preventDefault();move(active+(e.key==='ArrowDown'?1:-1));
  }else if(!searchable&&(e.key==='Home'||e.key==='End')){
   e.preventDefault();move(e.key==='Home'?0:found.length-1);
  }else if(e.key==='Enter'&&e.target===input.current){
   e.preventDefault();if(found[active])choose(found[active]);
  }
 }
 function searchFor(text:string){
  setSearch(text);setActive(0);if(list)list.scrollTop=0;
 }
 const trigger=<Button type="button" variant="outline" className="choice-select-trigger" role="combobox"
   aria-labelledby={id+'-label'+(showMark&&selected?.fiat?' '+id+'-value':'')} aria-controls={open?id+'-options':undefined} aria-expanded={open}
   aria-haspopup={inSheet?'dialog':'listbox'} disabled={disabled}/>;
 const valueView=<>
  {showMark&&selected?.fiat&&selected.mark}
  {selected?.icon&&<img src={selected.icon} alt="" width={24} height={24}/>}
  <span id={showMark&&selected?.fiat?id+'-value':undefined}>{selected?.label??placeholder??label}{!selected?.fiat&&selected?.detail&&<small>{selected.detail}</small>}</span><ChevronDown size={16}/>
 </>;
 const menu=<div className="choice-body">
    {searchable&&<div className="choice-select-search">
     <Search size={16}/>
     <Input ref={input} value={search} role="combobox" aria-autocomplete="list" aria-expanded="true" aria-controls={id+'-options'} aria-activedescendant={found[active]?id+'-item-'+active:undefined} aria-label={lookup+' · '+label} placeholder={lookup+'…'} onChange={e=>searchFor(e.target.value)} onKeyDown={keys}/>
     {search&&<Button type="button" className="choice-clear" aria-label={lang==='ru'?'Очистить поиск':lang==='en'?'Clear search':'清除搜索'} variant="ghost" size="icon-sm" onClick={()=>{searchFor('');input.current?.focus()}}><X/></Button>}
    </div>}
    <div className="choice-select-options" id={id+'-options'} role="listbox" aria-label={label} ref={setList} onKeyDown={keys}>
     {found.map((o,i)=><button type="button" role="option" id={id+'-item-'+i} key={o.value} aria-selected={value===o.value} tabIndex={!searchable&&i===active?0:-1} className={i===active?'focused':''} onPointerMove={e=>{if(e.pointerType==='mouse')setActive(i)}} onClick={()=>choose(o)}>
      {o.fiat&&o.mark}
      {o.icon&&<img src={o.icon} alt="" width={26} height={26}/>}
      <span><strong>{o.label}</strong>{o.detail&&<small>{o.detail}</small>}</span>{value===o.value&&<Check size={16}/>}
     </button>)}
     {!found.length&&<div className="choice-select-empty" role="status">{lang==='ru'?'Ничего не найдено':lang==='en'?'No results':'未找到结果'}</div>}
    </div>
 </div>;
 return <div className="choice-select">
  <span className="pricing-field-label" id={id+'-label'}>{label}</span>
  {inSheet?<Sheet open={open} onOpenChange={changeOpen}>
   <SheetTrigger render={trigger}>{valueView}</SheetTrigger>
   <SheetPopup side="bottom" className="choice-sheet" initialFocus={heading} closeProps={{'aria-label':close}}>
    <div className="choice-head"><SheetTitle><span ref={heading} tabIndex={-1}>{label}</span></SheetTitle></div>
    <SheetDescription className="sr-only">{lookup+' · '+label}</SheetDescription>
    {menu}
   </SheetPopup>
  </Sheet>:<Popover open={open} onOpenChange={changeOpen}>
   <PopoverTrigger render={trigger}>{valueView}</PopoverTrigger>
   <PopoverPopup className="choice-select-popup" align="start" initialFocus={searchable?input:false}>
    {menu}
   </PopoverPopup>
  </Popover>}
 </div>;
}
