import {useState,useEffect,useRef} from 'react';
import {Activity,Download,RefreshCw} from 'lucide-react';
import type {Owner} from './owner';
import {Button} from './registry/ui/button';
import {Dialog,DialogDescription,DialogPopup,DialogTitle} from './registry/ui/dialog';
import {closedReportRange,defaultFinancialDays} from './financial-days';
import {formatDay,formatStamp} from './owner-time';
import {translate,type Setup} from './project-config';
import type {Lang} from './i18n';
import {isInvoiceMethod,type InvoiceMethod} from './ordinary-invoice-wire';
import {checkoutAnalyticsMethodView,type Analytics,type CheckoutAnalyticsMethod} from './gateway/checkout-analytics-report.ts';

export function ProjectCheck({lang,api,name,owner,projectID,onClose,onSettings,onOrders,onReport}:{lang:Lang;api:Pick<Setup,'checkoutAnalytics'|'current'>;onClose?:()=>void;name:string;owner:Owner;projectID:string;onSettings?:()=>void;onOrders:()=>void;onReport:()=>void}){
 const t=translate(lang);
 const [open,show]=useState(!!onClose),[attempt,next]=useState(0);
 const [snapshot,record]=useState<{analytics?:Analytics;methods?:InvoiceMethod[];checked:string}>();
 const today=new Date().toISOString().slice(0,10),dates=defaultFinancialDays(today);
 useEffect(()=>{
  if(!open)return;
  const abort=new AbortController(),range=closedReportRange(defaultFinancialDays(today),today);
  record(undefined);
  void Promise.all([api.checkoutAnalytics&&range?api.checkoutAnalytics(range,abort.signal).catch(()=>undefined):undefined,
   owner.workspace('projects/'+projectID+'/links',abort.signal).then(r=>(r as {methods:unknown[]}).methods.filter(isInvoiceMethod)).catch(()=>undefined)]).then(([analytics,links])=>{
   if(!abort.signal.aborted&&api.current())record({analytics,methods:links,checked:new Date().toISOString()});
  });
  return ()=>abort.abort();
 },[api,today,attempt,open,owner,projectID]);
 const data=snapshot?.analytics,totals=data?.count;
 const exporting=useRef<AbortController|null>(null);
 const [failed,fail]=useState(false);
 useEffect(()=>{fail(false);return ()=>{exporting.current?.abort();exporting.current=null}},[attempt,open,projectID]);
 async function download(){
  if(owner.guest||!data||!snapshot||exporting.current||!api.current())return;
  const ctl=new AbortController();exporting.current=ctl;
  try{
   const scope=owner.checkoutAnalyticsReportLease(projectID,onClose?'overview':'project');
   if(!scope||!await scope.confirm(ctl.signal)||ctl.signal.aborted||!scope.current()||!api.current())throw Error();
   const payload={project_id:projectID,from:dates.from,to_inclusive:dates.to,checked:snapshot.checked,as_of:data.asOf,
     available_methods:snapshot.methods,totals:data.count,rows:data.rows};
   const url=URL.createObjectURL(new Blob([JSON.stringify(payload,null,2)],{type:'application/json'}));
   const link=document.createElement('a');link.download='huetix-project-check.json';link.href=url;link.click();setTimeout(()=>URL.revokeObjectURL(url),1000);
   fail(false);
  }catch{if(!ctl.signal.aborted)fail(true)}
  finally{if(exporting.current===ctl)exporting.current=null}
 }
 const labels:Record<InvoiceMethod,string>={
  'usdt.bep20':'USDT · BSC','usdc.bep20':'USDC · BSC','bsc.bnb':'BNB · BSC','usdt.ton':'USDT · TON','ton.gram':'TON',
  'tron.trx':'TRX · TRON','usdt.trc20':'USDT · TRON','ethereum.eth':'ETH','usdt.erc20':'USDT · ETH','usdc.erc20':'USDC · ETH',
  'bitcoin.btc':'BTC','litecoin.ltc':'LTC',
 };
 const names=[t('Выдано','Issued','已开出'),t('Зачислено','Booked','已入账'),t('Без ответа','No response','未响应')];
 const hint=!totals?t('История недоступна.','History unavailable.','历史数据不可用。'):
  !totals.issued?t('За семь дней нет счетов.','No invoices in these seven days.','这七天内没有账单。'):
  !totals.booked?t('Зачислений за период нет.','No bookings for this period.','期间无入账记录。'):
  totals.noAck?t('Есть зачисления без подтверждения вебхука.','Some bookings lack a webhook acknowledgement.','部分入账尚无回调确认。'):
  t('Все зачисления подтверждены вебхуком.','All bookings have a webhook acknowledgement.','所有入账均已收到回调确认。');
 return <>
  {!onClose&&<Button type="button" size="sm" variant="outline" data-project-check onClick={()=>show(true)}><Activity size={15}/>{t('Проверить проект','Check project','检查项目')}</Button>}
  <Dialog open={open} onOpenChange={next=>{show(next);if(!next)onClose?.()}}>
   <DialogPopup initialFocus={false} className="operations-check" closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
    <div className="sheet-head"><DialogTitle>{t('Диагностика проекта','Project health','项目诊断')}</DialogTitle><DialogDescription>{name}</DialogDescription></div>
    <div className="op-work operations-check-body">
     {!snapshot?<p className="op-muted" role="status">{t('Проверяем доступ и данные проекта…','Checking project access and data…','正在检查权限和项目数据…')}</p>:<>
      <div className="operations-period"><strong>{formatDay(dates.from,lang)} — {formatDay(dates.to,lang)} · UTC</strong>
       <span><span>{t('Проверено','Checked','已检查')} {formatStamp(snapshot.checked,lang)} UTC</span>{data&&<span>{t('Счета на','Invoices as of','账单截至')} {formatStamp(data.asOf,lang)} UTC</span>}</span>
      </div>
      <p role="status">{hint}</p>
      <p className="op-muted">{snapshot.methods
       ?t('Показаны настройки всей установки. Чтобы выставить счёт, проверьте адрес в проекте и подключение к сети.','These settings apply to the whole installation. Before issuing an invoice, check the project’s receiving address and network connection.','这里显示整个系统的设置。开具账单前，请检查项目的收款地址和网络连接。')
       :t('Не удалось загрузить настройки способов оплаты.','Could not load payment method settings.','无法加载支付方式设置。')}</p>
      <div className="operations-methods">
       <div className="operations-head" aria-hidden>{[t('Способ','Method','方式'),t('Настройки','Setup','设置'),...names].map(label=><span key={label}>{label}</span>)}</div>
       {(Object.keys(labels) as InvoiceMethod[]).map(method=>{
        const counts=data&&method!=='bitcoin.btc'&&method!=='litecoin.ltc'?checkoutAnalyticsMethodView(data,method as CheckoutAnalyticsMethod)?.count:undefined;
        return <div className="operations-method" key={method} data-checked-method={method}>
         <strong>{labels[method]}</strong>
         <span>{!snapshot.methods?'—':snapshot.methods.includes(method)?t('Включён','Enabled','已启用'):t('Не включён','Not enabled','未启用')}</span>
         {[counts?.issued,counts?.booked,counts?.noAck].map((value,i)=><span key={i}><small>{names[i]} </small>{value??'—'}</span>)}
        </div>
       })}
      </div>
      {failed&&<p role="alert">{t('Не удалось подтвердить доступ.','Could not confirm access.','无法确认访问权限。')}</p>}
      <div className="op-actions maintenance-check-actions">
       <Button variant="outline" onClick={onOrders}>{t('Заказы','Orders','订单')}</Button>
       <Button variant="outline" onClick={onReport}>{t('Отчёты','Reports','报表')}</Button>
       {onSettings&&<Button variant="outline" onClick={onSettings}>{t('Настройки','Settings','设置')}</Button>}
       <Button variant="ghost" onClick={()=>next(x=>x+1)}><RefreshCw size={14}/>{t('Проверить снова','Refresh','重新检查')}</Button>
       <Button disabled={!!owner.guest||!data} data-download-check onClick={()=>void download()}><Download size={14}/>{t('Скачать JSON','Download JSON','下载 JSON')}</Button>
      </div>
     </>}
    </div>
   </DialogPopup>
  </Dialog>
 </>
}
