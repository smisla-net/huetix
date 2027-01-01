import {useEffect,useRef,useState} from 'react';
import {Check, ClipboardCopy, Code2, PlugZap} from 'lucide-react';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import {CompactHelp} from './compact-help';
import {Dialog,DialogDescription,DialogPopup,DialogTitle} from './registry/ui/dialog';
import {Box,DataRow,Notice,Tabs} from './operator-read-box';
import {OperationsPicker as Picker,useOperation,words} from './operations-shared';
import {snippet as requestSnippet} from './sdk-request-examples';
import {fiatScale} from './rate-rule-model';
import {ManualMerchantRate} from './sdk-manual-rate';
import {OriginalCurrencyOrders,originalOrdersTitle} from './original-currency-orders';
import './sdk-result.css';

type Key = {id: string; label: string; state: string; scopes: string[]};
type Client = 'Python' | 'TypeScript' | 'Go';
type TestEvent = {profile:string;signature_verified:boolean;exact_replay:boolean;simulated_fulfillments:number;fingerprint:string};
type Probe = {same_project: boolean; project_id: string; can_create: boolean; can_read: boolean; external_order_id?: string; trade_id?: string; created?: boolean;money?:string;fiat?:string;trade_type?:string;callback_profile?:string;rate?:string;order_fingerprint?:string;demo_fingerprint?:string;test_event?:TestEvent};

export function Integration(props: {lang:Lang; owner:Owner; id:string; checkout:string}) {
 return <ProjectIntegration key={props.id} {...props}/>;
}

type Mode='v1'|'v2'|'epusdt'|'epay';
type Action='read'|'create';
type Intent={reference:string;amount:string;fiat:string;version:'v1'|'v2'};
function canonicalPrice(price:string, fiat:string){
 const scale=fiatScale(fiat);
 if(!/^(0|[1-9][0-9]{0,28})(?:\.[0-9]{1,3})?$/.test(price)||!/[1-9]/.test(price))return;
 const [whole,fraction='']=price.split('.');
 if(fraction.length>scale)return;
 return whole+(scale?'.'+fraction.padEnd(scale,'0'):'');
}
type Credentials={items:Key[];signing_version:number;checkout_origin:string};
const keywords=new Set(['from','import','const','new','await','if','nil','return','package','func']);
const amountUSD=/^(?:0|[1-9][0-9]{0,28})\.[0-9]{2}$/;
const tradeID=/^[A-Za-z0-9]{18}$/;
const credentialID=/^key_[a-f0-9]{32}$/;
const merchantToken=/^hxp1_[A-Za-z0-9_\-]{42}[AEIMQUYcgkosw048]$/;
function credentialsResponse(value:unknown):Credentials{
 const data=value as Partial<Credentials>|null;
 if(!data||!Array.isArray(data.items)||data.items.length>1000||
  typeof data.signing_version!=='number'||!Number.isSafeInteger(data.signing_version)||data.signing_version<0||
  typeof data.checkout_origin!=='string')throw Error('invalid credential list');
 const origin=new URL(data.checkout_origin);
 if(origin.protocol!=='https:'||origin.origin!==data.checkout_origin)throw Error('invalid checkout origin');
 for(const key of data.items){
  if(!key||typeof key.id!=='string'||!credentialID.test(key.id)||typeof key.label!=='string'||
   (key.state!=='active'&&key.state!=='revoked')||!Array.isArray(key.scopes)||
   !key.scopes.every(scope=>scope==='orders:create'||scope==='orders:read'))throw Error('invalid credential');
 }
 return data as Credentials;
}

function highlight(value:string){
 return value.split(/("[^"]*"|\b[A-Za-z_]\w*\b)/g).map((word,i,parts)=>{
  if(i%2===0)return word;
  const kind=word.startsWith('"')?'string':keywords.has(word)?'keyword':parts[i+1]?.startsWith('(')?'function':/^[A-Z]/.test(word)?'type':'';
  return kind?<span className={'op-token-'+kind} key={i}>{word}</span>:word;
 });
}

