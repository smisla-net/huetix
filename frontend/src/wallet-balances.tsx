import {useEffect,useState,useRef} from 'react';
import {Card} from './registry/ui/card';
import {Dialog,DialogPopup,DialogTitle,DialogDescription} from './registry/ui/dialog';
import {CoinImage} from './orders-screen';
import {ProjectPicker} from './project-picker';
import {displayCurrency,formatStamp} from './owner-time';
import {convertRate,fiatScale,freshMarket,marketForPair,ratePairs,type RateMarket} from './rate-rule-model';
import {translate} from './project-config';
import type {OwnerProject} from './owner-cookie/transport';
import {ArrowRight,Clock3,Copy,Check,Wallet as WalletIcon,RefreshCw} from 'lucide-react';
import {Button} from './registry/ui/button';
import {walletAssetLabel,projectWalletAccess,walletAddressPreview,walletReceiptAmount} from './project-wallet-model';
import type {Owner,OwnerSessionView} from './owner';
import type {Lang} from './i18n';
import {invoiceMethods} from './ordinary-invoice-wire';
type Wallet={name:string;address:string;network:string;project:string;amounts:Record<string,string>};
type Data={wallets:Wallet[];more:boolean;at:string};
const symbols:Record<string,string[]>={bitcoin:['BTC'],litecoin:['LTC'],bsc:['USDT','USDC','BNB'],ethereum:['USDT','USDC','ETH'],ton:['TON','USDT'],tron:['TRX','USDT']};
const exact=(n:string)=>{const [w,d='']=n.split('.');return BigInt(w+d.padEnd(18,'0'))};
const display=(n:bigint)=>{const v=n.toString().padStart(19,'0');return (v.slice(0,-18)+'.'+v.slice(-18)).replace(/0+$/,'').replace(/\.$/,'')};
type ProjectWalletProps={owner:Owner;lang:Lang;projectID:string};
type Receipt={address:string;method:string;atomic:string;count:number};
type ReadKind='directory'|'direct';
const usdPairs=ratePairs.filter(row=>row.fiat==='USD');

export function ProjectWalletPanel({owner,lang,projectID}:ProjectWalletProps){
 const t=translate(lang);
 const access=projectWalletAccess(projectID,owner.guest);
 const session=owner.getSnapshot();
 const [version,reload]=useState(0);
 const [history,setHistory]=useState<{session:OwnerSessionView;rows?:Receipt[];error?:true}>();
 const rows=history?.session===session?history.rows:undefined;
 const error=history?.session===session&&history.error===true;
 const loading=access!=='private'&&!rows&&!error;
 useEffect(()=>{
  if(access==='private')return;
  const controller=new AbortController();
  const current=()=>!controller.signal.aborted&&owner.getSnapshot()===session;
  setHistory(undefined);
  void owner.workspace('projects/'+projectID+'/wallets',controller.signal).then(result=>{
   if(!current())return;
   if(!Array.isArray(result)||result.some(row=>typeof row?.address!=='string'||typeof row.method!=='string'||
    typeof row.atomic!=='string'||!/^\d+$/.test(row.atomic)||!Number.isSafeInteger(row.count)||row.count<0))throw new Error('invalid_wallet_receipts');
   setHistory({session,rows:result as Receipt[]});
  }).catch(()=>{if(current())setHistory({session,error:true})});
  return ()=>controller.abort();
 },[access,session,owner,projectID,version]);

 return <Card data-workspace="wallets" data-ready={access==='private'||!!rows} data-wallet-access={access} className="hx-ws hx-ws-card">
  <h2>{t('Балансы кошельков','Wallet balances','钱包余额')}</h2>
  {access==='private'?<p role="status">{t(
   'Балансы и история поступлений доступны владельцу проекта.',
   'Balances and receipt history are available to the project owner.',
   '仅项目所有者可查看余额和收款记录。')}</p>:<>
   <ProjectNetworkBalances {...{owner,lang,projectID}} fixture={access==='fixture'}/>
   <ProjectWalletReceipts {...{lang,rows,error,loading}} fixture={access==='fixture'} reload={()=>reload(v=>v+1)}/>
  </>}
 </Card>;
}

