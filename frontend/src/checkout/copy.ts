import type {Lang} from '../i18n';

export const checkoutLabels = {
 ru:{title:'Оплата',amount:'Сумма платежа',network:'Сеть',address:'Адрес получателя',comment:'Комментарий',required:'Обязательно',commentHint:'Укажите при переводе TON',copyComment:'Скопировать комментарий',commentCopied:'Комментарий скопирован',qr:"QR-код оплаты",waiting:'Ожидаем перевод',details:'Детали заказа',purpose:'Назначение',store:'Магазин',invoice:'Сумма счёта',orderId:'ID Huetix',back:'К оплате',support:'Поддержка магазина',copyAmount:'Скопировать сумму',copyAddress:'Скопировать адрес',amountCopied:'Сумма скопирована',addressCopied:'Адрес скопирован',copyError:'Не удалось скопировать',},
 en:{title:'Payment',amount:'Payment amount',network:'Network',address:'Recipient address',comment:'Comment',required:'Required',commentHint:'Include with your TON transfer',copyComment:'Copy comment',commentCopied:'Comment copied',qr:"Payment QR code",waiting:'Awaiting transfer',details:'Order details',purpose:'Purpose',store:'Store',invoice:'Invoice amount',orderId:'Huetix ID',back:'Back to payment',support:'Store support',copyAmount:'Copy amount',copyAddress:'Copy address',amountCopied:'Amount copied',addressCopied:'Address copied',copyError:'Could not copy',},
 'zh-Hans':{title:'付款',amount:'付款金额',network:'网络',address:'收款地址',comment:'转账备注',required:'必填',commentHint:'TON 转账时请填写备注',copyComment:'复制备注',commentCopied:'备注已复制',qr:"付款二维码",waiting:'等待转账',details:'订单详情',purpose:'用途',store:'商店',invoice:'账单金额',orderId:'Huetix ID',back:'返回付款',support:'商店客服',copyAmount:'复制金额',copyAddress:'复制地址',amountCopied:'金额已复制',addressCopied:'地址已复制',copyError:'复制失败',},
} as const;

type CheckoutState='waiting'|'confirming'|'expired'|'paid'|'cancelled'|'unknown';
type StateText={title:string;description?:string};
type Text={invalid:string;invalidHint:string;backMethods:string;states:Record<CheckoutState,StateText>};
export const checkoutStateLabels:Record<Lang,Text>={
 ru:{invalid:'Способ оплаты не найден',invalidHint:'Реквизиты недоступны',backMethods:'К выбору способа',states:{
 waiting:{title:'Ожидаем оплату'},
 confirming:{title:'Нашли ваш платёж',description:'Ждём подтверждения сети'},
 paid:{title:'Оплата подтверждена'},
 expired:{title:'Срок оплаты истёк',description:'Не отправляйте перевод'},
 cancelled:{title:'Заказ отменён',description:'Не отправляйте перевод'},
 unknown:{title:'Статус неизвестен',description:'Не переводите повторно'}
 }},
 en:{invalid:'Payment method not found',invalidHint:'Details unavailable',backMethods:'Choose payment method',states:{
 waiting:{title:'Awaiting payment'},
 confirming:{title:'Payment found',description:'Awaiting network confirmation'},
 paid:{title:'Payment confirmed'},
 expired:{title:'Payment expired',description:'Do not send a transfer'},
 cancelled:{title:'Order cancelled',description:'Do not send a transfer'},
 unknown:{title:'Status unknown',description:'Do not send again'}
 }},
 'zh-Hans':{invalid:'未找到付款方式',invalidHint:'付款信息不可用',backMethods:'选择付款方式',states:{
 waiting:{title:'等待付款'},
 confirming:{title:'已找到您的付款',description:'等待网络确认'},
 paid:{title:'付款已确认'},
 expired:{title:'付款已过期',description:'请勿转账'},
 cancelled:{title:'订单已取消',description:'请勿转账'},
 unknown:{title:'付款状态未知',description:'请勿重复转账'}
 }}
};


