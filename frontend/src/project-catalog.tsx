import {useEffect,useRef,useState,type FormEvent} from 'react';
import {ChevronRight,Rows3,ArrowLeft,ArrowRight,LayoutGrid,Plus,Search} from 'lucide-react';
import {useMemo,type CSSProperties} from 'react';
import {Badge} from './registry/ui/badge';
import {Select,SelectItem,SelectPopup,SelectTrigger,SelectValue} from './registry/ui/select';
import {FinancialDays,shiftReportDay} from './financial-days';
import {CoinImage} from './orders-screen';
import {demoOwnerPage,type Owner} from './owner';
import {invoiceMethods} from './ordinary-invoice-wire';
import {useProjectIndex,ProjectBadge,projectTotal,projectNetworks,type ProjectFigures,type ProjectBrand,projectBrand} from './project-index';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Input} from './registry/ui/input';
import {labels,type Lang} from './i18n';
import {translate,problem,type Setup} from './project-config';
import {normalizeQuery,pickerLabels} from './project-picker';
import {ProjectAPIError} from './owner-cookie/project-api.ts';
import type {OwnerProject} from './owner-cookie/transport.ts';
import './project-catalog.css';

const brandAccents={blue:'#497aef',green:'#11a487',purple:'#a465cf',orange:'#d9833e'};
function ProjectLogoImage({logo,initials}:{logo:string;initials:string}){
 const ref=useRef<HTMLCanvasElement>(null);
 const [ready,setReady]=useState(false);
 useEffect(()=>{
  let active=true;
  const bytes=Uint8Array.from(atob(logo),c=>c.charCodeAt(0));
  void createImageBitmap(new Blob([bytes],{type:'image/jpeg'})).then(image=>{
   const canvas=ref.current;
   if(active&&canvas&&image.width<=192&&image.height<=192){
    const context=canvas.getContext('2d');
    if(context){
     canvas.width=image.width;
     canvas.height=image.height;
     context.drawImage(image,0,0);
     setReady(true);
    }
   }
   image.close();
  }).catch(()=>{});
  return ()=>{active=false};
 },[logo]);
 return <>
  {!ready&&<span className="project-avatar-large" aria-hidden="true">{initials}</span>}
  <canvas ref={ref} className="project-avatar-large" hidden={!ready} aria-hidden="true" style={{display:ready?'block':'none'}}/>
 </>;
}
export function ProjectLogo({name,index=0,brand}:{name:string;index?:number;brand?:ProjectBrand}){
 const initials=name.trim().split(/\s+/u).slice(0,2).map(part=>Array.from(part)[0]?.toUpperCase()).join('');
 const saved=projectBrand(brand);
 const accent=saved?.accent?brandAccents[saved.accent]:Object.values(brandAccents)[index%4];
 return <span className="store-avatar" style={{'--avatar-accent':accent} as CSSProperties}>
  {saved?.logo?<ProjectLogoImage key={saved.logo} logo={saved.logo} initials={initials}/>:<span className="project-avatar-large" aria-hidden="true">{initials}</span>}
 </span>;
}

