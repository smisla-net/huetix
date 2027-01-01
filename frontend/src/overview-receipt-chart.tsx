import {useState} from 'react';
import {formatDate} from './owner-time';
import {ReceiptText} from 'lucide-react';
import type {Lang} from './i18n';
import {translate} from './project-config';
import {Button} from './registry/ui/button';
import {Dialog,DialogDescription,DialogHeader,DialogPopup,DialogTitle,DialogTrigger} from './registry/ui/dialog';

export type ReceiptDay={day:string;payments:bigint;estimate?:bigint};

function labelDay(day:string,lang:Lang){
 return formatDate(day,lang,false);
}

export function OverviewReceiptChart({rows,lang,currency,format}:{
 rows:readonly ReceiptDay[];lang:Lang;currency:string;format:(value:bigint)=>string;
}){
 const t=translate(lang);
 const [focus,setFocus]=useState<number>();
 const valued=rows.every(row=>row.estimate!==undefined);
 const count=new Intl.NumberFormat(lang);
 const label=valued?t('Оценка, '+currency,'Estimated '+currency,'估算 '+currency):t('Подтверждённые оплаты','Confirmed payments','已确认付款');
 const value=(row:ReceiptDay)=>valued?row.estimate!:row.payments;
 const text=(n:bigint)=>valued?format(n):count.format(n);
 const peak=rows.reduce((max,row)=>value(row)>max?value(row):max,1n);
 const step=10n**BigInt(peak.toString().length-1);
 const ceiling=(2n*peak+step-1n)/step*step;
 const axis=(v:bigint)=>{
  const value=Number((valued?format(v):v.toString()).replace(/\s/g,''));
  return new Intl.NumberFormat('en',{notation:'compact',maximumFractionDigits:1}).format(value);
 };
 const width=620,height=112;
 const x=(i:number)=>rows.length===1?width/2:width*i/(rows.length-1);
 const y=(n:bigint)=>height*(1-Number(n*2n)/Number(ceiling));
 const plot=rows.map((row,i)=>(i?'L':'M')+x(i)+','+y(value(row))).join(' ');
 const area=plot+' L'+x(rows.length-1)+','+height+' L'+x(0)+','+height+' Z';
 const ticks=[0,Math.floor((rows.length-1)/2),rows.length-1].filter((v,i,a)=>a.indexOf(v)===i);
 const current=focus===undefined?undefined:rows[focus];
 const exact=t('Данные графика','Chart data','图表数据');
 return <Dialog><div className="chart-wrap workspace-receipt-chart" onPointerLeave={()=>setFocus(undefined)}>
  <div className="chart-heading"><span>{label}</span>
   <DialogTrigger render={<Button size="icon-sm" variant="ghost" aria-label={exact} title={exact}/>}>
    <ReceiptText size={15} aria-hidden/>
   </DialogTrigger></div>
  <div className="chart-body"><div className="chart-plot">
   <svg className="receipt-chart" viewBox={'0 0 '+width+' '+height} preserveAspectRatio="none" aria-hidden="true"
    onPointerMove={event=>{
     const box=event.currentTarget.getBoundingClientRect();
     setFocus(Math.max(0,Math.min(rows.length-1,Math.round((event.clientX-box.left)/box.width*(rows.length-1)))));
    }}>
    {[0,height/2,height].map(value=><line key={value} x1={0} x2={width} y1={value} y2={value} className="chart-grid" vectorEffect="non-scaling-stroke"/>)}
    {rows.length>1&&<path d={area} className="chart-area"/>}
    <path d={plot} className="chart-line" fill="none" vectorEffect="non-scaling-stroke"/>
    {current&&focus!==undefined&&<line x1={x(focus)} x2={x(focus)} y1={0} y2={height} className="chart-crosshair" vectorEffect="non-scaling-stroke"/>}
   </svg>
   {(current||rows.length===1)&&<span className="chart-point" aria-hidden style={{left:(x(focus??0)/width*100)+'%',top:(y(value(current??rows[0]))/height*100)+'%'}}/>}
  </div><div className="chart-y-axis" aria-hidden><span>{axis(ceiling/2n)}</span><span>{axis(ceiling/4n)}</span><span>0</span></div></div>
  <div className="chart-x-axis" aria-hidden>{ticks.map(i=><span key={i} style={{left:(x(i)/width*100)+'%',transform:'translateX('+
   (rows.length===1?'-50%':i===0?'0':i===rows.length-1?'-100%':'-50%')+')'}}>{labelDay(rows[i].day,lang)}</span>)}</div>
  {current&&<div className="chart-tooltip" aria-hidden><span>{labelDay(current.day,lang)}</span>
   <strong>{valued?'≈ '+text(value(current))+' '+currency:text(current.payments)}</strong>
   {valued&&<span>{t('Оплаты','Payments','付款')} · {count.format(current.payments)}</span>}</div>}
  </div>
  <DialogPopup className="overview-chart-dialog chart-data">
   <DialogHeader><DialogTitle>{exact}</DialogTitle><DialogDescription>{t('День включения платежа в блок · UTC','Payment inclusion day · UTC','付款上链日期 · UTC')}</DialogDescription></DialogHeader>
   <div className="chart-table"><table><thead><tr><th scope="col">{t('День','Day','日期')}</th><th scope="col">{t('Оплаты','Payments','付款')}</th>
    <th scope="col">{t('Оценка','Estimate','估算')} · {currency}</th></tr></thead><tbody>
    {rows.map(row=><tr key={row.day}><th scope="row"><time dateTime={row.day}>{labelDay(row.day,lang)}</time></th>
     <td>{count.format(row.payments)}</td><td>{row.estimate===undefined?'—':format(row.estimate)}</td></tr>)}
   </tbody></table></div>
  </DialogPopup>
 </Dialog>;
}
