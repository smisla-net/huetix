import {Fragment,useEffect,useLayoutEffect,useRef,useState,type FormEvent} from 'react';
import {ClipboardList,Info,ArrowLeft,ArrowUpRight,ChevronLeft,ChevronRight,ExternalLink,Search} from 'lucide-react';
import {parseReviewLookup,type ReviewDisposition,type ReviewEntry,type ReviewRail,type ReviewResult} from './owner-cookie/owner-payment-review.ts';
import {ProjectAPIError} from './owner-cookie/project-api.ts';
import {OrderFailure,type OrderEvidence} from './gateway/orders.ts';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Input} from './registry/ui/input';
import {CompactHelp} from './compact-help';
import {CopyValue} from './copy-value';
import {ChainReference} from './chain-reference';
import {Dialog,DialogPopup,DialogTitle,DialogDescription} from './registry/ui/dialog';
import {explorerReference} from './explorers';
import {DataStateScreen} from './data-state-screen';
import {labels,type Lang} from './i18n';
import {CoinImage,decimalText,DeliveryState,Status} from './orders-screen';
import {formatStamp} from './owner-time';
import {ChoiceSelect} from './choice-select';
import {ProjectPicker} from './project-picker';
import type {Owner,OwnerSessionView} from './owner';
import {translate} from './project-config';
import {baseUnits,isTransferMethod,normalizeTransferHash,readOriginalTONInvoice,readWorkspaceTransfer,transferMethods,type TransferMethod} from './workspace-order-evidence';
import './transfer-review.css';

const railLabels = {
 bsc:'BNB Smart Chain · USDT',bsc_linked:'BNB Smart Chain · USDT',bsc_usdc:'BNB Smart Chain · USDC',
 ton:'TON · TON / USDT',tron:'TRON · TRX / USDT',ethereum_native:'Ethereum · ETH',ethereum_tokens:'Ethereum · USDT / USDC',
} satisfies Record<ReviewRail,string>;
const networkIDs = ['ton','bsc','bsc_usdc','tron','ethereum_tokens','ethereum_native'] as const;

type Scope={owner:Owner;session:Extract<OwnerSessionView,{kind:'authenticated'}>;lang:Lang};
type Mode='review'|'cases';
type Lookup=ReviewRail|TransferMethod|'order';
type Props=Scope & {mode:Mode;onBack:()=>void;onOrder:(order:{projectID:string;tradeID:string})=>void};
type Result=({state:'loading'|'empty'|'denied'|'unavailable'|'invalid'}|
 {state:'transfers';value:ReviewResult;rail:ReviewRail}|{state:'order';value:OrderEvidence}|
 {state:'workspace';value:ReturnType<typeof readWorkspaceTransfer>}) & {originalOrder?:string};