export function ProjectCatalog({items,lang,select,create,owner}:{
 owner:Owner;items:readonly OwnerProject[];lang:Lang;select:(id:string)=>void;create:()=>void;
}){
 const [query,setQuery]=useState(''),[compact,setCompact]=useState(false);
 const [page,setPage]=useState(0),[pageSize,setSize]=useState(24);
 const t=translate(lang),needle=normalizeQuery(query),copy=pickerLabels[lang];
 const today=new Date().toISOString().slice(0,10);
 const [dates,setDates]=useState(()=>({from:shiftReportDay(today,-6),to:today}));
 const matches=useMemo(()=>{
  const rows=items.filter(p=>normalizeQuery(p.name+' '+p.id).includes(needle));
  const exact=rows.findIndex(p=>p.id===needle);
  if(exact>0)rows.unshift(rows.splice(exact,1)[0]);
  return rows;
 },[items,needle]);
 const pages=Math.ceil(matches.length/pageSize),current=Math.min(page,Math.max(0,pages-1));
 const visible=useMemo(()=>matches.slice(current*pageSize,(current+1)*pageSize),[matches,current,pageSize]);
 const [pending,request]=useState<{index:number;prior?:Map<string,ProjectFigures>}>();
 const [failed,showFailure]=useState<number>();
 const requested=pending?matches.slice(pending.index*pageSize,(pending.index+1)*pageSize):visible;
 const {data:result,error,retry,market}=useProjectIndex(owner,requested,dates);
 const data=pending?pending.prior:result;
 const show=(index:number)=>{showFailure(undefined);request({index,prior:data})};
 const cancelPage=()=>{showFailure(undefined);request(undefined)};
 useEffect(()=>{
  if(!pending)return;
  if(error){showFailure(pending.index);request(undefined)}
  else if(result){setPage(pending.index);request(undefined);window.scrollTo(0,0)}
 },[pending,error,result]);
 const search=t('Название или ID проекта','Project name or ID','项目名称或 ID');
 const perPage=t('На странице','Per page','每页');
 return <section className="projects-screen" data-project-catalog>
  <div className="page-heading">
   <div className="heading-with-count"><h1 tabIndex={-1}>{labels[lang].projects}</h1><Badge variant="secondary">{items.length}</Badge></div>
   <Button data-new-project disabled={!!owner?.guest} onClick={create}><Plus/>{t('Создать проект','Create project','创建项目')}</Button>
  </div>
  {items.length>0&&<div className="store-toolbar">
   <div className="catalog-search order-search"><Search size={16}/><Input type="search" name="project-search" aria-label={search}
    placeholder={search} value={query} onChange={e=>{cancelPage();setPage(0);setQuery(e.target.value)}}/></div>
   <FinancialDays {...{lang,today}} compact includeToday value={dates} onChange={v=>{cancelPage();setDates(v)}}/>
   <div className="pricing-view-switch store-view" role="group" aria-label={t('Вид проектов','Project view','项目视图')}>
    {[false,true].map(list=>{
     const title=list?t('Список','List','列表'):t('Карточки','Cards','卡片');
     return <Button key={title} variant="ghost" size="icon" aria-label={title} title={title} aria-pressed={compact===list} onClick={()=>setCompact(list)}>{list?<Rows3/>:<LayoutGrid/>}</Button>
    })}
   </div>
  </div>}
  <div className="projects-list store-grid" data-compact={compact} data-limited={items.length<=3}>
   {visible.map(item=>{
    const figures=data?.get(item.id),total=figures&&projectTotal(figures,owner.guest?.liveProjects.has(item.id)?{}:market);
    const nets=projectNetworks.filter(n=>figures?.methods.some(method=>invoiceMethods[method].endsWith(' · '+n.short)));
    const active=nets.length>0,description='store-metrics-'+item.id;
    return <Card className="project-list-card store-card" key={item.id}>
     <button type="button" className="project-list-link store-link" data-open-project={item.id} aria-label={item.name} aria-describedby={description} onClick={()=>select(item.id)}>
      <span className="store-identity">
       <ProjectLogo name={item.name} index={items.indexOf(item)} brand={figures?.brand}/>
       <span className="store-name">
        <strong title={item.name}>{item.name}</strong>
        <span className="store-meta"><code title={item.id} className="max-w-[42%] truncate">{item.id}</code><ProjectBadge count={figures?.unread} lang={lang}/>
         <span className="project-live-state" data-active={active}><i aria-hidden="true"/>{active?t('Активен','Active','已启用'):t('Не проверено','Unverified','未验证')}</span>
        </span>
       </span>
      </span>
      <ChevronRight className="project-chevron" size={17} aria-hidden="true"/>
      <span id={description} className="store-metrics">
       <span className="store-paid">
        <span className="store-full-label">{t('Оплачено по счетам','Paid invoice total','已支付账单总额')}</span>
        <span className="store-short-label">{t('Оплачено','Paid','已付款')}</span>
        <span className="store-totals">
         {figures?.paid&&total?<span data-currency={total.currency}><strong>{total.value}</strong> {total.currency}</span>:
          <span className="store-empty">{figures?.paid===0?t('Нет оплат','No payments','暂无收款'):'—'}</span>}
        </span>
       </span>
       <span className="store-counts">
        <span>{labels[lang].orders}<strong data-store-orders>{figures?.total??'—'}</strong></span>
        <span>{t('Оплачено','Paid','已付款')}<strong data-store-paid>{figures?.paid??'—'}</strong></span>
       </span>
      </span>
      <span className="store-networks">{t('Сети','Networks','网络')}
       <span>{nets.length?nets.map(n=><span key={n.short} title={n.name}><CoinImage coin={n.coin}/><span className="sr-only">{n.short} </span></span>):'—'}</span>
      </span>
     </button>
    </Card>
   })}
  </div>
  {pages>1&&<nav className="pricing-pagination" aria-label={t('Страницы проектов','Project pages','项目分页')}>
   <span>{current*pageSize+1}–{Math.min((current+1)*pageSize,matches.length)} / {matches.length}</span>
   <label>{perPage}<Select value={String(pageSize)} onValueChange={n=>{if(n){cancelPage();setSize(Number(n));setPage(0)}}}>
    <SelectTrigger aria-label={perPage} size="sm"><SelectValue/></SelectTrigger>
    <SelectPopup>{[24,48,96].map(n=><SelectItem value={String(n)} key={n}>{n}</SelectItem>)}</SelectPopup></Select>
   </label>
   <div><Button size="icon-sm" variant="outline" onClick={()=>show(current-1)} disabled={!!pending||current===0} aria-label={t('Предыдущая страница','Previous page','上一页')}><ArrowLeft size={16}/></Button>
    <span aria-live="polite">{current+1} / {pages}</span>
    <Button size="icon-sm" variant="outline" onClick={()=>show(current+1)} disabled={!!pending||current+1===pages} aria-label={t('Следующая страница','Next page','下一页')}><ArrowRight size={16}/></Button></div>
  </nav>}
  {pending&&<p className="owner-page-result" role="status">{t('Загрузка страницы…','Loading page…','正在加载…')}</p>}
  {!pending&&(error||failed!==undefined)&&<div className="owner-page-result"  role="status">{t('Не удалось загрузить страницу','Could not load this page','页面加载失败')} <Button size="sm" variant="outline" onClick={()=>failed===undefined?retry():show(failed)}>{t('Повторить','Retry','重试')}</Button></div>}
  {!matches.length&&<p role="status">{items.length?copy.empty:copy.noProjects}</p>}
 </section>;
}

