import {useEffect,useId,useRef,useState,useSyncExternalStore,type FormEvent} from 'react';
import {CheckCircle2,ChevronRight,MoreHorizontal,Clock3,RefreshCw,Search,TriangleAlert} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Dialog,DialogDescription,DialogPopup,DialogTitle} from './registry/ui/dialog';
import {Input} from './registry/ui/input';
import {useIssuance,IssuanceMethods} from './installation-issuance';
import {formatStamp,formatTime,ownerDefaults} from './owner-time';
import {CoreSourceEditor} from './core-source-editor';
import {CompactHelp} from './compact-help';
import {CoinImage} from './orders-screen';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {automaticNetworks,networks,problem,translate} from './project-config';
import {ProjectAPIError,sourceNetworks,validNetworkSource,type NetworkSourceLease,type NetworkSources,
  type NetworkSourceState,type SourceNetwork} from './owner-cookie/project-api.ts';
import './network-sources.css';

export const sourceDetails = {
 bsc:{provider:'BSC RPC',assets:'USDT · USDC · BNB',chain:'56'},
 ethereum:{provider:'Ethereum RPC',assets:'ETH · USDT · USDC',chain:'1'},
 tron:{provider:'TronGrid',assets:'TRX · USDT',chain:null},
 ton:{provider:'Toncenter',assets:'USDT · TON',chain:null},
} as const;
const automaticSources={
 btc:{rail:automaticNetworks[0],providers:'Blockstream · mempool.space'},
 ltc:{rail:automaticNetworks[1],providers:'ccnodes · RpcNode'},
} as const;
type AutomaticSource=keyof typeof automaticSources;

export const networkSourcesTitle=(lang:Lang)=>translate(lang)('Сети','Networks','网络');

export function networkSourceLabel(lang:Lang,state:NetworkSourceState|undefined) {
 const t=translate(lang);
 switch(state) {
  case 'missing':return t('Нужен источник','Source required','需要数据源');
  case 'pending':return t('Проверяем…','Checking…','正在检查…');
  case 'ready':return t('Источник проверен','Source verified','数据源已验证');
  case 'unavailable':return t('Недоступен','Unavailable','不可用');
  default:return t('Нет данных','No data','无数据');
 }
}

type Selection={network:SourceNetwork;trigger:HTMLButtonElement};
type AutomaticSelection={network:AutomaticSource;trigger:HTMLButtonElement};

type Incident={network:string;state:string;since:string};
type Duty={settings?:{enabled?:boolean;paused?:boolean};incidents?:Incident[]};
function PaymentMethods({lang,assets}:{lang:Lang;assets:string}){
 const t=translate(lang);
 return <section className="network-source-network-section checkout-preview-issuance">
  <h3>{t('Способы оплаты','Payment methods','支付方式')}</h3>
  <div className="network-source-network-methods">
   <div className="checkout-preview-method-head"><span>{t('Монета','Coin','币种')}</span>
    <span>{t('Новые счета','New invoices','新账单')}</span><span>{t('Старые счета','Existing invoices','既有账单')}</span></div>
   {assets.split(' · ').map(coin=><div key={coin} className="network-source-network-method">
    <span className="nr-coin"><CoinImage coin={coin}/><strong>{coin}</strong></span>
    <a href="#/projects">{t('По проектам','Projects','按项目')}</a><span>—</span>
   </div>)}
  </div>
 </section>
}
function Observation({lang,active,checked,snapshot}:{lang:Lang;active?:boolean;checked?:Date;snapshot?:ReturnType<typeof useIssuance>["saved"]}){
 const t=translate(lang);
 return <section className="network-source-network-section"><h3>{t('Наблюдение','Observation','观测')}</h3>
  <dl className="payment-offer-facts">
   <div><dt>{t('Активный источник','Active source','活动数据源')}</dt><dd>{active?t('Основной','Primary','主'):'—'}</dd></div>
   <div><dt>{t('Вебхуки','Webhooks','Webhook')}</dt><dd className="checkout-preview-hook" data-tone={snapshot?.webhooks==='working'?'ready':snapshot?.webhooks==='unavailable'?'warning':'neutral'}>{snapshot?.webhooks==='working'?t('Работают','Working','正常'):snapshot?.webhooks==='unavailable'?t('Нет подтверждения','Unconfirmed','未确认'):<a href="#/projects">{t('По проектам','Projects','按项目')}</a>}</dd></div>
   <div><dt>{t('Последний обработанный блок','Last processed block','上次处理的区块')}</dt><dd>{snapshot?.cursor?.toLocaleString(lang)??'—'}</dd></div>
   <div><dt>{t('Последняя проверка','Last check','上次检查')}</dt><dd>{checked?formatTime(checked,lang):snapshot?.checked_at?formatTime(snapshot.checked_at,lang):'—'}</dd></div>
   {active&&<div><dt>{t('Последний блок сети','Network height','最新区块')}</dt><dd>{snapshot?.tip?.toLocaleString(lang)??'—'}</dd></div>}
  </dl>
 </section>;
}