const words = {
 ru:{title:'Проверить перевод',cases:'Случаи для разбора',back:'К заказам',projectBack:'К проекту',results:'Результат проверки',
  search:'Проверить',load:'Загрузить случаи',hash:'Хеш транзакции',tron:'ID транзакции TRON',ton:'ID счёта Huetix',
  reference:'Номер заказа магазина',transfer:'Перевод',order:'Заказ магазина',linked:'Со счётом',unlinked:'Без связи',
  saved:'Поиск по сохранённым данным проекта. Статус счёта и доставка вебхука при проверке не меняются.',
  possible:'Нет подходящей сохранённой записи. Сверьте сеть, проект и идентификатор исходного перевода.',
  noCases:'Нет сохранённых случаев в выбранном профиле.', more:'Показаны первые 50 переводов. Уточните поиск, чтобы найти остальные.',
  help:'Сверьте исходный счёт, сеть, точную сумму и перевод. Не отправляйте платёж повторно по результату поиска.',
  invalid:'Проверьте формат идентификатора.',bscFormat:'0x и 64 шестнадцатеричных символа.',tronFormat:'64 шестнадцатеричных символа без 0x.',
  tonFormat:'18 букв или цифр с учётом регистра.',refFormat:'Введите исходный внешний номер заказа магазина.',
  initial:'Укажите сеть и идентификатор для поиска.',initialCases:'Выберите сеть и загрузите сохранённые случаи.',
  loading:'Загружаем сохранённые данные…',denied:'Нет доступа к данным проекта',unavailable:'Проверка недоступна. Повторите позже.',
  select:'Выберите проект для проверки.',observed:'Получено',expected:'Сумма счёта',difference:'Разница по переводу',when:'Включение в блок · UTC',
  index:'Индекс события',open:'Открыть заказ',records:'Сохранённые случаи',native:'Прямой перевод'},
 en:{title:'Check a transfer',cases:'Payment review cases',back:'Back to orders',projectBack:'Back to project',results:'Review results',
  search:'Check',load:'Load cases',hash:'Transaction hash',tron:'TRON transaction ID',ton:'Huetix invoice ID',
  reference:'Merchant order reference',transfer:'Transfer',order:'Merchant order',linked:'Linked invoice',unlinked:'Unassigned',
  saved:'Search saved records for this project. Checking leaves the invoice and webhook delivery unchanged.',
  possible:'No matching saved record. Check the network, project and original transfer ID.',
  noCases:'No saved cases for this profile.',more:'Showing the first 50 transfers. Refine your search to find the rest.',
  help:'Check the original invoice, network, exact amount and transfer. Do not send the payment again based on this lookup.',
  invalid:'Check the identifier format.',bscFormat:'0x followed by 64 hexadecimal characters.',tronFormat:'64 hexadecimal characters without 0x.',
  tonFormat:'18 case-sensitive letters or digits.',refFormat:'Enter the original external merchant order reference.',
  initial:'Choose the network and enter the identifier to search.',initialCases:'Choose a network and load its saved cases.',
  loading:'Reading saved records…',denied:'Project access denied',unavailable:'The check is unavailable. Try again later.',
  select:'Select a project to search.',observed:'Observed',expected:'Invoice amount',difference:'Transfer difference',when:'Receipt time · UTC',
  index:'Event position from 0',open:'Open order',records:'Saved cases',native:'Direct transfer'},
 'zh-Hans':{title:'核查转账',cases:'待核查的付款',back:'返回订单',projectBack:'返回项目',results:'核查结果',
  search:'核查',load:'加载记录',hash:'交易哈希',tron:'TRON 交易 ID',ton:'Huetix 账单号',
  reference:'商户订单号',transfer:'转账',order:'商家订单',linked:'已关联账单',unlinked:'未关联账单',
  saved:'搜索此项目的已保存记录。核查不会更改账单或 Webhook 投递状态。',
  possible:'没有相符的已保存记录。请核对项目、网络和原交易标识。',
  noCases:'此网络没有已保存的记录。',more:'显示前 50 条符合条件的记录。',
  help:'请核对原始账单、网络、确切金额和转账。请勿依据搜索结果重复付款。',
  invalid:'请检查标识格式。',bscFormat:'0x 后跟 64 位十六进制字符。',tronFormat:'64 位十六进制字符，无 0x。',
  tonFormat:'18 位区分大小写的字母或数字。',refFormat:'请输入商户订单的原始外部编号。',
  initial:'选择网络并输入标识以搜索。',initialCases:'选择网络并加载已保存的记录。',
  loading:'正在读取已保存的记录…',denied:'无权访问项目',unavailable:'核查暂不可用，请稍后重试。',
  select:'请选择需要核查的项目。',observed:'实际到账',expected:'账单应付',difference:'转账差额',when:'到账时间 · UTC',
  index:'从 0 开始的事件序号',open:'打开订单',records:'已保存记录',native:'直接转账'},
};

const dispositions: Record<Lang,Record<ReviewDisposition,string>> = {
 ru:{unmatched:'Подходящего счёта не найдено',ambiguous:'Несколько возможных счетов',legacy_boundary:'До начала наблюдения за счётом',late:'Поздний перевод',
  underpayment:'Недоплата',overpayment:'Переплата',cancelled:'Счёт отменён',already_paid:'Счёт уже оплачен'},
 en:{unmatched:'No matching invoice',ambiguous:'Several invoices match',legacy_boundary:'Before observation began',late:'Received after expiry',
  underpayment:'Less than the invoice amount',overpayment:'More than the invoice amount',cancelled:'Invoice cancelled',already_paid:'Separate transfer for a paid invoice'},
 'zh-Hans':{unmatched:'没有匹配的账单',ambiguous:'有多笔账单符合',legacy_boundary:'早于监测开始时间',late:'在到期后收到',
  underpayment:'收款少于账单金额',overpayment:'收款超过账单金额',cancelled:'账单已取消',already_paid:'已付账单的另一笔转账'},
};
export const transferReviewTitle=(lang:Lang,mode:Mode)=>mode==='cases'?words[lang].cases:words[lang].title;

