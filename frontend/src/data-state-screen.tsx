import {ArrowRight,Inbox,ReceiptText,RefreshCw,TriangleAlert,Store} from 'lucide-react';
import {Card} from './registry/ui/card';
import {Button} from './registry/ui/button';
import {labels,type Lang} from './i18n';
import type {ReactNode} from 'react';
export type DataState='ready'|'empty'|'loading'|'error';
const ru={empty:'Пока нет заказов',emptyHint:'Создайте платёжную ссылку, чтобы принять первый платёж.',loading:'Загрузка данных',error:'Не удалось загрузить данные',retry:'Повторить',overview:'Обзор',orders:'Заказы'};
const en:typeof ru={empty:'No orders yet',emptyHint:'Create a payment link to accept your first payment.',loading:'Loading data',error:'Could not load data',retry:'Try again',overview:'Overview',orders:'Orders'};
const zh:typeof ru={empty:'暂无订单',emptyHint:'创建付款链接以接收第一笔付款。',loading:'正在加载数据',error:'无法加载数据',retry:'重试',overview:'概览',orders:'订单'};
const stateLabels:Record<Lang,typeof ru>={ru,en,'zh-Hans':zh};
function Skeleton({className=''}:{className?:string}){return <span className={'data-skeleton '+className}/>}
export function DataStateScreen({screen,state:shown,lang,onReady,headingAction}:{
 screen:'overview'|'orders'|'projects';state:'loading'|'error'|'empty';lang:Lang;onReady:()=>void;headingAction?:ReactNode;
}){
 const t=stateLabels[lang],l=labels[lang];
 return <section className="data-state-screen" data-state={shown} aria-labelledby="data-state-title">

 <div className="page-heading"><h1 id="data-state-title" tabIndex={-1}>{screen==='overview'?t.overview:l[screen]}</h1>{headingAction}</div>

 {shown==='loading'?<div role="status" aria-busy="true" aria-label={t.loading}>

 <p className="sr-only">{t.loading}</p>

 {screen==='projects'?<Card className="data-skeleton-table data-skeleton-projects" aria-hidden="true"><div className="s-toolbar"><Skeleton className="s-search"/><Skeleton className="s-control"/></div>{[1,2,3].map(i=><div className="s-project-row" key={i}><Skeleton className="s-project-avatar"/><div><Skeleton className="s-project-name"/><Skeleton className="s-project-id"/></div><Skeleton className="s-project-methods"/><Skeleton className="s-project-state"/></div>)}</Card>:<Card className="data-skeleton-table" aria-hidden="true"><div className="s-toolbar"><Skeleton className="s-search"/><Skeleton className="s-control"/></div>{[1,2,3,4,5,6].map(i=><div className="s-table-row" key={i}><Skeleton/><Skeleton/><Skeleton/><Skeleton/></div>)}</Card>}

 </div>:<Card className="data-state-card" role={shown==='error'?'alert':'status'}>

 <div className="data-state-icon">{shown==='error'?<TriangleAlert size={22}/>:screen==='orders'?<ReceiptText size={22}/>:<Inbox size={22}/>}</div>

 <h2>{shown==='error'?t.error:t.empty}</h2>

 {shown==='empty'&&<p>{t.emptyHint}</p>}

 {shown==='error'?<Button data-retry variant="outline" onClick={()=>onReady()}><RefreshCw size={14}/>{t.retry}</Button>:null}
 </Card>}
 </section>
}
