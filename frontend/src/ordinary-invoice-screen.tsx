import {useEffect,useRef,useState,type FormEvent} from 'react';
import {ArrowLeft,ArrowRight} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Input} from './registry/ui/input';
import {CopyValue} from './copy-value';
import {InvoicePrice} from './invoice-price';
import {OwnerPayLink} from './owner-paylink';
import {invoiceOnlyCheckout,copyCurrentCheckoutHref,projectHomeHash,withCurrentCheckoutHref,type Owner,type OwnerSessionView} from './owner';
import {defaultInvoiceMethod,invoiceIntent,invoiceMethods,isInvoiceMethod,type CreateInvoiceResult,type InvoiceMethod} from './ordinary-invoice-wire';
import {bitcoinOrderMethod} from './owner-cookie/bitcoin-receiver.ts';
import {isUTXOMethod} from './gateway/utxo-method.ts';
import type {Lang} from './i18n';
import {formatZonedStamp} from './owner-time';
import './manual-link.css';

const words={
 ru:['Создать счёт','К заказам','Данные счёта','Проект','Сумма','Валюта','Номер заказа','Назначение','Срок оплаты','Вебхук','Ссылка на поддержку','Параметры','Итого','Проверить по номеру','Открыть оплату','Счёт найден','Создание счёта недоступно для этого проекта.','Не удалось подтвердить. Не отправляйте повторно: проверьте заказ по номеру.','Проверьте номер и сумму.','Номер уже используется. Проверьте существующий заказ.','Задаётся системой','Настройки проекта','Недоступно для этого способа','Проверка…','Ссылка сейчас недоступна.','Метод оплаты'],
 en:['Create invoice','Back to orders','Invoice details','Project','Amount','Currency','Order reference','Purpose','Payment window','Webhook','Support URL','Parameters','Summary','Check by reference','Open checkout','Invoice found','Invoice creation is unavailable for this project.','Could not confirm. Do not submit again: check the order by reference.','Check the reference and amount.','That reference is in use. Check the existing order.','Set by Huetix','Project settings','Unavailable for this method','Checking…','The link is unavailable now.','Payment method'],
 'zh-Hans':['创建账单','返回订单','账单详情','项目','金额','币种','订单编号','用途','付款期限','回调','客服链接','参数','合计','按编号查询','打开付款页面','已找到账单','该项目无法创建账单。','无法确认，请勿重复提交。请按编号查询。','请核对编号和金额。','该编号已使用，请查询原订单。','由 Huetix 设置','项目设置','此付款方式不可用','正在检查…','付款链接当前不可用。','付款方式']
} as const;
const linkCopy={ru:['Ссылка на оплату','Скопировать ссылку','Открыть страницу оплаты'],en:['Payment link','Copy link','Open payment page'],'zh-Hans':['付款链接','复制链接','打开付款页面']} as const;
const linkHeading={ru:'Создать платёжную ссылку',en:'Create payment link','zh-Hans':'创建付款链接'} as const;
const linkTab={ru:'Создать ссылку',en:'Create payment link','zh-Hans':'创建付款链接'} as const;
const blockWindow={
 ru:(count:number)=>`${count} блоков после выставления`,
 en:(count:number)=>`${count} blocks from issuance`,
 'zh-Hans':(count:number)=>`账单创建后 ${count} 个区块`,
};
const methodCopy={
 ru:{notReady:'Способ оплаты пока недоступен. Даже при успешном подключении данные сети могут запаздывать. Проверьте, включён ли способ и указан ли адрес. Повторите позже с тем же номером заказа и той же суммой.',settings:'Открыть проект',capacity:'На эту сумму нельзя выставить счёт этим способом. Измените сумму или способ оплаты.',invalid:'Проверьте номер, сумму и способ оплаты.',payable:'К оплате'},
 en:{notReady:'This method is temporarily unavailable. Network data can lag even after a successful connection check. Make sure the method is enabled and has a receiving address. Retry later with the same order ID and amount.',settings:'Open project',capacity:'This method cannot issue an invoice for that amount. Change the amount or payment method.',invalid:'Check the reference, amount, and payment method.',payable:'Payment amount'},
 'zh-Hans':{notReady:'此付款方式暂时不可用。即使连接测试成功，网络数据也可能有延迟。请检查是否已启用该方式并设置收款地址。稍后请使用原订单编号和金额重试。',settings:'打开项目',capacity:'此付款方式无法按该金额创建账单。请更改金额或付款方式。',invalid:'请核对订单编号、金额和付款方式。',payable:'应付金额'},
} as const;
export const invoiceTitle=(lang:Lang)=>invoiceOnlyCheckout()?words[lang][0]:linkHeading[lang];
const chooseProject={ru:'Выберите активный проект',en:'Select an active project','zh-Hans':'选择有效项目'};
const openProjects={ru:'Перейти к проектам',en:'Go to projects','zh-Hans':'打开项目'};

