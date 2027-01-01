import type {Lang} from './i18n';
const ru={
 first:'Создайте первый проект',firstHint:'Добавьте магазин, чтобы настроить приём платежей.',create:'Создать проект',setup:'Настройка',title:'Первые шаги',
 about:'Данные проекта',saved:'Сохранены',payment:'Приём платежей',none:'Нет настроенных способов',enabled:'Включено способов',configured:'Настроено способов',unverified:'Приём не проверен',configure:'Настроить',edit:'Изменить',
 integration:'Подключение магазина',api:'Ключ API',keySet:'Создан',keyMissing:'Не создан',hook:'Вебхук',hookSet:'URL сохранён',hookMissing:'Не настроен',hookUnverified:'Доставка не проверена',
 manual:'Ручная платёжная ссылка',manualHint:'API-ключ не требуется',needMethod:'Включите хотя бы один способ оплаты',createLink:'Создать ссылку',later:'Продолжить позже',
 noOrders:'Пока нет заказов',noOrdersHint:'Для приёма платежей настройте проект.',goProjects:'К проектам'
};
const en:typeof ru={
 first:'Create your first project',firstHint:'Add a store to configure payment methods.',create:'Create project',setup:'Setup',title:'Getting started',
 about:'Project details',saved:'Saved',payment:'Accept payments',none:'No configured methods',enabled:'Enabled methods',configured:'Configured methods',unverified:'Receiving not verified',configure:'Configure',edit:'Edit',
 integration:'Store connection',api:'API key',keySet:'Created',keyMissing:'Not created',hook:'Webhook',hookSet:'URL saved',hookMissing:'Not configured',hookUnverified:'Delivery not verified',
 manual:'Manual payment link',manualHint:'No API key required',needMethod:'Enable at least one payment method',createLink:'Create link',later:'Continue later',
 noOrders:'No orders yet',noOrdersHint:'Configure a project to accept payments.',goProjects:'Projects'
};
const zh:typeof ru={
 first:'创建第一个项目',firstHint:'添加商店并配置收款方式。',create:'创建项目',setup:'设置',title:'开始设置',
 about:'项目信息',saved:'已保存',payment:'接收付款',none:'未配置付款方式',enabled:'已启用方式',configured:'已配置方式',unverified:'尚未验证收款',configure:'配置',edit:'编辑',
 integration:'商店连接',api:'API 密钥',keySet:'已创建',keyMissing:'未创建',hook:'Webhook',hookSet:'URL 已保存',hookMissing:'未配置',hookUnverified:'尚未验证通知',
 manual:'手动付款链接',manualHint:'无需 API 密钥',needMethod:'请至少启用一种付款方式',createLink:'创建链接',later:'稍后继续',
 noOrders:'暂无订单',noOrdersHint:'请配置项目以接收付款。',goProjects:'项目'
};
export const setupLabels:Record<Lang,typeof ru>={ru,en,'zh-Hans':zh};
