import type { Lang } from './i18n';


export const catalogLabels = {
  ru: {
    requisites:'Реквизиты',orderInfo:'Сведения о заказе',allTime:'Всё время', createdPeriod:'Дата создания', search:'Номер заказа или ID Huetix',filters:'Фильтры',reset:'Сбросить',resetAll:'Сбросить поиск и фильтры',found:'Найдено',of:'из',empty:'Заказы не найдены',emptyHint:'Измените запрос или фильтры.',newest:'Новые сначала',oldest:'Старые сначала',previous:'Назад',next:'Далее',page:'Страница',allNetworks:'Все сети',allCoins:'Все монеты',allStatuses:'Все статусы',anyWebhook:'Любой вебхук',coin:'Монета',expired:'Срок истёк',cancelled:'Отменён',not_sent:'Не отправлялся',merchantNumber:'ID заказа магазина',internalNumber:'ID заказа Huetix',paymentLink:'Ссылка на оплату',openPayment:'Открыть',linkUnavailable:'Ссылка недоступна',previewOrder:"Форма оплаты",storeInvoice:'Счёт магазина',recorded:'Учтено по заказу',notRecorded:'Не подтверждено',expires:'Срок счёта',recipient:'Адрес получателя',transaction:'Транзакция',copy:'Копировать',copied:'Скопировано',copyFailed:'Не удалось скопировать',back:'К заказам',attempts:'Попыток',lastAttempt:'Последняя попытка',webhookUrl:'Адрес вебхука',webhookAck:'Магазин подтвердил получение уведомления.',webhookPending:'Оплата учтена. Магазин пока не подтвердил уведомление.',webhookNotSent:'Уведомление об оплате не отправлялось.',amountAdjustment:'Сумма включает {amount} {coin} для различения счетов.',snapshot:'3 дек 2026, 14:32 МСК',studio:'Мастерская цифровых товаров и подписок',projectSearch:'Название или ID проекта',projectOrders:'Заказы проекта',enabledNetworks:'Приём включён',noProjects:'Проекты не найдены',bsc:'BNB Smart Chain',ton:'TON',eventCreated:'Заказ создан',eventPaid:'Оплата учтена',eventAck:'Магазин подтвердил вебхук',eventPending:'Вебхук не подтверждён',eventExpired:'Срок счёта истёк',eventCancelled:'Заказ отменён',eventInvoice:'Счёт {invoice} USD. К переводу {amount} {coin}.',eventReceived:'Учтено {amount} {coin}.',eventAttempts:'Попыток: {count}.',eventNotPaid:'Оплата не подтверждена.',openOrder:'Открыть заказ',networkLabel:'Сеть',orderColumn:'Заказ / № магазина',paymentDetails:'Платёж и реквизиты',historyDate:'История заказа',bscExplorer:'Открыть в BscScan',
  },
  en: {
    requisites:'Payment details',orderInfo:'Order information',allTime:'All time',createdPeriod:'Created date',search:'Store order number or Huetix ID',filters:'Filters',reset:'Reset',resetAll:'Reset search and filters',found:'Found',of:'of',empty:'No orders found',emptyHint:'Change the search or filters.',newest:'Newest first',oldest:'Oldest first',previous:'Previous',next:'Next',page:'Page',allNetworks:'All networks',allCoins:'All coins',allStatuses:'All statuses',anyWebhook:'Any webhook',coin:'Coin',expired:'Expired',cancelled:'Cancelled',not_sent:'Not sent',merchantNumber:'Store order ID',internalNumber:'Huetix order ID',paymentLink:'Payment link',openPayment:'Open',linkUnavailable:'Link unavailable',previewOrder:"checkout",storeInvoice:'Store invoice',recorded:'Recorded payment',notRecorded:'Not confirmed',expires:'Expires',recipient:'Recipient address',transaction:'Transaction',copy:'Copy',copied:'Copied',copyFailed:'Could not copy',back:'Back to orders',attempts:'Attempts',lastAttempt:'Last attempt',webhookUrl:'Webhook URL',webhookAck:'The store acknowledged the notification.',webhookPending:'Payment is recorded. The store has not acknowledged the notification.',webhookNotSent:'The payment notification has not been sent.',amountAdjustment:'Includes {amount} {coin} to distinguish invoices.',snapshot:'3 Dec 2026, 14:32 MSK',studio:'Digital Goods and Subscriptions Studio',projectSearch:'Project name or ID',projectOrders:'Project orders',enabledNetworks:'Receiving enabled',noProjects:'No projects found',bsc:'BNB Smart Chain',ton:'TON',eventCreated:'Order created',eventPaid:'Payment recorded',eventAck:'Webhook acknowledged',eventPending:'Webhook unconfirmed',eventExpired:'Invoice expired',eventCancelled:'Order cancelled',eventInvoice:'Invoice {invoice} USD. Transfer {amount} {coin}.',eventReceived:'Recorded {amount} {coin}.',eventAttempts:'Attempts: {count}.',eventNotPaid:'Payment is not confirmed.',openOrder:'Open order',networkLabel:'Network',orderColumn:'Order / store no.',paymentDetails:'Payment details',historyDate:'Order history',bscExplorer:'Open in BscScan',
  },
  'zh-Hans': {
    requisites:'付款地址',orderInfo:'订单信息',allTime:'全部时间',createdPeriod:'创建日期',search:'商店订单号或 Huetix ID',filters:'筛选',reset:'重置',resetAll:'重置搜索和筛选',found:'已找到',of:'共',empty:'未找到订单',emptyHint:'请更改搜索条件或筛选。',newest:'最新优先',oldest:'最早优先',previous:'上一页',next:'下一页',page:'页',allNetworks:'所有网络',allCoins:'所有币种',allStatuses:'所有状态',anyWebhook:'所有 Webhook',coin:'币种',expired:'已过期',cancelled:'已取消',not_sent:'未发送',merchantNumber:'商店订单 ID',internalNumber:'Huetix 订单 ID',paymentLink:'付款链接',openPayment:'打开',linkUnavailable:'链接不可用',previewOrder:"付款页",storeInvoice:'商店账单',recorded:'已记入订单',notRecorded:'未确认',expires:'到期时间',recipient:'收款地址',transaction:'交易',copy:'复制',copied:'已复制',copyFailed:'无法复制',back:'返回订单',attempts:'尝试次数',lastAttempt:'上次尝试',webhookUrl:'Webhook 地址',webhookAck:'商店已确认收到通知。',webhookPending:'付款已记入，商店尚未确认通知。',webhookNotSent:'尚未发送付款通知。',amountAdjustment:'金额包含 {amount} {coin}，用于区分账单。',snapshot:'2026年12月3日 14:32 莫斯科时间',studio:'数字商品与订阅工作室',projectSearch:'项目名称或 ID',projectOrders:'项目订单',enabledNetworks:'已启用收款',noProjects:'未找到项目',bsc:'BNB Smart Chain',ton:'TON',eventCreated:'订单已创建',eventPaid:'付款已记入',eventAck:'Webhook 已确认',eventPending:'Webhook 未确认',eventExpired:'账单已过期',eventCancelled:'订单已取消',eventInvoice:'账单 {invoice} USD，应转 {amount} {coin}。',eventReceived:'已记入 {amount} {coin}。',eventAttempts:'尝试次数：{count}。',eventNotPaid:'付款尚未确认。',openOrder:'打开订单',networkLabel:'网络',orderColumn:'订单 / 商店订单号',paymentDetails:'付款详情',historyDate:'订单历史',bscExplorer:'在 BscScan 中打开',
  },
} as const;

