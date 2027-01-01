import qr from './qr.mjs';
import {offerCheckoutChat} from './chat.mjs';

const el = id => document.getElementById(id);
const alt = (english, russian, chinese) => ({en: english, ru: russian, zh: chinese});
const language = ['ru', 'zh'].find(code => navigator.language.toLowerCase().startsWith(code)) || 'en';
const t = (...variants) => alt(...variants)[language];
const money = /^(?:0|[1-9][0-9]*)(?:\.[0-9]+)?$/;
const dynamic = new Set(['status', 'confirmation_state', 'ethereum_observation_held',
    'checkout_ready_permit', 'confirmations', 'checked_height', 'issue']);
const receiptKeys = new Set(['tx_hash', 'trade_url']);
const rails = {
    'usdt.bep20': ['USDT', 'BNB Smart Chain · BEP-20', 18],
    'usdc.bep20': ['USDC', 'BNB Smart Chain · BEP-20', 18],
    'bsc.bnb': ['BNB', 'BNB Smart Chain', 18],
    'ton.gram': ['GRAM', 'TON', 9],
    'usdt.ton': ['USDT', 'TON', 6],
    'tron.trx': ['TRX', 'TRON', 6],
    'usdt.trc20': ['USDT', 'TRON · TRC-20', 6],
    'ethereum.eth': ['ETH', 'Ethereum Mainnet · Chain 1', 18],
    'usdt.erc20': ['USDT', 'Ethereum Mainnet · ERC-20', 6],
    'usdc.erc20': ['USDC', 'Ethereum Mainnet · ERC-20', 6],
    'bitcoin.btc': ['BTC', 'Bitcoin', 8],
    'litecoin.ltc': ['LTC', 'Litecoin', 8],
};

const payment = el('payment');
const saved = JSON.parse(payment.dataset.saved);
const trade = saved.trade_id;
const method = saved.trade_type;
const rail = Object.hasOwn(rails, method) && rails[method];
const amount = saved.actual_amount;
const recipient = saved.token;
const expires = Date.parse(saved.expired_at_utc);
const starts = Date.parse(saved.created_at_utc);
const path = '/pay/checkout/' + trade;
const ethereum = method === 'ethereum.eth' || method === 'usdt.erc20' || method === 'usdc.erc20';
const utxo = method === 'bitcoin.btc' || method === 'litecoin.ltc';
const blockHeight = value => Number.isSafeInteger(value) && value >= 0 && value <= 2147483647;
const utxoIssues = new Set(['', 'source_unavailable', 'ambiguous', 'reorg', 'late', 'orphaned']);
const regtest = utxo && ((saved.network?.network || saved.network) === (method === 'bitcoin.btc' ? 'bitcoin:regtest' : 'litecoin:regtest'));
const demo = Boolean(el('demo'));
const tron = method === 'tron.trx' || method === 'usdt.trc20';
const positive = value => typeof value === 'string' && money.test(value) && /[1-9]/.test(value);

const seenKey = 'huetixCheckoutTransferPreviouslySeen';
const heldKey = 'huetixCheckoutUsdcObservationHeld';
const cutoffKey = 'huetixCompatibleCheckoutBlockCutoff';
const sentKey = 'huetixCheckoutAlreadySentTONUSDT';

let active = false;
let checked = false;
let held = utxo && recalled(cutoffKey);
let watchHeld = method === 'usdc.erc20' && recalled(heldKey);
let utxoBooked = utxo && saved.status === 2;
let transferSeen = recalled(seenKey);
let sent = false;
let terminal = false;
let readyReported = false;
let timer;
let deadlineTimer;
let sentScope;

function recalled(key) {
    try {
        return location.pathname === path && history.state?.[key] === trade;
    } catch {
        return false;
    }
}

// A same-invoice reload can preserve a payment hold. History never supplies
// evidence of a payment or allows controls to reopen.
function remember(key, value) {
    if (location.pathname !== path || recalled(key) === value) return;
    try {
        const state = {...history.state};
        if (value) state[key] = trade;
        else delete state[key];
        history.replaceState(state, '');
    } catch { /* Retain the in-page hold. */ }
}