type Props={owner:Owner;session:Extract<OwnerSessionView,{kind:'authenticated'}>;lang:Lang;back:()=>void};

export function OrdinaryInvoiceScreen({owner,session,lang,back}:Props){
 const [linkMode,setLinkMode]=useState(()=>!invoiceOnlyCheckout());
 // Scope replacement must never commit a render of the previous form,
 // even when the new authenticated snapshot selects the same project.
 const [scope,setScope]=useState(()=>({owner,session,generation:0}));
 if(scope.owner!==owner||scope.session!==session){
   setScope({owner,session,generation:scope.generation+1});
   return null;
 }
 const directory=session.directory;
 const project=directory.kind==='ready'?directory.items.find(x=>x.id===directory.selected&&x.state==='active'):undefined;
 if(owner.guest)return <section className="manual-screen" aria-labelledby="create-page-title">
   <div className="manual-back"><Button variant="ghost" size="sm" onClick={back}><ArrowLeft/>{words[lang][1]}</Button></div>
   <div className="page-heading manual-heading"><h1 id="create-page-title">{linkHeading[lang]}</h1></div>
   <OwnerPayLink owner={owner} session={session} lang={lang} project={owner.guest.project} checkoutOrigin={owner.guest.access.wallet.checkout_origin}/>
 </section>;
 if(!project||!session.canCreatePayment)return <section className="manual-screen" aria-labelledby="create-page-title">
   <div className="manual-back"><Button variant="ghost" size="sm" onClick={back}><ArrowLeft/>{words[lang][1]}</Button></div>
   <div className="page-heading manual-heading"><h1 id="create-page-title">{invoiceTitle(lang)}</h1></div>
   {session.canCreatePayment&&directory.kind==='ready'?
    invoiceOnlyCheckout()?<Card className="manual-card">
     <h2>{chooseProject[lang]}</h2>
     <div className="flex flex-wrap gap-2">
      {directory.items.filter(p=>p.state==='active').map(p=><Button key={p.id} variant="outline" onClick={()=>owner.selectProject(p.id)}>{p.name}</Button>)}
      <a className="underline" href={projectHomeHash}>{openProjects[lang]}</a>
     </div>
    </Card>:<OwnerPayLink owner={owner} session={session} lang={lang}/>:
    <Card className="manual-card"><p role="status">{words[lang][16]}</p></Card>}
 </section>;
 return <CreateForm linkMode={linkMode} setLinkMode={setLinkMode} key={project.id+":"+scope.generation} owner={owner} session={session} lang={lang} back={back} project={project}/>;
}
function CreateForm({owner,session,lang,back,project,linkMode,setLinkMode}:Props&{linkMode:boolean;setLinkMode:(enabled:boolean)=>void;project:{id:string;name:string}}){
 const w=words[lang], [reference,setReference]=useState(''), [amount,setAmount]=useState('');
 const methods=methodCopy[lang], [method,setMethod]=useState<InvoiceMethod>(defaultInvoiceMethod);
 const [result,setResult]=useState<CreateInvoiceResult>(), [checking,setChecking]=useState(false), [linkProblem,setLinkProblem]=useState(false);
 const [projection,setProjection]=useState<Readonly<{receipt:CreateInvoiceResult;href:string;current:()=>boolean}>>();
 const op=useRef<AbortController|undefined>(undefined);
 const visible=owner.getSnapshot()===session;
 const lease=visible?owner.ordinaryInvoice(project.id):undefined;
 useEffect(()=>()=>{op.current?.abort();op.current=undefined;},[owner,session,project.id]);
 const activity=async(kind:'issue'|'reconcile'|'open'|'copy')=>{
   if(op.current||!lease?.current()||!visible)return false;
   const control=new AbortController();op.current=control;
   const same=()=>!control.signal.aborted&&op.current===control&&lease.current()&&owner.getSnapshot()===session;
   setChecking(true);setLinkProblem(false);
   try{
     if(kind==='open'||kind==='copy'){
       if(result?.kind!=='saved')return false;
       const access=owner.checkoutForInvoiceDetail(result.detail);
       const used=access?(kind==='copy'
         ?await copyCurrentCheckoutHref(access,control.signal,same,navigator.clipboard,typeof ClipboardItem==='undefined'?undefined:ClipboardItem)
         :await withCurrentCheckoutHref(access,control.signal,same,href=>{window.location.assign(href);})) :false;
       if(!used&&same()){setProjection(undefined);setLinkProblem(true);}
       return used&&same();
     }else{
       const value=await lease[kind](reference,amount,control.signal,method);
       if(same())setResult(value);
     }
   }catch{if(same()){if(kind==='open'||kind==='copy')setProjection(undefined);setLinkProblem(true);}return false;}
   finally{if(op.current===control){const live=same();op.current=undefined;if(live)setChecking(false);}}
 };
 const submit=(e:FormEvent<HTMLFormElement>)=>{e.preventDefault();if(!locked&&valid)void activity('issue');};
 const valid=Boolean(invoiceIntent(reference,amount)), retry=result?.kind==='unconfirmed'||result?.kind==='conflict';
 const saved=result?.kind==='saved'?result.detail:undefined;
 const paymentWindow=isUTXOMethod(method)?blockWindow[lang](method===bitcoinOrderMethod?6:24):saved?.expiresAt?formatZonedStamp(saved.expiresAt,lang):w[20];
 useEffect(()=>{
   if(result?.kind!=='saved'||result.detail.payment!=='waiting'||owner.getSnapshot()!==session)return;
   const access=owner.checkoutForInvoiceDetail(result.detail);
   if(!access?.current()){setLinkProblem(true);return;}
   const trace=new AbortController();
   const current=()=>!trace.signal.aborted&&owner.getSnapshot()===session&&access.current();
   access.watchDeadline(trace.signal,()=>{trace.abort();setProjection(old=>old?.receipt===result?undefined:old);});
   void access.read(trace.signal).then(href=>{
     if(!current())return;
     if(href)setProjection({receipt:result,href,current});
     else setLinkProblem(true);
   });
   return()=>trace.abort();
 },[owner,session,result]);
 const link=projection&&projection.receipt===result&&projection.current()?projection.href:undefined;
 const locked=checking||Boolean(retry||saved);
 return <section className="manual-screen" aria-labelledby="create-page-title">
  <div className="manual-back"><Button variant="ghost" size="sm" onClick={back}><ArrowLeft/>{w[1]}</Button></div>
  <div className="page-heading manual-heading"><h1 id="create-page-title" tabIndex={-1}>{linkMode?linkHeading[lang]:w[0]}</h1></div>
  {lease?.current()&&!linkMode&&!invoiceOnlyCheckout()&&<div className="mb-4 flex flex-wrap gap-2">
   <Button type="button" variant={linkMode?'outline':'default'} aria-pressed={!linkMode} onClick={()=>setLinkMode(false)}>{w[0]}</Button>
   <Button type="button" data-payment-link-mode disabled={checking||retry} variant={linkMode?'default':'outline'} aria-pressed={linkMode} onClick={()=>setLinkMode(true)}>{linkTab[lang]}</Button>
  </div>}
  {!lease?.current()?<Card className="manual-card"><p role="status">{w[16]}</p></Card>:<>
  {linkMode&&!invoiceOnlyCheckout()&&<OwnerPayLink owner={owner} session={session} project={project} checkoutOrigin={lease.checkoutOrigin} lang={lang} onInvoice={()=>setLinkMode(false)}/>}
  {!linkMode&&<form className="manual-form" noValidate onSubmit={submit}>
   <div className="manual-layout">
    <Card className="manual-main manual-form-surface">
     <section className="manual-section manual-basics" aria-labelledby="manual-basics-title">
      <h2 id="manual-basics-title">{w[2]}</h2>
      <div className="manual-basics-grid">
       <label className="manual-field manual-project-field"><span>{w[3]}</span><Input value={project.name} readOnly/></label>
       <div className="manual-amount-field">
        <label className="manual-field"><span>{w[4]}</span><Input id="manual-amount" inputMode="decimal" maxLength={32} value={amount} disabled={locked} onChange={e=>{setAmount(e.target.value);setResult(undefined);}}/></label>
        <label className="manual-field manual-currency"><span>{w[5]}</span><Input value="USD" readOnly/></label>
       </div>
       <label className="manual-field manual-external-field"><span>{w[6]}</span><Input id="manual-external" autoComplete="off" maxLength={128} value={reference} disabled={locked} onChange={e=>{setReference(e.target.value);setResult(undefined);}}/></label>
       <label className="manual-field"><span>{w[25]}</span><select value={method} disabled={locked} onChange={e=>{
         if(isInvoiceMethod(e.target.value)){setMethod(e.target.value);setResult(undefined);}
       }}>
        {Object.entries(invoiceMethods).map(([value,label])=><option key={value} value={value}>{label}</option>)}
       </select></label>
      </div>
      {!locked&&!linkMode&&<InvoicePrice key={method} owner={owner} project={project.id} method={method} lang={lang} apply={value=>{setAmount(value);setResult(undefined)}}/>}
     </section>
     <section className="manual-section manual-parameters" aria-labelledby="manual-params-title">
      <header className="manual-section-head"><h2 id="manual-params-title">{w[11]}</h2></header>
      <div className="manual-setting"><label className="manual-field"><span>{w[8]}</span><Input readOnly value={paymentWindow}/></label></div>
      <div className="manual-setting"><label className="manual-field"><span>{w[9]}</span><Input readOnly value={w[21]}/></label></div>
      <div className="manual-setting"><label className="manual-field"><span>{w[10]}</span><Input disabled placeholder={w[22]}/></label></div>
     </section>
    </Card>
    <aside className="manual-side" aria-labelledby="manual-summary-title">
     <Card className="manual-card manual-summary">
      <h2 id="manual-summary-title">{w[12]}</h2>
      <div className="manual-total">{amount||'—'} <span>USD</span></div>
      <span className="manual-muted">{project.name}</span>
      <div className="manual-source"><span>{w[25]}</span><strong>{invoiceMethods[method]}</strong></div>
      {saved&&<div className="manual-source"><span>{methods.payable}</span><strong className="break-all">{saved.amount} {invoiceMethods[method].split(' · ')[0]}</strong></div>}
      {!saved&&!retry&&<Button type="submit" disabled={!valid||checking}>{w[0]}</Button>}
      {retry&&<Button type="button" variant="outline" disabled={checking} onClick={()=>void activity('reconcile')}>{w[13]}</Button>}
      {saved&&<p role="status">{w[15]} <code>{saved.tradeID}</code></p>}
      {link&&<div className="manual-field"><label htmlFor="payment-link">{linkCopy[lang][0]}</label><div className="manual-link-copy"><Input id="payment-link" readOnly value={link} aria-label={linkCopy[lang][0]} onFocus={event=>event.target.select()}/><CopyValue value={link} label={linkCopy[lang][1]} lang={lang} copy={async()=>await activity('copy')===true} disabled={checking}/></div></div>}
      {saved&&<div className="manual-outcome-actions"><Button type="button" variant="outline" disabled={!link||checking} onClick={()=>void activity('open')}>{linkCopy[lang][2]}<ArrowRight/></Button></div>}
      {checking&&<p role="status">{w[23]}</p>}
      {result?.kind==='invalid'&&<p className="manual-error" role="alert">{methods.invalid}</p>}
      {result?.kind==='conflict'&&<p className="manual-error" role="alert">{w[19]}</p>}
      {result?.kind==='unconfirmed'&&<p className="manual-error" role="alert">{w[17]}</p>}
      {result?.kind==='not-ready'&&<p className="manual-error" role="alert">{methods.notReady} <a className="underline" href={projectHomeHash}>{methods.settings}</a></p>}
      {result?.kind==='capacity'&&<p className="manual-error" role="alert">{methods.capacity}</p>}
      {linkProblem&&<p className="manual-error" role="alert">{w[24]}</p>}
     </Card>
    </aside>
   </div>
  </form>}</>}
 </section>;
}