function ProjectNetworkBalances({owner,lang,projectID,fixture}:ProjectWalletProps&{fixture:boolean}){
 const t=translate(lang);
 const [mode,setMode]=useState('all');
 const [result,setResult]=useState<{session:OwnerSessionView;data:Data;readAt?:string;rates:RateMarket}>();
 const [loading,setLoading]=useState<ReadKind>(),[failed,setFailed]=useState<ReadKind>();
 const pending=useRef<AbortController|undefined>(undefined);
 const session=owner.getSnapshot();
 const snapshot=result?.session===session?result:undefined;
 const path='projects/'+projectID+'/';

 async function read(kind:ReadKind){
  if(pending.current||owner.getSnapshot()!==session||kind==='direct'&&fixture)return;
  const controller=new AbortController();
  pending.current=controller;
  const {signal}=controller;
  const current=()=>!signal.aborted&&owner.getSnapshot()===session;
  setLoading(kind);
  setFailed(undefined);
  try{
   const [result,quotes]=await Promise.all([
    owner.workspace(path+'balances',signal,kind==='direct'?{read:true}:undefined) as Promise<Data>,
    kind==='direct'?owner.workspace(path+'rates',signal).catch(()=>undefined) as Promise<{market:RateMarket}|undefined>:undefined,
   ]);
   if(!current())return;
   if(!Array.isArray(result?.wallets)||typeof result.more!=='boolean'||!Number.isFinite(Date.parse(result.at))||
    result.wallets.some(wallet=>wallet?.project!==projectID||typeof wallet.address!=='string'||
     typeof wallet.network!=='string'||!wallet.amounts||typeof wallet.amounts!=='object'))throw new Error('invalid_wallet_snapshot');
   setResult({session,data:result,readAt:kind==='direct'?result.at:undefined,rates:quotes?.market??{}});
  }catch{
   if(current())setFailed(kind);
  }finally{
   if(pending.current===controller){
    pending.current=undefined;
    if(current())setLoading(undefined);
   }
   controller.abort();
  }
 }

 useEffect(()=>{
  setResult(undefined);setMode('all');
  void read('directory');
  return ()=>{
   pending.current?.abort();
   pending.current=undefined;
  };
 },[session,owner,projectID,fixture]);

 const available=t('Нет данных','Unavailable','暂无数据');
 const filters=[['all',t('Все','All','全部')],['nonzero',t('Ненулевые','Nonzero','非零')],
  ...(!fixture?[['usd','≥ 1 USD']]:[])];
 const data=snapshot?.data,readAt=snapshot?.readAt;
 const wallets=data?.wallets??[];
 const visible=wallets.map(wallet=>{
  const coins=(Object.hasOwn(symbols,wallet.network)?symbols[wallet.network]:[]).map(coin=>{
   const amount=wallet.amounts[coin];
   const quantity=(fixture||readAt)&&typeof amount==='string'&&/^\d{1,80}(\.\d{1,18})?$/.test(amount)?amount:undefined;
   const pair=usdPairs.find(row=>row.network.toLowerCase()===(wallet.network==='bsc'?'bnb smart chain':wallet.network)&&row.coin===coin);
   const rate=pair&&freshMarket(snapshot?.rates[pair.method])?.rate;
   const marketRate=rate&&/^\d{1,30}(\.\d{1,18})?$/.test(rate)?exact(rate):0n;
   const usd=quantity!==undefined&&marketRate>0n?exact(quantity)*marketRate:undefined;
   return {coin,quantity,usd};
  });
  return {wallet,known:coins.length>0,coins:coins.filter(({quantity,usd})=>
   mode==='nonzero'?quantity===undefined||exact(quantity)!==0n:
   mode==='usd'?quantity===undefined||exact(quantity)>0n&&(usd===undefined||usd>=10n**36n):true)};
 }).filter(({known,coins})=>!known||coins.length);

 return <section className="hx-wallet-section" data-wallet-balances aria-busy={!!loading}>
  <div className="hx-ws-line">
   <h3>{t('Балансы в сетях','Network balances','链上余额')}</h3>
   {!fixture&&wallets.length>0&&<Button variant="outline" data-balance-refresh disabled={!!loading} onClick={()=>void read('direct')}>
    <RefreshCw aria-hidden="true" className={loading==='direct'?'animate-spin':''}/>
    {t('Запросить балансы','Fetch balances','查询余额')}
   </Button>}
  </div>
  {fixture?<p>{t('Демонстрационные балансы','Demonstration balances','演示余额')}</p>:<>
   <p>{t('При запросе балансов провайдеры получат адреса кошельков. Для BTC это Blockstream, для LTC — ccnodes.',
    'Fetching balances shares wallet addresses with the network providers, including Blockstream for BTC and ccnodes for LTC.',
    '查询余额时，钱包地址会发送给网络服务商。BTC 使用 Blockstream，LTC 使用 ccnodes。')}</p>
   {readAt&&<p>{t('Последний запрос','Last query','上次查询')} · <time dateTime={readAt}>{formatStamp(readAt,lang)}</time></p>}
  </>}
  {loading&&<p role="status">{loading==='direct'?t('Запрашиваем балансы…','Fetching balances…','正在查询余额…'):
   t('Загружаем адреса…','Loading addresses…','正在加载地址…')}</p>}
  {failed&&<div className="hx-ws-line"><p role="alert">{failed==='direct'?
   t('Не удалось запросить балансы.','Could not fetch balances.','无法查询余额。'):
   t('Не удалось загрузить адреса.','Could not load addresses.','无法加载地址。')}</p>
   {failed==='directory'&&<Button variant="outline" onClick={()=>void read('directory')}>{t('Повторить','Retry','重试')}</Button>}
  </div>}
  {data?.more&&<p role="status">{t('Показаны первые 96 адресов.','First 96 addresses shown.','仅显示前 96 个地址。')}</p>}
  {data&&!wallets.length&&<p>{fixture?t('Нет демонстрационных балансов.','No demonstration balances are available.','暂无演示余额。'):
   t('Нет настроенных адресов.','No configured addresses.','尚未配置地址。')}</p>}
  {wallets.length>0&&(fixture||readAt)&&<div className="hx-ws-tabs" role="group" aria-label={t('Фильтр балансов','Filter balances','筛选余额')}>
   {filters.map(([id,label])=><Button key={id} data-balance-filter={id} size="sm" variant={mode===id?'secondary':'ghost'}
    aria-pressed={mode===id} onClick={()=>setMode(id)}>{label}</Button>)}
  </div>}
  {mode==='usd'&&<p>{t('Адреса с неизвестной стоимостью остаются в списке.',
   'Addresses with unavailable estimates remain visible.','估值未知的地址仍会显示。')}</p>}
  {wallets.length>0&&!visible.length&&<p role="status">{t('Нет балансов для этого фильтра.','No matching balances.','没有符合筛选条件的余额。')}</p>}
  {visible.map(({wallet,known,coins},i)=><div className="hx-wallet-address" key={wallet.network+':'+wallet.address+':'+i}>
   <div className="hx-ws-line"><strong>{Object.hasOwn(networkName,wallet.network)?networkName[wallet.network]:wallet.network}</strong><WalletAddress address={wallet.address}/></div>
   {known?<ul className="hx-wallet-amounts">{coins.map(({coin,quantity,usd})=><li key={coin}>
    <span className="owner-token"><CoinImage coin={coin}/>{walletAssetLabel(coin)}</span>
    <span><bdi>{quantity===undefined?available:group(quantity)}</bdi>
     {usd!==undefined&&<small>≈ {usd>0n&&usd<10n**30n?'<0.01':formatMicro(usd/10n**30n,'USD')} USD</small>}</span>
   </li>)}</ul>:<p>{available}</p>}
  </div>)}
 </section>;
}