function sawTransfer() {
    transferSeen = true;
    remember(seenKey, true);
}

function sameSavedTerms(result) {
    if (!result || typeof result !== 'object' || Array.isArray(result)) return false;
    const immutable = key => !dynamic.has(key) && !(ethereum && receiptKeys.has(key));
    const known = Object.keys(saved).filter(immutable);
    return Object.keys(result).filter(immutable).length === known.length &&
        known.every(key => JSON.stringify(saved[key]) === JSON.stringify(result[key]));
}

// The Ethereum projection adds both receipt fields only for a recorded Paid
// invoice. Their identity is checked separately from the saved quote.
function validReceipt(result) {
    const includesReceipt = Object.hasOwn(result, 'tx_hash') || Object.hasOwn(result, 'trade_url');
    if (!ethereum || result.status !== 2) return !includesReceipt;
    const hash = result.tx_hash;
    return typeof hash === 'string' && hash.length === 66 && /^0x[0-9a-f]{64}$/.test(hash) &&
        result.trade_url === 'https://etherscan.io/tx/' + hash;
}

function validSavedTerms() {
    if (!/^[A-Za-z0-9]{18}$/.test(trade) || location.pathname !== path || !rail || saved.reselect !== false ||
        !positive(amount) || amount.length > 105 || !/^[1-9][0-9]{0,79}$/.test(saved.actual_amount_raw) ||
        typeof recipient !== 'string' || !/^[A-Za-z0-9:_-]{14,128}$/.test(recipient) ||
        !Number.isFinite(starts) || !Number.isFinite(expires) || starts >= expires) return false;
    const [whole, fraction = ''] = amount.split('.');
    // PostgreSQL can preserve zero padding beyond the asset's scale.
    const significantFraction = fraction.replace(/0+$/, '');
    if (significantFraction.length > rail[2] ||
        BigInt(whole + significantFraction.padEnd(rail[2], '0')) !== BigInt(saved.actual_amount_raw)) return false;
    if (rail[1] === 'TON') {
        const token = method === 'usdt.ton' ? 'jetton=EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs&' : '';
        return saved.memo_required === true && /^[1-9][0-9]{7}$/.test(saved.memo) &&
            saved.payment_uri === 'ton://transfer/' + recipient + '?' + token + 'amount=' + saved.actual_amount_raw + '&text=' + saved.memo;
    }
    if (utxo && (!blockHeight(saved.last_eligible_height) || saved.last_eligible_height < 1 ||
        !blockHeight(saved.required_confirmations) || saved.required_confirmations < 1)) return false;
    return saved.memo_required !== true;
}

const label = {
    title: t('Payment', 'Оплата', '付款'),
    retry: t('Check status', 'Проверить статус', '查询状态'),
    'network-label': t('Network', 'Сеть', '网络'),
    'amount-label': t('Amount', 'Сумма', '金额'),
    'address-label': t('Recipient', 'Получатель', '收款地址'),
    'memo-label': t('Required memo', 'Обязательный комментарий', '必填备注'),
    'copy-amount': t('Copy amount', 'Копировать сумму', '复制金额'),
    'copy-address': t('Copy address', 'Копировать адрес', '复制地址'),
    'copy-memo': t('Copy memo', 'Копировать комментарий', '复制备注'),
    sent: t('I already sent it', 'Я уже отправил перевод', '我已转账'),
    'receipt-link': t('View transaction on Etherscan', 'Посмотреть транзакцию в Etherscan', '在 Etherscan 查看交易'),
    'bnb-warning-text': t('Send native BNB directly from a different address, with no data and a gas limit of exactly 21,000. Do not send BNB if your wallet cannot set that exact limit.',
        'Отправляйте нативный BNB напрямую с другого адреса, без данных и с лимитом газа ровно 21 000. Если кошелёк не позволяет задать этот лимит, не отправляйте BNB.',
        '请从不同地址直接发送原生 BNB，不附带数据，gas 上限必须恰好为 21,000。钱包无法设置此准确上限时，请勿发送 BNB。'),
};
Object.entries(label).forEach(([id, text]) => el(id).textContent = text);
document.documentElement.lang = language;

