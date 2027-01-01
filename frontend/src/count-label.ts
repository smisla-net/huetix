import type {Lang} from './i18n';

const forms = {
  coin: ['монета', 'монеты', 'монет'],
  payment: ['оплата', 'оплаты', 'оплат'],
  webhook: ['вебхук без подтверждения', 'вебхука без подтверждения', 'вебхуков без подтверждения'],
};
const plural = new Intl.PluralRules('ru');

export function countLabel(n:number, lang:Lang, kind:keyof typeof forms) {
  if (lang === 'zh-Hans') return {coin:'币种', payment:'笔付款', webhook:'未确认的 Webhook'}[kind];
  if (lang === 'en') return {coin:'coin', payment:'payment', webhook:'unconfirmed webhook'}[kind]+(n===1?'':'s');
  const form = plural.select(n);
  return forms[kind][form==='one'?0:form==='few'?1:2];
}