export function CreateProject({api,lang,cancel,reload,onCreated,readOnly=false}:{readOnly?:boolean;api:Setup;onCreated:(id:string)=>void;lang:Lang;cancel:()=>void;reload:()=>void}){
 const t=translate(lang),title=t('Создать проект','Create project','创建项目');
 const [value,setValue]=useState(''),[busy,setBusy]=useState(false),[error,setError]=useState(''),[unknown,setUnknown]=useState(false);
 const pending=useRef<AbortController|null>(null);
 useEffect(()=>()=>{pending.current?.abort();pending.current=null},[]);
 async function submit(event:FormEvent){
  event.preventDefault();
  if(readOnly||pending.current||unknown||!value.trim()||!api.current()||!api.selectCreated)return;
  const controller=new AbortController(),signal=controller.signal;
  const live=()=>pending.current===controller&&!signal.aborted&&api.current();
  pending.current=controller;
  setBusy(true);setError('');
  try{
   const created=await api.create(value.trim(),signal);
   if(live()){api.selectCreated(created);onCreated(created.id)}
  }catch(reason){
   if(live()){
    setError(problem(reason,lang));
    setUnknown(!(reason instanceof ProjectAPIError&&['invalid','conflict','denied'].includes(reason.kind)));
   }
  }finally{
   if(live())setBusy(false);
   if(pending.current===controller)pending.current=null;
  }
 }
 return <section className="projects-screen" data-project-create>
  <div className="page-heading"><h1 tabIndex={-1}>{title}</h1></div>
  <Card className="project-form-card create-project-card">
    <form onSubmit={submit} autoComplete="off">
     <div className="project-field"><label htmlFor="new-project-name">{demoOwnerPage()?t('Название проекта','Project name','项目名称'):t('Название магазина','Store name','店铺名称')}</label>
      <Input id="new-project-name" name="create" required maxLength={128} value={value} disabled={readOnly||busy||unknown} spellCheck={false}
       placeholder={demoOwnerPage()?t('Мой проект','My project','我的项目'):t('Мой магазин','My store','我的商店')} onChange={e=>setValue(e.target.value)}/>
     </div>
     {error&&<p role="alert">{error}</p>}
     <div className="project-form-actions">
      {unknown?<Button type="button" onClick={reload}>{t('Обновить список','Refresh projects','刷新项目')}</Button>:
       <Button type="submit" disabled={readOnly||!value.trim()||busy||!api.selectCreated} loading={busy}>{title}</Button>}
      {!unknown&&<Button type="button" variant="outline" onClick={cancel} disabled={busy}>{t('Отмена','Cancel','取消')}</Button>}
     </div>
    </form>
  </Card>
 </section>;
}
