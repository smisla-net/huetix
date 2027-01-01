import {useState} from 'react';
import {Check,Copy,RefreshCw,TriangleAlert} from 'lucide-react';
import {Button} from '../registry/ui/button';
import {Card} from '../registry/ui/card';
import type {Lang} from '../i18n';
import {CopyValue} from '../copy-value';
import {initialLabels} from './copy';
const local=(lang:Lang)=>(r:string,e:string,z:string)=>lang==='ru'?r:lang==='en'?e:z;

export function CheckoutUnavailable({lang,stage,id,pending,retry}:{lang:Lang;stage:'initial'|'page';id?:string;pending?:boolean;retry:()=>void}){
 const t=local(lang);
 const label=initialLabels[lang].simpleInitialRequestID;
 return <Card className="checkout-card detail-group-panel" data-load-failure={stage}>
 <TriangleAlert size={24}/><h1>{stage==='page'?t('Страница оплаты недоступна','Payment page unavailable','付款页暂不可用'):t('Не удалось загрузить счёт','Could not load invoice','无法加载账单')}</h1>
 <p>{t('Откройте эту же ссылку ещё раз. Если вы уже отправили перевод, не платите повторно.','Retry this same link. If you already sent funds, do not pay again.','请重试同一链接。若已转账，请勿重复支付。')}</p>
 {id&&<div className="detail-group-result"><span>{label}</span><div className="detail-group-heading"><code data-initial-request-id>{id}</code><CopyValue lang={lang} value={id} label={label}/></div></div>}
 <Button disabled={pending} onClick={retry} data-retry-invoice><RefreshCw size={15}/>{t('Повторить','Retry','重试')}</Button>
 </Card>
}

// Request reference reads from the admitted checkout.
export function RequestReference({lang,id}:{lang:Lang;id:string}){
 const t=local(lang),[copied,setCopied]=useState(false),[fail,setFail]=useState(false);
 return <div className="access-request" data-request-id><span>{t('Код запроса','Request ID','请求编号')}</span><code>{id}</code><Button size="icon-sm" variant="outline" aria-label={t('Скопировать Request ID','Copy Request ID','复制 Request ID')} onClick={async()=>{try{await navigator.clipboard.writeText(id);setCopied(true);setFail(false)}catch{setFail(true)}}}>{copied?<Check size={14}/>:<Copy size={14}/>}</Button>{fail&&<span role="status">{t('Не удалось скопировать','Copy failed','复制失败')}</span>}</div>;
}

export function ContactSeller({lang,tron}:{lang:Lang;tron:boolean}){
 const t=local(lang);
 function focus(){
  const row=document.getElementById('checkout-invoice-id');
  row?.scrollIntoView({block:'center'});row?.querySelector('button')?.focus({preventScroll:true});
 }
 return <aside className="detail-group" data-contact-seller>
 <h3>{t('Уже отправили перевод?','Already sent funds?','已经转账？')}</h3>
 <p>{t('Чат недоступен. Обратитесь к продавцу там, где оформили заказ. Сообщите ID счёта Huetix','Chat is unavailable. Contact the seller where you ordered. Share the Huetix invoice ID','聊天不可用。请在下单处联系商家，提供 Huetix 账单 ID')}{tron?t(' и TXID перевода в TRON.',' and the TRON TXID.',' 和 TRON 转账 TXID。'):t('.','.','。')}</p>
 <Button variant="outline" size="sm" onClick={focus}>{t('Найти ID счёта','Find invoice ID','查找账单 ID')}</Button>
 </aside>
}