export const REQUIRED_LOCALE_KEYS=['simpleInitialRequestID'] as const;
export const initialLabels:Record<Lang,Record<typeof REQUIRED_LOCALE_KEYS[number],string>>={
 ru:{simpleInitialRequestID:'Идентификатор запроса'},
 en:{simpleInitialRequestID:'Request ID'},
 'zh-Hans':{simpleInitialRequestID:'请求 ID'},
};
export function paymentGuide(lang:Lang,method:string,delegated:boolean){
 const t=(r:string,e:string,z:string)=>lang==='ru'?r:lang==='en'?e:z;
 const guides:Record<string,string[]>={
  'usdc.bep20':[t('Только Binance-Peg USDC в BNB Smart Chain.','Use Binance-Peg USDC on BNB Smart Chain.','请使用 BNB Smart Chain 上的 Binance-Peg USDC。')],
  'bsc.bnb':[t('Нативный BNB. Нужен обычный перевод с лимитом газа ровно 21 000. Если кошелёк этого не позволяет, не отправляйте.','Use native BNB and a standard transfer with a gas limit of exactly 21,000. Stop if your wallet cannot do this.','仅限原生 BNB 普通转账，Gas 上限必须为 21,000。若钱包不支持，请勿转账。')],
  'ethereum.eth':delegated?[
    t('Делегированный адрес. Отправьте ETH с другого адреса транзакцией типа 0, 1 или 2 без данных, записей доступа или авторизаций.','Delegated address. Use ETH from a different sender, type 0, 1 or 2 with empty data, no access entries or authorizations.','委托地址。请从另一地址发送 ETH，交易类型为 0、1 或 2，数据、访问列表和授权留空。'),
    t('Смарт-аккаунты, пакеты и спонсирование не поддерживаются. Допустима оценка газа от 21 000 до 100 000. Не снижайте её вручную. Если условия не выполнены, не отправляйте.','Smart accounts, batches and sponsorship are unsupported. The estimated gas limit must be 21,000–100,000. Never lower the estimate. Stop if these conditions are unmet.','不支持智能账户、批量或代付。预估 Gas 上限须为 21,000 至 100,000。切勿手动调低，条件不符时请勿转账。')
  ]:[t('Обычный адрес. Переведите нативный ETH напрямую, без данных, с лимитом газа 21 000.','Standard address. Send native ETH directly with empty data and a gas limit of 21,000.','普通地址。请直接发送原生 ETH，数据留空，Gas 上限为 21,000。')],
 };
 const eth=method.endsWith('erc20')||method==='ethereum.eth',tron=method==='tron.trx'||method==='usdt.trc20';
 const utxo=method==='bitcoin.btc'||method==='litecoin.ltc';
 const fee=eth?'ETH':tron?'TRX':method.endsWith('.ton')||method==='ton.gram'?'TON':method.endsWith('.bep20')||method==='bsc.bnb'?'BNB':method==='bitcoin.btc'?'BTC':method==='litecoin.ltc'?'LTC':'';
 return [...guides[method]??[],
 ...(eth?[t('Только Ethereum Mainnet (1). После включения в блок подтверждение обычно занимает около 15 минут.','Ethereum Mainnet (1) only. Finality typically takes about 15 minutes after inclusion.','仅限 Ethereum 主网（1）。打包入块后，最终确认通常需要约 15 分钟。')]:[]),
 ...(utxo?[t('Отправьте одним выходом на основной сети. Перевод должен попасть в цепочку не позднее последнего блока для оплаты.','Send one output on mainnet. The transfer must be included by the last eligible block.','请在主网通过一个交易输出转账。交易必须在最后可付款区块之前或当时被打包。')]:[]),
 ...(fee?[t('Оплатите комиссию отдельно в '+fee+'.','Pay the fee separately in '+fee+'.','请另行用 '+fee+' 支付手续费。')]:[])];
}

export const tr=(l:Lang,ru:string,en:string,zh:string)=>l==='ru'?ru:l==='en'?en:zh;

// Both the expanded invoice and the open-amount summary use the same rail notes.
export const addressQrCaption=(lang:Lang)=>tr(lang,
 'В QR только адрес. Точную сумму введите вручную.',
 'Address-only QR. Enter the exact amount manually.',
 '二维码仅包含收款地址，请手动输入准确金额。');
export const tronSenderHint=(lang:Lang)=>tr(lang,
 'Адрес отправителя должен отличаться от адреса получателя.',
 'The sender address must differ from the recipient address.',
 '发送地址必须与收款地址不同。');
