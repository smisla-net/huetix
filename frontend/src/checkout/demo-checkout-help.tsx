import {MessageCircle,MessagesSquare} from 'lucide-react';
import {Button} from '../registry/ui/button';
import {Dialog,DialogDescription,DialogPopup,DialogTitle,DialogTrigger} from '../registry/ui/dialog';
import {useMediaQuery} from '../registry/hooks/use-media-query';
import type {Lang} from '../i18n';
import {tr} from './copy';
import './demo-checkout-help.css';

// The checkout page supplies the demo flag only for a saved guest invoice.
// This example has no transport, composer, ticket ID or private transcript.
export function DemoCheckoutHelp({lang}:{lang:Lang}){
 const wide=useMediaQuery('xl');
 const t=(ru:string,en:string,zh:string)=>tr(lang,ru,en,zh);
 const title=t('Поддержка магазина','Store support','商店客服');
 const label=t('Чат с поддержкой','Chat with support','联系客服');
 return <Dialog modal={!wide} disablePointerDismissal={wide}>
  <DialogTrigger aria-label={label} title={label} render={<Button size="icon-xl" className="support-buyer-support" data-demo-checkout-help/>}>
   <MessageCircle size={24} aria-hidden="true"/>
  </DialogTrigger>
  <DialogPopup className="support-chat-popup demo-checkout-help" portalProps={{className:wide?'support-chat-side':undefined}}
   closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
   <section className="support-conversation">
    <header className="support-thread-head">
     <span className="support-thread-icon"><MessagesSquare size={18} aria-hidden="true"/></span>
     <div className="inbox-thread-name">
      <DialogTitle>{title}</DialogTitle>
      <DialogDescription>{t('Пример беседы · только просмотр','Example conversation · read-only','对话示例 · 只读')}</DialogDescription>
     </div>
    </header>
    <ol className="support-transcript demo-checkout-transcript">
     <li className="support-bubble-row own">
      <div className="support-bubble">{t('Как узнать статус платежа?','How can I check the payment status?','在哪里查看付款状态？')}</div>
      <span className="demo-checkout-speaker">{t('Покупатель','Buyer','买家')}</span>
     </li>
     <li className="support-bubble-row incoming">
      <div className="support-bubble">{t(
       'Откройте ту же ссылку. На странице оплаты отобразится текущий статус счёта.',
       'Open the same link. The payment page shows the current invoice status.',
       '请重新打开同一链接。付款页面会显示账单的当前状态。')}</div>
      <span className="demo-checkout-speaker">{t('Поддержка','Support','客服')}</span>
     </li>
    </ol>
   </section>
  </DialogPopup>
 </Dialog>;
}
