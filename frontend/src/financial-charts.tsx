import {ChartNoAxesColumn} from 'lucide-react';
import {useState,useRef,useEffect,type CSSProperties} from 'react';
import {translate} from './project-config';
import type {Lang} from './i18n';
import {countLabel} from './count-label';
import {formatDate} from './owner-time';
import {shiftReportDay,type DayRange} from './financial-day-range';
import {convertRate,fiatScale,freshMarket,marketForPair,type RateMarket} from './rate-rule-model';
import type {InvoiceMethod} from './ordinary-invoice-wire';
import type {NativeRow} from './financial-report-wire';

export const networks={bsc:'BNB Smart Chain',ethereum:'Ethereum',ton:'TON',tron:'TRON',btc:'Bitcoin',ltc:'Litecoin'} as const;
export type ReceiptSlice=Pick<NativeRow,'asset'|'network'|'method'|'paid_amount'>&{day:string;payments:number};

type Daily={day:string;count:number;value:bigint;parts:Record<string,bigint>;partCounts:Record<string,number>};
type Slice={key:string;count:number;value:bigint};
type Analytics={dates:DayRange;payments:number;total:bigint;currency:string;missing:boolean;daily:Daily[];groups:Slice[];chains:Slice[]};
const networkNames:Record<string,string>=networks;
const networkColors:Record<string,string>={bsc:'#e2b844',ethereum:'#9281ee',ton:'#19a9df',tron:'#ef697c',btc:'#e28d23',ltc:'#4777c9'};
const assetColors:Record<string,string>={USDT:'#20a98b',USDC:'#528df5',GRAM:'#19a9df',ETH:'#9281ee',BNB:'#e2b844',TRX:'#ef697c',BTC:'#e28d23',LTC:'#4777c9'};
const locale=(lang:Lang)=>lang==='ru'?'ru-RU':lang==='zh-Hans'?'zh-CN':'en-US';
const number=(n:number,lang:Lang,digits=0)=>new Intl.NumberFormat(locale(lang),{maximumFractionDigits:digits,minimumFractionDigits:digits}).format(n);
const dayText=(d:string,lang:Lang)=>formatDate(d,lang,false);
const compact=(n:number,lang:Lang)=>new Intl.NumberFormat(locale(lang),{notation:n>=10000?'compact':'standard',maximumFractionDigits:n>=10000?1:0}).format(n);
const pct=(n:number,lang:Lang)=>number(n,lang,1)+'%';
const coinLabel=(s:string)=>s==='GRAM'?'TON':s;
const moneyNumber=(v:bigint)=>Number(v)/1e18;
const breakdown=(a:Analytics,by:'asset'|'network')=>by==='asset'?a.groups:a.chains;