function EvidenceReference({hash,network,lang}:{hash:string;network:string;lang:Lang}){
 return <dd className="hx-case-hash"><ChainReference value={hash} network={network} lang={lang} kind="transaction" explicitView hideExplorer/>
  <CopyValue value={hash} lang={lang}/></dd>;
}
function EvidenceActions({hash,network,amount,places,index,lang}:{hash:string;network:string;amount:string;places:number;index?:number;lang:Lang}){
 const t=translate(lang),[expanded,show]=useState(false);
 const explorer=explorerReference(network,'transaction',hash)?.href
  ?? (network==='bitcoin'?'https://blockstream.info/tx/'+encodeURIComponent(hash):
   network==='litecoin'?'https://ccnodes.net/explorer/litecoin/tx/'+encodeURIComponent(hash):undefined);
 const title=t('Обозреватель сети','Block explorer','区块浏览器');
 return <div className="payment-review-actions hx-review-actions">
  {network==='ton'&&<span className="payment-status payment-green">{t('Memo совпал','Memo matched','备注匹配')}</span>}
  <CompactHelp lang={lang} title={t('Точное значение','Exact transfer value','转账精确金额')}
   body={[t('В минимальных единицах','Smallest units','最小单位')+' · '+baseUnits(amount,places),
    ...(index===undefined?[]:[words[lang].index+' · '+index]),
    t('Запись относится к сохранённому переводу. Статус счёта и доставка подтверждаются отдельно.','This is a saved transfer. Invoice status and webhook delivery are tracked separately.','此处展示已保存的转账。账单状态和回调投递需单独确认。')]}/>
  {explorer&&<><Button type="button" size="icon-sm" variant="outline" data-review-explorer aria-label={title} title={title} onClick={()=>show(true)}><ExternalLink size={16}/></Button>
   <Dialog open={expanded} onOpenChange={show}><DialogPopup className="op-dialog" closeProps={{'aria-label':labels[lang].close}}>
    <DialogTitle>{title}</DialogTitle>
    <DialogDescription>{t('При переходе хеш станет известен внешнему сервису.','Opening this page shares the transaction hash with the explorer.','打开链接会将交易哈希发送给区块浏览器。')}</DialogDescription>
    <div className="legacy-order-dialog"><code>{explorer}</code><Button render={<a href={explorer} target="_blank" rel="noopener noreferrer"/>}>{t('Открыть','Open','打开')}</Button></div>
   </DialogPopup></Dialog></>}
 </div>;
}
const twoPlaces=(v:string)=>v.includes('.')?v.split('.')[1].length===1?v+'0':v:v+'.00';
function TransferRow({entry,lang,rail,open}:{entry:ReviewEntry;lang:Lang;rail:ReviewRail;open?:(id:string)=>void}){
 const t=words[lang],loc=translate(lang);
 const network=rail==='ton'?'ton':rail==='tron'?'tron':rail.startsWith('ethereum')?'ethereum':'bsc';
 const places=network==='bsc'||entry.asset==='ETH'?18:entry.asset==='GRAM'?9:6;
 return <article className="review-evidence" data-review-disposition={entry.disposition}>
  <header><div className="payment-result-amount"><CoinImage coin={entry.asset}/><div>
   <strong data-precise={entry.observed.length>16}><bdi>{decimalText(twoPlaces(entry.observed))} {entry.asset}</bdi></strong><span>{railLabels[rail].split(' · ')[0]}</span>
  </div></div><span className="payment-status payment-amber">{dispositions[lang][entry.disposition]}</span></header>
  <dl className="payment-result-facts">
   {entry.expected!==undefined&&<div><dt>{t.expected}</dt><dd><bdi>{decimalText(twoPlaces(entry.expected))} {entry.asset}</bdi></dd></div>}
   {entry.amountDifference!==undefined&&<div><dt>{t.difference}</dt><dd><bdi>{decimalText(entry.amountDifference)} {entry.asset}</bdi></dd></div>}
   <div><dt>{t.when}</dt><dd><time dateTime={entry.receivedAt}>{formatStamp(entry.receivedAt,lang)}</time></dd></div>
   {entry.eventKind==='native_transfer'?<div><dt>{t.transfer}</dt><dd>{t.native}</dd></div>:
    entry.ordinal!==undefined&&<div><dt>{t.index}</dt><dd>{entry.ordinal}</dd></div>}
   <div className="payment-result-hash"><dt>{rail==='tron'?t.tron:t.hash}</dt><EvidenceReference hash={entry.hash} network={network} lang={lang}/></div>
   <div><dt>{loc('Исходный счёт','Original invoice','原始账单')}</dt><dd>{entry.tradeID&&open?
    <button type="button" className="overview-linked-invoice" data-review-open-order={entry.tradeID} aria-label={t.open+' '+entry.tradeID}
     onClick={()=>open(entry.tradeID!)}>{entry.tradeID}<ArrowUpRight size={14}/></button>:
    entry.tradeID?<span>{entry.tradeID}</span>:<span data-unlinked>{loc('Связь со счётом не установлена','No invoice association','未建立账单关联')}</span>}</dd></div>
  </dl>
  <EvidenceActions hash={entry.hash} network={network} amount={entry.observed} places={places} index={entry.ordinal} lang={lang}/>
 </article>;
}

function CaseTransferDetails({entry,rail,lang}:{entry:ReviewEntry;rail:ReviewRail;lang:Lang}){
 const t=translate(lang);
 const title=t('Реквизиты перевода','Transfer details','转账详情');
 const [open,setOpen]=useState(false);
 return <>
  <button type="button" className="inline-flex align-middle ms-1" title={title} aria-label={title} onClick={()=>setOpen(true)}><Info size={16}/></button>
  <Dialog open={open} onOpenChange={setOpen}>
   <DialogPopup className="op-dialog" closeProps={{'aria-label':labels[lang].close}}>
    <DialogTitle>{title}</DialogTitle>
    <DialogDescription>{dispositions[lang][entry.disposition]}</DialogDescription>
    <TransferRow entry={entry} rail={rail} lang={lang}/>
   </DialogPopup>
  </Dialog>
 </>;
}