const messages = {
    waiting: t('Waiting for payment.', 'Ожидаем оплату.', '等待付款。'),
    confirming: t('Checking the transfer. Do not pay again.', 'Проверяем перевод. Не платите повторно.', '正在确认转账，请勿重复付款。'),
    paid: t('Payment received.', 'Платёж получен.', '付款已到账。'),
    expired: t('The deadline passed. We are still checking the network for timely transfers. If you already sent it, do not pay again.',
        'Срок оплаты истёк. Мы продолжаем проверять сеть. Если вы уже отправили перевод, не платите повторно。',
        '付款期限已过。我们仍会检查按时转账。如果您已转账，请勿重复付款。'),
    paidReview: t('Payment is recorded. Its network confirmation cannot currently be verified. Do not pay again. Contact the merchant if you need help.',
        'Платёж записан. Сейчас не удаётся подтвердить его в сети. Не платите повторно. Если нужна помощь, обратитесь к продавцу.',
        '付款已记录，目前无法核实网络确认。请勿重复付款。如需帮助请联系商家。'),
    review: t('The transfer needs review. Do not pay again. Contact the merchant if you need help.',
        'Перевод требует проверки. Не платите повторно. Если нужна помощь, обратитесь к продавцу。',
        '转账需要核查。请勿重复付款。如需帮助请联系商家。'),
    cancelled: t('Invoice cancelled. Do not pay.', 'Счёт отменён. Не отправляйте средства.', '账单已取消，请勿付款。'),
    unverified: t('Payment status is unavailable. If you already sent it, do not pay again.',
        'Статус оплаты недоступен. Если вы уже отправили перевод, не платите повторно。',
        '无法确认付款状态。如果您已转账，请勿重复付款。'),
};

function instructions(result) {
    const copy = [t('Send the exact amount. Pay the network fee separately. If you already sent a transfer, do not pay again.',
        'Отправьте точную сумму. Оплатите комиссию сети отдельно. Если перевод уже отправлен, не платите повторно。',
        '请发送准确金额，网络手续费另付。如果您已转账，请勿重复付款。')];
    if (saved.memo_required) copy.push(t('Include the required memo.', 'Укажите обязательный комментарий.', '请填写必填备注。'));
    if (utxo) {
        if (regtest) copy.push(t('Use only a local regtest wallet and test funds.', 'Используйте только локальный кошелёк regtest и тестовые средства.', '仅可使用本地 regtest 钱包和测试币。'));
        if (method === 'litecoin.ltc') copy.push(t('Keep MWEB turned off.', 'Отключите MWEB.', '请关闭 MWEB。'));
        copy.push(t('Last eligible block: ', 'Последний допустимый блок: ', '最后有效区块：') + saved.last_eligible_height + '.');
        copy.push(t('Required confirmations: ', 'Необходимые подтверждения: ', '所需确认数：') + saved.required_confirmations + '.');
    } else {
        copy.push(t('The transfer must enter a block before ', 'Перевод должен попасть в блок до ', '转账须在此时间前被打包：') + saved.expired_at_utc + '.');
    }
    if (method === 'ethereum.eth') {
        if (result.ethereum_native_payment_profile === 'eip7702-direct-v1') copy.push(t(
            'Use a different sender and a direct type 0, 1 or 2 transfer with empty data, access list and authorizations. No smart accounts, batching or sponsorship. Send only if the wallet estimates a gas limit from 21,000 to 100,000. Do not lower a higher estimate.',
            'Отправьте с другого адреса прямым переводом типа 0, 1 или 2 без данных, списка доступа и разрешений. Без смарт-аккаунта, пакетной отправки или спонсирования. Отправляйте только при оценке лимита газа от 21 000 до 100 000. Не снижайте более высокий лимит вручную.',
            '请从不同地址使用类型 0、1 或 2 的直接转账，保持数据、访问列表和授权列表为空。勿用智能账户、批处理或代付。钱包估算的 gas 上限须为 21,000 至 100,000，勿手动下调更高估算值。'));
        else copy.push(t('Use a plain transfer with empty data and a gas limit of 21,000.',
            'Используйте обычный перевод без данных с лимитом газа 21 000.', '请使用空数据的普通转账，gas 上限设为 21,000。'));
    }
    return copy.join(' ');
}