export function paymentValue(method:InvoiceMethod,amount:string,currency:string,market:RateMarket){
 const quote=freshMarket(marketForPair(market,method,currency==='USDT'?'USD':currency));
 const value=convertRate(quote?.rate,amount,18,true);
 const converted=currency!=='USDT'?value:method.startsWith('usdt.')?convertRate('1',amount,18):
  value&&convertRate(freshMarket(market['usdt.bep20'])?.rate,value,18);
 return converted?BigInt(converted.replace('.','')):undefined;
}
function money(n:bigint,lang:Lang,currency:string){
 const scale=fiatScale(currency),divisor=10n**BigInt(18-scale);
 const value=String((2n*n+divisor)/(2n*divisor)).padStart(scale+1,'0');
 const whole=scale?value.slice(0,-scale):value;
 return whole.replace(/\B(?=(\d{3})+(?!\d))/g,'\u00a0')+(scale?(lang==='ru'?',':'.')+value.slice(-scale):'');
}
export function chartData(dates:DayRange,days:readonly ReceiptSlice[],currency:string,market:RateMarket,asset:string,network:string):Analytics{
 const groups=new Map<string,Slice>(),chains=new Map<string,Slice>(),series=new Map<string,Daily>();
 for(let day=dates.from;day<=dates.to;day=shiftReportDay(day,1)){
  series.set(day,{day,count:0,value:0n,parts:{},partCounts:{}});
 }
 let missing=false,total=0n,payments=0;
 for(const row of days){
  const key=row.asset,chain=row.network;
  if((asset!=='all'&&asset!==coinLabel(key))||(network!=='all'&&network!==chain))continue;
  const day=series.get(row.day);
  if(!day)continue;
  const value=paymentValue(row.method,row.paid_amount,currency,market);
  if(value===undefined)missing=true;
  const group=groups.get(key)??{key,count:0,value:0n};
  const net=chains.get(chain)??{key:chain,count:0,value:0n};
  net.value+=value??0n;net.count+=row.payments;
  chains.set(chain,net);
  total+=value??0n;payments+=row.payments;
  group.value+=value??0n;group.count+=row.payments;
  day.count+=row.payments;day.value+=value??0n;
  day.parts[key]=(day.parts[key]??0n)+(value??0n);
  day.partCounts[key]=(day.partCounts[key]??0)+row.payments;
  groups.set(key,group);
 }
 const ranked=(values:Map<string,Slice>)=>[...values.values()].sort((a,b)=>missing||a.value===b.value?b.count-a.count:b.value>a.value?1:-1);
 return {dates,payments,total,missing,currency,daily:[...series.values()],groups:ranked(groups),chains:ranked(chains)};
}
function captions(lang:Lang){
 const t=translate(lang);
 return {
  trend:t('Динамика поступлений','Receipt trends','收款趋势'),structure:t('Структура поступлений','Receipt breakdown','收款构成'),
  amount:t('Сумма','Amount','金额'),count:t('Количество','Count','数量'),payments:t('оплат','payments','笔付款'),
  line:t('Линия','Line','折线'),bars:t('Столбцы','Bars','柱状'),current:t('Текущий период','This period','本期'),
  byNetwork:t('По сетям','By network','按网络'),activity:t('Активность','Highlights','重点数据'),
  bestDay:t('Лучший день','Best day','最高收款日'),topAsset:t('Лидирующая монета','Leading coin','主要币种'),
  topNetwork:t('Лидирующая сеть','Leading network','主要网络'),
  previousShort:t('Прошлый период','Previous period','上期'),
 };
}
function Seg({values,selected,onChange,label}:{values:[string,string][];selected:string;onChange:(s:string)=>void;label:string}){return <div className="an-segment" role="group" aria-label={label}>{values.map(([v,l])=><button key={v} type="button" aria-pressed={selected===v} className={selected===v?'selected':''} onClick={()=>onChange(v)}>{l}</button>)}</div>}
function DailyChart({a,previous,showCompare,metric,mode,lang,t}:{a:Analytics;previous:Analytics;showCompare:boolean;metric:'amount'|'count';mode:'line'|'bars';lang:Lang;t:ReturnType<typeof captions>}){
 const ref=useRef<HTMLDivElement>(null),[w,setW]=useState(620),[active,setActive]=useState<number|null>(null);
 useEffect(()=>{if(!ref.current)return;const ro=new ResizeObserver(([e])=>setW(Math.max(240,Math.round(e.contentRect.width))));ro.observe(ref.current);return()=>ro.disconnect()},[]);
 useEffect(()=>setActive(null),[a.dates.from,a.dates.to,metric,mode,a.currency,a.payments]);
 const series=a.daily,old=previous.daily,n=series.length,h=w<420?215:257,L=lang==='ru'?57:45,R=16,T=12,B=28;
 const value=(d:Daily)=>metric==='amount'?moneyNumber(d.value):d.count;
 const maxRaw=Math.max(1,...series.map(value),...(showCompare?old.map(value):[]));const rough=maxRaw/4,base=Math.pow(10,Math.floor(Math.log10(rough))),step=([1,2,2.5,5,10].find(k=>k*base>=rough)??10)*base,max=Math.ceil(maxRaw/step)*step;
 const pw=w-L-R,ph=h-T-B,x=(i:number)=>L+pw*(i+.5)/n,y=(v:number)=>T+ph*(1-v/max);
 const points=(data:Daily[])=>data.map((d,i)=>x(i)+','+y(value(d))).join(' ');
 const area='M'+x(0)+' '+(T+ph)+' L'+series.map((d,i)=>x(i)+' '+y(value(d))).join(' L')+' L'+x(n-1)+' '+(T+ph)+'Z';
 const index=active===null?null:Math.min(active,n-1),selected=index!==null?series[index]:null;
 const update=(e:React.PointerEvent<SVGSVGElement>)=>{const r=e.currentTarget.getBoundingClientRect();setActive(Math.max(0,Math.min(n-1,Math.floor(((e.clientX-r.left)*w/r.width-L)/pw*n))))};
 const labelStep=Math.max(1,Math.ceil(n/(w<420?4:7))),ticks=Array.from({length:Math.round(max/step)+1},(_,i)=>i*step);
 return <div className="an-chart-wrap" ref={ref}><svg viewBox={'0 0 '+w+' '+h} width="100%" height={h} role="img" aria-label={t.trend+' '+(metric==='amount'?a.currency:t.count)} tabIndex={0} onKeyDown={e=>{if(e.key==='ArrowLeft'||e.key==='ArrowRight'){e.preventDefault();setActive(v=>Math.max(0,Math.min(n-1,(v??0)+(e.key==='ArrowRight'?1:-1))))}else if(e.key==='Escape')setActive(null)}} onPointerMove={update} onPointerLeave={()=>setActive(null)} onPointerDown={update}>
 <defs><linearGradient id="an-area" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stopColor="#20a98b" stopOpacity=".24"/><stop offset="100%" stopColor="#20a98b" stopOpacity=".025"/></linearGradient></defs>
 {ticks.map((v,i)=><g key={i}><line x1={L} x2={w-R} y1={y(v)} y2={y(v)} stroke="currentColor" strokeOpacity=".13" strokeDasharray={i?'3 4':undefined}/><text x={L-7} y={y(v)+4} textAnchor="end" className="an-axis">{compact(v,lang)}</text></g>)}
 {mode==='line'&&<><path d={area} fill="url(#an-area)"/><polyline points={points(series)} stroke="#20a98b" strokeWidth="2.5" fill="none" strokeLinejoin="round" strokeLinecap="round"/>{n===1&&<circle cx={x(0)} cy={y(value(series[0]))} r={4} fill="#20a98b"/>}</>}
 {mode==='bars'&&series.map((d,i)=>{let acc=0;return <g key={d.day}>{Object.keys(assetColors).map(key=>{const val=metric==='amount'?moneyNumber(d.parts[key]??0n):d.partCounts[key]??0;const bottom=acc;acc+=val;return val>0?<rect key={key} x={x(i)-Math.min(19,pw/n*.34)} width={Math.min(38,pw/n*.68)} y={y(acc)} height={Math.max(0,y(bottom)-y(acc))} rx={1.5} fill={assetColors[key]}/>:null})}</g>})}
 {showCompare&&<polyline points={points(old)} stroke="#9281ee" strokeWidth="1.7" fill="none" strokeDasharray="5 5" strokeLinejoin="round"/>}
 {series.map((d,i)=>(i%labelStep===0||i===n-1&&n%labelStep>1)?<text className="an-axis" key={d.day} x={x(i)} y={h-6} textAnchor="middle">{dayText(d.day,lang)}</text>:null)}
 {index!==null&&selected&&<g pointerEvents="none"><line x1={x(index!)} x2={x(index!)} y1={T} y2={T+ph} stroke="currentColor" strokeOpacity=".45" strokeDasharray="3 3"/><circle cx={x(index!)} cy={y(value(selected))} r="4.5" fill="#20a98b" stroke="var(--card)" strokeWidth="2"/></g>}
 </svg>{selected&&index!==null&&<div className="an-chart-tip" style={{left:Math.max(0,Math.min(w-196,x(index!)-98)),top:12}}><strong>{dayText(selected.day,lang)}</strong><span>{metric==='amount'?'≈\u00a0'+money(selected.value,lang,a.currency)+' '+a.currency:number(selected.count,lang)+' '+t.payments}</span>{showCompare&&<small>{t.previousShort}: {metric==='amount'?money(old[index!].value,lang,a.currency):old[index!].count}</small>}</div>}</div>
}
function Breakdown({a,lang,t,onAsset,selectedAsset}:{a:Analytics;lang:Lang;t:ReturnType<typeof captions>;onAsset:(s:string)=>void;selectedAsset:string}){
 const groups=breakdown(a,'asset'),total=a.missing?a.payments:moneyNumber(a.total);let acc=0;
 return <section className="an-card an-donut-card"><div className="an-card-head"><h3>{t.structure}</h3><span className="an-chip">{a.missing?t.count:a.currency}</span></div><div className="an-donut"><svg viewBox="0 0 160 160" width="154" height="154" aria-label={t.structure} role="img"><circle cx="80" cy="80" r="63" stroke="var(--border)" strokeWidth="19" fill="none"/>{groups.map(g=>{const p=total?(a.missing?g.count:moneyNumber(g.value))/total*100:0,start=acc;acc+=p;return <circle key={g.key} cx="80" cy="80" r="63" pathLength="100" fill="none" stroke={assetColors[g.key]} strokeWidth="19" strokeDasharray={Math.max(0,p-.8)+' '+(100-Math.max(0,p-.8))} strokeDashoffset={-start} transform="rotate(-90 80 80)"/>})}</svg><div className="an-donut-center"><strong>{groups.length}</strong><span>{countLabel(groups.length,lang,'coin')}</span></div></div><div className="an-legend">{groups.map(g=>{const p=total?(a.missing?g.count:moneyNumber(g.value))/total*100:0;return <button type="button" className="an-legend-row" key={g.key} aria-pressed={selectedAsset===coinLabel(g.key)} onClick={()=>onAsset(selectedAsset===coinLabel(g.key)?'all':coinLabel(g.key))}><span className="an-legend-name"><i style={{background:assetColors[g.key]}}/>{coinLabel(g.key)}</span><strong>{a.missing?number(g.count,lang):money(g.value,lang,a.currency)}</strong><span>{pct(p,lang)}</span></button>})}</div></section>
}