function WalletAddress({address}:{address:string}){
 const preview=walletAddressPreview(address);
 return preview===address?<code dir="ltr">{address}</code>:
  <details><summary><code dir="ltr">{preview}</code></summary><code dir="ltr">{address}</code></details>;
}

function ProjectWalletReceipts({lang,fixture,rows,error,loading,reload}:{
 lang:Lang;fixture:boolean;rows?:Receipt[];error:boolean;loading:boolean;reload:()=>void;
}){
 const t=translate(lang);
 return <section className="hx-wallet-section" data-wallet-receipts aria-busy={loading}>
  <div className="hx-ws-line">
   <h3>{t('Подтверждённые поступления','Confirmed receipts','已确认收款')}</h3>
   {!fixture&&<Button variant="ghost" disabled={loading} onClick={reload}><RefreshCw aria-hidden="true"/>
    {error?t('Повторить','Retry','重试'):t('Обновить историю','Reload history','刷新收款记录')}</Button>}
  </div>
  <p>{fixture?t('По оплаченным заказам демопроекта.','From paid orders in this demo project.','来自此演示项目的已付款订单。'):t('Все подтверждённые поступления через Huetix. Списания из кошелька не учитываются.',
   'All-time confirmed receipts through Huetix. Wallet debits are excluded.','通过 Huetix 确认的全部历史收款，不含钱包支出。')}</p>
  {error?
   <p role="alert">{t('Не удалось загрузить поступления.','Could not load receipts.','无法加载收款记录。')}</p>:!rows?
   <p role="status">{t('Загружаем поступления…','Loading receipts…','正在加载收款记录…')}</p>:
   rows.length===0?<p>{t('Подтверждённых поступлений пока нет.','No confirmed receipts yet.','暂无已确认收款。')}</p>:
   <ul className="hx-wallet-receipt-list">{rows.map(row=>{
    const native=walletReceiptAmount(row.method,row.atomic);
    return <li className="hx-wallet-address" key={row.method+':'+row.address}>
     <div className="hx-ws-line">
      <strong>{native?native.coin+' · '+native.network:row.method}</strong>
      <strong className="hx-wallet-quantity"><bdi>{native?group(native.amount)+' '+native.coin:
       t('Единица неизвестна','Unknown unit','计量单位未知')}</bdi></strong>
     </div>
     <div className="hx-ws-line">{row.address&&<WalletAddress address={row.address}/>}
      <small>{t('Платежей','Payments','付款笔数')} · {row.count}</small></div>
     {!native&&<details><summary>{t('Исходная сумма','Raw amount','原始金额')}</summary><code>{row.atomic}</code></details>}
    </li>;
   })}</ul>}
 </section>;
}

