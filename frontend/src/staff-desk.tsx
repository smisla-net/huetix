import {StaffIntegration} from './staff-integration';
import {useCallback,useEffect,useId,useRef,useState,type FormEvent} from 'react';
import {ArrowLeft,ArrowRight,CheckCircle2,ChevronRight,CircleHelp,Clock3,Inbox,ImagePlus,ReceiptText,Search,Send,Shield,Store,Users} from 'lucide-react';
import {ProjectPicker} from './project-picker';
import {ChoiceSelect} from './choice-select';
import {BrandMark} from './brand-mark';
import {Badge} from './registry/ui/badge';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Input} from './registry/ui/input';
import {Dialog,DialogDescription,DialogPopup,DialogTitle} from './registry/ui/dialog';
import {CopyValue} from './copy-value';
import {CoinImage,Status,networkShort,decimalText} from './orders-screen';
import {formatStamp,ownerDefaults} from './owner-time';
import {CompactHelp} from './compact-help';
import {Picture,photoData,type History} from './checkout-contact';
import {invoiceMethods,isInvoiceMethod} from './ordinary-invoice-wire';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import './owner-workspace-styles.css';

type Role='viewer'|'support'|'operator';
const roles=['viewer','support','operator'] as const;
const words=(lang:Lang)=>(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
const roleName=(lang:Lang,role:Role)=>{
 const t=words(lang);
 if(role==='support')return t('Ответы покупателям','Support replies','回复买家');
 if(role==='operator')return t('Заказы и ответы','Orders and replies','订单与回复');
 return t('Просмотр заказов','View orders','查看订单');
};

type Access={integration_read?:boolean;access_revision?:number;id:string;project_id:string;project:string;name:string;role:Role;expires:string};

export function StaffAccess({owner,lang}:{owner:Owner;lang:Lang}){
 const session=owner.getSnapshot();
 const directory=session.kind==='authenticated'?session.directory:undefined;
 const projects=directory?.kind==='ready'?directory.items.filter(p=>p.state==='active'):[];
 const id=useId();
 const [project,select]=useState(''),[name,edit]=useState(''),[role,setRole]=useState<Role>('viewer'),[key,show]=useState('');
 const [busy,wait]=useState(false),[failed,fail]=useState(false),[list,set]=useState<Access[]>([]);
 const [query,setQuery]=useState(''),[limit,setLimit]=useState(6);
 const [integration,allow]=useState(false);
 const integrationLabel=words(lang)('Интеграция · только чтение','Integration · read only','集成 · 只读');
 const [revoke,setRevoke]=useState<Access>();
 const request=useRef<AbortController>(null);
 const t=words(lang);
 const currentProject=projects.find(p=>p.id===project)?.id??projects[0]?.id??'';
 const fieldsDisabled=busy||!currentProject;
 const needle=list.length>6?query.trim().toLocaleLowerCase():'';
 const visible=list.filter(a=>[a.name,a.project,a.project_id,roleName(lang,a.role)].some(s=>s.toLocaleLowerCase().includes(needle)));
 const duplicate=list.some(a=>a.project_id===currentProject&&a.name.toLocaleLowerCase()===name.trim().toLocaleLowerCase());

 async function update(body?:object){
  if(request.current)return;
  const active=new AbortController();
  request.current=active;
  wait(true);fail(false);
  try{
   if(body){
    const result=await owner.workspace('staff',active.signal,body) as {key?:string;revoked?:boolean};
    if(active.signal.aborted)return;
    if(result.key){
     show(result.key);allow(false);
     edit('');
    }else if(result.revoked){setRevoke(undefined)}
   }
   const next=await owner.workspace('staff',active.signal);
   if(!Array.isArray(next))throw Error();
   if(!active.signal.aborted)set(next as Access[]);
  }catch{if(!active.signal.aborted)fail(true)}
  finally{
   if(request.current===active){request.current=null;wait(false)}
  }
 }
 useEffect(()=>{
  void update();
  return()=>{request.current?.abort();request.current=null};
 },[owner]);

 return <Card className="installation-card owner-settings-layout" data-staff aria-labelledby={id+'-title'}>
  <header className="installation-card-head"><h2 id={id+'-title'}><Users size={18} aria-hidden/>{t('Доступ к проектам','Project access','项目权限')}</h2></header>
  <div className="installation-body settings-body">
   <div className="staff-owner">
    <span className="workspace-feature-icon"><Shield size={17} aria-hidden/></span>
    <strong>{t('Владелец установки','Installation owner','安装所有者')}</strong>
    <Badge variant="outline">{t('Все проекты','All projects','所有项目')}</Badge>
   </div>
   {list.length>6&&<Input type="search" value={query} placeholder={t('Имя сотрудника, проект или ID','Staff name, project or ID','员工姓名、项目或 ID')} aria-label={t('Поиск сотрудников','Search staff','搜索员工')} onChange={e=>{setQuery(e.target.value);setLimit(6)}}/>}
   {needle&&!visible.length&&<p role="status" className="settings-help">{t('Сотрудники не найдены','No matching staff','未找到员工')}</p>}
   {!!visible.length&&<ul className="staff-grants">{visible.slice(0,limit).map(a=><li className="staff-grant" key={a.id}>
    <div className="staff-identity"><strong>{a.name}</strong>
     <p>{a.project}{projects.filter(p=>p.name===a.project).length>1?' · '+a.project_id:''} · {roleName(lang,a.role)} · <time dateTime={a.expires}>{new Date(a.expires).toLocaleString(lang)}</time></p>
    </div>
    <div className="staff-grant-actions">
     <label className="settings-check"><input type="checkbox" checked={a.integration_read===true} disabled={busy||failed}
       onChange={e=>void update({project:a.project_id,access:a.id,access_revision:a.access_revision??0,integration_read:e.target.checked})}/><span>{integrationLabel}</span></label>
     <Button variant="outline" size="sm" disabled={busy} onClick={()=>setRevoke(a)}>{t('Отозвать','Revoke','撤销')}</Button>
    </div>
   </li>)}</ul>}
   {visible.length>limit&&<Button className="settings-more" variant="outline" type="button" onClick={()=>setLimit(limit+6)}>{t('Показать ещё','Show more','显示更多')} · {visible.length-limit}</Button>}
   {key?<div className="hx-staff-secret">
    <strong>{t('Сохраните ключ сейчас. Он показывается один раз.','Save the key now. It is shown once.','请保存密钥。密钥只会显示一次。')}</strong>
    <div className="hx-staff-grant"><code data-store-secret>{key}</code><CopyValue value={key} lang={lang} label={t('Скопировать ключ','Copy key','复制密钥')}/></div>
    <Button className="settings-more" type="button" onClick={()=>show('')}>{t('Готово','Done','完成')}</Button>
   </div>:<form className="staff-form" onSubmit={event=>{
    event.preventDefault();
    if(name.trim()&&currentProject&&!duplicate)void update({name:name.trim(),project:currentProject,role,...(integration?{integration_read:true}:{})});
   }}>
    <fieldset className="settings-fields" aria-describedby={!currentProject?id+'-empty':undefined}>
     <legend>{t('Доступ сотрудника','Staff grant','员工授权')}</legend>
     {!currentProject&&<div className="staff-empty" id={id+'-empty'}><Store size={17} aria-hidden/><p>{directory?.kind==='ready'?
      t('Создайте активный проект, чтобы выдать доступ сотруднику.','Create an active project to grant staff access.','创建启用的项目后即可向员工授予权限。'):
      t('Список проектов недоступен.','The project list is unavailable.','项目列表不可用。')}</p></div>}
     <label className="settings-field"><span>{t('Имя сотрудника','Staff name','成员姓名')}</span><Input required value={name} maxLength={64} disabled={fieldsDisabled} onChange={e=>{edit(e.target.value);allow(false)}}/></label>
     <div className="settings-grid">
      <div className="choice-select staff-project-choice">
       <span className="pricing-field-label">{t('Проект','Project','项目')}</span>
       <ProjectPicker lang={lang} projects={projects} value={currentProject} onChange={id=>{allow(false);select(id)}} showId disabled={fieldsDisabled}/>
      </div>
      <ChoiceSelect lang={lang} label={t('Права','Permissions','权限')} value={role} options={roles.map(r=>({value:r,label:roleName(lang,r)}))} disabled={fieldsDisabled} onChange={v=>{setRole(v as Role);allow(false)}}/>
     </div>
     <div className="settings-option">
      <label className="settings-check"><input type="checkbox" checked={integration} disabled={fieldsDisabled} aria-describedby={id+'-integration'} onChange={e=>allow(e.target.checked)}/><span>{integrationLabel}</span></label>
      <p className="settings-help" id={id+'-integration'}>{t('Видны статус вебхука и права ключей. Адреса, ключи и изменение настроек недоступны.','Shows webhook status and key permissions. No addresses, keys or changes.','仅显示回调状态和密钥权限，不显示地址或密钥，无法更改设置。')}</p>
     </div>
     {name.trim()&&<p className="settings-help">{t('Ключ действует 24 часа. Сотрудник вводит его в рабочем месте на странице входа.','The key lasts 24 hours. Staff enter it in the staff workspace from sign-in.','密钥有效期为 24 小时。员工可在登录页打开工作区并输入密钥。')}</p>}
     {duplicate&&<p role="status" className="settings-help">{t('У сотрудника уже есть доступ','Already has access','已有权限')}</p>}
    </fieldset>
    <div className="settings-actions"><Button type="submit" disabled={!name.trim()||fieldsDisabled||duplicate}>{t('Предоставить доступ','Grant access','授予权限')}</Button></div>
   </form>}
   {failed&&<div className="settings-actions staff-error">
    <p role="alert">{t('Не удалось подтвердить изменение. Проверьте список перед повтором.','Could not confirm the change. Check the list before retrying.','无法确认更改，请检查权限列表后重试。')}</p>
    <Button type="button" variant="outline" disabled={busy} onClick={()=>void update()}>{t('Обновить права','Reload permissions','刷新权限')}</Button>
   </div>}
  </div>
  <Dialog open={!!revoke} onOpenChange={v=>{if(!v&&!busy)setRevoke(undefined)}}>
   <DialogPopup className="staff-revoke">
    <div className="sheet-head"><DialogTitle>{t('Отозвать доступ к проекту?','Revoke project access?','撤销项目权限？')}</DialogTitle>
    <DialogDescription>{revoke&&revoke.name+' · '+revoke.project}</DialogDescription></div>
    <div className="installation-dialog-actions">
     <Button variant="outline" disabled={busy} onClick={()=>setRevoke(undefined)}>{t('Отмена','Cancel','取消')}</Button>
     <Button loading={busy} disabled={!revoke} onClick={()=>{if(revoke)void update({revoke:revoke.id})}}>{t('Отозвать','Revoke','撤销')}</Button>
    </div>
   </DialogPopup>
  </Dialog>
 </Card>;
}

type Order={trade:string;ref:string;method:string;usd:string;amount?:string;adjustment?:string;state:string;created:string;expires?:string};
type Desk={integration_revision?:number;name:string;role:Role;orders:Order[]};
type Thread={id:string;trade:string;last:string;unread:number;closed:boolean;touched:string};
type StaffCall=<T>(path:'orders'|'support'|'integration',data:object,signal:AbortSignal)=>Promise<T>;

function staffRequest(key:string,onExpired:()=>void):StaffCall {
 return async <T,>(path:'orders'|'support'|'integration',body:object,signal:AbortSignal)=>{
  const response=await fetch('/api/portal/staff/'+path,{
   method:'POST',signal,redirect:'error',credentials:'omit',cache:'no-store',mode:'same-origin',
   headers:{'Content-Type':'application/json',Accept:'application/json'},body:JSON.stringify({key,...body}),
  });
  const wire=await response.json() as {code:number;data:T;error?:{code?:string}};
  if(response.status===403&&wire.error?.code==='access_expired'&&!signal.aborted)onExpired();
  if(!response.ok||wire.code!==200)throw Error();
  return wire.data;
 };
}

export function StaffDesk({lang,exit}:{lang:Lang;exit:()=>void}){
 const [key,set]=useState(''),[data,load]=useState<Desk>(),[pending,wait]=useState(false),[failed,fail]=useState(false);
 const [section,select]=useState<'orders'|'inbox'|'integration'>('orders'),[trade,setTrade]=useState('');
 const request=useRef<AbortController>(null);
 const t=words(lang);

 function invalidate(){
  load(undefined);set('');setTrade('');fail(true);
 }
 useEffect(()=>{
  window.addEventListener('pagehide',exit);
  const timer=setTimeout(exit,15*60*1000);
  return()=>{window.removeEventListener('pagehide',exit);request.current?.abort();clearTimeout(timer)};
 },[exit]);

 async function check(event:FormEvent){
  event.preventDefault();
  if(request.current||!key)return;
  const active=new AbortController();request.current=active;
  wait(true);fail(false);
  try{
   const result=await staffRequest(key,invalidate)<Desk>('orders',{query:''},active.signal);
   if(!roles.includes(result.role)||!Array.isArray(result.orders)||typeof result.name!=='string')throw Error();
   if(!active.signal.aborted){load(result);select(result.role==='support'?'inbox':'orders')}
  }catch{
   if(!active.signal.aborted)invalidate();
  }finally{
   if(request.current===active){request.current=null;wait(false)}
  }
 }
 const call=staffRequest(key,invalidate);
 const revision=data?.integration_revision??0;
 const canInspect=Number.isSafeInteger(revision)&&revision>0;
 const readIntegration=useCallback((signal:AbortSignal)=>staffRequest(key,invalidate)('integration',{revision},signal),[key,revision]);
 return <main className="hx-staff-workspace" data-staff-workspace>
  <header className="hx-staff-brand"><div className="brand"><BrandMark/><span>Huetix</span></div><span>{t('Рабочее место','Staff workspace','员工工作区')}</span></header>
  {data?<div data-staff-project="" data-staff-role={data.role}><header className="hx-staff-title">
   <div><h1>{data.name}</h1><p>{data.role==='viewer'?t('Просмотр','Viewer','查看'):data.role==='operator'?t('Оператор проекта','Project operator','项目操作员'):roleName(lang,data.role)}</p></div>
   <button type="button" className="text-muted-foreground cursor-pointer" aria-label={t('Выйти','Sign out','退出')} title={t('Выйти','Sign out','退出')} onClick={exit}><Store aria-hidden/></button>
  </header>
  {(data.role==='operator'||canInspect)&&<nav className="hx-staff-tabs" aria-label={t('Разделы проекта','Project sections','项目栏目')}>
   {data.role!=='support'&&<Button size="sm" variant={section==='orders'?'secondary':'ghost'} aria-pressed={section==='orders'} onClick={()=>select('orders')}><ReceiptText size={16}/>{t('Заказы','Orders','订单')}</Button>}
   {data.role!=='viewer'&&<Button size="sm" variant={section==='inbox'?'secondary':'ghost'} aria-pressed={section==='inbox'} onClick={()=>{setTrade('');select('inbox')}}><Inbox size={16}/>{t('Обращения','Inbox','收件箱')}</Button>}
   {canInspect&&<Button data-staff-integration size="sm" variant={section==='integration'?'secondary':'ghost'} aria-pressed={section==='integration'} onClick={()=>select('integration')}>{t('Интеграция','Integration','集成')}</Button>}
  </nav>}
  {canInspect&&section==='integration'&&<StaffIntegration lang={lang} read={readIntegration}/>}
  {section==='orders'&&data.role!=='support'&&<StaffOrders call={call} initial={data.orders} lang={lang} openInbox={data.role==='operator'?id=>{setTrade(id);select('inbox')}:undefined}/>}
  {section==='inbox'&&data.role!=='viewer'&&<StaffInbox call={call} lang={lang} key={trade} query={trade}/>}
  </div>:<>
   <div className="hx-staff-title"><Button variant="ghost" onClick={exit}><ArrowLeft/>{t('Ко входу','Back to sign in','返回登录')}</Button><Store size={19}/></div>
   <Card className="owner-panel hx-staff-login">
    <h1>{t('Рабочее место сотрудника','Staff workspace','员工工作区')}</h1>
    <form className="owner-factor-form" onSubmit={check}>
     <label className="access-field">{t('Ключ сотрудника','Staff key','员工密钥')}<Input type="password" autoComplete="off" value={key} maxLength={71} disabled={pending} onChange={e=>set(e.target.value.trim())}/></label>
     <Button type="submit" loading={pending} disabled={!key}>{t('Войти','Sign in','登录')}</Button>
    </form>
    {failed&&<p role="alert">{t('Доступ не подтверждён или ключ отозван.','Access could not be confirmed or the key was revoked.','无法确认访问权限或密钥已被撤销。')}</p>}
   </Card>
  </>}
 </main>;
}

function StaffOrders({call,initial,lang,openInbox}:{call:StaffCall;initial:Order[];lang:Lang;openInbox?:(id:string)=>void}){
 const t=words(lang),[orders,setOrders]=useState(initial),[query,setQuery]=useState(''),[search,setSearch]=useState('');
 const [failed,fail]=useState(false),[selected,select]=useState<string>(),[limit,setLimit]=useState(10);
 const stableCall=useRef(call);
 useEffect(()=>{stableCall.current=call},[call]);
 useEffect(()=>{
  const active=new AbortController();
  let requesting=false;
  async function update(){
   if(requesting)return;
   requesting=true;
   try{
    const next=await stableCall.current<Desk>('orders',{query:search},active.signal);
    if(!active.signal.aborted){setOrders(next.orders);fail(false)}
   }catch{
    if(!active.signal.aborted){setOrders([]);fail(true)}
   }finally{requesting=false}
  }
  void update();
  const timer=setInterval(()=>{if(!document.hidden)void update()},15000);
  return()=>{active.abort();clearInterval(timer)};
 },[search]);
 useEffect(()=>{
  const timer=setTimeout(()=>{setSearch(query.trim());setLimit(10)},250);
  return()=>clearTimeout(timer);
 },[query]);
 const order=orders.find(o=>o.trade===selected);
 if(order)return <StaffInvoice order={order} lang={lang} back={()=>{select(undefined);requestAnimationFrame(()=>document.querySelector<HTMLButtonElement>('[data-staff-order="'+CSS.escape(order.trade)+'"]')?.focus())}} openInbox={openInbox}/>;
 return <Card className="owner-panel hx-staff-orders">
  <div className="hx-staff-toolbar">
   <h2 className={openInbox?'sr-only':undefined}><ReceiptText/>{t('Заказы','Orders','订单')}<span className="hx-staff-total">{orders.length}</span></h2>
   <label className="hx-staff-search"><Search size={16} aria-hidden/><Input type="search" placeholder={t('Номер заказа или ID','Order number or ID','订单号或 ID')} aria-label={t('Поиск по номеру или ID','Search by order number or ID','按订单编号搜索')} maxLength={128} value={query} onChange={e=>setQuery(e.target.value)}/></label>
  </div>
  <div className="hx-staff-list">
   {!!orders.length&&<div className="hx-staff-columns" aria-hidden="true">
    <span>{t('Заказ','Order','订单')}</span><span>{t('Способ','Method','方式')}</span><span>{t('Счёт магазина','Store invoice','商店账单')}</span><span>{t('Состояние','Status','状态')}</span><span>{t('Создан','Created','创建时间')}</span>
   </div>}
   {orders.slice(0,limit).map(o=>{
    const {coin,network}=staffRail(o.method);
    return <Button type="button" key={o.trade} variant="ghost" data-staff-order={o.trade} onClick={()=>select(o.trade)}>
     <span className="hx-staff-number"><strong>{o.ref||o.trade}</strong>{o.ref&&<small>{o.trade}</small>}</span>
     <span className="hx-staff-method">{coin&&<CoinImage coin={coin}/>}<span>{coin||o.method}{coin!==networkShort(network)&&<small>{networkShort(network)}</small>}</span></span>
     <span className="hx-staff-invoice"><strong>{o.usd} USD</strong></span>
     <span className="hx-staff-state"><StaffStatus order={o} lang={lang}/></span>
     <time dateTime={o.created}>{formatStamp(o.created,lang,ownerDefaults)}</time><ChevronRight size={15}/>
    </Button>;
   })}
  </div>
   {failed?<p role="alert">{t('Не удалось загрузить заказы','Could not load orders','无法加载订单')}</p>:!orders.length&&<p role="status">{t('Заказы не найдены','No matching orders','未找到订单')}</p>}
   {orders.length>limit&&<Button variant="outline" onClick={()=>setLimit(limit+10)}>{t('Показать ещё','Show more','显示更多')}</Button>}
 </Card>;
}

function staffRail(method:string){
 const [coin='',network='']=isInvoiceMethod(method)?invoiceMethods[method].split(' · '):[];
 const icon=({BSC:'BNB',TRON:'TRX',TON:'TON',Ethereum:'ETH',Bitcoin:'BTC',Litecoin:'LTC'} as Record<string,string>)[network];
 const standard=({'usdt.bep20':'BEP-20','usdc.bep20':'BEP-20','usdt.erc20':'ERC-20','usdc.erc20':'ERC-20','usdt.trc20':'TRC-20'} as Record<string,string>)[method];
 return {coin,network,icon,standard};
}
function StaffStatus({order,lang}:{order:Order;lang:Lang}){
 if(order.state==='not_booked')return <span>{words(lang)('Зачисление не зарегистрировано','Credit not recorded','未登记入账')}</span>;
 return <Status status={order.state} lang={lang}/>;
}
function StaffInvoice({order:o,lang,back,openInbox}:{order:Order;lang:Lang;back:()=>void;openInbox?:(id:string)=>void}){
 const t=words(lang),{coin,network,icon,standard}=staffRail(o.method);
 const paid=o.state==='paid',heading=useRef<HTMLHeadingElement>(null);
 useEffect(()=>{window.scrollTo(0,0);heading.current?.focus({preventScroll:true})},[]);
 const stamp=(s:string)=><time dateTime={s}>{formatStamp(s,lang,ownerDefaults)}</time>;
 const adjustment=t('Разница суммы','Amount difference','金额差额');
 return <section className="hx-staff-order order-detail-order" data-staff-detail={o.trade} data-long-amount={o.amount&&decimalText(o.amount).length>12||undefined} aria-labelledby="staff-order-title">
  <div className="order-detail-order-back"><Button size="sm" variant="ghost" onClick={back}><ArrowLeft size={15}/>{t('К заказам','Back to orders','返回订单')}</Button></div>
  <header className="order-detail-order-heading">
   <h2 id="staff-order-title" tabIndex={-1} ref={heading}>{t('Заказ','Order','订单')} {o.trade}</h2>
   {openInbox&&<Button variant="outline" size="sm" data-staff-ticket onClick={()=>openInbox(o.trade)}><Inbox size={15}/>{t('Обращение по заказу','Order conversation','订单对话')}</Button>}
  </header>
  <div className="order-detail-detail-grid invoice-summary-detail-grid">
   <Card className="invoice-summary-summary invoice-summary-amount-card">
    <span className="invoice-summary-summary-label">{t('К переводу','To transfer','转账金额')}</span>
    <div className="invoice-summary-amount-body">
     <div className="invoice-summary-money" data-owner-value="original">{coin&&<CoinImage coin={coin}/>}<strong>{o.amount?decimalText(o.amount):'—'}</strong><span>{coin||o.method}</span></div>
     <StaffStatus order={o} lang={lang}/>
    </div>
   </Card>
   <Card className="invoice-summary-summary invoice-summary-context-card">
    <div className="invoice-summary-context-fact invoice-summary-network">
     <span className="invoice-summary-summary-label">{t('Сеть','Network','网络')}</span>
     <div className="invoice-summary-context-value">{icon&&<CoinImage coin={icon}/>}<div className="invoice-summary-network-name"><strong>{network==='BSC'?'BNB Smart Chain':network||o.method}</strong>{standard&&<span>{standard}</span>}</div></div>
    </div>
    <div className="invoice-summary-context-fact invoice-summary-invoice">
     <span className="invoice-summary-summary-label">{t('Счёт магазина','Store invoice','商店账单')}</span>
     <div className="invoice-summary-context-value"><strong>{o.usd} <span>USD</span></strong></div>
    </div>
   </Card>
   <Card className="order-detail-card order-detail-payment">
    <header className="order-detail-card-heading"><h2>{t('Платёж','Payment','付款')}</h2></header>
    <div className="payment-payment-facts" data-payment-facts>
     <div><span>{t('Перевод','Transfer','转账')}</span><strong className={'payment-status '+(paid?'payment-green':'payment-neutral')}>{paid?<CheckCircle2 size={15}/>:<CircleHelp size={15}/>}<span>{paid?t('Найден','Found','已发现'):t('Не подтверждён','Unconfirmed','未确认')}</span></strong></div>
     <div><span>{t('Зачисление Huetix','Huetix credit','Huetix 入账')}</span><strong className={'payment-status '+(paid?'payment-green':'payment-neutral')}>{paid?<CheckCircle2 size={15}/>:<Clock3 size={15}/>}<span>{paid?t('Подтверждено','Confirmed','已确认'):t('Не подтверждено','Unconfirmed','未确认')}</span></strong></div>
    </div>
    {o.adjustment&&<div className="order-detail-adjustment"><span>{adjustment}</span><strong>+{o.adjustment} {coin}</strong><CompactHelp lang={lang} title={adjustment} body={[t('Сумма отличается для распознавания платежа по этому счёту.','The adjustment identifies payments for this invoice.','调整金额用于识别此账单的付款。')]}/></div>}
    <section className="order-detail-requisites"><h3>{t('Реквизиты','Payment details','付款信息')}</h3>
     <div className="order-detail-refs"><div className="detail-code-field order-detail-ref-field"><div className="detail-code-label"><span>{t('Адрес получателя','Recipient address','收款地址')}</span></div><div className="order-detail-ref-control"><div className="detail-code">{t('Доступен владельцу','Owner access only','仅限所有者查看')}</div></div></div></div>
    </section>
   </Card>
   <Card className="order-detail-card order-detail-info">
    <header className="order-detail-card-heading"><h2>{t('Сведения о заказе','Order details','订单详情')}</h2><span className="order-detail-zone">UTC</span></header>
    <dl className="order-detail-fact-list">
     <div><dt>{t('ID заказа Huetix','Huetix order ID','Huetix 订单号')}</dt><dd><code>{o.trade}</code></dd></div>
     <div><dt>{t('ID заказа магазина','Merchant order ID','商店订单号')}</dt><dd><code>{o.ref||'—'}</code></dd></div>
     <div><dt>{t('Создан','Created','创建时间')}</dt><dd>{stamp(o.created)}</dd></div>
     <div><dt>{t('Срок счёта','Invoice expiry','到期时间')}</dt><dd>{o.expires?stamp(o.expires):'—'}</dd></div>
    </dl>
   </Card>
   <Card className="order-detail-card order-detail-history">
    <header className="order-detail-card-heading"><h2>{t('История заказа','Order history','订单历史')}</h2></header>
    <ol className="order-detail-timeline"><li className="order-detail-event blue"><span className="order-detail-event-marker"><ArrowRight size={15}/></span><strong>{t('Счёт выдан','Invoice issued','已开具账单')}</strong>{stamp(o.created)}</li></ol>
   </Card>
  </div>
 </section>
}

function StaffInbox({call,lang,query}:{call:StaffCall;lang:Lang;query:string}){
 const t=words(lang),[thread,select]=useState<Thread>(),[list,setList]=useState<Thread[]>([]);
 const [failed,fail]=useState(false),[loading,wait]=useState(true),[filter,setFilter]=useState(query);
 const stableCall=useRef(call);
 useEffect(()=>{stableCall.current=call},[call]);
 useEffect(()=>{
  if(thread)return;
  const active=new AbortController();
  let running=false;
  async function update(){
   if(running)return;
   running=true;
   try{
    const next=await stableCall.current<Thread[]>('support',{action:'inbox'},active.signal);
    if(!active.signal.aborted){setList(next);fail(false)}
   }catch{
    if(!active.signal.aborted){setList([]);fail(true)}
   }finally{running=false;if(!active.signal.aborted)wait(false)}
  }
  void update();
  const timer=setInterval(()=>{if(!document.hidden)void update()},15000);
  return()=>{active.abort();clearInterval(timer)};
 },[thread]);
 if(thread)return <StaffThread key={thread.id} thread={thread} call={call} lang={lang} back={()=>{wait(true);select(undefined)}}/>;
 const visible=list.filter(item=>(item.trade+' '+item.last).toLocaleLowerCase().includes(filter.trim().toLocaleLowerCase()));
 return <Card className="owner-panel hx-staff-orders">
  <div className="hx-staff-toolbar">
   <h2>{t('Обращения покупателей','Customer conversations','买家对话')}</h2>
   <label className="hx-staff-search"><Search size={16}/><Input type="search" value={filter} aria-label={t('Поиск по обращениям','Search conversations','搜索对话')} onChange={e=>setFilter(e.target.value)}/></label>
  </div>
  <div className="hx-staff-messages">{visible.map(item=><Button type="button" variant="ghost" key={item.id} onClick={()=>select(item)}>
   <span><strong>{item.trade}</strong><small>{item.last}</small></span>
   <span>{item.unread>0&&<b>{item.unread}</b>}<ChevronRight size={15}/></span>
  </Button>)}</div>
  {failed?<p role="alert">{t('Не удалось загрузить обращения','Could not load conversations','无法加载对话')}</p>:loading?<p role="status">{t('Загрузка…','Loading…','正在加载…')}</p>:!visible.length&&<p role="status">{t('Обращения не найдены','No matching conversations','未找到对话')}</p>}
 </Card>;
}

function StaffThread({thread,call,lang,back}:{thread:Thread;call:StaffCall;lang:Lang;back:()=>void}){
 const t=words(lang),[history,setHistory]=useState<History>(),[text,setText]=useState(''),[photo,setPhoto]=useState('');
 const [pending,wait]=useState(false),[failed,fail]=useState(false),[imageBusy,setImageBusy]=useState(false);
 const control=useRef<AbortController>(null),stableCall=useRef(call),bottom=useRef<HTMLDivElement>(null);
 useEffect(()=>{stableCall.current=call},[call]);
 const retry=useRef<{text:string;photo:string;request_id:string}|undefined>(undefined);
 async function exchange(action:'read'|'send'){
  if(control.current)return;
  const active=new AbortController();
  control.current=active;
  if(action==='send'){
   wait(true);fail(false);
   if(retry.current?.text!==text.trim()||retry.current.photo!==photo)retry.current={text:text.trim(),photo,request_id:crypto.randomUUID().replaceAll('-','')};
  }
  try{
   const next=await stableCall.current<History>('support',{action,id:thread.id,...(action==='send'?retry.current:{})},active.signal);
   if(!active.signal.aborted){
    setHistory(next);
    if(action==='send'||next.messages.some(m=>!m.buyer&&m.request_id&&m.request_id===retry.current?.request_id)){retry.current=undefined;setText('');setPhoto('');fail(false)}
   }
  }catch{
   if(!active.signal.aborted)fail(true);
  }finally{
   if(control.current===active){control.current=null;wait(false)}
  }
 }
 useEffect(()=>{
  void exchange('read');
  const timer=setInterval(()=>{if(!document.hidden)void exchange('read')},15000);
  return()=>{clearInterval(timer);control.current?.abort();control.current=null};
 },[thread.id]);
 useEffect(()=>{const box=bottom.current;if(box)box.scrollTop=box.scrollHeight},[history?.messages.length]);
 return <Card className="owner-panel hx-staff-orders">
  <Button variant="ghost" onClick={back}><ArrowLeft size={16}/>{t('Назад к обращениям','Back to inbox','返回收件箱')}</Button>
  <div className="hx-ws-chat">
   <div className="hx-ws-line"><strong>{thread.trade}</strong>{history?.closed&&<span>{t('Закрыто','Closed','已关闭')}</span>}</div>
   <div className="hx-ws-messages" ref={bottom} aria-live="polite">{history?.messages.map(m=><article className={m.buyer?'':'mine'} key={m.id}>
    {m.photo&&<Picture value={m.photo} size={300}/>}
    {m.text}
    <small><time dateTime={m.sent}>{new Date(m.sent).toLocaleString(lang)}</time></small>
   </article>)}</div>
   {failed&&<p role="alert">{t('Не удалось подтвердить ответ. Проверьте переписку перед повтором.','Response could not be confirmed. Check the conversation before retrying.','无法确认发送结果，请先检查对话。')}</p>}
   {history&&!history.closed&&<form onSubmit={event=>{event.preventDefault();if((text.trim()||photo)&&!imageBusy)void exchange('send')}}>
    {photo&&<Button variant="outline" type="button" onClick={()=>setPhoto('')}>{t('Убрать фото','Remove photo','移除图片')}</Button>}
    <div className="hx-ws-line">
     <Input aria-label={t('Сообщение','Message','消息')} maxLength={1000} value={text} disabled={pending} onChange={e=>setText(e.target.value)}/>
     <label className="hx-file"><ImagePlus size={19}/><input type="file" accept="image/jpeg,image/png,image/webp" aria-label={t('Добавить изображение','Attach image','添加图片')} disabled={pending||imageBusy} onChange={e=>{
      const file=e.target.files?.[0];e.target.value='';
      if(file){setImageBusy(true);void photoData(file,768).then(setPhoto).catch(()=>fail(true)).finally(()=>setImageBusy(false))}
     }}/></label>
     <Button type="submit" aria-label={t('Ответить','Reply','回复')} disabled={pending||imageBusy||(!text.trim()&&!photo)}><Send size={16}/></Button>
    </div>
   </form>}
  </div>
 </Card>;
}