type Journal={unallocated?:string;revision:number;entries:{note:string;author:string;closed:boolean;at:string}[]}
function CaseJournal({owner,projectID,entry,rail,lang,onDecision,children}:{children?:React.ReactNode;onDecision?:(closed:boolean)=>void;owner:Owner;projectID:string;entry:ReviewEntry;rail:string;lang:Lang}){
 const [data,setData]=useState<Journal>(),[note,edit]=useState(''),[busy,wait]=useState(false),[failed,fail]=useState(false);
 const [ctl]=useState(()=>new AbortController());
 useLayoutEffect(()=>()=>ctl.abort(),[ctl]);
 const t=translate(lang);
 const closed=data?.entries.at(-1)?.closed??false;
 async function run(action:'read'|'open'|'close'|'comment'){
  wait(true);fail(false);
  try{
   const next=await owner.workspace('projects/'+projectID+'/case-journal',ctl.signal,{
    action,rail,trade:entry.tradeID,hash:entry.hash,ordinal:entry.ordinal??0,revision:data?.revision??0,note:action==='read'?'':note.trim()
   }) as Journal;
   if(ctl.signal.aborted)return;
   if(!Array.isArray(next.entries)||next.entries.length!==next.revision)throw Error('invalid_journal');
   setData(next);onDecision?.(next.entries.at(-1)?.closed??false);if(action!=='read')edit('')
  }catch{fail(true)}finally{wait(false)}
 }
 useEffect(()=>{void run('read')},[]);
 return <>
 <div className="owner-line" data-unallocated><span>{t('Нераспределённый остаток','Unallocated amount','待分配金额')}</span><strong>{!failed&&data?.unallocated&&/^(0|[1-9]\d{0,77})(?:\.\d{1,18})?$/.test(data.unallocated)?decimalText(twoPlaces(data.unallocated))+' '+entry.asset:busy?'…':'—'}</strong></div>
 {children}
 {failed&&<div className="owner-line"><span>{t('Запись изменилась или недоступна','Record changed or unavailable','记录已更改或不可用')}</span><Button variant="outline" disabled={busy} onClick={()=>run('read')}>{t('Обновить','Refresh','刷新')}</Button></div>}
 {data&&<>
 {data.entries.map((n,i)=><div key={i} className="owner-line"><span>{n.note}<small>{n.author} · {formatStamp(n.at,lang)} · {n.closed?t('Разбор завершён','Review closed','核查已完成'):t('Запись оператора','Operator note','操作员备注')}</small></span></div>)}
 <label className="owner-field">{t('Основание решения','Decision reason','处理依据')}<textarea maxLength={500} value={note} onChange={e=>edit(e.target.value)}/></label>
 <div className="owner-actions">{!closed&&<Button disabled={busy||failed||!note.trim()} onClick={()=>run('comment')}>{t('Записать основание','Save reason','保存原因')}</Button>}
 <Button variant="outline" disabled={busy||failed||!note.trim()} onClick={()=>run(closed?'open':'close')}>{closed?t('Открыть снова','Reopen','重新打开'):t('Завершить разбор','Close review','关闭核查')}</Button></div>
 </>}</>
}
function TransferResults({owner,projectID,result,lang,mode,listing,open}:{owner:Owner;projectID:string;result?:Result;lang:Lang;mode:Mode;listing:boolean;open:(id:string)=>void}){
 const t=words[lang],common=labels[lang],loc=translate(lang);
 const [filter,setFilter]=useState<ReviewDisposition|''>('');
 const [position,setPosition]=useState('');
 const [page,setPage]=useState(1);
 const heading=useRef<HTMLHeadingElement>(null);
 useLayoutEffect(()=>{setPosition('');setPage(1);},[result]);
 const transferItems=result?.state==='transfers'?result.value.items:[];
 const workspaceItems=result?.state==='workspace'?result.value.items:[];
 const indexes=Array.from(new Set(transferItems.filter(row=>row.eventKind!=='native_transfer'&&row.ordinal!==undefined).map(row=>row.ordinal!)
  .concat(workspaceItems.flatMap(row=>row.position===null?[]:[row.position])))).sort((a,b)=>a-b);
 const transfers=transferItems.filter(row=>(mode!=='cases'||!filter||row.disposition===filter) &&
  (!position||(row.eventKind!=='native_transfer'&&String(row.ordinal)===position)));
 const workspace=workspaceItems.filter(row=>!position||String(row.position)===position);
 const count=transfers.length+workspace.length;
 const size=6,pages=Math.ceil(count/size),current=Math.max(1,Math.min(pages,page));
 const start=(current-1)*size,end=start+size;
 function go(next:number){
  setPage(next);
  heading.current?.focus({preventScroll:true});
  heading.current?.scrollIntoView({block:'start'});
 }
 const pagination=(side:string)=>pages>1&&<nav className="orders-pagination transfer-pages" data-review-pages={side}
  aria-label={loc('Страницы переводов','Transfer pages','转账分页')}>
  <span>{start+1}–{Math.min(end,count)} / {count}</span>
  <div><Button variant="outline" size="icon-sm" disabled={current<=1} aria-label={loc('Предыдущая страница','Previous page','上一页')} onClick={()=>go(current-1)}><ChevronLeft size={16}/></Button>
   <span className="page-index" aria-live="polite">{current} / {pages}</span>
   <Button variant="outline" size="icon-sm" disabled={current>=pages} aria-label={loc('Следующая страница','Next page','下一页')} onClick={()=>go(current+1)}><ChevronRight size={16}/></Button></div>
 </nav>;
 const indexFilter=!listing&&mode==='review'&&indexes.length>1&&<ChoiceSelect label={loc('Индекс события','Event index','事件索引')} lang={lang}
  value={position} onChange={v=>{setPosition(v);setPage(1)}} options={[{value:'',label:loc('Все события','All events','全部事件')},...indexes.map(index=>({value:String(index),label:t.index+' · '+index}))]}/>;
 const state=result?.state??'initial';
 const caseList=mode==='cases'||listing;
 const status=state==='initial'?(caseList?t.initialCases:t.initial):state==='empty'?(caseList?t.noCases:t.possible):
  state==='loading'?t.loading:state==='denied'?t.denied:state==='invalid'?t.invalid:state==='unavailable'?t.unavailable:undefined;
 return <Card className="review-results payment-review-results" data-review-state={state} aria-busy={state==='loading'}>
  <div className="payment-heading-line"><h2 ref={heading} tabIndex={-1}>{t.results}</h2>
   {(result?.state==='transfers'||result?.state==='workspace')&&<span className="payment-review-bound">{count}{result.value.hasMore&&!position&&!filter?'+':''}</span>}</div>
  {status&&<div className="review-empty" role={state==='unavailable'||state==='denied'||state==='invalid'?'alert':'status'}>
   {state==='initial'&&<Search aria-hidden="true" size={22}/>}<p>{status}</p>
  </div>}
  {result?.state==='transfers'&&<>
   {result.value.hasMore&&<p className="legacy-order-review-more" role="status">{t.more}</p>}
   {indexFilter}
   {mode==='cases'&&<label className="hx-case-filter">{loc('Причина разбора','Review reason','核查原因')}
    <select value={filter} onChange={event=>{setFilter(event.target.value as ReviewDisposition|'');setPage(1);}}>
     <option value="">{loc('Все причины','All reasons','所有原因')}</option>
     {Object.entries(dispositions[lang]).map(([id,label])=><option key={id} value={id}>{label}</option>)}
    </select>
   </label>}
   {pagination('top')}
   <div className="review-evidence-list">{transfers.slice(start,end).map(entry=>{
     const key=entry.hash+':'+(entry.eventKind??'')+':'+(entry.ordinal??entry.tradeID??'');
     const row=<TransferRow entry={entry} lang={lang} rail={result.rail} open={open}/>;
     return mode==='cases'?<details key={key} className="hx-case-view"><summary>
      <span><strong><bdi>{decimalText(twoPlaces(entry.observed))} {entry.asset}</bdi></strong><small>{dispositions[lang][entry.disposition]}</small></span>
      <span>{loc('Разобрать','Review','查看')}</span>
     </summary>{row}{entry.tradeID&&<CaseJournal owner={owner} projectID={projectID} entry={entry} rail={result.rail} lang={lang}/>}</details>:<Fragment key={key}>{row}</Fragment>;
    })}</div>
   {pagination('bottom')}
   {mode==='cases'&&filter&&!transfers.length&&<p role="status">{loc('Среди загруженных записей нет этой причины.','No loaded cases match this reason.','已加载记录中没有符合此原因的记录。')}</p>}
  </>}
  {result?.state==='workspace'&&<>
   {result.value.hasMore&&<p className="legacy-order-review-more" role="status">{t.more}</p>}
   {indexFilter}{pagination('top')}
   <div className="review-evidence-list">{workspace.slice(start,end).map(row=>{
    const method=result.value.method,asset=method==='bsc.bnb'?'BNB':method==='bitcoin.btc'?'BTC':'LTC';
    const network=method==='bsc.bnb'?'bsc':method==='bitcoin.btc'?'bitcoin':'litecoin',hash=result.value.hash;
    return <article key={row.position??'native'} className="review-evidence" data-transfer-status={row.status}>
     <header><div className="payment-result-amount"><CoinImage coin={asset}/><div><strong data-precise={row.amount.length>16}><bdi>{decimalText(row.amount)} {asset}</bdi></strong>
      <span>{transferMethods[method]}</span></div></div><span className="payment-status payment-amber">{row.status==='booked'?loc('Зачислено','Booked','已入账'):
      row.status==='observed'?loc('Наблюдалось','Observed','已观测'):
      dispositions[lang][row.status==='cancelled_order'?'cancelled':row.status]}</span></header>
     <dl className="payment-result-facts"><div><dt>{t.when}</dt><dd><time dateTime={row.observed_at}>{formatStamp(row.observed_at,lang)}</time></dd></div>
      {row.position!==null&&<div><dt>{loc('Выход транзакции','Transaction output','交易输出')}</dt><dd>{row.position}</dd></div>}
      <div className="payment-result-hash"><dt>{t.hash}</dt><EvidenceReference hash={hash} network={network} lang={lang}/></div>
      <div><dt>{loc('Исходный счёт','Original invoice','原始账单')}</dt><dd>{row.trade_id?
       <button type="button" className="overview-linked-invoice" data-review-open-order={row.trade_id} aria-label={t.open+' '+row.trade_id}
        onClick={()=>open(row.trade_id!)}>{row.trade_id}<ArrowUpRight size={14}/></button>:
       <span data-unlinked>{loc('Связь со счётом не установлена','No invoice association','未建立账单关联')}</span>}</dd></div>
     </dl>
     <EvidenceActions hash={hash} network={network} amount={row.amount} places={method==='bsc.bnb'?18:8} index={row.position??undefined} lang={lang}/>
    </article>;
   })}</div>
   {pagination('bottom')}
  </>}
  {result?.originalOrder&&<div><Button type="button" size="sm" variant="outline" data-review-open-original={result.originalOrder}
   onClick={()=>open(result.originalOrder!)}>{t.open}<ArrowUpRight size={15}/></Button></div>}
  {result?.state==='order'&&<article className="review-evidence" data-review-order={result.value.tradeID}>
   <header><code>{result.value.tradeID}</code><Status status={result.value.payment} lang={lang}/></header>
   <dl><div><dt>{t.reference}</dt><dd><bdi>{result.value.externalOrderID}</bdi></dd></div>
    <div><dt>{common.webhook}</dt><dd><DeliveryState status={result.value.delivery==='not_started'?'not-sent':result.value.delivery} lang={lang}/></dd></div></dl>
   <Button type="button" size="sm" variant="outline" data-review-open-order={result.value.tradeID}
    onClick={()=>open(result.value.tradeID)}>{t.open}<ArrowUpRight size={15}/></Button>
  </article>}
 </Card>;
}

