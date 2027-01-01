import {useEffect,useRef,useState} from 'react';
import {Pencil,CheckCircle2,TriangleAlert,ClipboardList,Copy,RefreshCw,ReceiptText} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Dialog,DialogTrigger,DialogPopup,DialogHeader,DialogTitle,DialogDescription,DialogFooter} from './registry/ui/dialog';
import {DataRow,Notice,Tabs} from './operator-read-box';
import {AdminNoteText} from './admin-note-text';
import {adminLabels} from './order-admin-i18n';
import {formatStamp} from './owner-time';
import {translate} from './project-config';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import type {Facts,ReviewEntry} from './order-facts';
import type {OrderDetail as Detail} from './gateway/orders.ts';

type Props={lang:Lang;facts:Facts;refresh:()=>void};
const noteLimit=2000;

export function OrderAdminEditor({owner,item,lang,facts,refresh}:Props&{owner:Owner;item:Detail}){
 const entries=facts.review??[],readOnly=!!owner.guest;
 const title=readOnly?translate(lang)('Комментарий к заказу','Order note','订单备注'):adminLabels[lang].title;
 const admin={note:entries.filter(e=>e.kind==='note').at(-1)?.value??'',manual:entries.some(e=>e.kind==='manual')};
 const t=adminLabels[lang],[open,setOpen]=useState(false),[draft,setDraft]=useState(admin.note),
 [step,setStep]=useState<'note'|'confirm'|'discard'>('note'),[reason,setReason]=useState(''),
 [verified,setVerified]=useState(false),[returnStep,setReturnStep]=useState<'note'|'confirm'>('note');
 const [saving,setSaving]=useState(false),[failed,setFailed]=useState(false),[revision,setRevision]=useState(entries.length);
 const pending=useRef<AbortController|null>(null);
 useEffect(()=>()=>pending.current?.abort(),[]);
 const allowed=!admin.manual&&(item.payment==='waiting'||item.payment==='expired');
 const noteDirty=draft!==admin.note,dirty=noteDirty||!!reason||verified;
 function reset(){setDraft(admin.note);setStep('note');setReason('');setVerified(false)}
 function close(){if(saving)return;if(step==='discard'){setStep(returnStep);return;}if(dirty){setReturnStep(step);setStep('discard')}else setOpen(false)}

 async function submit(action:'note'|'manual'){
  if(readOnly||saving||action==='manual'&&(!verified||!reason.trim()||!allowed||noteDirty))return;
  const ctl=new AbortController();
  pending.current=ctl;
  setSaving(true);setFailed(false);
  try{
   const result=await owner.workspace('projects/'+item.projectID+'/order-review',ctl.signal,{
    action,day:new Date(item.createdAt).toISOString().slice(0,10),trade:item.tradeID,revision,
    value:action==='note'?draft:reason,verified:action==='manual'
   }) as {revision:number};
   if(ctl.signal.aborted)return;
   if(result?.revision!==revision+1)throw new Error();
   setOpen(false);refresh();
  }catch{if(!ctl.signal.aborted)setFailed(true)}
  finally{if(!ctl.signal.aborted)setSaving(false)}
 }
 return <Dialog open={open} onOpenChange={next=>{if(saving)return;if(next){setRevision(entries.length);setFailed(false);reset();setOpen(true)}else close()}}>

 <DialogTrigger render={<Button data-edit-order variant="ghost" size="icon-sm" aria-label={readOnly?title:t.edit} title={readOnly?title:t.edit}/>}>{readOnly?<ClipboardList size={14}/>:<Pencil size={14}/>}</DialogTrigger>

 <DialogPopup className={'admin-order-dialog'+(readOnly?' guest-pane':'')} data-guest-readonly={readOnly||undefined} closeProps={{'aria-label':t.close}} showCloseButton={step!=='discard'}>

 <DialogHeader><DialogTitle>{step==='note'?title:step==='confirm'?t.recognizeTitle:t.confirmExit}</DialogTitle><DialogDescription>{item.tradeID}</DialogDescription></DialogHeader>

 <div className="admin-editor-body">

 {step==='note'?<>

 <label htmlFor="admin-note">{t.note}</label>

 <textarea id="admin-note" rows={4} maxLength={noteLimit} value={draft} disabled={readOnly} onChange={e=>setDraft(e.target.value)} placeholder={t.placeholder}/>

 <div className="admin-editor-meta"><span>{readOnly?translate(lang)('Только просмотр','Read only','只读'):t.privateNote}</span><span>{draft.length}/{noteLimit}</span></div>

 {allowed&&<section className="admin-editor-resolution"><div><h3>{t.manualSource}</h3><p>{noteDirty?t.saveBeforeRecognition:t.immutable}</p></div><Button data-recognize variant="outline" disabled={readOnly||saving||noteDirty} onClick={()=>setStep('confirm')}>{t.recognize}</Button></section>}

 </>:step==='confirm'?<>

 <div className="admin-confirm-notice"><TriangleAlert size={17}/><div><strong>{t.recognizeHint}</strong><p>{t.hookUnchanged}</p></div></div>

 <label htmlFor="admin-reason">{t.reason}</label><textarea id="admin-reason" rows={3} maxLength={noteLimit} value={reason} onChange={e=>setReason(e.target.value)} placeholder={t.reasonPlaceholder}/>

 <label className="admin-verified"><input data-verified type="checkbox" checked={verified} onChange={e=>setVerified(e.target.checked)}/><span>{t.verified}</span></label>

 </>:<p className="admin-discard-text">{t.discardHint}</p>}

 </div>

 {failed&&<Notice error>{translate(lang)('Изменения не сохранены. Обновите сведения и повторите попытку.','Changes not saved. Refresh the order and try again.','未保存更改。请刷新订单后重试。')}</Notice>}
 <DialogFooter variant="bare">

 {step==='note'?<><Button variant="outline" onClick={close}>{readOnly?t.close:t.cancel}</Button><Button data-save-note disabled={readOnly||saving||draft.trim()===admin.note||draft.length>noteLimit} onClick={()=>void submit('note')}>{t.save}</Button></>:step==='confirm'?<><Button variant="outline" onClick={()=>{setStep('note');setReason('');setVerified(false)}}>{t.back}</Button><Button data-confirm-paid disabled={saving||!reason.trim()||reason.length>noteLimit||!verified||!allowed||noteDirty} onClick={()=>void submit('manual')}><CheckCircle2 size={15}/>{t.confirm}</Button></>:<><Button variant="outline" onClick={()=>setStep(returnStep)}>{t.back}</Button><Button data-discard-admin onClick={()=>{reset();setOpen(false)}}>{t.discard}</Button></>}

 </DialogFooter>

 </DialogPopup>
 </Dialog>
}

