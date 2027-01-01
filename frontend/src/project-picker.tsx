import {useMemo,useState,useRef} from 'react';
import {Activity,Search,ChevronDown,Check,X} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import {Sheet,SheetPopup,SheetTrigger,SheetTitle,SheetDescription} from './registry/ui/sheet';
import {Dialog,DialogPopup,DialogTrigger,DialogTitle,DialogDescription} from './registry/ui/dialog';
import {useIsMobile} from './registry/hooks/use-media-query';
import type {Lang} from './i18n';
import type {OwnerProject as Project} from './owner-cookie/transport.ts';
export const normalizeQuery = (value:string) => value.normalize('NFKC').trim().toLocaleLowerCase();
const displayProjectName=(project:Project,_lang:Lang)=>project.name;
const ru={project:'Проект',select:'Выберите проект',search:'Название или ID проекта',empty:'Проекты не найдены',emptyHint:'Измените запрос.',noProjects:'Нет проектов',denied:'Нет доступа к проектам',error:'Не удалось загрузить проекты',loading:'Загружаем проекты…',stale:'Список устарел. Выбор недоступен до обновления.',cancel:'Отмена',current:'Текущий проект',found:'Найдено',close:'Закрыть'};
const en:typeof ru={project:'Project',select:'Select a project',search:'Project name or ID',empty:'No matching projects',emptyHint:'Change the search.',noProjects:'No projects',denied:'Project access denied',error:'Could not load projects',loading:'Loading projects…',stale:'List is stale. Selection is unavailable until refreshed.',cancel:'Cancel',current:'Current project',found:'Found',close:'Close'};
const zh:typeof ru={project:'项目',select:'选择项目',search:'项目名称或 ID',empty:'未找到项目',emptyHint:'更改搜索内容。',noProjects:'暂无项目',denied:'无项目访问权限',error:'无法加载项目',loading:'正在加载项目…',stale:'列表已过期。刷新前无法选择。',cancel:'取消',current:'当前项目',found:'找到',close:'关闭'};
export const pickerLabels:Record<Lang,typeof ru>={ru,en,'zh-Hans':zh};
type ProjectPickerProps={action?:string;projects:readonly Project[];catalogCase?:'ready'|'loading'|'denied'|'stale'|'error';value:string;onChange:(id:string)=>void;lang:Lang;disabled?:boolean;allowAll?:boolean;allowNone?:boolean;showId?:boolean};
export function ProjectField(props:ProjectPickerProps){
 return <div className="op-field project-choice-field">
  <span>{pickerLabels[props.lang].project}</span>
  <ProjectPicker {...props}/>
 </div>
}
export function ProjectPicker({action,projects,value,onChange,lang,disabled=false,allowAll=false,allowNone=false,showId=false,catalogCase='ready'}:ProjectPickerProps){
 const t=pickerLabels[lang],mobile=useIsMobile(),[open,setOpen]=useState(false),[query,setQuery]=useState(''),[index,setIndex]=useState(0),heading=useRef<HTMLSpanElement>(null),input=useRef<HTMLInputElement>(null),list=useRef<HTMLDivElement>(null);
 const noneLabel=lang==='ru'?'Без проекта':lang==='en'?'Without a project':'无项目';
 const restricted=catalogCase!=='ready';
 const items=useMemo(()=>{
  if(restricted)return [];
  const extra:Project[]=[];
  if(allowAll)extra.push({id:'all',name:lang==='ru'?'Все проекты':lang==='en'?'All projects':'所有项目'} as Project);
  if(allowNone)extra.push({id:'none',name:noneLabel} as Project);
  return extra.length?[...extra,...projects]:projects;
 },[projects,restricted,lang,allowAll,allowNone,noneLabel]);
 const selected=items.find(p=>p.id===value);
 // Search the full catalogue, even when the project grid itself is paginated.
 const searchable=useMemo(()=>items.map(p=>({
  project:p,
  text:normalizeQuery(displayProjectName(p,lang)+' '+p.name+' '+p.id)
 })),[items,lang]);
 const matches=useMemo(()=>{
  const needle=normalizeQuery(query),rows=searchable.filter(row=>row.text.includes(needle)).map(row=>row.project);
  // A complete ID wins over a prefix of the previous selection, e.g. project-10 vs project-100.
  const first=needle?(rows.find(p=>normalizeQuery(p.id)===needle)??selected):selected;
  return first&&rows.includes(first)?[first,...rows.filter(p=>p!==first)]:rows;
 },[query,searchable,selected]);
 function changeOpen(v:boolean){setOpen(v);if(v){setQuery('');setIndex(0)}}
 function choose(id:string){if(!items.some(p=>p.id===id))return;changeOpen(false);onChange(id)}
 function key(e:React.KeyboardEvent){
  if(e.nativeEvent.isComposing||!matches.length)return;
  if(e.key==='Enter'&&matches[index]){e.preventDefault();choose(matches[index].id);return}
  const inSearch=e.currentTarget===input.current;
  const next=e.key==='ArrowDown'?index+1:e.key==='ArrowUp'?index-1:
   !inSearch&&e.key==='Home'?0:!inSearch&&e.key==='End'?matches.length-1:null;
  if(next===null)return;
  e.preventDefault();
  const n=Math.max(0,Math.min(matches.length-1,next));
  setIndex(n);
  const row=list.current?.querySelector<HTMLButtonElement>('[data-picker-index="'+n+'"]');
  if(!inSearch)row?.focus({preventScroll:true});
  row?.scrollIntoView({block:'nearest'});
 }
 const content=<div className="project-picker-body" data-picker-body><div className="project-picker-search"><Search size={16}/><Input ref={input} unstyled data-project-query aria-label={t.search} placeholder={t.search} value={query} onChange={e=>{setQuery(e.target.value);setIndex(0);list.current?.scrollTo(0,0)}} onKeyDown={key} autoComplete="off"/>{query&&<Button className="picker-clear" type="button" size="icon-sm" variant="ghost" aria-label={lang==='ru'?'Очистить поиск':lang==='en'?'Clear search':'清除搜索'} onClick={()=>{setQuery('');setIndex(0);list.current?.scrollTo(0,0);input.current?.focus()}}><X size={16}/></Button>}</div>
 {restricted?<div className="project-picker-empty" role="status">{catalogCase==='denied'?t.denied:catalogCase==='loading'?t.loading:catalogCase==='stale'?t.stale:t.error}</div>:!matches.length?<div className="project-picker-empty" role="status"><strong>{projects.length?t.empty:t.noProjects}</strong>{projects.length>0&&<span>{t.emptyHint}</span>}</div>:<><div className="project-picker-count" role="status">{t.found} · {matches.length}</div><div ref={list} className="project-picker-results" aria-label={t.project}><ProjectRows matches={matches} lang={lang} index={index} value={value} choose={choose} highlight={setIndex} onKey={key}/></div></>}
 <div className="project-picker-footer"><Button type="button" variant="outline" onClick={()=>changeOpen(false)}>{t.cancel}</Button></div></div>;
 const selectedLabel=selected?displayProjectName(selected,lang):t.select;
 const duplicate=selected&&items.some(p=>p.id!==selected.id&&displayProjectName(p,lang)===selectedLabel);
 const suffix=(showId||duplicate)&&selected?selected.id:'';
 const accessibleLabel=selectedLabel+(suffix?' · '+suffix:'');
 const label=action?<><Activity size={15}/>{action}</>:<><span className="project-picker-value" title={accessibleLabel}>{selectedLabel}</span>{suffix&&<code className="project-picker-id">{suffix}</code>}<ChevronDown size={15}/></>;
 const trigger=action?<Button type="button" variant="outline" size="sm" data-project-check data-project-picker disabled={disabled}/>:<Button type="button" variant="outline" className="project-picker-trigger" data-project-picker title={accessibleLabel} aria-label={t.project+': '+accessibleLabel} disabled={disabled}/>;
 if(!mobile)return <Dialog open={open} onOpenChange={changeOpen}>
  <DialogTrigger render={trigger}>{label}</DialogTrigger>
  <DialogPopup className="project-picker-sheet" initialFocus={input} closeProps={{'aria-label':t.close}}>
   <div className="project-drawer-heading"><DialogTitle>{t.select}</DialogTitle><DialogDescription className="sr-only">{t.search}</DialogDescription></div>
   {content}
  </DialogPopup>
 </Dialog>;
 return <Sheet open={open} onOpenChange={changeOpen}>
  <SheetTrigger render={trigger}>{label}</SheetTrigger>
  <SheetPopup initialFocus={heading} side="bottom" className="project-picker-sheet" closeProps={{'aria-label':t.close}}>
   <div className="project-drawer-heading"><SheetTitle><span ref={heading} tabIndex={-1}>{t.select}</span></SheetTitle><SheetDescription className="sr-only">{t.search}</SheetDescription></div>
   {content}
  </SheetPopup>
 </Sheet>
}

// Keep a long result list inside the portal. Closed fields never render these
// buttons, and Tab can leave the list without traversing the whole catalogue.
function ProjectRows({matches,lang,index,value,choose,highlight,onKey}:{
 matches:readonly Project[];lang:Lang;index:number;value:string;
 choose:(id:string)=>void;highlight:(i:number)=>void;onKey:(event:React.KeyboardEvent)=>void;
}){
 return matches.map((p,i)=><button type="button" data-picker-id={p.id} data-picker-index={i} key={p.id}
   className="project-picker-row" tabIndex={i===index?0:-1} data-highlight={i===index}
   aria-current={p.id===value?'true':undefined} onClick={()=>choose(p.id)} onKeyDown={onKey} onFocus={()=>highlight(i)}>
   <span><strong>{displayProjectName(p,lang)}</strong>{p.id!=='none'&&p.id!=='all'&&<code>{p.id}</code>}</span>
   {p.id===value?<Check size={16}/>:null}
 </button>);
}
