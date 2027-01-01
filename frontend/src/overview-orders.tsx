import {useState,type ReactNode} from 'react';
import {ArrowRight,ChevronRight,MessagesSquare,Store} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Badge} from './registry/ui/badge';
import {Card} from './registry/ui/card';
import {Table,TableHeader,TableRow,TableHead,TableBody,TableCell} from './registry/ui/table';
import {Status,decimalText,networkShort} from './orders-screen';
import {ProjectPicker} from './project-picker';
import {formatDate,formatTime,dayKey} from './owner-time';
import {translate} from './project-config';
import type {Lang} from './i18n';
import './registry-summary.css';

export type OverviewOrder = {
 id:string; project:string; name:string; amount:string; coin:string; network:string;
 original:string; currency:string; estimate?:string; at:string; status:string; unread?:number;
};
export type OrderCounts = Record<'total'|'paid'|'waiting'|'expired'|'cancelled',number>;
export function RecentOrders({lang,rows,unit,onOpen,onOrders,notice,state='ready'}:{
 lang:Lang;rows:readonly OverviewOrder[];unit:string;onOpen:(row:OverviewOrder)=>void;
 onOrders:()=>void;notice?:ReactNode;state?:'ready'|'loading'|'error';
}){
 const [view,setView]=useState<'crypto'|'invoice'|'estimate'>('estimate'),t=translate(lang);
 const latest=t('Последние заказы','Recent orders','最近订单'),all=t('Все заказы','All orders','所有订单');
 const mixed=rows.some(row=>dayKey(row.at)!==dayKey(rows[0]?.at??''));
 const when=(row:OverviewOrder)=>(mixed?formatDate(row.at,lang,false)+' · ':'')+formatTime(row.at,lang);
 const amount=(row:OverviewOrder)=>view==='estimate'?
  <span className="money">{row.estimate===undefined?'—':<>≈ {decimalText(row.estimate)} <span className="money-unit">{unit}</span></>}</span>:
  view==='invoice'?<span className="money">{decimalText(row.original)} <span className="money-unit">{row.currency}</span></span>:
   <span className="money">{decimalText(row.amount)} <span className="money-unit">{row.coin}</span> {row.coin!==networkShort(row.network)&&<span className="order-network-short">{networkShort(row.network)}</span>}</span>;
 const title=(row:OverviewOrder)=>t('Заказ','Order','订单')+' '+row.id+', '+row.name;
 return <Card className="orders-card hx-overview-recent" data-overview-recent={state}>
  <div className="section-heading"><div><h2>{latest}</h2>{!!rows.length&&!mixed&&<span className="latest-date">{formatDate(rows[0].at,lang,false)}</span>}</div>
   <div className="pricing-recent-actions">{!!rows.length&&<div className="pricing-view-switch" role="group" aria-label={t('Валюта отображения','Amount display','金额显示')}>
   {(['crypto','invoice','estimate'] as const).map(v=><button key={v} type="button" aria-pressed={v===view} onClick={()=>setView(v)}>{v==='estimate'?unit:v==='invoice'?t('Счёт','Invoice','账单'):t('Крипто','Crypto','加密货币')}</button>)}</div>}
   <Button variant="ghost" size="sm" aria-label={all} onClick={onOrders}>{all}<ArrowRight size={16}/></Button></div>
  </div>
  {notice?notice:rows.length?<><div className="desktop-orders"><Table aria-label={latest}>
   <TableHeader><TableRow><TableHead>{t('Проект','Project','项目')}</TableHead><TableHead className="text-right">{view==='estimate'?'≈ '+unit:view==='invoice'?t('Сумма счёта','Invoice','账单金额'):t('К переводу','To transfer','转账金额')}</TableHead>
   <TableHead>{t('Оплата','Payment','付款')}</TableHead><TableHead className="text-right">{t('Создан','Created','创建时间')}</TableHead><TableHead className="w-10"><span className="sr-only">{t('Подробнее','Details','详情')}</span></TableHead></TableRow></TableHeader>
   <TableBody>{rows.map(row=><TableRow key={row.project+'/'+row.id} className="order-table-row"><TableCell><button className="order-project" type="button" data-overview-order={row.id} aria-label={title(row)} onClick={()=>onOpen(row)}>
   <span className="project-avatar"><Store size={14}/></span><span><strong>{row.name}</strong><small>{row.id} {!!row.unread&&<Badge size="sm" className="inbox-unread-count" aria-label={t('Непрочитанные обращения','Unread tickets','未读工单')+' · '+row.unread}><MessagesSquare size={12}/>{row.unread>99?'99+':row.unread}</Badge>}</small></span></button></TableCell>
   <TableCell className="text-right">{amount(row)}</TableCell><TableCell><Status status={row.status} lang={lang}/></TableCell>
   <TableCell className="text-right text-muted-foreground tabular-nums"><time dateTime={row.at}>{when(row)}</time></TableCell><TableCell><Button variant="ghost" size="icon-sm" aria-label={title(row)} onClick={()=>onOpen(row)}><ChevronRight size={16}/></Button></TableCell></TableRow>)}</TableBody></Table></div>
   <div className="mobile-order-list">{rows.map(row=><button key={row.project+'/'+row.id} className="mobile-order" data-overview-order={row.id} type="button" onClick={()=>onOpen(row)} aria-label={title(row)}>
    <span className="mobile-order-main"><span className="mobile-order-name">{row.name}</span>{amount(row)}</span>
    <span className="mobile-order-meta"><span className="mobile-order-state"><Status status={row.status} lang={lang}/></span><time dateTime={row.at}>{when(row)}</time></span></button>)}</div></>:<p className="recent-empty">{t('Заказов пока нет','No orders yet','暂无订单')}</p>}
 </Card>;
}

export function RegistrySummary({lang,projects,project,onProject,counts,onOrders,notice}:{
 lang:Lang;projects:readonly {id:string;name:string}[];project:string;onProject:(id:string)=>void;
 counts?:OrderCounts;onOrders:()=>void;notice?:ReactNode;
}){
 const t=translate(lang),metrics=[['total',t('Всего','Total','总计')],['paid',t('Оплачено','Paid','已付款')],['waiting',t('Ожидают','Pending','待付款')],['expired',t('Истекли','Expired','已过期')],['cancelled',t('Отменены','Cancelled','已取消')]] as const;
 return <Card className="registry-summary"><div className="registry-summary-head"><h2>{t('Заказы по статусам','Orders by status','订单状态')}</h2>
  {projects.length>0&&<div data-registry-project><ProjectPicker lang={lang} projects={projects} value={project} allowAll onChange={onProject}/></div>}</div>
 {notice??<div className="registry-summary-grid">{metrics.map(([key,label])=><div data-registry-metric={key} key={key}><strong>{counts?new Intl.NumberFormat(lang).format(counts[key]):'—'}</strong><span>{label}</span></div>)}</div>}
 <div className="registry-summary-footer"><Button variant="ghost" size="sm" onClick={onOrders}>{t('Все заказы','View orders','查看订单')}<ArrowRight/></Button></div></Card>;
}