type Directory=Extract<Scope['session']['directory'],{kind:'ready'}>;

function ReviewForm({owner,session,lang,mode,projectID,directory,onOrder}:Props&{
 projectID:string;directory:Directory;
}){
 const t=words[lang],common=labels[lang],loc=translate(lang);
 const hashInput=useRef<HTMLInputElement>(null);
 const [lookup,setLookup]=useState<Lookup>('bsc'),[input,setInput]=useState(''),[result,setResult]=useState<Result>();
 const [listing,setListing]=useState(false);
 const flight=useRef<AbortController|null>(null);
 useLayoutEffect(()=>()=>{flight.current?.abort();flight.current=null},[]);
 const caseMode=mode==='cases'||listing;
 const profile=lookup==='bsc_linked'?'bsc':lookup;
 const idLabel=lookup==='order'?t.reference:lookup==='ton'?t.ton:lookup==='tron'?t.tron:t.hash;
 const idFormat=lookup==='order'?t.refFormat:lookup==='ton'?t.tonFormat:lookup==='tron'||lookup==='bitcoin.btc'||lookup==='litecoin.ltc'?t.tronFormat:t.bscFormat;
 const projects=directory.items.filter(item=>item.state==='active');
 function reset(){
  flight.current?.abort();flight.current=null;setResult(undefined);
 }
 function change(next:Lookup){
  if(next!=='bsc'&&next!=='ton')setListing(false);
  reset();setLookup(next);setInput('');
 }
 function chooseMode(next:'exact'|'order'|'list'){
  if(next==='list'&&listing||next==='order'&&lookup==='order'||next==='exact'&&!listing&&lookup!=='order')return;
  const previous=lookup==='ton'?'ton':'bsc';
  change(next==='order'?'order':previous);setListing(next==='list');
 }
 async function submit(event:FormEvent<HTMLFormElement>){
  event.preventDefault();
  if(flight.current||owner.getSnapshot()!==session)return;
  const turn=new AbortController(),signal=turn.signal;
  const active=()=>!signal.aborted&&flight.current===turn&&owner.getSnapshot()===session;
  const transferLease=caseMode?undefined:owner.transferReviewLease(projectID);
  const casesLease=caseMode?owner.paymentCasesLease(projectID,mode==='review'):undefined;
  if(!transferLease&&!casesLease){setResult({state:'denied'});return}
  const newHash=isTransferMethod(lookup)?normalizeTransferHash(input,lookup):undefined;
  if(!caseMode&&(lookup==='order'?!input:isTransferMethod(lookup)?!newHash:!parseReviewLookup(lookup,input))){
   setResult({state:'invalid'});return;
  }
  flight.current=turn;setResult({state:'loading'});
  try{
   if(lookup==='order'&&transferLease){
    const value=await transferLease.order(input,signal);
    if(active()&&transferLease.current())setResult(value?{state:'order',value}:{state:'empty'});
   }else if(isTransferMethod(lookup)){
    if(!newHash)return;
    const value=await owner.workspace('projects/'+projectID+'/transfer',signal,{method:lookup,hash:newHash});
    const evidence=readWorkspaceTransfer(value,lookup,newHash);
    if(active()&&transferLease?.current())setResult(evidence.items.length?{state:'workspace',value:evidence}:{state:'empty'});
   }else if(lookup!=='order'){
    const rail=caseMode?(lookup==='ton'?'ton':'bsc_linked'):lookup;
    const value=casesLease?await casesLease.read(rail==='ton'?'ton':'bsc_linked',signal):
     await transferLease!.transfer(rail,input,signal);
    let originalOrder:string|undefined;
    const originalID=rail==='ton'&&!caseMode&&!value.items.length?parseReviewLookup(rail,input)?.id:undefined;
    if(originalID&&active()&&transferLease?.current()){
     const wire=await owner.workspace('projects/'+projectID+'/transfer',signal,{method:'ton.original',hash:originalID});
     originalOrder=readOriginalTONInvoice(wire,originalID);
    }
    if(active()&&(casesLease??transferLease)?.current())setResult(value.items.length?
     {state:'transfers',value,rail,originalOrder}:{state:'empty',originalOrder});
   }
  }catch(error){
   if(active())setResult({state:error instanceof ProjectAPIError&&error.kind==='denied'?'denied':
    (error instanceof ProjectAPIError||error instanceof OrderFailure)&&error.kind==='invalid'?'invalid':'unavailable'});
  }finally{
   if(flight.current===turn)flight.current=null;
  }
 }
 return <>
  <Card className="review-form payment-review-form">
   <form onSubmit={submit} className="hx-review-form-body">
    <div className="review-fields">
     <div><label>{common.project}</label>
      <ProjectPicker projects={projects} value={projectID} lang={lang} onChange={id=>{if(id!==projectID&&owner.getSnapshot()===session){reset();owner.selectProject(id)}}}/></div>
     <div data-review-profile><ChoiceSelect label={common.network} value={profile} disabled={result?.state==='loading'} lang={lang} onChange={id=>change(id as Lookup)}
      options={[...networkIDs.map(value=>({value,label:railLabels[value]})),...Object.entries(transferMethods).map(([value,label])=>({value,label})),{value:'order',label:t.order}]}/></div>
    </div>
    {(profile==='bsc'||profile==='ton')&&<div className="payment-offer-review-mode" role="group" aria-label={t.search}>
     <Button type="button" size="sm" data-review-mode="list" variant={listing?'outline':'ghost'} aria-pressed={listing} onClick={()=>chooseMode('list')}>{loc('Все переводы','Transfers','转账记录')}</Button>
     <Button type="button" size="sm" data-review-mode="exact" variant={!listing?'outline':'ghost'} aria-pressed={!listing} onClick={()=>chooseMode('exact')}>{lookup==='ton'?loc('По ID счёта','By invoice ID','按账单号'):loc('По хешу','By hash','按哈希')}</Button>
    </div>}
    {!caseMode&&(lookup==='bsc'||lookup==='bsc_linked')&&<div className="payment-offer-review-mode" role="group" aria-label={t.transfer}>
     <Button type="button" size="sm" variant={lookup==='bsc'?'outline':'ghost'} aria-pressed={lookup==='bsc'} onClick={()=>{if(lookup!=='bsc'){reset();setLookup('bsc')}}}>{t.unlinked}</Button>
     <Button type="button" size="sm" variant={lookup==='bsc_linked'?'outline':'ghost'} aria-pressed={lookup==='bsc_linked'} onClick={()=>{if(lookup!=='bsc_linked'){reset();setLookup('bsc_linked')}}}>{t.linked}</Button>
    </div>}
    {!caseMode&&<div className="review-hash"><label htmlFor="review-hash">{idLabel}</label>
     <div className="hx-review-hash-controls"><Input ref={hashInput} id="review-hash" value={input} maxLength={lookup==='order'?128:80}
      onChange={event=>{reset();setInput(event.target.value)}} autoComplete="off" spellCheck={false}
      placeholder={lookup==='order'?undefined:lookup==='ton'?loc('18 символов','18 characters','18 位'):lookup==='tron'||lookup==='bitcoin.btc'||lookup==='litecoin.ltc'?loc('64 символа','64 characters','64 位'):'0x…'}
      autoCapitalize="off" dir="ltr" aria-invalid={result?.state==='invalid'} aria-describedby="review-hash-format"/>
      <Button type="button" size="sm" variant="outline" disabled={!input} onClick={()=>{reset();setInput('');hashInput.current?.focus();}}>
       {loc('Очистить','Clear','清空')}</Button></div>
     <p className={result?.state==='invalid'?'nr-error':'sr-only'} id="review-hash-format" >{idFormat}</p>
    </div>}
    <div className="review-submit"><Button type="submit" data-review-submit loading={result?.state==='loading'}
     disabled={result?.state==='loading'}><Search size={16}/>{t.search}</Button></div>
   </form>
  </Card>
  <TransferResults owner={owner} projectID={projectID} result={result} lang={lang} mode={mode} listing={listing} open={tradeID=>{
   if(owner.getSnapshot()===session)onOrder({projectID,tradeID});
  }}/>
 </>;
}