export function NetworkSourceEditor({api,lang,selection,sources,onSources,onClose,onSaved,closeAfterSave,owner,reload,incident}:{
 owner?:Owner;reload?:()=>void;incident?:Incident;
 api:Pick<NetworkSourceLease,'current'|'networkSources'|'saveNetworkSource'|'checkNetworkSource'>;lang:Lang;selection:Selection;sources:NetworkSources;
 onSources:(next:NetworkSources)=>void;onClose:()=>void;onSaved?:()=>void;closeAfterSave?:boolean;
}){
 const t=translate(lang),id=useId(),input=useRef<HTMLInputElement>(null),lastFocus=useRef(selection.trigger);
 const {network}=selection,source=sources[network],item=networks.find(n=>n.id===network)!;
 const readOnly=!!owner?.guest;
 const issuance=useIssuance(owner,network);
 const info=sourceDetails[network],isRPC=info.chain!==null;
 const [draft,setDraft]=useState(false),[valid,setValid]=useState(false);
 const [busy,setBusy]=useState<'save'|'check'|'refresh'>();
 const [error,setError]=useState<ProjectAPIError['kind']>();
 const [saved,setSaved]=useState(false),[checked,setChecked]=useState<Date>(),[reserveBusy,setReserveBusy]=useState(false);
 const operation=useRef<AbortController|null>(null),changed=useRef(false);
 useEffect(()=>()=>operation.current?.abort(),[]);
 const needsRefresh=error==='conflict'||error==='uncertain'||error==='unavailable';
 const fieldLabel=isRPC?'RPC URL':info.provider+' '+t('API-ключ','API key','API 密钥');
 const fieldError=isRPC
   ?t('Укажите публичный HTTPS URL основной сети.','Enter a public mainnet HTTPS URL.','请输入主网的公共 HTTPS URL。')
   :t('Введите API-ключ от 16 до 256 символов без пробелов.','Enter a 16–256 character API key without spaces.','请输入 16–256 个字符且不含空格的 API 密钥。');
 const errorText=error==='invalid'?fieldError:error==='conflict'?
   t('Источник изменился. Обновите настройки перед сохранением.','The source changed. Refresh before saving.','数据源已更改。请刷新后保存。'):
   error?problem(new ProjectAPIError(error),lang):'';
 const hint=isRPC
   ?t('Публичный HTTPS URL основной сети, chain ID ','Public mainnet HTTPS URL, chain ID ','公共主网 HTTPS URL，链 ID ')+info.chain+'.'
   :t('Вставьте ключ, полученный в кабинете провайдера.','Paste the API key from your provider account.','请粘贴服务商账户提供的 API 密钥。');

 function changeInput(value:string) {
  setDraft(!!value);
  setValid(validNetworkSource(network,isRPC?value.trim():value));
  if(error==='invalid')setError(undefined);
  setSaved(false);setChecked(undefined);
 }
 async function run(action:'save'|'check'|'refresh') {
  if(operation.current||reserveBusy||!api.current()||readOnly&&action!=='refresh')return;
  let value=input.current?.value??'';
  if(isRPC)value=value.trim();
  if(action!=='refresh'&&(needsRefresh||error==='denied'))return;
  if(action==='save'||action==='check'&&draft){
   if(!validNetworkSource(network,value)){setError('invalid');input.current?.focus();return;}
  }else if(action==='check'&&!source.configured)return;
  const controller=new AbortController(),signal=controller.signal;
  const live=()=>!signal.aborted&&api.current();
  operation.current=controller;
  setBusy(action);setError(undefined);
  if(action!=='refresh'){setSaved(false);setChecked(undefined);}
  let didSave=false;
  try{
   let observed:NetworkSources|undefined;
   if(action==='save'||action==='check'&&draft){
    await api.saveNetworkSource(network,source.revision,value,signal);
    if(!live())return;
    didSave=true;changed.current=true;value='';
    if(input.current)input.current.value='';
    setDraft(false);setValid(false);setSaved(true);
    observed=await api.networkSources(signal);
    if(!live())return;
    if(!observed[network].configured||observed[network].revision<=source.revision)
     throw new ProjectAPIError('uncertain');
    onSources(observed);
   }
   if(action==='check'){
    const state=await api.checkNetworkSource(network,signal);
    if(!live())return;
    changed.current=true;
    const before=observed??sources;
    const after=await api.networkSources(signal);
    if(!live())return;
    const matched=after[network].revision===before[network].revision;
    onSources(matched?{...after,[network]:{...after[network],state}}:after);
    if(!matched)throw new ProjectAPIError('conflict');
    setChecked(new Date());
   }else if(action==='refresh'){
    const refreshed=await api.networkSources(signal);
    if(!live())return;
    onSources(refreshed);
   }
  }catch(reason){
   if(live())setError(reason instanceof ProjectAPIError?reason.kind:'uncertain');
   return;
  }finally{
   operation.current=null;
   if(live())setBusy(undefined);
  }
  if(didSave&&closeAfterSave&&action==='save'){onSaved?.();onClose();}
 }
 const submit=(event:FormEvent)=>{
  event.preventDefault();
  if(readOnly)return;
  if(issuance.dirty){if(!draft&&!reserveBusy&&!busy)issuance.save();return}
  void run('save');
 };
 const close=()=>{if(!operation.current&&!reserveBusy&&!issuance.loading){if(changed.current)onSaved?.();onClose();}};
 const label=busy==='check'?t('Проверяем…','Checking…','正在检查…'):
   draft?t('Не сохранено','Unsaved','未保存'):networkSourceLabel(lang,source.state);
 const StateIcon=busy==='check'?RefreshCw:draft?Clock3:
   source.state==='ready'?CheckCircle2:source.state==='unavailable'?TriangleAlert:Clock3;

 return <Dialog open onOpenChange={open=>{if(!open)close();}}>
  <DialogPopup className="network-source-network-dialog" finalFocus={lastFocus} initialFocus={false} showCloseButton={false}>
   <div className="sheet-head checkout-preview-source-heading">
    <CoinImage coin={item.icon}/>
    <div><DialogTitle>{item.title}</DialogTitle><DialogDescription>{isRPC?'JSON-RPC':info.provider} · Mainnet</DialogDescription></div>
   </div>
   <form className={'network-source-network-editor'+(readOnly?' guest-pane':'')} data-guest-readonly={readOnly||undefined} onSubmit={submit}
    data-network-editor={network} autoComplete="off" noValidate>
    {source.state==='unavailable'&&<section className="detail-group" data-network-observation={network}>
     <h3>{t('Проверка переводов','Payment checks','转账检查')}</h3>
     <dl className="detail-group-rows" role="status">
      <div><dt>{t('Последний источник','Last source','上次使用的数据源')}</dt><dd>—</dd></div>
      <div><dt>{t('Сбой с','Incident since','故障开始')}</dt><dd>{incident?.state==='unavailable'?formatStamp(incident.since,lang,ownerDefaults)+' UTC':'—'}</dd></div>
      <div><dt>{t('Проверка','Check','核验')}</dt><dd>{networkSourceLabel(lang,source.state)}</dd></div>
      <div><dt>{t('Адреса','Addresses','地址')}</dt><dd>{t('Нет подтверждения','Unverified','未确认')}</dd></div>
      <div><dt>{t('На паузе','Paused','暂停')}</dt><dd>—</dd></div>
      <div><dt>{t('Последний обработанный блок','Last processed block','上次处理的区块')}</dt><dd>{issuance.saved?.cursor?.toLocaleString(lang)??'—'}</dd></div>
      <div><dt>{t('Не проверено','Unverified','待核验')}</dt><dd>{issuance.saved?.cursor!=null&&issuance.saved.tip!=null&&issuance.saved.tip>issuance.saved.cursor?
        (issuance.saved.cursor+1).toLocaleString(lang)+' – '+issuance.saved.tip.toLocaleString(lang):'—'}</dd></div>
     </dl>
     <p data-warning>{t('Источник недоступен. Проверьте подключение и настройки сети.','The source is unavailable. Check the connection and network settings.','数据源不可用。请检查连接和网络设置。')}</p>
     <Button type="button" variant="outline" disabled={readOnly||!!busy||reserveBusy||draft||!!error||!source.configured} onClick={()=>void run('check')}><RefreshCw size={14}/>{t('Проверить восстановление','Check recovery','检查恢复')}</Button>
    </section>}
    <section className="network-source-network-section">
     <div className="network-source-network-section-head">
      <h3>{t('Источник','Source','数据源')}</h3>
      <span className={'network-source-source-state '+(draft||busy?'neutral':source.state==='ready'?'good':'warning')} data-source-state={source.state}
       data-tone={draft||busy?'neutral':source.state} role="status"><StateIcon size={15}/><span>{label}</span></span>
     </div>
     <label className="network-source-source-field" htmlFor={id}><span>{fieldLabel}</span>
     <Input id={id} ref={input} nativeInput type="password" inputMode={isRPC?'url':undefined} name={isRPC?'rpc_url':'api_key'}
      placeholder={source.configured?t('Сохранён · введите новое значение','Saved · enter a replacement','已保存 · 输入新值'):
       isRPC?'https://':undefined} spellCheck={false} autoComplete="new-password"
      autoCapitalize="none" maxLength={isRPC?2048:256} disabled={readOnly||!!busy||reserveBusy||issuance.dirty||error==='denied'}
      aria-invalid={error==='invalid'} aria-describedby={error==='invalid'?id+'-error':id+'-hint'}
      onChange={event=>changeInput(event.target.value)}/></label>
     <p className={source.configured&&!draft?'sr-only':'hx-live-source-hint'} id={id+'-hint'}>{hint}</p>
     {error&&<p className="hx-live-source-error" id={id+'-error'} role="alert">{errorText}</p>}
     {saved&&<p className="hx-live-source-notice" role="status">{t('Источник сохранён','Source saved','数据源已保存')}</p>}
     {checked&&<p className="hx-live-source-hint">{t('Проверено подключение к источнику. Готовность выставлять счета зависит от настроек проекта.','Source connection checked. Invoice availability depends on the project settings.','已检查数据源连接。账单可用性取决于项目设置。')}</p>}

      {needsRefresh?<Button type="button" variant="outline" onClick={()=>void run('refresh')} loading={busy==='refresh'}>
        <RefreshCw size={15}/>{t('Обновить','Refresh','刷新')}
       </Button>:<Button type="button" variant="outline" className="network-source-source-check" data-check-source={network}
        disabled={readOnly||!!busy||reserveBusy||error==='denied'||(draft?!valid:!source.configured)}
        loading={busy==='check'} onClick={()=>void run('check')}>
        <RefreshCw size={15}/>{draft?t('Сохранить и проверить','Save and check','保存并检查'):t('Проверить подключение','Check connection','检查连接')}
       </Button>}
    </section>
    {owner&&reload&&<ProviderReserve owner={owner} lang={lang} network={network} sources={sources} reload={reload} locked={!!busy||draft||issuance.dirty} onBusy={setReserveBusy}/>}
    {source.state!=='unavailable'&&<Observation lang={lang} active={source.state==='ready'} checked={checked} snapshot={issuance.saved}/>}
    {owner?<IssuanceMethods settings={issuance} network={network} lang={lang} locked={readOnly||!!busy||draft||reserveBusy}
       ready={source.state==='ready'}/>:<PaymentMethods lang={lang} assets={info.assets}/>}
    <footer className="network-source-network-actions">
     {issuance.updated&&<p className="nr-feedback" role="status">{t('Настройки сохранены','Settings saved','设置已保存')}</p>}
     <Button type="button" variant="outline" data-close-source disabled={!!busy||reserveBusy||issuance.loading} onClick={close}>{issuance.dirty?t('Отмена','Cancel','取消'):t('Закрыть','Close','关闭')}</Button>
     <Button type="submit" data-save-source={network} loading={busy==='save'||issuance.loading&&issuance.dirty}
      disabled={readOnly||!!busy||reserveBusy||issuance.loading||(issuance.dirty?issuance.failed:!draft||!valid||needsRefresh||error==='denied')}>{t('Сохранить','Save','保存')}</Button>
    </footer>
   </form>
  </DialogPopup>
 </Dialog>;
}