function ProjectIntegration({lang,owner,id,checkout}: {lang:Lang;owner:Owner;id:string;checkout:string}) {
 const readOnly=!!owner.guest;
 const t=words(lang);
 const [credentials,setCredentials]=useState<Credentials>();
 const [listError,setListError]=useState(false);
 const [keyID,setKey]=useState('');
 const [client,setClient]=useState<Client>('Python');
 const [copied,setCopied]=useState<string>();
 const [history,setHistory]=useState(false);
 const [mode,setMode]=useState<Mode>('v1');
 const [action,setAction]=useState<Action>('read');
 const [probe,setProbe]=useState<Probe>();
 const [result,setResult]=useState<Probe>();
 const [reference,setReference]=useState('');
 const [trade,setTrade]=useState('');
 const [price,setPrice]=useState('');
 const [currency,setCurrency]=useState<string>('JPY');
 const [confirm,setConfirm]=useState(false);
 const [intent,setIntent]=useState<Intent>();
 const [unknown,setUnknown]=useState(false);
 const [mismatch,setMismatch]=useState(false);
 const [prompt,setPrompt]=useState(false);
 const [demo,setDemo]=useState<{trade:string;fingerprint:string;testEvent:TestEvent}>();
 const demoPending=useOperation();
 const secret=useRef<HTMLInputElement>(null);
 const lease=useRef<{id:string;token:string}|undefined>(undefined);
 const code=useRef<HTMLElement>(null);
 const {operation,busy,error}=useOperation();
 const base='projects/'+id;
 const path=base+'/sdk-check';
 const keys=credentials?.items??[];
 const key=keys.find(item=>item.id===keyID);
 const origin=credentials?.checkout_origin??checkout;
 const version=mode==='v2'?'v2':'v1';
 const merchant=mode==='v1'||mode==='v2';
 const amount=version==='v2'?canonicalPrice(price,currency):amountUSD.test(price)&&price!=='0.00'?price:undefined;
 const example=requestSnippet(client,version,action);
 const helpTitle=t('Как подключить магазин','Connect a store','接入商店');
 const help=[
  ...(client==='Go'?[t('В go.mod подключите github.com/smisla-net/huetix/sdk/go версии v0.0.1. Укажите путь к локальной папке sdk/go через replace. Сохраните пример как main.go.','In go.mod require github.com/smisla-net/huetix/sdk/go v0.0.1 and use replace to point it to your local sdk/go directory. Save the example as main.go.','在 go.mod 中引入 github.com/smisla-net/huetix/sdk/go v0.0.1，并使用 replace 指向本地 sdk/go 目录。将示例保存为 main.go。')]:[]),
  action==='read'?t('Сверьте проект, внешний номер и сохранённый trade_id из базы магазина. Чтение не создаёт счёт.','Verify the project, merchant reference and saved trade_id from the store database. Reading creates no invoice.','请核对项目、商家订单号和商店数据库中的 trade_id。读取不会开单。'):t('До создания сохраните номер, цену, валюту, способ и версию API. До показа ссылки сохраните счёт и независимо подтвердите привязку ключа подписи.','Save the reference, price, currency, method and API version before creation. Save the invoice and independently verify its signing key binding before sharing a link.','创建前保存编号、价格、货币、支付方式和 API 版本。展示链接前请保存账单并独立验证签名密钥绑定。'),
  t('При потере ответа прочитайте прежний заказ и сверьте условия. Даже после 404 сохраните тот же номер, сумму, валюту и API.','If the reply is lost, read the original order and check its terms. Keep the reference, amount, currency and API even after a 404.','响应丢失时读取原订单并核对条件。即使返回 404，也要保留原编号、金额、币种和 API。'),
  ...(client==='Python'?[t('Поместите examples/merchant-v1/check_connection.py рядом со скриптом.','Place the reviewed examples/merchant-v1/check_connection.py beside this script.','请将已验证的 examples/merchant-v1/check_connection.py 放在脚本同一目录。')]:[]),
  t('Проверьте подпись исходного тела и сохранённые условия. В одной транзакции запишите выдачу по проекту и trade_id и отпечаток события. Подтверждайте только после фиксации или сверки точного повтора.','Verify the signature over the original body and check the saved terms. Commit fulfillment by project and trade_id with the event fingerprint in one transaction. Acknowledge only a committed effect or verified exact replay.','验证原始请求体签名与已保存条件。在同一事务中记录项目、trade_id、发货结果及事件指纹。仅在提交成功或确认完全相同的重试后应答。')
 ];
 useEffect(()=>{
  const control=new AbortController();
  void owner.workspace(path,control.signal).then(raw=>{
   if(control.signal.aborted)return;
   const next=credentialsResponse(raw);
   setCredentials(next);
   setKey(next.items.find(item=>item.state==='active'&&item.scopes.includes('orders:read'))?.id??next.items[0]?.id??'');
  }).catch(()=>{if(!control.signal.aborted)setListError(true);});
  return ()=>{control.abort();lease.current=undefined};
 },[owner,path]);

 function reset(){
  setDemo(undefined);setResult(undefined);setMismatch(false);setCopied(undefined);
 }
 function changeAction(value:Action){
  if(value===action||busy||demoPending.busy||unknown)return;
  setAction(value);setIntent(undefined);setTrade('');setPrice('');setConfirm(false);setDemo(undefined);
  reset();
 }
 function selectClient(value:Client){
  const panel=code.current?.closest('.op-example');
  if(panel&&panel.getBoundingClientRect().top<0)panel.scrollIntoView({block:'start',behavior:'instant'});
  setClient(value);setCopied(undefined);
 }
 async function copy(){
  try{await navigator.clipboard.writeText(example);if(code.current?.textContent===example)setCopied(example);}
  catch{if(code.current)window.getSelection()?.selectAllChildren(code.current);}
 }
 function verify(){
  if(readOnly)return;
  const token=secret.current?.value.trim();
  if(!token||!merchantToken.test(token)||!key||busy)return;
  if(secret.current)secret.current.value='';
  setProbe(undefined);setPrompt(false);reset();
  lease.current=undefined;
  void operation(async signal=>{
   const value=await owner.workspace(path,signal,{id:key.id,token,version}) as Probe;
   if(!signal.aborted){
    if(!value.same_project||value.project_id!==id||!value.can_read)throw Error('unconfirmed credential');
    lease.current={id:key.id,token};
    setProbe(value);
   }
  });
 }
 function read(){
  if(readOnly)return;
  const grant=lease.current;
  const ref=intent?.reference??reference.trim();
  const expected=trade.trim()||result?.trade_id;
  if(!grant||!ref||!probe?.can_read||(!unknown&&!tradeID.test(expected??'')))return;
  setDemo(undefined);setResult(undefined);setMismatch(false);
  void operation(async signal=>{
   const value=await owner.workspace(base+'/sdk-read',signal,{id:grant.id,token:grant.token,version:intent?.version??version,external_order_id:ref}) as Probe;
   if(signal.aborted)return;
   if(!value.same_project||value.project_id!==id||value.external_order_id!==ref||!tradeID.test(value.trade_id??''))throw Error('unconfirmed order');
   if((expected&&value.trade_id!==expected)||(intent&&(
    value.money!==intent.amount||value.fiat!==intent.fiat||value.trade_type!=='usdt.bep20'
   ))){setMismatch(true);return;}
   setResult(value);setTrade(value.trade_id!);setUnknown(false);
  });
 }
 function issue(){
  if(readOnly)return;
  const grant=lease.current;
  if(!intent&&!amount)return;
  const draft:Intent=intent??{reference:reference.trim(),amount:amount!,fiat:version==='v2'?currency:'USD',version};
  if(!grant||!probe?.can_create||!confirm||!draft.reference)return;
  setIntent(draft);setUnknown(true);reset();
  void operation(async signal=>{
   const value=await owner.workspace(base+'/sdk-create',signal,{id:grant.id,token:grant.token,
    external_order_id:draft.reference,amount:draft.amount,version:draft.version,
    ...(draft.version==='v2'?{fiat:draft.fiat}:{}),confirm:true}) as Probe;
   if(signal.aborted)return;
   if(!value.same_project||value.project_id!==id||value.external_order_id!==draft.reference||!tradeID.test(value.trade_id??''))throw Error('unconfirmed order');
   setResult(value);setTrade(value.trade_id!);setUnknown(false);
  });
 }
 const copyLabel=copied===example?t('Скопировано','Copied','已复制'):t('Копировать','Copy','复制');
 const signature=t('Ключ подписи','Signing key','签名密钥');
 const demoReady=result?.created===undefined&&result?.trade_type==='usdt.bep20'&&!!result.order_fingerprint&&
  (version==='v1'||result.callback_profile==='huetix-paid-v3')&&!!credentials?.signing_version;
 function checkDemo(){
  const grant=lease.current,expected=result;
  if(!grant||!demoReady||!expected||!expected.trade_id||!expected.external_order_id)return;
  const trade=expected.trade_id;
  void demoPending.operation(async signal=>{
   const out=await owner.workspace(base+'/sdk-read',signal,{id:grant.id,token:grant.token,version,
    external_order_id:expected.external_order_id,demo_trade_id:trade}) as Probe;
   if(signal.aborted||grant!==lease.current)return;
   const fingerprint=out.demo_fingerprint;
   const event=out.test_event;
   if(!out.same_project||out.project_id!==id||out.trade_id!==trade||out.external_order_id!==expected.external_order_id||
    out.money!==expected.money||out.fiat!==expected.fiat||out.trade_type!==expected.trade_type||
    out.rate!==expected.rate||out.callback_profile!==expected.callback_profile||
    !fingerprint||!/^[a-f0-9]{64}$/.test(fingerprint))throw Error('Order terms unverified');
   if(expected.order_fingerprint!==fingerprint||out.order_fingerprint!==fingerprint)throw Error('Order terms changed');
   if(!event||event.profile!==(version==='v1'?'v1':'huetix-paid-v3')||event.signature_verified!==true||
    event.exact_replay!==true||event.simulated_fulfillments!==1||typeof event.fingerprint!=='string'||
    !/^[a-f0-9]{64}$/.test(event.fingerprint))throw Error('Test event unverified');
   setDemo({trade,fingerprint,testEvent:event});
  });
 }
 const modeOptions=[
  {value:'v1',label:'Merchant API v1'},
  {value:'v2',label:t('Merchant API v2 · ручной курс','Merchant API v2 · manual rate','Merchant API v2 · 手动汇率')},
  {value:'epusdt',label:'EPusdt'},{value:'epay',label:'Epay'}
 ] as {value:Mode;label:string}[];
 if(history)return <OriginalCurrencyOrders owner={owner} projectID={id} lang={lang}
  fromProject back={()=>setHistory(false)}/>;
 return <section className="op-work" data-integration-tools aria-label={t('Интеграция магазина','Store integration','商店集成')}>
  <Box title={t('Проверка подключения','Connection check','连接检查')}>
   <div className="op-grid">
    <div><DataRow name={t('Проект','Project','项目')} value={<code className="sdk-project-id" tabIndex={0} title={id}>{id}</code>}/>
     <DataRow name={t('Адрес оплаты','Checkout origin','收银台地址')} value={<code>{origin}</code>}/></div>
    <div className="op-sdk-key">
     {keys.length>0?<Picker label={t('Ключ проекта','Project key','项目密钥')} value={keyID} disabled={busy||demoPending.busy||unknown}
      options={keys.map(item=>({value:item.id,label:(item.state==='revoked'?t('Отозван · ','Revoked · ','已撤销 · '):'')+item.label+' · '+item.id}))}
      onChange={value=>{setKey(value);setProbe(undefined);lease.current=undefined;setIntent(undefined);setConfirm(false);setUnknown(false);setTrade('');reset();}}/>
      :<p className="op-empty">{listError?t('Не удалось загрузить ключи','Could not load keys','密钥加载失败'):credentials?t('В проекте нет ключа','No project key','项目尚无密钥'):t('Загрузка…','Loading…','正在加载…')}</p>}
     {key&&<code>{key.scopes.map(scope=>scope==='orders:create'?t('Создание счетов','Create invoices','创建账单'):t('Чтение заказов','Read orders','读取订单')).join(' · ')}</code>}
    </div>
   </div>
   <div className="op-actions"><Button variant="outline" loading={busy&&merchant&&!probe} disabled={readOnly||busy||demoPending.busy||unknown||!merchant||key?.state!=='active'||!key.scopes.includes('orders:read')} onClick={()=>setPrompt(true)}>
    <PlugZap size={16}/>{t('Проверить подключение','Check connection','检查连接')}</Button></div>
   {probe&&merchant&&<Notice>{t('Проект и право чтения подтверждены','Project and read access verified','项目和读取权限已验证')}</Notice>}
   {error&&!probe&&<Notice error>{t('Не удалось подтвердить ключ. Проверьте проект и право чтения.','Could not verify the key. Check the project and read permission.','无法验证密钥，请检查项目和读取权限。')}</Notice>}
  </Box>
  <Dialog open={prompt&&!readOnly} onOpenChange={setPrompt}><DialogPopup className="op-dialog" closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
   <DialogTitle>{t('Проверка подключения','Connection check','连接检查')}</DialogTitle>
   <DialogDescription>{t('Введите секрет ранее созданного ключа проекта.','Enter the token of the previously created project key.','输入之前创建的项目密钥令牌。')}</DialogDescription>
   <form className="op-work" onSubmit={event=>{event.preventDefault();verify();}}>
    <label className="op-field"><span>{t('Секрет API-ключа','Project API token','项目 API 令牌')}</span>
     <Input ref={secret} required type="password" autoComplete="off" pattern={merchantToken.source} maxLength={48} disabled={busy}/>
    </label>
    <div className="op-actions"><Button type="submit" disabled={busy}><PlugZap size={16}/>{t('Проверить подключение','Check connection','检查连接')}</Button></div>
   </form>
  </DialogPopup></Dialog>
  <Box title={t('Серверный SDK','Server SDK','服务端 SDK')} action={merchant?<CompactHelp title={helpTitle} body={help} lang={lang}/>:undefined}>
   <div data-sdk-interface><Picker label={t('Интерфейс магазина','Store interface','商店接口')} value={mode} options={modeOptions} disabled={busy||demoPending.busy||unknown}
    onChange={value=>{setMode(value);setAction('read');setProbe(undefined);lease.current=undefined;setIntent(undefined);setConfirm(false);setUnknown(false);setTrade('');setPrice('');reset();}}/></div>
   {merchant?<>
    <DataRow name={t('Версия','Version','版本')} value={client+' SDK 0.0.1'+(client==='Go'?' · Go 1.22+':'')}/>
    <Tabs label={t('Операция','Operation','操作')} value={action} options={[{value:'read',label:t('Чтение','Read','读取')},{value:'create',label:t('Создание','Create','创建')}]}
     onChange={changeAction}/>
    <div className="op-example">
     <div className="op-example-head">
      <Tabs label={t('Язык SDK','SDK language','SDK 语言')} value={client} options={(['Python','TypeScript','Go'] as const).map(value=>({value,label:value}))} onChange={selectClient}/>
      <Button size="sm" variant="ghost" aria-label={copyLabel} title={copyLabel} onClick={()=>void copy()}>
       {copied===example?<Check size={16}/>:<ClipboardCopy size={16}/>}<span>{copyLabel}</span>
      </Button>
     </div>
     <pre key={client+mode+action} className="op-code" data-client={client} tabIndex={0} aria-label={client+' · '+(action==='read'?t('Чтение','Read','读取'):t('Создание','Create','创建'))}><code ref={code}>{highlight(example)}</code></pre>
    </div>
    <div className="op-actions"><a href={`/docs/#${lang}/sdk`} target="_blank" rel="noreferrer">{t('Как установить SDK','Install this SDK','安装 SDK')}</a></div>
    {version==='v2'&&<Button type="button" variant="outline" disabled={busy||demoPending.busy||unknown} onClick={()=>{
     lease.current=undefined;setProbe(undefined);setResult(undefined);setHistory(true);
    }}>{originalOrdersTitle(lang)}</Button>}
    {version==='v2'&&<ManualMerchantRate {...{owner,id,lang,currency}} choose={setCurrency} disabled={busy||!!intent} clear={()=>{setPrice('');setConfirm(false);}}/>}
    {probe&&<form className="op-work" onSubmit={event=>{event.preventDefault();if(action==='create'&&!unknown&&!result)issue();else read();}}>
     <label className="op-field"><span>{t('Заказ в магазине','Merchant reference','商店订单号')}</span>
      <Input required value={reference} maxLength={128} disabled={busy||demoPending.busy||!!intent} onChange={event=>{setReference(event.target.value);reset();}}/>
     </label>
     {action==='create'&&!unknown&&!result?<><label className="op-field"><span>{t('Цена','Price','价格')} · {version==='v2'?currency:'USD'} · USDT BSC</span>
      <Input required value={price} maxLength={32} inputMode="decimal" disabled={busy||!!intent} onChange={event=>{setPrice(event.target.value);setConfirm(false);}}/>
     </label><label className="hx-ops-check"><input type="checkbox" checked={confirm} disabled={busy||!probe.can_create} onChange={event=>setConfirm(event.target.checked)}/>
      {t('Создать реальный счёт USDT в BSC с этим номером и ценой','Create a real USDT invoice on BSC with this reference and price','使用此编号及价格创建实际的 BSC USDT 账单')}
     </label><div className="op-actions"><Button type="submit" variant="outline" loading={busy}
      disabled={busy||!confirm||!probe.can_create||!amount||!reference.trim()}>
      <Code2 size={15}/>{t('Выдать счёт','Issue invoice','开具账单')}</Button>
      {!probe.can_create&&<span className="op-muted">{t('Нужно разрешение на создание счетов','Also requires orders:create','还需要 orders:create')}</span>}
     </div></>:<>
      {(!intent||action==='read'&&!unknown)&&<label className="op-field"><span>{t('Сохранённый trade_id','Saved trade_id','已保存的 trade_id')}</span>
       <Input required={!unknown} value={trade} maxLength={18} disabled={busy||demoPending.busy} onChange={event=>{setTrade(event.target.value);reset();}}/></label>}
      <div className="op-actions"><Button type="submit" variant="outline" loading={busy} disabled={busy||demoPending.busy||!reference.trim()||!unknown&&!tradeID.test(trade)}>
       <Code2 size={15}/>{intent?t('Прочитать тот же счёт','Read the same invoice','读取同一账单'):t('Прочитать сохранённый счёт','Read saved invoice','读取已保存账单')}</Button>
       {unknown&&mismatch&&<Button type="button" variant="outline" disabled={busy} onClick={()=>{
        setUnknown(false);setIntent(undefined);setReference('');setTrade('');setPrice('');setConfirm(false);reset();
       }}>{t('Сбросить проверку без отмены счёта','Reset check without cancelling the invoice','重置检查，不取消账单')}</Button>}
       {unknown&&error&&<Button type="button" variant="ghost" onClick={issue}>{t('Повторить тот же запрос','Retry the same request','重试同一请求')}</Button>}
      </div>
     </>}
    </form>}
    {(mismatch||unknown||error&&probe||result?.trade_id)&&<div className="sdk-order-result" aria-live="polite">
     {unknown&&!mismatch?<Notice error>{t('Результат выдачи неизвестен. Проверьте исходный заказ.','Issuance result unknown. Check the original order.','开单结果未知，请核对原订单。')}</Notice>:
      mismatch?<Notice error>{t('Номер, сумма, валюта или способ оплаты не совпадают. Ссылка скрыта.','Order ID, amount, currency or payment method mismatch. Link withheld.','订单编号、金额、货币或付款方式不匹配。已隐藏链接。')}</Notice>:
      error&&probe?<Notice error>{t('Счёт не подтверждён','Invoice not confirmed','账单未确认')}</Notice>:
      result&&<><DataRow name={t('Заказ в магазине','Merchant reference','商店订单号')} value={result.external_order_id}/>
       <DataRow name="trade_id" value={<code>{result.trade_id}</code>}/>
       {version==='v2'&&result.rate&&<DataRow name={t('Сохранённый курс','Saved rate','保存的汇率')} value={result.rate+' '+result.fiat+' / USDT'}/>}
       <DataRow name={t('Операция','Operation','操作')} value={result.created?t('Счёт создан','Invoice created','账单已创建'):t('Чтение','Read','读取')}/></>}
    </div>}
    <DataRow name={t('Формат вебхука','Webhook format','回调格式')} value={version==='v2'?(result?.callback_profile==='huetix-paid-v2'?'v2':'v3'):'v1'}/>
    <p><a href={`/docs/#${lang}/delivery`} target="_blank" rel="noreferrer">{t('Проверка подписи и точного повтора вебхука','Verify the webhook signature and exact retries','验证回调签名和完全相同的重试')}</a></p>
    {demoReady&&<section className="operations-details">
     <p className="op-muted">{t('Сверка счёта и тест подписи с отдельным временным ключом. Событие и его точный повтор проверяются в изолированном получателе.','Verify invoice terms and test the signature with a temporary key. The event and its exact replay are checked in an isolated receiver.','核对账单并使用临时密钥测试签名。事件及其完全相同的重试在隔离接收器中验证。')}</p>
     <div className="op-actions"><Button type="button" variant="outline" loading={demoPending.busy} disabled={readOnly||busy||demoPending.busy} onClick={checkDemo}>
      {demo?.trade===result?.trade_id?t('Повторить проверку','Repeat test','再次测试'):t('Проверить тестовое событие','Check test event','检查测试事件')}</Button></div>
     {demo&&demo.trade===result?.trade_id&&!demoPending.error&&<DataRow name={t('Отпечаток условий','Order fingerprint','订单指纹')} value={<code className="break-all">{demo.fingerprint}</code>}/>}
     {demo&&demo.trade===result?.trade_id&&!demoPending.error&&!demoPending.busy&&<>
      <DataRow name={t('Тестовых выдач товара','Simulated fulfillments','模拟发货次数')} value={String(demo.testEvent.simulated_fulfillments)}/>
      <DataRow name={t('Отпечаток тестового события','Test event fingerprint','测试事件指纹')} value={<code className="break-all">{demo.testEvent.fingerprint}</code>}/>
      <Notice>{t('Условия счёта совпадают. Подпись проверена. Точный повтор не вызвал повторной тестовой выдачи.','Invoice terms match. Signature verified. Exact replay caused no second simulated fulfillment.','账单信息一致，签名验证成功，完全相同的重试未重复模拟发货。')}</Notice>
     </>}
     {demoPending.error&&<Notice error>{t('Не удалось проверить условия счёта или тестовое событие','Could not verify invoice terms or test event','无法核对账单或测试事件')}</Notice>}
    </section>}

   </>:<>
    <DataRow name={t('Вход магазина','Store entry','商店入口')} value={<code>{mode==='epay'?'/submit.php':'/api/v1/order/*'}</code>}/>
    <DataRow name={t('Протокол','Protocol','接口协议')} value={mode==='epay'?t('Параметры и подпись Epay','Epay parameters and signature','Epay 参数及签名'):t('Совместимая выдача и чтение EPusdt','Compatible EPusdt creation and lookup','兼容的 EPusdt 开单及读取')}/>
    <p className="op-muted">{t('Эти маршруты относятся к классической установке. Для проектов Huetix доступны Merchant API v1 и v2.','These routes belong to the classic installation. Huetix projects use Merchant API v1 or v2.','这些路由属于经典安装。Huetix 项目使用 Merchant API v1 或 v2。')}</p>
   </>}
   <DataRow name={<span className="op-sdk-signature">{signature}<CompactHelp title={signature} lang={lang} body={help.slice(-1)}/></span>}
    value={credentials?.signing_version?'#'+credentials.signing_version:t('Не настроен','Unconfigured','未配置')}/>
  </Box>
 </section>;
}