export function TransferReviewScreen(props:Props){
 const {owner,session,lang,mode,onBack}=props,t=words[lang],directory=session.directory;
 const heading=useRef<HTMLHeadingElement>(null);
 useLayoutEffect(()=>{window.scrollTo(0,0);heading.current?.focus({preventScroll:true})},[mode]);
 if(directory.kind!=='ready')return <DataStateScreen screen="projects" state={directory.kind==='loading'?'loading':'error'} lang={lang} onReady={owner.retryProjects}/>;
 const projects=directory.items.filter(item=>item.state==='active');
 const project=projects.find(item=>item.id===directory.selected);
 if(mode==='cases'&&project)return <SavedCases key={project.id} {...props} projectID={project.id} name={project.name}/>;
 return <section className="payment-review-screen payment-ui-review" data-payment-review={mode==='review'||undefined} data-payment-cases={mode==='cases'||undefined} aria-labelledby="transfer-review-title">
  <Button variant="ghost" size="sm" className="review-back" onClick={onBack}><ArrowLeft size={16}/>{mode==='cases'?t.projectBack:t.back}</Button>
  <div className="page-heading"><h1 ref={heading} tabIndex={-1} id="transfer-review-title">{transferReviewTitle(lang,mode)}</h1>
   <CompactHelp lang={lang} title={transferReviewTitle(lang,mode)} body={[t.saved,t.help]}/></div>
  {project?<ReviewForm key={mode+'/'+project.id} {...props} directory={directory} projectID={project.id}/>:
   <Card className="review-form"><p role="status">{t.select}</p>
    {projects.length>0&&<ProjectPicker projects={projects} value="" lang={lang} onChange={owner.selectProject}/>}</Card>}
 </section>;
}