export function NetworkSourcesPanel({owner,lang}:{owner:Owner;lang:Lang}){
 const t=translate(lang),searchLabel=t('Сеть или монета','Network or asset','网络或币种');
 const session=useSyncExternalStore(owner.subscribe,owner.getSnapshot);
 const [search,setSearch]=useState('');
 const [selection,setSelection]=useState<Selection>();
 const [automatic,setAutomatic]=useState<AutomaticSelection>();
 const [sources,setSources]=useState<NetworkSources>();
 const [incidents,setIncidents]=useState<Incident[]>([]);
 const [api,setApi]=useState<NetworkSourceLease>();
 const [error,setError]=useState(false);
 const [refresh,setRefresh]=useState(0);
 const searchField=useRef<HTMLInputElement>(null);

 async function readMonitoring(signal:AbortSignal){
  const duty=await owner.workspace('alerts',signal) as Duty;
  if(!signal.aborted)setIncidents(duty.settings?.enabled&&!duty.settings.paused&&Array.isArray(duty.incidents)?duty.incidents:[]);
 }
 useEffect(()=>{
  const controller=new AbortController(),signal=controller.signal;
  setSources(undefined);setSelection(undefined);setError(false);
  const lease=owner.networkSettings();
  if(!lease){
   if(session.kind!=='authenticated'||session.directory.kind!=='loading')setError(true);
   return;
  }
  setApi(lease);setIncidents([]);
  void readMonitoring(signal).catch(()=>{});
  void lease.networkSources(signal).then(data=>{
   if(!signal.aborted&&lease.current()){setSources(data);setError(false);}
  }).catch(()=>{
   if(!signal.aborted)setError(true);
  });
  return ()=>controller.abort();
 },[owner,session,refresh]);

 // Refresh the server's cached diagnostics. Never submit credentials or
 // replace the revision of an editor that may contain an unsaved change.
 useEffect(()=>{
  if(owner.guest||!api||!sources)return;
  const controller=new AbortController();
  const {signal}=controller;
  const pending=sourceNetworks.some(name=>sources[name].state==='pending');
  let timer=setTimeout(poll,pending?3000:30000);
  async function poll(){
   if(!api?.current()||!sources||signal.aborted)return;
   try{
    if(!document.hidden){
     const next=await api.networkSources(signal);
     if(signal.aborted||!api.current())return;
     const open=selection?.network;
     const keepDraft=open&&next[open].revision!==sources[open].revision;
     setSources(current=>current!==sources?current:
      keepDraft?{...next,[open]:sources[open]}:next);
     return;
    }
   }catch{/* Retry the status read without disturbing an open editor. */}
   if(!signal.aborted)timer=setTimeout(poll,15000);
  }
  return ()=>{controller.abort();clearTimeout(timer)};
 },[api,owner,selection,sources]);

 const rows=sourceNetworks.filter(network=>{
  const item=networks.find(n=>n.id===network)!;
  return [item.title,network,sourceDetails[network].assets,sourceDetails[network].provider]
   .join(' ').toLowerCase().includes(search.trim().toLowerCase());
 });
 const autoRows=(['btc','ltc'] as const).filter(network=>{
  const {rail,providers}=automaticSources[network];
  return [rail.title,rail.asset,rail.title+" Core",providers].join(' ').toLowerCase().includes(search.trim().toLowerCase());
 });
 const active=(network:AutomaticSource)=>incidents.some(i=>i.network===automaticSources[network].rail.id&&i.state==='ready'
   &&Date.parse(i.since)<=Date.now()&&Date.now()-Date.parse(i.since)<=145000);
 const activeLabel=t('Активна','Active','活跃');
 return <section className="nr-source-list network-policy-network-page" aria-label={networkSourcesTitle(lang)} data-network-sources>
  <div className="checkout-preview-network-tools">
   <div className="order-search"><Search size={16}/><Input type="search" ref={searchField} nativeInput
    aria-label={searchLabel} placeholder={searchLabel} value={search} onChange={event=>setSearch(event.target.value)}/></div>
   <CompactHelp lang={lang} title={t('Настройка сетей','Network setup','网络设置')} body={[
    owner.guest?t('Откройте сеть, чтобы посмотреть источник и способы оплаты.',
      'Open a network to view its source and payment methods.','打开网络查看数据源和支付方式。'):
    t('Huetix сам проверяет сохранённые источники. Откройте сеть, чтобы сменить источник или повторить проверку.',
      'Huetix checks saved providers automatically. Open a network to change the provider or check again.','Huetix 会自动检查已保存的数据源。打开网络可更换数据源或重新检查。'),
    t('Источник общий для всех проектов. Адреса и вебхуки настраиваются в каждом проекте.',
      'Projects share the network source. Receiving addresses and webhooks are set per project.','所有项目共用网络数据源。收款地址和回调按项目设置。'),
   ]}/>
  </div>
  {!sources&&(error?<Card className="hx-live-source-message">
   <p role="alert">{t('Не удалось загрузить источники сетей.','Network sources could not be loaded.','无法加载网络数据源。')}</p>
   <Button variant="outline" onClick={()=>{if(!owner.guest)owner.retryProjects();setRefresh(n=>n+1);}}><RefreshCw size={15}/>{t('Обновить','Refresh','刷新')}</Button>
  </Card>:<p role="status">{t('Загружаем источники…','Loading sources…','正在加载数据源…')}</p>)}
  {(sources&&rows.length>0)||autoRows.length>0?<Card className="checkout-preview-networks" data-network-list="installation">
    {sources&&rows.map(network=>{
     const item=networks.find(n=>n.id===network)!,source=sources[network];
     return <Button key={network} type="button" variant="ghost" className="checkout-preview-network"
      data-install-network={network} data-source-configured={source.configured} aria-haspopup="dialog"
      onClick={event=>setSelection({network,trigger:event.currentTarget as HTMLButtonElement})}>
      <CoinImage coin={item.icon}/>
      <span className="checkout-preview-network-id"><strong>{item.title}</strong><span>{sourceDetails[network].assets}</span></span>
      <span className="checkout-preview-network-state" title={networkSourceLabel(lang,source.state)} data-tone={source.state==='ready'?'ready':'warning'}>{source.state==='ready'?activeLabel:networkSourceLabel(lang,source.state)}</span>
      <ChevronRight aria-hidden="true" size={17}/>
     </Button>;
    })}
    {autoRows.map(network=>{
     const {rail}=automaticSources[network];
     return <Button key={network} type="button" variant="ghost" className="checkout-preview-network"
      data-install-network={network} data-source-type="automatic" aria-haspopup="dialog"
      onClick={event=>setAutomatic({network,trigger:event.currentTarget as HTMLButtonElement})}>
      <CoinImage coin={rail.asset}/>
      <span className="checkout-preview-network-id"><strong>{rail.title}</strong><span>{rail.asset}</span></span>
      <span className="checkout-preview-network-state" data-tone={active(network)?'ready':'neutral'}>{active(network)?activeLabel:t('Автоматический','Automatic','自动')}</span>
      <ChevronRight aria-hidden="true" size={17}/>
     </Button>;
    })}
   </Card>:<Card className="hx-live-source-message">
    <p role="status">{t('Сети не найдены','No networks found','未找到网络')}</p>
    <Button variant="outline" onClick={()=>{setSearch('');searchField.current?.focus();}}>{t('Сбросить','Clear','清除')}</Button>
   </Card>}
  {selection&&api&&sources&&<NetworkSourceEditor key={selection.network} api={api} lang={lang} selection={selection}
   owner={owner} reload={()=>setRefresh(n=>n+1)} incident={incidents.find(i=>i.network===selection.network)}
   sources={sources} onSources={setSources} onClose={()=>setSelection(undefined)}/>}
  {automatic&&api&&<CoreSourceEditor key={automatic.network} lang={lang} api={api}
   network={automaticSources[automatic.network].rail.id} readOnly={!!owner.guest} trigger={automatic.trigger} onClose={()=>setAutomatic(undefined)}/>}
 </section>;
}