const networkName:Record<string,string>={bitcoin:'BTC',litecoin:'LTC',ethereum:'ETH',ton:'TON',bsc:'BSC',tron:'TRON'};
const group=(value:string)=>value.replace(/^\d+/,digits=>digits.replace(/\B(?=(\d{3})+$)/g,'\u2009'));
const nativeText=(value:bigint)=>group(display(value));
function formatMicro(value:bigint,currency:string){
 const places=currency==='USDT'?2:fiatScale(currency);
 const adjust=10n**BigInt(6-places),minor=(value+adjust/2n)/adjust;
 if(!minor&&value>0n)return places?'<0.'+'0'.repeat(places-1)+'1':'<1';
 const digits=String(minor).padStart(places+1,'0');
 return group(places?digits.slice(0,-places)+'.'+digits.slice(-places):digits);
}
type Position={network:string;projects:string[];address:string;quantity:bigint|null};
function walletGroups(wallets:Wallet[],currency:string,rates:RateMarket,now:number){
 const grouped=new Map<string,Map<string,Position>>();
 for(const wallet of wallets){
  const network=networkName[wallet.network];
  for(const coin of symbols[wallet.network]??[]){
   const key=network+':'+wallet.address;
   const positions=grouped.get(coin)??new Map<string,Position>();
   grouped.set(coin,positions);
   const raw=wallet.amounts[coin];
   const quantity=raw&&/^\d{1,78}(\.\d{1,18})?$/.test(raw)?exact(raw):null;
   const match=positions.get(key);
   if(match){
    match.projects.push(wallet.project);
    if(match.quantity!==quantity)match.quantity=null;
   }else positions.set(key,{network,projects:[wallet.project],address:wallet.address,quantity});
  }
 }
 return [...grouped].map(([coin,positions])=>{
  const rows=[...positions.values()];
  const missing=rows.some(row=>row.quantity===null);
  const amount=rows.reduce((sum,row)=>sum+(row.quantity??0n),0n);
  const target=currency==='USDT'?'USD':currency;
  const rate=Object.entries(invoiceMethods).filter(([,label])=>label.split(' · ')[0].replace('GRAM','TON')===coin)
   .map(([method])=>freshMarket(marketForPair(rates,method,target,undefined,now),now)?.rate).find(Boolean);
  const quote=currency==='USDT'&&coin==='USDT'?'1':rate;
  const converted=convertRate(quote,display(amount),18,true);
  const priced=currency==='USDT'&&coin!=='USDT'&&converted?
   convertRate(freshMarket(rates['usdt.bep20'],now)?.rate,converted,6):convertRate(quote,display(amount),6,true);
  const value=missing?null:!amount?0n:priced?BigInt(priced.replace('.','')):null;
  return {coin,rows,amount,missing,value};
 }).sort((a,b)=>a.value===b.value?0:a.value===null?1:b.value===null||a.value>b.value?-1:1);
}