function SavedCases({owner,lang,projectID,name,onBack,onOrder}:Props&{projectID:string;name:string}){
 const t=translate(lang),[reload,retry]=useState(0);
 const [results,update]=useState<{rows:{rail:'ton'|'bsc_linked';entry:ReviewEntry}[];partial:boolean;more:boolean}>();
 const [expanded,toggle]=useState('');
 const [decisions,remember]=useState<Record<string,boolean>>({});
 useEffect(()=>{
  const ctl=new AbortController(),lease=owner.paymentCasesLease(projectID);
  if(!lease){update({rows:[],partial:true,more:false});return}
  update(undefined);
  const rails=['bsc_linked','ton'] as const;
  void Promise.allSettled(rails.map(rail=>lease.read(rail,ctl.signal))).then(values=>{
   if(ctl.signal.aborted||!lease.current())return;
   const rows=values.flatMap((value,i)=>value.status==='fulfilled'?value.value.items.map(entry=>({rail:rails[i],entry})):[]);
   rows.sort((a,b)=>Date.parse(b.entry.receivedAt)-Date.parse(a.entry.receivedAt));
   update({rows,partial:values.some(v=>v.status==='rejected'),more:values.some(v=>v.status==='fulfilled'&&v.value.hasMore)});
  });
  return ()=>ctl.abort();
 },[owner,projectID,reload]);
 return <section className="projects-screen" data-payment-cases aria-labelledby="transfer-review-title">
 <div className="project-context-page" data-project-view="cases" data-project-id={projectID}>
  <header className="project-context-header"><button type="button" className="project-context-back" onClick={onBack}><ArrowLeft size={19}/><span>{name}</span></button></header>
  <div className="project-context-pane"><Card className="owner-panel" data-review-state={!results?'loading':results.partial?'unavailable':results.rows.length?'transfers':'empty'}>
   <h2 id="transfer-review-title"><ClipboardList/>{words[lang].cases}</h2>
   {!results?<output>…</output>:<>
    {results.partial&&<output>{words[lang].unavailable} <Button onClick={()=>retry(n=>n+1)}>{t('Повторить','Retry','重试')}</Button></output>}
    {results.more&&<output>{words[lang].more}</output>}
    {!results.partial&&!results.rows.length&&<output>{t('Открытых случаев нет','No open cases','暂无待核查记录')}</output>}
    {results.rows.map(({entry,rail})=>{
     const key=[projectID,rail,entry.tradeID,entry.hash,entry.ordinal].join('/'),active=expanded===key;
     const amount=decimalText(twoPlaces(entry.observed))+' '+entry.asset;
     const network=rail==='ton'?'TON':'BNB Smart Chain';
     return <Fragment key={key}>
      <div className="owner-line"><span title={entry.hash}>{entry.hash.slice(0,8)}{entry.ordinal!==undefined?' #'+entry.ordinal:''} · {amount}<CaseTransferDetails entry={entry} rail={rail} lang={lang}/><small className="case-order-id" title={entry.tradeID}>{network} · {entry.tradeID}</small></span>
       <Button variant="outline" data-case-review aria-expanded={active} onClick={()=>toggle(active?'':key)}>{active?t('Свернуть','Collapse','收起'):decisions[key]?t('Решение','Decision','决定'):t('Разобрать','Review','查看')}</Button></div>
      {active&&<>
       <div className="owner-line" data-observed-transfer><span>{t('Поступление зафиксировано','Observed transfer','已记录转账')}</span><strong>{amount}</strong></div>
       {entry.tradeID&&<CaseJournal owner={owner} lang={lang} entry={entry} projectID={projectID} rail={rail} onDecision={closed=>remember(old=>({...old,[key]:closed}))}>
       <div>{t('Проверяемый заказ','Candidate order','候选订单')} · <button type="button" onClick={()=>onOrder({projectID,tradeID:entry.tradeID!})}>{entry.tradeID} ↗</button></div>
       </CaseJournal>}
      </>}
     </Fragment>;
    })}
   </>}
  </Card></div>
 </div>
 </section>;
}