type Backup={revision:number;configured:boolean};
function ProviderReserve({owner,lang,network,sources,reload,locked,onBusy}:{owner:Owner;lang:Lang;network:SourceNetwork;sources:NetworkSources;reload:()=>void;locked:boolean;onBusy:(v:boolean)=>void}){
 const readOnly=!!owner.guest;
 const [manage,options]=useState(false),[expanded,toggle]=useState(false),[row,load]=useState<Backup>(),[value,edit]=useState('');
 const [busy,wait]=useState(false),[note,set]=useState('');
 const controller=useRef<AbortController|null>(null);
 const t=translate(lang),label=t('Резервный источник','Backup provider','备用数据源');
 const error=t('Не удалось подтвердить изменение. Обновите страницу.','Could not confirm this change. Reload the page.','无法确认更改。请重新加载页面。');
 useEffect(()=>{
  const ctl=new AbortController();
  controller.current=ctl;
  owner.workspace('reserve',ctl.signal).then(r=>{
   if(ctl.signal.aborted)return;
   const item=(r as Record<SourceNetwork,Backup>)[network]??{revision:0,configured:false};
   load(item);toggle(item.configured);
  }).catch(()=>{if(!ctl.signal.aborted)set(error)});
  return ()=>ctl.abort();
 },[owner,network,error]);
 async function save(action:'save'|'activate'|'clear'|'check'){
  const ctl=controller.current;
  if(!ctl||ctl.signal.aborted||!row||busy||locked||readOnly)return;
  wait(true);onBusy(true);set('');
  try{
   const saved=await owner.workspace('reserve',ctl.signal,{action,network,revision:row.revision,active:sources[network].revision,...(action==='save'?{value}:{})}) as Backup;
   if(ctl.signal.aborted)return;
   if(action==='check'){
    if(!(saved as Backup&{reachable?:boolean}).reachable||saved.revision!==row.revision)throw Error('reserve_check');
    set(t('Резерв отвечает. Основной источник не изменён.','Backup responded. Primary unchanged.','备用源响应正常，主源未更改。'));return;
   }
   load(saved);toggle(saved.configured);edit('');set(t('Сохранено','Saved','已保存'));
   if(action==='activate')reload();
  }catch{if(!ctl.signal.aborted)set(action==='check'?t('Не удалось проверить резерв. Проверьте настройки и повторите попытку.','Backup check failed. Check the settings and retry.','备用源检查失败，请检查设置后重试。'):error)}finally{if(!ctl.signal.aborted){wait(false);onBusy(false)}}
 }
 return <section className="network-source-network-section">
  <div className="network-source-network-section-head"><h3>{label}</h3>
   <Button type="button" variant="outline" size="sm" aria-expanded={expanded} disabled={!row||locked||busy}
    onClick={()=>{toggle(!expanded);edit('');set('')}}>{expanded?t('Свернуть','Collapse','收起'):readOnly?t('Посмотреть','View','查看'):t('Настроить','Configure','设置')}</Button>
  </div>
  {row&&<p className="hx-live-source-hint">{row.configured?t('Резерв сохранён. Переключение вручную.','Backup saved. Manual switch.','备用源已保存，需手动切换。'):t('Резерв не настроен','No backup configured','未配置备用源')}</p>}
  {row?.configured&&<Button type="button" variant="outline" data-check-reserve disabled={readOnly||locked||busy||!!value} onClick={()=>save('check')}>{t('Проверить резерв','Check backup','检查备用源')}</Button>}
  {expanded&&<>
   <div className="network-source-source-field">
    <div className="network-source-core-backup-label"><label htmlFor="network-reserve">{sourceDetails[network].chain?'RPC URL':'API key'}</label>
     <Button variant="ghost" type="button" size="icon-sm" aria-expanded={manage||!!value} onClick={()=>options(v=>!v)}
      title={t('Управление резервом','Manage backup','管理备用来源')} aria-label={t('Управление резервом','Manage backup','管理备用来源')}><MoreHorizontal size={15}/></Button>
    </div>
    <Input id="network-reserve" type="password" autoComplete="new-password" value={value} disabled={readOnly||locked||busy} onChange={e=>{edit(e.target.value);set('')}}
     onKeyDown={e=>{if(e.key==='Enter')e.preventDefault()}} placeholder={row?.configured?'••••••••':''}/>
   </div>
   {(manage||!!value)&&<>
   <p className="hx-live-source-hint">{t('Переключение вручную. При активации резерв заменит основной источник для всех проектов и освободит резервное место.','Manual failover. Activating replaces the main source for all projects and clears the backup slot.','手动切换将替换所有项目的主数据源并清空备用配置。')}</p>
   <Button type="button" disabled={readOnly||!row||busy||locked||!validNetworkSource(network,value)} onClick={()=>save('save')}>{t('Сохранить резерв','Save backup','保存备用配置')}</Button>
   {row?.configured&&<><Button type="button" variant="outline" disabled={readOnly||locked||busy||!!value} onClick={()=>save('activate')}>{t('Сделать основным','Make primary','设为主数据源')}</Button>
    <Button type="button" variant="ghost" disabled={readOnly||locked||busy||!!value} onClick={()=>save('clear')}>{t('Удалить резерв','Remove backup','删除备用配置')}</Button></>}
   </>}
  </>}
  {note&&<p role="status">{note}</p>}
 </section>;
}