export function ReviewHistory({lang,trade,entries}:{lang:Lang;trade:string;entries:ReviewEntry[]}){
 const a=adminLabels[lang];
 return <ol className="order-detail-admin-events">{entries.map((entry,index)=><li key={index} data-event={entry.kind==='manual'?'manual_paid':'note'}>
  <span className="order-detail-extra-marker"><ReceiptText size={14}/></span>
  <div><strong>{entry.kind==='manual'?a.manualEvent:entry.value?a.noteChanged:a.noteRemoved}</strong>
  <time dateTime={entry.at}>{formatStamp(entry.at,lang)}</time>
  {entry.value&&<AdminNoteText value={entry.value} title={entry.kind==='manual'?a.readReason:a.readNew} orderId={trade} lang={lang}/>}</div>
 </li>)}</ol>;
}

export function PaymentInspection({lang,facts:current,method,refresh,observed,privateWebhook}:Omit<Props,'facts'>&{facts?:Facts;method:string;observed:boolean;privateWebhook?:boolean}){
 const t=translate(lang),[open,show]=useState(false),[view,setView]=useState('evidence'),[copy,setCopy]=useState('');
 const [snapshot,remember]=useState(current);
 const [requested,setRequested]=useState<Facts>();
 useEffect(()=>{if(current)remember(current)},[current]);
 const facts=current??snapshot;
 if(!facts)return null;
 const manual=facts.review?.some(e=>e.kind==='manual');
 const yes=t('Да','Yes','是'),no=t('Нет','No','否'),unknown=t('Нет данных','Unknown','未知');
 const payment=t('Статус счёта','Invoice status','账单状态'),record=t('Запись перевода','Transfer record','转账记录'),credit=t('Зачисление','Credit','Huetix 入账'),delivery=t('Вебхук','Webhook','回调');
 const paid=facts.state==='paid';
 const status=paid?t('Оплачен','Paid','已付'):facts.state==='cancelled'?t('Отменён','Cancelled','已取消'):facts.state==='expired'?t('Истёк','Expired','过期'):t('Ожидает','Waiting','等待');
 const delivered=facts.delivery==='acknowledged';
 const webhook=privateWebhook?unknown:!facts.merchant_hook?t('Отключён','Disabled','已禁用'):delivered?t('Доставлен','Delivered','已送达'):
  facts.delivery==='retry'?t('Ожидает повтора','Retry scheduled','待重试'):facts.delivery==='unavailable'?unknown:
  facts.attempts?t('Нет подтверждения','Unconfirmed','未确认'):t('Не отправлялся','Not sent','未发送');
 const pairs=[[t('Способ','Method','方式'),method],[payment,status],[record,paid||observed?yes:unknown],[credit,paid?yes:no],[delivery,webhook]];
 if(manual)pairs.push([t('Ручная отметка','Manual mark','手动标记'),t('Требует сверки','Needs review','需要核对')]);
 const summary=pairs.map(r=>r.join(' · ')).join('\n');
 const title=t('Сведения об оплате','Payment details','核对与摘要');
 return <><Button title={title} aria-label={title} size="icon-sm" variant="ghost" data-inspection onClick={()=>{show(true);setCopy('')}}><ClipboardList size={16}/></Button>
 <Dialog open={open} onOpenChange={show}><DialogPopup className="op-dialog hx-report-popup"><DialogTitle>{title}</DialogTitle>
 <Tabs label={title} options={[{value:'evidence',label:t('Этапы оплаты','Payment stages','支付阶段')},{value:'brief',label:t('Для поддержки','For support','客服摘要')}]} value={view} onChange={setView}/>
 {view==='brief'?<><pre className="hx-transfer-summary">{summary}</pre><Button onClick={async()=>{try{await navigator.clipboard.writeText(summary);setCopy('ok')}catch{setCopy('error')}}}><Copy size={15}/>{t('Копировать справку','Copy summary','复制摘要')}</Button>{copy&&<Notice error={copy==='error'}>{copy==='error'?t('Выделите текст и скопируйте вручную','Select and copy the text manually','请手动选择并复制文本'):t('Скопировано','Copied','已复制')}</Notice>}</>:<>
 {!current&&<p role="status">{t('Ожидаем обновления данных','Waiting for updated details','等待更新')}</p>}
 <div className="hx-evidence">
 <DataRow name={record} value={paid||observed?yes:unknown}/>
 <DataRow name={t('Подтверждено сетью','Network confirmed','网络确认')} value={paid?yes:unknown}/>
 <DataRow name={credit} value={paid?yes:no}/>
 <DataRow name={delivery} value={webhook}/>
 {facts.merchant_hook&&facts.attempts>0&&<DataRow name={t('Попыток','Attempts','尝试次数')} value={String(facts.attempts)}/>}
 {facts.merchant_hook&&facts.acknowledged&&<DataRow name={t('Принято магазином','Acknowledged by store','商店确认')} value={formatStamp(facts.acknowledged,lang)}/>}
 </div>
 <Button variant="outline" onClick={()=>{setRequested(facts);refresh()}} data-evidence-refresh><RefreshCw size={14}/>{requested&&current&&requested!==current?t('Обновлено','Refreshed','已更新'):t('Обновить сведения','Refresh details','刷新信息')}</Button></>}
 </DialogPopup></Dialog></>;
}