// Only an explicit refresh contacts network providers. A directory response
// has no amounts and is never interpreted as a set of zero balances.
export function OverviewWallets({owner,lang,projects,onProject}:{
 owner:Owner;lang:Lang;projects:readonly OwnerProject[];onProject:(id:string)=>void;
}){
 const t=translate(lang);
 const [open,setOpen]=useState(false),[threshold,setThreshold]=useState('positive');
 const [project,setProject]=useState('all'),[detail,setDetail]=useState(''),[copied,setCopied]=useState(''),[coin,setCoin]=useState('');
 const [data,set]=useState<Data>(),[error,fail]=useState(false),[loading,busy]=useState(false);
 const [rates,setRates]=useState<RateMarket>({}),[now,tick]=useState(Date.now);
 const pending=useRef<AbortController|undefined>(undefined);
 const session=owner.getSnapshot();
 async function refresh(){
  if(pending.current||session!==owner.getSnapshot())return;
  const ctl=new AbortController();pending.current=ctl;
  busy(true);fail(false);
  try{
   const [result,quotes]=await Promise.all([
    owner.workspace('balances',ctl.signal,{read:true}) as Promise<Data>,
    owner.workspace('rates',ctl.signal).catch(()=>undefined) as Promise<{market:RateMarket}|undefined>,
   ]);
   if(ctl.signal.aborted||session!==owner.getSnapshot())return;
   if(!Array.isArray(result.wallets)||!Number.isFinite(Date.parse(result.at))||
    result.wallets.some(w=>!projects.some(p=>p.id===w.project&&p.name===w.name)||!Object.hasOwn(symbols,w.network)||
     typeof w.address!=='string'||!w.amounts))throw new Error('invalid_balance_response');
   setRates(quotes?.market??{});set(result);tick(Date.now());resetDetail();
  }catch{if(!ctl.signal.aborted)fail(true)}
  finally{if(!ctl.signal.aborted){pending.current=undefined;busy(false)}}
 }
 useEffect(()=>{
  const timer=setInterval(()=>tick(Date.now()),30000);
  set(undefined);fail(false);busy(false);setOpen(false);
  if(owner.guest)void refresh();
  return()=>{clearInterval(timer);pending.current?.abort();pending.current=undefined};
 },[owner,session]);
 const currency=displayCurrency(),updated=data?.at;
 const stale=!!updated&&now-Date.parse(updated)>5*60_000;
 const wallets=data?.wallets??[];
 const assets=walletGroups(wallets,currency,rates,now);
 const total=!data||data.more||assets.some(a=>a.value===null)?null:assets.reduce((sum,a)=>sum+a.value!,0n);
 const positive=assets.filter(a=>a.amount>0n);
 const subset=project==='all'?assets:walletGroups(wallets.filter(w=>w.project===project),currency,rates,now);
 const shown=subset.filter(a=>(!coin||a.coin===coin)&&(a.missing||threshold==='any'||(threshold==='positive'?a.amount>0n:a.value===null||a.value>=1000000n)));
 const resetDetail=()=>{setDetail('');setCopied('')};
 const copy=async(address:string)=>{
  try{await navigator.clipboard.writeText(address);setCopied(address)}
  catch{setCopied('error')}
 };
 const title=t('Балансы кошельков','Wallet balances','钱包余额');
 const all=t('Все балансы','All balances','全部余额');
 const missing=t('Нет данных','Unavailable','暂无数据');
 const stamp=updated?formatStamp(updated,lang):'';
 const subtitle=!updated?missing:stale?t('Данные устарели','Out of date','数据已过期'):t('Обновлено','Updated','更新时间');
 const openDetails=(name='')=>{setProject('all');resetDetail();setCoin(name);setThreshold(!data||positive.length?'positive':'any');setOpen(true)};
 const identity=(name:string)=><span className="owner-token"><CoinImage coin={name}/>{walletAssetLabel(name)}</span>;
 return <Card className="owner-wallets" data-wallets="all" data-wallet-balances>
  <div className="owner-wallet-heading"><h2>{title}</h2>
   <Button size="sm" variant="ghost" data-open-wallets onClick={()=>openDetails()}>{all}<ArrowRight size={14}/></Button>
  </div>
  <div className="owner-wallet-total"><strong>{total===null?missing:'≈ '+formatMicro(total,currency)+' '+currency}</strong>
   <span data-stale={stale} title={updated}>{stale&&<Clock3 size={14}/>}{stale&&subtitle+' · '}{stamp}</span></div>
  {!data?<Button size="sm" variant="outline" onClick={()=>openDetails()}>{t('Обновить балансы','Refresh balances','刷新余额')}<RefreshCw size={14}/></Button>:positive.length?<div className="owner-wallet-list">{positive.slice(0,4).map(a=>
   <button type="button" key={a.coin} data-wallet-coin={a.coin} onClick={()=>openDetails(a.coin)}>
    {identity(a.coin)}<strong>{a.missing?missing:nativeText(a.amount)}</strong>
   </button>)}</div>:<span className="owner-muted">{total===null?missing:t('Нет ненулевых остатков','All balances are zero','全部余额为零')}</span>}
  <Dialog open={open} onOpenChange={setOpen}><DialogPopup className="owner-balances-popup" closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
   <div className="sheet-head"><DialogTitle>{title}{coin?' · '+walletAssetLabel(coin):''}</DialogTitle>
   <DialogDescription data-stale={stale} title={updated}>{subtitle}{stamp&&' · '+stamp}</DialogDescription></div>
   {projects.length>1&&<div className="wallet-scope"><ProjectPicker lang={lang} projects={projects} value={project} allowAll onChange={id=>{setProject(id);resetDetail()}}/></div>}
   {project!=='all'&&<Button variant="ghost" size="sm" onClick={()=>{setOpen(false);onProject(project)}}>{t('Открыть проект','Open project','打开项目')}<ArrowRight size={14}/></Button>}
   <div className="owner-balance-controls">
    {coin?<Button size="sm" variant="outline" onClick={()=>{setCoin('');resetDetail()}}><WalletIcon size={14}/>{all}</Button>:
     <div className="owner-modes" role="group" aria-label={t('Показывать остатки','Filter balances','筛选余额')}>
      {([['any',t('Все','All','全部')],['positive',t('Ненулевые','Non-zero','非零')],['floor','≥ 1 '+currency]]).map(([id,label])=>
       <button type="button" key={id} data-balance-filter={id} aria-pressed={id===threshold} onClick={()=>{setThreshold(id);resetDetail()}}>{label}</button>)}
     </div>}
    {(stale||!data||error||assets.some(a=>a.missing))&&<Button data-balance-refresh variant="outline" size="sm" disabled={loading} onClick={()=>void refresh()} aria-label={t('Обновить','Refresh','刷新')}><RefreshCw className={loading?'animate-spin':''} size={14}/></Button>}
   </div>
   <div className="owner-balance-scroll" key={[coin,threshold,project].join()}>
    {!data&&<p className="owner-muted">{t('Обновите балансы. Запросы адресов отправляются провайдерам сетей, включая Blockstream для BTC и ccnodes для LTC.','Refresh to query your network providers, including Blockstream for BTC and ccnodes for LTC, for these addresses.','刷新将向网络服务商（包括 BTC 的 Blockstream 和 LTC 的 ccnodes）查询地址余额。')}</p>}
    {error&&<p role="alert">{t('Не удалось обновить балансы','Could not refresh balances','无法刷新余额')}</p>}
    {data?.more&&<p role="status">{t('Первые 96 адресов. Общая сумма недоступна.','First 96 addresses only. Total unavailable.','仅前96个地址，合计不可用。')}</p>}
    {data&&!shown.length&&<div className="wallet-empty"><p>{t('Нет остатков для этого фильтра','No matching balances','无匹配余额')}</p>
    {(coin||threshold!=='any')&&<Button variant="outline" size="sm" onClick={()=>{setThreshold('any');setCoin('');resetDetail()}}>{t('Сбросить фильтр','Clear filter','清除筛选')}</Button>}</div>}
    {shown.map(a=><section key={a.coin} data-balance-asset={a.coin}>
     <header>{identity(a.coin)}<span><strong>{a.missing?missing:nativeText(a.amount)}</strong>{a.coin!==currency&&a.value!==null&&<small>≈ {formatMicro(a.value,currency)} {currency}</small>}</span></header>
     {a.rows.filter(row=>threshold==='any'||row.quantity!==0n).map(row=>{
      const key=[row.network,a.coin,row.address].join(':');
      const expanded=detail===key;
      return <div className="wallet-position" key={key}>
       <div className="owner-address">
        <span>{project==='all'&&row.projects.map(id=>projects.find(p=>p.id===id)?.name).join(' · ')}
         {owner.guest?<span>{row.network} · <code>{walletAddressPreview(row.address)}</code></span>:
         <button type="button" className="wallet-address-link" aria-expanded={expanded} onClick={()=>{setDetail(expanded?'':key);setCopied('')}}>
          {row.network} · <code>{walletAddressPreview(row.address)}</code>
         </button>}
        </span><span>{row.quantity===null?missing:nativeText(row.quantity)}</span>
       </div>
       {!owner.guest&&expanded&&<div className="wallet-full-address"><code>{row.address}</code>
        <Button size="sm" variant="ghost" aria-label={copied===row.address?t('Скопировано','Copied','已复制'):t('Скопировать адрес','Copy address','复制地址')} onClick={()=>copy(row.address)}>
         {copied===row.address?<Check/>:<Copy/>}
        </Button>{copied==='error'&&<span role="alert">{t('Выделите и скопируйте адрес','Select and copy the address','请选中并复制地址')}</span>}</div>}
      </div>
     })}
    </section>)}
   </div>
  </DialogPopup></Dialog>
 </Card>
}