function paymentPayload() {
    if (saved.memo_required) return saved.payment_uri;
    if (method === 'bsc.bnb') return 'ethereum:' + recipient + '@56?value=' + saved.actual_amount_raw;
    if (method === 'usdt.bep20' || method === 'usdc.bep20') {
        const token = method === 'usdt.bep20' ? '0x55d398326f99059ff775485246999027b3197955' : '0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d';
        return 'ethereum:' + token + '@56/transfer?address=' + recipient + '&uint256=' + saved.actual_amount_raw;
    }
    return recipient;
}

function drawQR(payload) {
    const code = qr.QrCode.encodeText(payload, qr.QrCode.Ecc.MEDIUM);
    const dom = name => document.createElementNS('http://www.w3.org/2000/svg', name);
    const svg = dom('svg'), background = dom('rect'), pixels = dom('path');
    const size = code.size + 8;
    svg.setAttribute('viewBox', '0 0 ' + size + ' ' + size);
    svg.setAttribute('shape-rendering', 'crispEdges');
    background.setAttribute('width', size);
    background.setAttribute('height', size);
    background.setAttribute('fill', 'white');
    const ink = [];
    for (let y = 0; y < code.size; y++) {
        for (let x = 0; x < code.size; x++) {
            if (code.getModule(x, y)) ink.push('M' + (x + 4) + ' ' + (y + 4) + 'h1v1h-1z');
        }
    }
    pixels.setAttribute('fill', 'black');
    pixels.setAttribute('d', ink.join(''));
    svg.append(background, pixels);
    el('qr').replaceChildren(svg);
}

function render(state, result) {
    clearTimeout(deadlineTimer);
    payment.dataset.state = state;
    el('status').textContent = messages[state];
    el('retry').hidden = terminal;
    const receipt = el('receipt-link');
    if (state === 'paid' && ethereum) {
        receipt.href = result.trade_url;
        el('receipt').hidden = false;
    } else {
        receipt.removeAttribute('href');
        el('receipt').hidden = true;
    }
    const send = el('send');
    send.hidden = state !== 'waiting' || sent;
    if (send.hidden) {
        el('qr').replaceChildren();
        return;
    }
    el('instructions').textContent = instructions(result);
    el('bnb-warning').hidden = method !== 'bsc.bnb';
    const network = regtest ? rail[1] + ' · regtest' : rail[1];
    el('network').textContent = network;
    el('amount').textContent = amount + ' ' + rail[0];
    el('address').textContent = recipient;
    if (tron) {
        el('sender-note').hidden = false;
        el('sender-note').textContent = t('The sender address must differ from the recipient address.',
            'Адрес отправителя должен отличаться от адреса получателя.', '发送地址必须与收款地址不同。');
    }
    el('memo-line').hidden = !saved.memo_required;
    if (saved.memo_required) el('memo').textContent = saved.memo;
    const payload = paymentPayload();
    drawQR(payload);
    el('qr-label').textContent = payload === recipient
        ? t('Address-only QR. Enter the exact amount manually.', 'В QR только адрес. Точную сумму введите вручную.', '二维码仅包含收款地址，请手动输入准确金额。')
        : t('Verify the amount and network in your wallet.', 'Проверьте сумму и сеть в кошельке.', '请在钱包中核对金额和网络。');
    if (!utxo) {
        deadlineTimer = setTimeout(() => {
            held = true;
            render('expired');
        }, Math.max(0, expires - Date.now()));
    }
}

function allowed() {
    return !sent && !held && payment.dataset.state === 'waiting' && (utxo || Date.now() < expires) && location.pathname === path;
}