export const orderLabels = {
  ru: {
    ...catalogLabels['ru'],
    expired: 'Срок истёк',
    cancelled: 'Отменён',
    back: 'К заказам',
    storeInvoice: 'Счёт магазина',
    internalNumber: 'ID заказа Huetix',
    merchantNumber: 'ID заказа магазина',
    expires: 'Срок счёта',
    filters: 'Фильтры',
    openOrder: 'Открыть заказ',
    previous: 'Назад',
    next: 'Далее',
    not_sent: 'Не отправлялся',
  },
  en: {
    ...catalogLabels['en'],
    expired: 'Expired',
    cancelled: 'Cancelled',
    back: 'Back to orders',
    storeInvoice: 'Store invoice',
    internalNumber: 'Huetix order ID',
    merchantNumber: 'Store order ID',
    expires: 'Expires',
    filters: 'Filters',
    openOrder: 'Open order',
    previous: 'Previous',
    next: 'Next',
    not_sent: 'Not sent',
  },
  'zh-Hans': {
    ...catalogLabels['zh-Hans'],
    expired: '已过期',
    cancelled: '已取消',
    back: '返回订单',
    storeInvoice: '商店账单',
    internalNumber: 'Huetix 订单 ID',
    merchantNumber: '商店订单 ID',
    expires: '到期时间',
    filters: '筛选',
    openOrder: '打开订单',
    previous: '上一页',
    next: '下一页',
    not_sent: '未发送',
  },
} as const;