function Networks({a,lang,t,onNetwork,selectedNetwork}:{a:Analytics;lang:Lang;t:ReturnType<typeof captions>;onNetwork:(s:string)=>void;selectedNetwork:string}){
 const groups=breakdown(a,'network'),total=a.missing?a.payments:moneyNumber(a.total);
 return <section className="an-card an-network-card"><div className="an-card-head"><h3>{t.byNetwork}</h3><span className="an-chip">{a.missing?t.count:a.currency}</span></div><div className="an-networks">{groups.map(g=>{const p=total?(a.missing?g.count:moneyNumber(g.value))/total*100:0;return <button type="button" className="an-network-row" key={g.key} aria-pressed={selectedNetwork===g.key} onClick={()=>onNetwork(selectedNetwork===g.key?'all':g.key)}><div className="an-network-line"><span><i style={{background:networkColors[g.key]}}/>{networkNames[g.key]}</span><strong>{a.missing?number(g.count,lang):'≈\u00a0'+money(g.value,lang,a.currency)+' '+a.currency}</strong></div><div className="an-bar-track"><i style={{width:p+'%',background:networkColors[g.key]}}/></div><div className="an-network-meta"><span>{number(g.count,lang)} {countLabel(g.count,lang,'payment')}</span><span>{pct(p,lang)}</span></div></button>})}</div></section>
}
function Highlights({a,lang,t}:{a:Analytics;lang:Lang;t:ReturnType<typeof captions>}){
 const assets=breakdown(a,'asset'),nets=breakdown(a,'network'),peak=[...a.daily].sort((x,y)=>a.missing||x.value===y.value?y.count-x.count:x.value>y.value?-1:1)[0];
 const items=[[t.bestDay,peak?dayText(peak.day,lang):'—',peak?(a.missing?number(peak.count,lang):'≈\u00a0'+money(peak.value,lang,a.currency)+' '+a.currency):'—','#20a98b'],[t.topAsset,coinLabel(assets[0]?.key??'—'),assets[0]?(a.missing?number(assets[0].count,lang):'≈\u00a0'+money(assets[0].value,lang,a.currency)+' '+a.currency):'—',assetColors[assets[0]?.key]??'#888'],[t.topNetwork,nets[0]?networkNames[nets[0].key]:'—',nets[0]?(a.missing?number(nets[0].count,lang):'≈\u00a0'+money(nets[0].value,lang,a.currency)+' '+a.currency):'—',networkColors[nets[0]?.key]??'#888']];
 return <section className="an-card an-insights-card"><div className="an-card-head"><h3>{t.activity}</h3></div><div className="an-insights">{items.map(([label,name,detail,color])=><div className="an-insight" key={label}><span className="an-insight-icon" style={{'--tone':color} as CSSProperties}><ChartNoAxesColumn size={17}/></span><div><span>{label}</span><strong>{name}</strong></div><strong>{detail}</strong></div>)}</div></section>
}
export function FinancialCharts({a,previous,lang,asset,setAsset,network,setNetwork}:{network:string;setNetwork:(value:string)=>void;a:Analytics;previous?:Analytics;lang:Lang;asset:string;setAsset:(value:string)=>void}){
 const [metric,setMetric]=useState<'amount'|'count'>('amount'),[mode,setMode]=useState<'line'|'bars'>('bars');
 const chartMetric=a.missing?'count':metric,prior=previous??a,currency=a.currency,t=captions(lang);
 const chartCompare=!!previous&&(chartMetric==='count'||!previous.missing);
 return <><div className="an-primary-grid"><section className="an-card an-chart-card"><div className="an-card-head an-chart-head"><div><h3>{t.trend}</h3><div className="an-chart-total"><strong>{chartMetric==='count'?number(a.payments,lang):'≈\u00a0'+money(a.total,lang,a.currency)}</strong><span>{chartMetric==='count'?t.payments:currency}</span></div></div><div className="an-chart-tools"><Seg label={t.trend} values={[[ 'amount',t.amount],['count',t.count]]} selected={chartMetric} onChange={v=>{if(v==='count'||!a.missing)setMetric(v as 'amount'|'count')}}/><Seg label={t.trend+' style'} values={[[ 'line',t.line],['bars',t.bars]]} selected={mode} onChange={v=>setMode(v as 'line'|'bars')}/></div></div><DailyChart a={a} previous={prior} showCompare={chartCompare} metric={chartMetric} mode={mode} lang={lang} t={t}/><div className="an-chart-legend">{mode==='bars'?breakdown(a,'asset').map(g=><span key={g.key}><i style={{background:assetColors[g.key]}}/>{coinLabel(g.key)}</span>):<span><i style={{background:'#20a98b'}}/>{t.current}</span>}{chartCompare&&<span><i className="an-dash"/>{t.previousShort}</span>}</div></section><Breakdown a={a} lang={lang} t={t} onAsset={setAsset} selectedAsset={asset}/></div>
 <div className="an-secondary-grid">
  <Networks {...{a,lang,t}} onNetwork={setNetwork} selectedNetwork={network}/>
  <Highlights {...{a,lang,t}}/>
 </div>
 </>;
}