function reportVisibleReady(permit) {
    if (readyReported || method !== 'usdt.bep20' || !/^[A-Za-z0-9_-]{66}$/.test(permit) ||
        document.visibilityState !== 'visible' || typeof AbortSignal.timeout !== 'function') return;
    readyReported = true;
    requestAnimationFrame(() => requestAnimationFrame(() => {
        const form = el('send');
        const box = form.getBoundingClientRect();
        if (!allowed() || document.visibilityState !== 'visible' || !el('qr').firstChild ||
            box.bottom <= 0 || box.right <= 0 || box.top >= innerHeight || box.left >= innerWidth) return;
        fetch('/api/v1/pay/checkout-ready', {
            method: 'POST', headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({trade_id: trade, permit}), credentials: 'omit',
            referrerPolicy: 'no-referrer', cache: 'no-store', redirect: 'error', signal: AbortSignal.timeout(700),
        }).catch(() => {});
    }));
}

function utxoState(data) {
    const {status, issue, confirmations, checked_height: height} = data;
    if (status === 4 || !utxoIssues.has(issue) || !blockHeight(confirmations) || !blockHeight(height)) {
        return utxoBooked ? 'paidReview' : 'unverified';
    }

    // The timestamp in the UTXO projection estimates the block window. Record
    // the inclusive bound once scanned, including during a provider incident.
    const cutoffReached = height >= saved.last_eligible_height;
    held ||= cutoffReached || (status === 3 && (issue !== '' || confirmations > 0));
    if (held) remember(cutoffKey, true);
    if (status === 2) {
        const final = !issue && confirmations >= saved.required_confirmations;
        if (!final && issue !== 'reorg' && issue !== 'source_unavailable') {
            return utxoBooked ? 'paidReview' : 'unverified';
        }
        utxoBooked = true;
        sawTransfer();
        return final ? 'paid' : 'paidReview';
    }
    if (utxoBooked) return 'paidReview';
    if (issue) {
        if (issue !== 'source_unavailable' || confirmations > 0) sawTransfer();
        return issue === 'source_unavailable' ? 'unverified' : 'review';
    }
    if (confirmations > 0) {
        sawTransfer();
        return 'confirming';
    }
    if (held) return 'expired';
    if (status === 3 || transferSeen) return 'unverified';
    return sent ? 'confirming' : 'waiting';
}

function timedState(data) {
    if (data.status === 2 || data.status === 4) {
        terminal = true;
        return data.status === 2 ? 'paid' : 'cancelled';
    }

    held ||= data.status === 3 || Date.now() >= expires;
    if (method === 'usdc.erc20' && typeof data.ethereum_observation_held === 'boolean') {
        watchHeld = data.ethereum_observation_held;
        remember(heldKey, watchHeld);
    }
    const confirmed = data.confirmation_state === 'confirming' || data.confirmation_state === 'network_confirmed';
    if (confirmed || data.confirmation_state === 'unverified') sawTransfer();
    // A timely transfer can still be confirming after the payment window
    // closes. Only a marker from this read supersedes the expired display.
    if (data.status === 3) return confirmed ? 'confirming' : 'expired';
    if (watchHeld || data.confirmation_state === 'unverified') return 'unverified';
    if (confirmed) return 'confirming';
    if (held) return 'expired';
    if (transferSeen || Date.now() < starts || (method === 'ethereum.eth' &&
        !['plain-direct-v1', 'eip7702-direct-v1'].includes(data.ethereum_native_payment_profile))) return 'unverified';
    return sent ? 'confirming' : 'waiting';
}

function unavailableState() {
    return utxoBooked ? 'paidReview' : held ? 'expired' : 'unverified';
}

