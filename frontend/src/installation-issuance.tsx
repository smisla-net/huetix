import {useEffect,useRef,useState} from 'react';
import {Activity,CheckCircle2,CircleHelp,TriangleAlert} from 'lucide-react';
import {Button} from './registry/ui/button';
import {CoinImage} from './orders-screen';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {translate} from './project-config';
import type {SourceNetwork} from './owner-cookie/project-api';

const methods={
 bsc:[['USDT','usdt.bep20'],['USDC','usdc.bep20'],['BNB','bsc.bnb']],
 ton:[['USDT','usdt.ton'],['TON','ton.gram']],
 ethereum:[['ETH','ethereum.eth'],['USDT','usdt.erc20'],['USDC','usdc.erc20']],
 tron:[['TRX','tron.trx'],['USDT','usdt.trc20']],
} as const;
type Flags=Record<string,boolean>;
type Snapshot={network:SourceNetwork;enabled:Flags;revision:number;cursor:number|null;tip:number|null;
 checked_at:string|null;webhooks:'working'|'unavailable'|'unknown'};

function parse(value:unknown,network:SourceNetwork){
 const row=value as Snapshot;
 if(row?.network!==network||!Number.isSafeInteger(row.revision)||row.revision<0||
  !row.enabled||Object.keys(row.enabled).length!==methods[network].length||
  methods[network].some(([,key])=>typeof row.enabled[key]!=='boolean')||
  [row.cursor,row.tip].some(n=>n!==null&&(!Number.isSafeInteger(n)||n<0))||
  row.checked_at!==null&&!Number.isFinite(Date.parse(row.checked_at))||
  !['working','unavailable','unknown'].includes(row.webhooks))throw new Error('issuance_unavailable');
 return row;
}

export function useIssuance(owner:Owner|undefined,network:SourceNetwork){
 const [saved,setSaved]=useState<Snapshot>(),[pending,change]=useState<Flags>();
 const [loading,wait]=useState(false),[failed,fail]=useState(false),[updated,confirm]=useState(false);
 const request=useRef<AbortController|null>(null);
 async function load(data?:{revision:number;enabled:Flags}){
  if(!owner||request.current)return;
  const ctl=new AbortController();
  request.current=ctl;
  wait(true);fail(false);confirm(false);
  try{
   const raw=await owner.workspace('issuance',ctl.signal,{network,action:data?'save':'read',...data});
   if(ctl.signal.aborted)return;
   const row=parse(raw,network);
   if(data&&(row.revision!==data.revision+1||Object.keys(data.enabled).some(k=>row.enabled[k]!==data.enabled[k])))throw new Error();
   setSaved(row);change(undefined);confirm(!!data);
  }catch{if(!ctl.signal.aborted)fail(true)}
  finally{if(request.current===ctl){wait(false);request.current=null}}
 }
 useEffect(()=>{
  setSaved(undefined);change(undefined);void load();
  return ()=>{request.current?.abort();request.current=null};
 },[owner,network]);
 const dirty=!!(pending&&saved&&Object.keys(pending).some(k=>pending[k]!==saved.enabled[k]));
 return {saved,flags:pending??saved?.enabled,loading,failed,updated,dirty,
  reload:()=>void load(),
  toggle(key:string){
   const flags=pending??saved?.enabled;
   if(flags&&!loading&&!failed){change({...flags,[key]:!flags[key]});confirm(false)}
  },
  save(){if(dirty&&saved&&pending&&!failed&&!loading)void load({enabled:pending,revision:saved.revision})}};
}

export function IssuanceMethods({network,settings,lang,locked,ready}:{
 network:SourceNetwork;settings:ReturnType<typeof useIssuance>;lang:Lang;locked:boolean;ready:boolean;
}){
 const t=translate(lang),issue=t('Новые счета','New invoices','新账单'),existing=t('Старые счета','Existing invoices','既有账单');
 return <section className="network-source-network-section checkout-preview-issuance">
  <h3>{t('Способы оплаты','Payment methods','支付方式')}</h3>
  <div className="network-source-network-methods">
   <div className="checkout-preview-method-head" aria-hidden="true"><span>{t('Монета','Coin','币种')}</span><span>{issue}</span><span>{existing}</span></div>
   {methods[network].map(([coin,id])=>{
    const enabled=settings.flags?.[id],unknown=settings.failed||enabled===undefined;
    const allowed=ready&&enabled&&!unknown;
    const watching=ready&&!settings.failed&&settings.saved?.checked_at!=null&&settings.saved.cursor!=null;
    const NewIcon=allowed?CheckCircle2:TriangleAlert,WatchIcon=watching?Activity:CircleHelp;
    return <div key={id} data-source-method={id} className="network-source-network-method">
     <span className="nr-coin"><CoinImage coin={coin}/><strong>{coin}</strong></span>
     <div className="contract-pair payment-status-pair" data-method-contract={id}>
      <div className="payment-status-cell" title={t('Настройка установки. Выдача также зависит от реквизитов и готовности проекта.','Installation setting. Issuance also requires project configuration and readiness.','全局开关。开单还需要完成项目配置。')} data-issue-contract={allowed?'allowed':'blocked'}><span className="payment-status-label">{issue}</span>
       <span className={'payment-status '+(allowed?'payment-green':'payment-amber')}><NewIcon size={15}/><span>{unknown?'—':!enabled?t('Приостановлены','Paused','已暂停'):allowed?t('Разрешены','Allowed','允许'):t('Нужна проверка','Check required','需要检查')}</span></span></div>
      <div className="payment-status-cell"><span className="payment-status-label">{existing}</span>
       <span className={'payment-status '+(watching?'payment-green':'payment-neutral')}><WatchIcon size={15}/><span>{watching?t('Проверка идёт','Watching','监测中'):t('Нет данных','No data','暂无数据')}</span></span></div>
     </div>
     <button type="button" className="nr-switch" role="switch" data-source-issuance={id} aria-label={issue+' · '+coin}
       aria-checked={enabled??false} disabled={unknown||settings.loading||locked} onClick={()=>settings.toggle(id)}><span aria-hidden="true"/></button>
    </div>;
   })}
  </div>
  {settings.failed&&<><p role="alert">{t('Проверьте сохранённые настройки.','Check saved settings.','请检查已保存设置。')}</p>
    <Button type="button" variant="outline" onClick={settings.reload}>{t('Обновить','Reload','刷新')}</Button></>}
 </section>;
}
