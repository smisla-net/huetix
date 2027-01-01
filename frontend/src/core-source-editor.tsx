import {useEffect,useRef,useState,type FormEvent} from 'react';
import {Activity,CheckCircle2,Clock3,KeyRound,RotateCcw,RefreshCw,TriangleAlert} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Dialog,DialogDescription,DialogPopup,DialogTitle} from './registry/ui/dialog';
import {Input} from './registry/ui/input';
import {CoinImage} from './orders-screen';
import {problem,translate} from './project-config';
import {formatTime} from './owner-time';
import type {Lang} from './i18n';
import {ProjectAPIError,validBSCRPCURL,type CoreEndpoint,type CoreNetwork,type CoreSource,type NetworkSourceLease} from './owner-cookie/project-api';

const empty = {url:'',username:'',password:''};
type Role = 'primary'|'reserve';
type Draft = typeof empty;

export function CoreSourceEditor({lang,api,network,trigger,onClose,readOnly=false}:{lang:Lang;api:NetworkSourceLease;
 network:CoreNetwork;trigger:HTMLButtonElement;onClose:()=>void;readOnly?:boolean}){
 const t=translate(lang),litecoin=network==='litecoin',coin=litecoin?'LTC':'BTC',name=litecoin?'Litecoin':'Bitcoin';
 const provider=name+' Core';
 const [saved,setSaved]=useState<CoreSource>();
 const [primary,setPrimary]=useState<Draft>(empty),[reserve,setReserve]=useState<Draft>(empty);
 const [backup,setBackup]=useState(false),[issue,setIssue]=useState(true),[usePublic,setUsePublic]=useState(false);
 const [expanded,setExpanded]=useState<Partial<Record<Role,boolean>>>({});
 const [checking,setChecking]=useState<Role|'load'|'save'>();
 const [invalid,setInvalid]=useState<Role>(),[error,setError]=useState(''),[message,setMessage]=useState('');
 const [unknown,setUnknown]=useState(false);
 const request=useRef<AbortController|undefined>(undefined);
 const focus=useRef(trigger);
 const urlPrimary=useRef<HTMLInputElement>(null),urlReserve=useRef<HTMLInputElement>(null);
 const retained=t('Адрес сохранён','Endpoint saved','节点地址已保存');
 const issueLabel=t('Новые счета','New invoices','新账单');
 const reserveLabel=t('Резервный источник','Backup provider','备用数据源');
 const authLabel=t('Вход в RPC','RPC authentication','RPC 认证');
 const checkLabel=t('Проверить подключение','Check connection','检查连接');
 const reloadLabel=t('Обновить','Reload','刷新');
 const saveLabel=t('Сохранить','Save','保存');
 const emptyWord=t('Нет данных','No data','无数据');
 const dirty=!!saved&&(!!primary.url||!!reserve.url||backup!==saved.backup_enabled||issue!==saved.issuance_enabled||usePublic);
 const loading=!!checking;

 // A check of a draft never switches the active provider. Only observations
 // returned for the committed revision may refresh status and issuance.
 const revision=saved?.revision;
 useEffect(()=>{
  if(revision===undefined||dirty||unknown||loading||saved?.state==='ready')return;
  const ctrl=new AbortController();
  let retries=0;
  let timer=setTimeout(poll,3000);
  async function poll(){
   try{
    const row=await api.coreSource(network,ctrl.signal);
    if(ctrl.signal.aborted||!api.current())return;
    if(row.revision!==revision){setUnknown(true);return}
    setSaved(row);
    if(row.state==='ready')return;
   }catch{/* Leave the manual reload available. */}
   if(!ctrl.signal.aborted&&++retries<6)timer=setTimeout(poll,5000);
  }
  return ()=>{clearTimeout(timer);ctrl.abort()};
 },[api,network,revision,saved?.state,dirty,unknown,loading]);

 function apply(row:CoreSource){
  setSaved(row);setBackup(row.backup_enabled);setIssue(row.issuance_enabled);setUsePublic(false);
  setPrimary(empty);setReserve(empty);setExpanded({});setUnknown(false);
 }
 useEffect(()=>{
  const ctrl=new AbortController();
  request.current=ctrl;setChecking('load');
  void api.coreSource(network,ctrl.signal).then(row=>{
   if(!ctrl.signal.aborted&&api.current())apply(row);
  }).catch(e=>{
   if(!ctrl.signal.aborted)setError(problem(e,lang));
  }).finally(()=>{
   if(!ctrl.signal.aborted&&request.current===ctrl){request.current=undefined;setChecking(undefined)}
  });
  return ()=>{request.current?.abort();request.current=undefined};
 },[api,network,lang]);
 function edit(role:Role,value:Draft){
  (role==='primary'?setPrimary:setReserve)(value);setMessage('');setError('');setInvalid(undefined);
 }
 function endpoint(role:Role):CoreEndpoint|undefined{
  const draft=role==='primary'?primary:reserve;
  if(!draft.url&&!draft.username&&!draft.password)return;
  const url=draft.url;
  if(!validBSCRPCURL(url)||url.includes('?')||
   !!draft.username!==!!draft.password||draft.username.includes(':')||
   !/^[!-~]*$/.test(draft.username)||!/^[!-~]*$/.test(draft.password)){
   setInvalid(role);
   setError(t('Укажите публичный HTTPS-адрес RPC без параметров. Для входа заполните имя и пароль.','Enter a public HTTPS RPC URL without parameters. Fill in both username and password for authentication.','请输入无参数的公共 HTTPS RPC 地址。身份验证需要填写用户名和密码。'));
   (role==='primary'?urlPrimary:urlReserve).current?.focus();
   throw new ProjectAPIError('invalid');
  }
  return draft;
 }
 function begin(action:Role|'load'|'save'){
  if(request.current||!api.current())return;
  const ctrl=new AbortController();request.current=ctrl;setChecking(action);setInvalid(undefined);setError('');setMessage('');
  return ctrl;
 }
 function finish(ctrl:AbortController){
  if(request.current!==ctrl)return;
  request.current=undefined;
  if(!ctrl.signal.aborted)setChecking(undefined);
 }
 async function reload(){
  const ctrl=begin('load');if(!ctrl)return;
  try{
   const row=await api.coreSource(network,ctrl.signal);
   if(!ctrl.signal.aborted&&api.current())apply(row);
  }catch(e){if(!ctrl.signal.aborted)setError(problem(e,lang))}
  finally{finish(ctrl)}
 }
 async function check(role:Role){
  if(readOnly||!saved||unknown||role==='primary'&&usePublic)return;
  const ctrl=begin(role);if(!ctrl)return;
  let draft:CoreEndpoint|undefined;
  try{draft=endpoint(role)}catch{finish(ctrl);return}
  try{
   const height=await api.checkCoreSource(network,saved.revision,role,draft,ctrl.signal);
   if(!draft&&!dirty&&!ctrl.signal.aborted&&api.current()){
    const current=await api.coreSource(network,ctrl.signal);
    if(ctrl.signal.aborted||!api.current())return;
    if(current.revision!==saved.revision){setUnknown(true);return}
    setSaved(current);
   }
   if(!ctrl.signal.aborted&&api.current())setMessage(t('Блок проверен','Block verified','区块已验证')+' · '+height.toLocaleString(lang));
  }catch(e){if(!ctrl.signal.aborted)setError(problem(e,lang))}
  finally{finish(ctrl)}
 }
 async function save(event:FormEvent){
  event.preventDefault();
  if(readOnly||!saved||!dirty||unknown)return;
  const ctrl=begin('save');if(!ctrl)return;
  let main:CoreEndpoint|undefined,back:CoreEndpoint|undefined;
  try{
   main=usePublic?undefined:endpoint('primary');
   back=backup?endpoint('reserve'):undefined;
   if(backup&&(!main&&!saved.primary_configured||!back&&!saved.reserve_configured)){
    const role=!main&&!saved.primary_configured?'primary':'reserve';
    setInvalid(role);setError(t('Укажите основной и резервный адреса RPC.','Enter both the primary and backup RPC URLs.','请输入主节点和备用节点 RPC 地址。'));
    (role==='primary'?urlPrimary:urlReserve).current?.focus();
    finish(ctrl);return;
   }
  }catch{finish(ctrl);return}
  try{
   await api.saveCoreSource(network,{revision:saved.revision,primary:main,reserve:back,use_public:usePublic,
    backup_enabled:backup,issuance_enabled:issue},ctrl.signal);
   const row=await api.coreSource(network,ctrl.signal);
   if(!ctrl.signal.aborted&&api.current()){apply(row);setMessage(t('Настройки сохранены','Settings saved','设置已保存'))}
  }catch(e){
   if(!ctrl.signal.aborted){
    if(!(e instanceof ProjectAPIError&&e.kind==='invalid'))setUnknown(true);
    setError(problem(e,lang));
   }
  }finally{finish(ctrl)}
 }
 function credentials(role:Role,draft:Draft){
  if(!draft.url)return null;
  return <div className="network-source-core-credentials">
   <Button type="button" variant="ghost" size="sm" disabled={readOnly||loading||unknown} aria-expanded={!!expanded[role]}
    onClick={()=>setExpanded(v=>({...v,[role]:!v[role]}))}><KeyRound size={14}/>{authLabel}</Button>
   {expanded[role]&&<div className="network-source-core-auth">
    <label className="network-source-source-field"><span>{t('Имя пользователя','Username','用户名')}</span><Input autoComplete="off" maxLength={128}
     value={draft.username} disabled={readOnly||loading||unknown} onChange={e=>edit(role,{...draft,username:e.target.value})}/></label>
    <label className="network-source-source-field"><span>{t('Пароль','Password','密码')}</span><Input type="password" autoComplete="new-password" maxLength={512}
     value={draft.password} disabled={readOnly||loading||unknown} onChange={e=>edit(role,{...draft,password:e.target.value})}/></label>
   </div>}
  </div>;
 }
 // A draft reserve or an issuance switch does not replace the observed primary.
 const editingPrimary=usePublic||!!primary.url;
 const verified=saved?.state==='ready'&&!editingPrimary&&!unknown;
 const stateText=!saved?emptyWord:editingPrimary||unknown?t('Не сохранено','Unsaved','未保存'):
  verified?t('Источник проверен','Source verified','数据源已验证'):saved.state==='unavailable'?t('Недоступен','Unavailable','不可用'):t('Ожидает проверки','Check pending','等待检查');
 const status=verified?'good':saved?.state==='unavailable'&&!editingPrimary?'warning':'neutral';
 const Icon=verified?CheckCircle2:status==='warning'?TriangleAlert:Clock3;
 const active=saved?.active==='public'?t('Публичный','Public','公共'):saved?.active==='primary'?t('Основной','Primary','主'):saved?.active==='reserve'?t('Резервный','Backup','备用'):'—';
 const callback=saved?.webhooks==='working'?t('Работают','Working','正常'):saved?.webhooks==='unavailable'?t('Ошибки доставки','Delivery errors','发送失败'):emptyWord;
 const height=saved?.height?.toLocaleString(lang)??'—',tip=saved?.tip?.toLocaleString(lang)??'—';
 return <Dialog open onOpenChange={v=>{if(!v)onClose()}}>
  <DialogPopup className="network-source-network-dialog" finalFocus={focus} initialFocus={false} showCloseButton={false}>
   <div className="sheet-head checkout-preview-source-heading">
    <CoinImage coin={coin}/>
    <div><DialogTitle>{name}</DialogTitle><DialogDescription>{provider} · Mainnet</DialogDescription></div>
   </div>
   <form className={'network-source-network-editor'+(readOnly?' guest-pane':'')} data-guest-readonly={readOnly||undefined} data-network-source-info={litecoin?'ltc':'btc'} data-core-ready={!!saved} onSubmit={save} autoComplete="off" noValidate>
    <section className="network-source-network-section network-source-core-primary">
     <div className="network-source-network-section-head"><h3>{t('Источник','Source','数据源')}</h3>
      <span className={'network-source-source-state '+status} role="status" aria-live="polite"><Icon size={15}/><span>{stateText}</span></span>
     </div>
     <label className="network-source-source-field"><span>{provider} RPC</span>
      <Input nativeInput ref={urlPrimary} name="core-primary" autoComplete="off" type="url" inputMode="url" spellCheck={false} maxLength={2048}
       placeholder={saved?.primary_configured&&!usePublic?retained:'https://'}
       value={primary.url} disabled={readOnly||loading||unknown||!saved||usePublic} aria-invalid={invalid==='primary'}
       onChange={event=>edit('primary',{...primary,url:event.target.value})}/>
     </label>
     {credentials('primary',primary)}
     <Button className="network-source-source-check" type="button" variant="outline" data-check-core="primary" loading={checking==='primary'}
      disabled={readOnly||!saved||loading||unknown||usePublic||(!primary.url&&dirty)} onClick={()=>void check('primary')}><RefreshCw size={15}/>{checkLabel}</Button>
     {saved?.primary_configured&&<Button type="button" variant="ghost" size="icon-sm" className="network-source-core-public" disabled={readOnly||loading||unknown}
      aria-pressed={usePublic} aria-label={t('Использовать автоматический источник','Use automatic provider','使用自动数据源')}
      title={t('Использовать автоматический источник','Use automatic provider','使用自动数据源')} onClick={()=>{
       setUsePublic(v=>!v);setPrimary(empty);setReserve(empty);setBackup(usePublic&&saved.backup_enabled);setError('');setMessage('');
      }}><RotateCcw size={14}/></Button>}
    </section>
    <section className="network-source-network-section">
     <div className="network-source-network-section-head"><h3>{reserveLabel}</h3>
      <button type="button" className="nr-switch" role="switch" aria-label={reserveLabel} aria-checked={backup}
       disabled={readOnly||loading||unknown||!saved||usePublic} onClick={()=>{setBackup(v=>!v);setError('');setMessage('');setInvalid(undefined)}}><span aria-hidden="true"/></button>
     </div>
     {backup&&<>
      <div className="network-source-source-field">
       <div className="network-source-core-backup-label">
        <label htmlFor="network-source-core-reserve">RPC URL</label>
        {(reserve.url||saved?.reserve_configured)&&<Button type="button" variant="ghost" size="icon-sm" title={t('Проверить резерв','Check backup','检查备用')} data-check-core="reserve"
         aria-label={t('Проверить резерв','Check backup','检查备用')} loading={checking==='reserve'}
         disabled={readOnly||loading||unknown||!saved} onClick={()=>void check('reserve')}><RefreshCw size={13}/></Button>}
       </div>
       <Input nativeInput ref={urlReserve} id="network-source-core-reserve" name="core-reserve" autoComplete="off" inputMode="url" type="url" spellCheck={false}
        maxLength={2048} placeholder={saved?.reserve_configured?retained:'https://'} value={reserve.url}
        aria-invalid={invalid==='reserve'} disabled={readOnly||loading||unknown||!saved} onChange={e=>edit('reserve',{...reserve,url:e.target.value})}/>
      </div>
      {credentials('reserve',reserve)}
     </>}
    </section>
    <section className="network-source-network-section">
     <h3>{t('Наблюдение','Observation','观测')}{saved&&!dirty&&!unknown&&saved.state!=='ready'&&
      <button type="button" data-core-refresh aria-label={reloadLabel} title={reloadLabel} disabled={loading} onClick={()=>void reload()}><RefreshCw size={14}/></button>}</h3>
     <dl className="payment-offer-facts">
      <div><dt>{t('Активный источник','Active source','活动数据源')}</dt><dd>{active}</dd></div>
      <div><dt>{t('Вебхуки','Webhooks','Webhook')}</dt><dd className="checkout-preview-hook" data-tone={saved?.webhooks==='working'?'ready':saved?.webhooks==='unavailable'?'warning':'neutral'}>{callback}</dd></div>
      <div><dt>{t('Последний обработанный блок','Last processed block','上次处理的区块')}</dt><dd>{height}</dd></div>
      <div><dt>{t('Последняя проверка','Last check','上次检查')}</dt><dd>{saved?.checked_at?formatTime(saved.checked_at,lang):'—'}</dd></div>
      {verified&&<div><dt>{t('Последний блок сети','Network height','最新区块')}</dt><dd>{tip}</dd></div>}
     </dl>
    </section>
    <section className="network-source-network-section checkout-preview-issuance">
     <h3>{t('Способы оплаты','Payment methods','支付方式')}</h3>
     <div className="network-source-network-methods">
      <div className="checkout-preview-method-head" aria-hidden="true"><span>{t('Монета','Coin','币种')}</span>
       <span>{issueLabel}</span><span>{t('Старые счета','Existing invoices','既有账单')}</span></div>
      <div className="network-source-network-method">
       <span className="nr-coin"><CoinImage coin={coin}/><strong>{coin}</strong></span>
       <span className={'payment-status '+(verified&&issue?'payment-green':'payment-neutral')}>{verified&&issue&&<CheckCircle2 size={15}/>}
        {issue?verified?t('Разрешены','Allowed','允许'):t('Ожидают проверки','Check pending','等待检查'):t('Приостановлены','Paused','已暂停')}</span>
       <span className={'payment-status '+(verified?'payment-green':'payment-neutral')}>{verified&&<Activity size={15}/>}
        {verified?t('Проверка идёт','Watching','监测中'):t('Ожидают источника','Waiting for source','等待数据源')}</span>
       <button type="button" className="nr-switch" role="switch" aria-label={issueLabel+' · '+coin} aria-checked={issue}
        data-core-issuance disabled={readOnly||loading||unknown||!saved} onClick={()=>{setIssue(v=>!v);setMessage('')}}><span aria-hidden="true"/></button>
      </div>
     </div>
    </section>
    <footer className="network-source-network-actions">
     {error&&<p className="nr-error" role="alert">{error}</p>}
     {message&&<p className="nr-feedback" role="status">{message}</p>}
     <Button type="button" variant="outline" data-close-source onClick={onClose}>{dirty||backup?t('Отмена','Cancel','取消'):t('Закрыть','Close','关闭')}</Button>
     {unknown||!saved?<Button type="button" variant="outline" loading={checking==='load'} onClick={()=>void reload()}>{reloadLabel}</Button>:
      <Button type="submit" data-save-core disabled={readOnly||!dirty||loading} loading={checking==='save'}>{saveLabel}</Button>}
    </footer>
   </form>
  </DialogPopup>
 </Dialog>;
}
