import type { Lang } from './i18n';

export const compactLabels = {
  ru: {
    details: 'Сведения о заказе',
    ack: 'Подтверждён',
    pending: 'Не подтверждён',
    retry: 'Повтор',
    stopped: 'Остановлен',
    unavailable: 'Недоступен',
    unknown: 'Неизвестно',
    notSent: 'Не отправлен',
  },
  en: {
    details: 'Order details',
    ack: 'Acknowledged',
    pending: 'Unacknowledged',
    retry: 'Retry scheduled',
    stopped: 'Stopped',
    unavailable: 'Unavailable',
    unknown: 'Unknown',
    notSent: 'Not sent',
  },
  'zh-Hans': {
    details: '订单信息',
    ack: '已确认',
    pending: '未确认',
    retry: '计划重试',
    stopped: '已停止',
    unavailable: '不可用',
    unknown: '未知',
    notSent: '未发送',
  },
} as const;
