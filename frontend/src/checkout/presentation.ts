import type {Lang} from '../i18n';
import {checkoutStateLabels,tr} from './copy.ts';
import {beforeWallDeadline,paymentPayload,type Terms} from './invoice.ts';
import type {View} from './reader.ts';

// One presentation for the card, timer and actions. Only the reader supplies
// payment evidence. A local cutoff withdraws actions while the order is checked.
export function invoicePresentation(view:View & {terms:Terms},lang:Lang,now:number){
 const {terms}=view;
 const statusUnavailable=view.state==='lost'&&view.statusUnavailable===true;
 const paused=view.state==='held', disconnected=view.state==='lost'&&!statusUnavailable;
 const utxo=terms.lastEligibleHeight!==undefined;
 const blockDeadline=utxo||terms.network==='ethereum'||terms.network==='tron';
 const elapsed=view.cutoffPassed===true||!beforeWallDeadline(terms,now);
 const cutoffOnly=elapsed&&view.state==='waiting';
 const suppressed=terms.method==='usdt.ton'&&view.state==='waiting'&&!!view.sent;
 const state=view.state==='loading'||view.state==='unavailable'?'unknown':
   view.state==='held'?'waiting':view.state==='lost'?'unknown':view.state;
 const qr=paymentPayload(view,now);
 const canPay=qr!==null;
 const toggleSent=terms.method==='usdt.ton'&&!elapsed&&(canPay||suppressed);
 const showCountdown=!utxo&&(canPay||(paused&&!elapsed));
 const nextRead=statusUnavailable||cutoffOnly||(blockDeadline&&(state==='expired'||state==='confirming'&&elapsed))||
   (utxo&&state==='unknown'&&!disconnected);
 const states=checkoutStateLabels[lang].states,copy=states[state];

 // Keep each title paired with its own instruction, including when a
 // newer read replaces a provisional signal without changing the terms.
 function message(){
  const progress=view.utxo;
  if(utxo&&progress?.issue&&progress.issue!=='source_unavailable') {
   const summaries={
    ambiguous:tr(lang,'Найдено несколько возможных переводов.','Several transfers match this invoice.','有多笔转账可能与此账单匹配。'),
    late:tr(lang,'Перевод попал в блок после срока оплаты.','The transfer was included after the payment window.','转账在付款期限后的区块中被打包。'),
    reorg:tr(lang,'Сеть изменила подтверждённую цепочку блоков.','The network reorganized the confirmed blocks.','网络已重组确认区块。'),
    orphaned:tr(lang,'Перевод больше не находится в действующей цепочке.','The transfer is no longer in the active chain.','转账已不在当前主链上。'),
   };
   return {
    title:tr(lang,'Нужна проверка перевода','Transfer needs review','需要核对转账'),
    description:summaries[progress.issue]+' '+tr(lang,'Не платите повторно. Передайте продавцу ID транзакции.','Do not pay again. Share the transaction ID with the seller.','请勿重复付款，将交易 ID 告知商家。')
   };
  }
  if(utxo&&state==='paid'&&progress?.issue==='source_unavailable') return {
   title:copy.title,
   description:tr(lang,'Оплата записана. Проверка новых подтверждений временно недоступна.','The payment was recorded. New confirmations cannot be checked right now.','已记录付款，暂时无法核对新的确认。')
  };
  if(paused) return {
   title:tr(lang,'Проверка платежей на паузе','Payment checks paused','暂停核对付款'),
   description:tr(lang,'Дождитесь возобновления проверки. Если вы уже заплатили, не отправляйте перевод повторно.','Wait for checks to resume. If you have already paid, do not send again.','请等待恢复检查。如果已经付款，请勿重复转账。')
  };
  if(state==='unknown') return {
   title:disconnected?tr(lang,'Связь потеряна','Connection lost','连接已断开'):tr(lang,'Текущий статус недоступен','Current status unavailable','当前状态不可用'),
   description:tr(lang,'Статус не обновлён. Не повторяйте перевод.','Status not updated. Do not send again.','状态未更新，请勿重复转账。')
  };
  if(cutoffOnly) return {
   title:tr(lang,'Проверяем статус платежа','Checking payment status','正在检查付款状态'),
   description:states.expired.description
  };
  if(suppressed) return {
   title:copy.title,
   description:tr(lang,'Проверьте историю кошелька. Не отправляйте повторно.','Check your wallet history. Do not send again.','请核对钱包记录，勿重复转账。')
  };
  if(state==='confirming'){
   if(view.finalized) return {
    title:tr(lang,'Ethereum подтвердил перевод','Ethereum confirmed the transfer','以太坊已确认转账'),
    description:tr(lang,'Ждём зачисления в Huetix. Не платите повторно.','Awaiting credit in Huetix. Do not pay again.','等待 Huetix 入账，请勿重复支付。')
   };
   const confirmations=utxo&&progress?progress.confirmations+'/'+terms.requiredConfirmations:undefined;
   return {title:tr(lang,'Нашли перевод','Transfer found','已找到转账'),
    description:confirmations?tr(lang,'Подтверждения '+confirmations,'Confirmations '+confirmations,'确认 '+confirmations):copy.description};
  }
  if(state==='expired'){
   if(!blockDeadline) return {
    title:copy.title,
    description:tr(lang,'Не отправляйте перевод. Если уже отправили, свяжитесь с магазином.','Do not send funds. If you already sent them, contact the store.','请勿转账。如已转账，请联系商店。')
   };
   return {
    title:tr(lang,'Срок оплаты истёк','Payment deadline passed','入块期限已过'),
    description:terms.network==='tron'?
     tr(lang,'Перевод может подтвердиться, если попал в блок вовремя. Не платите повторно. Передайте продавцу ID транзакции.','Transfers included on time can still confirm. Do not pay again. Share the transaction ID with the seller.','按时打包的转账仍可确认。请勿重复付款，将交易 ID 告知商家。'):
     tr(lang,'Если перевод попал в блок вовремя, он ещё может подтвердиться. Проверяем этот счёт. Не платите повторно.','A transfer included on time may still confirm. We are checking this invoice. Do not pay again.','按时入块的转账仍可确认。正在检查本账单，请勿重复支付。')
   };
  }
  return copy;
 }
 const {title:statusTitle,description:statusHint}=message();
 return {state,statusTitle,statusHint,qr,canPay,paused,disconnected,blockDeadline,
  suppressed,toggleSent,showCountdown,nextRead} as const;
}