// Markup for this local preview is emitted only for a verified guest invoice.
function showDemoHelp() {
    const trigger = el('demoHelpTrigger'), dialog = el('demoHelp');
    if (!trigger || typeof dialog?.showModal !== 'function') return;
    const text = {
        Label: t('Chat with support', 'Чат с поддержкой', '联系客服'),
        Title: t('Store support', 'Поддержка магазина', '商店客服'),
        Notice: t('Example conversation · read-only', 'Пример беседы · только просмотр', '对话示例 · 只读'),
        Buyer: t('Buyer', 'Покупатель', '买家'),
        Question: t('How can I check the payment status?', 'Как узнать статус платежа?', '在哪里查看付款状态？'),
        Staff: t('Support', 'Поддержка', '客服'),
        Answer: t('Open the same link. The payment page shows the current invoice status.',
            'Откройте ту же ссылку. На странице оплаты отобразится текущий статус счёта.',
            '请重新打开同一链接。付款页面会显示账单的当前状态。'),
        Close: t('Close', 'Закрыть', '关闭'),
    };
    for (const [key, value] of Object.entries(text)) el('demoHelp' + key).textContent = value;
    trigger.addEventListener('click', () => dialog.showModal());
    el('demoHelpClose').addEventListener('click', () => dialog.close());
    trigger.hidden = false;
}

async function check() {
    if (active || terminal || location.pathname !== path) return;
    clearTimeout(timer);
    active = true;
    el('retry').disabled = true;
    try {
        const response = await fetch('/api/v1/pay/info', {
            method: 'POST', headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({trade_id: trade}), mode: 'same-origin', cache: 'no-store', redirect: 'error',
            referrerPolicy: 'no-referrer', signal: AbortSignal.timeout(6000),
        });
        if (!response.ok) throw new Error('status unavailable');
        const {status_code: status, data} = await response.json();
        if (status !== 200 || !sameSavedTerms(data) || ![1, 2, 3, 4].includes(data.status) || !validReceipt(data)) throw new Error('invoice differs');
        if (!checked) {
            if (demo) showDemoHelp();
            else if (method === 'usdt.bep20') offerCheckoutChat(trade, language);
        }
        checked = true;
        const state = utxo ? utxoState(data) : timedState(data);
        render(state, data);
        if (state === 'waiting') reportVisibleReady(data.checkout_ready_permit);
    } catch {
        render(unavailableState());
    } finally {
        active = false;
        el('retry').disabled = false;
        if (!terminal) {
            const quiet = ['expired', 'paid', 'paidReview'].includes(payment.dataset.state);
            timer = setTimeout(check, quiet ? 30000 : 5000);
        }
    }
}

function copy(id, text) {
    el(id).addEventListener('click', async () => {
        if (!allowed()) return;
        try {
            await navigator.clipboard.writeText(text);
            el('copied').textContent = t('Copied.', 'Скопировано.', '已复制。');
        } catch {
            el('copied').textContent = t('Select the value to copy it manually.', 'Выделите значение для ручного копирования.', '请选择内容手动复制。');
        }
    });
}

if (validSavedTerms()) {
    el('invoice').textContent = [trade, saved.money, saved.fiat].join(' · ');
    el('retry').addEventListener('click', check);
    el('sent').addEventListener('click', () => {
        if (!allowed()) return;
        sent = true;
        if (sentScope) {
            try { history.replaceState({...history.state, [sentKey]: sentScope}, ''); } catch { /* keep the in-page choice */ }
        }
        render('confirming');
    });
    copy('copy-amount', amount);
    copy('copy-address', recipient);
    copy('copy-memo', saved.memo);
    window.addEventListener('online', check);
    window.addEventListener('pageshow', event => { if (event.persisted && !terminal) { render(unavailableState()); check(); } });
    document.addEventListener('visibilitychange', () => {
        if (document.visibilityState === 'visible' && !terminal) {
            render(unavailableState());
            check();
        }
    });
    if (method === 'usdt.ton' && globalThis.crypto?.subtle) {
        // Use the same per-history-entry marker as the Workspace buyer.
        const scope = new TextEncoder().encode('huetix-checkout-ton-usdt-sent-v1\x00' + path);
        crypto.subtle.digest('SHA-256', scope).then(hash => {
            const hex = Array.from(new Uint8Array(hash), byte => byte.toString(16).padStart(2, '0')).join('');
            sentScope = hex;
            sent = history.state?.[sentKey] === sentScope;
        }).catch(() => {}).then(check);
    } else {
        check();
    }
} else {
    render('unverified');
    el('retry').disabled = true;
}
