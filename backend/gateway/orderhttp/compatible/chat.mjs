export function offerCheckoutChat(id, language) {
    var path = '/pay/checkout/' + id;
    var el = function (name) { return document.getElementById('checkoutChat' + name); };
    var dialog = el('Dialog'), trigger = el('Trigger');
    if (!dialog || !trigger || typeof dialog.showModal !== 'function' || !window.isSecureContext ||
        !window.crypto || typeof window.crypto.getRandomValues !== 'function' ||
        typeof TextEncoder !== 'function' || typeof AbortController !== 'function' ||
        !/^[A-Za-z0-9]{18}$/.test(id) || window.location.pathname !== path) return;

    var entry = document.getElementById('simpleCheckoutChatEntry');
    var consent = el('Consent'), announce = el('Status'), form = el('Form'), input = el('Text');
    var messages = el('Messages'), start = el('Start'), send = el('Send'), close = el('Close');
    if (!entry || !consent || !announce || !form || !input || !messages || !start || !send || !close) return;
    var endpoint = path + '/support/';
    // HTTP refusal is a private identity. Parsed JSON can never impersonate it.
    var httpUnavailable = Object.freeze({});
    var started = false, available = false, cursor = 0, pending = null, timer = null, active = null, notice = 'empty';
    var draftRevision = {};
    input.addEventListener('input', function () { draftRevision = {}; });
    var copy = {
        en: {
            label: 'Chat with support', consent: 'Open a conversation about this invoice. Please do not send passwords or wallet recovery phrases.',
            start: 'Start chat', close: 'Close', input: 'Message', send: 'Send', buyer: 'You', staff: 'Support',
            empty: '', loading: 'Opening chat…', waiting: 'Sending…', sent: 'Message sent.',
            retry: 'The request could not be confirmed. Please try again.', retrySend: 'Retry original',
            retryMessage: 'The message could not be confirmed. Please try again to resend the original. Your edits stay in the draft.',
            sentDraft: 'Original message sent. Select Send to send the edited draft as a new message.',
            invalid: 'Enter a message of up to 2,000 bytes.',
            invalidCharacters: 'Remove unsupported characters such as tabs and hidden control characters.', unavailable: 'Chat is no longer available for this invoice.'
        },
        ru: {
            label: 'Чат с поддержкой', consent: 'Откройте диалог по этому счёту. Не отправляйте пароли и секретные фразы кошелька.',
            start: 'Начать чат', close: 'Закрыть', input: 'Сообщение', send: 'Отправить', buyer: 'Вы', staff: 'Поддержка',
            empty: '', loading: 'Открываем чат…', waiting: 'Отправляем…', sent: 'Сообщение отправлено.',
            retry: 'Не удалось подтвердить запрос. Попробуйте ещё раз.', retrySend: 'Повторить исходное',
            retryMessage: 'Не удалось подтвердить отправку. Повторите исходное сообщение. Изменения останутся в черновике.',
            sentDraft: 'Исходное сообщение отправлено. Нажмите «Отправить», чтобы отправить черновик новым сообщением.',
            invalid: 'Введите сообщение размером до 2 000 байт.',
            invalidCharacters: 'Уберите из текста табуляцию и невидимые управляющие символы.', unavailable: 'Чат по этому счёту больше недоступен.'
        },
        zh: {
            label: '联系支持', consent: '就此账单开始对话。请勿发送密码或钱包恢复短语。',
            start: '开始对话', close: '关闭', input: '消息', send: '发送', buyer: '您', staff: '支持',
            empty: '', loading: '正在打开对话…', waiting: '正在发送…', sent: '消息已发送。',
            retry: '无法确认请求，请再试一次。', retrySend: '重发原消息',
            retryMessage: '无法确认消息是否已发送。请重发原消息；修改会保留在草稿中。',
            sentDraft: '原消息已发送。请选择“发送”将草稿作为新消息发送。',
            invalid: '请输入不超过 2,000 字节的消息。',
            invalidCharacters: '请移除制表符、隐藏方向标记等控制字符。',
            unavailable: '此账单的对话已不可用。'
        }
    };
    function labels() { return copy[language] || copy.en; }
    function paintComposer(c) {
        var retrying = pending !== null;
        send.textContent = retrying && notice !== 'waiting' ? c.retrySend : c.send;
        // The existing submit button also supports keyboard activation. A
        // cleared draft must not block explicit retry of an already valid message.
        send.formNoValidate = retrying;
    }
    function paint() {
        var c = labels();
        trigger.textContent = c.label;
        el('Title').textContent = c.label;
        consent.textContent = c.consent;
        el('Label').textContent = c.input;
        start.textContent = c.start;
        paintComposer(c);
        close.textContent = c.close;
        announce.textContent = c[notice];
        messages.querySelectorAll('[data-chat-speaker]').forEach(function (name) {
            name.textContent = c[name.dataset.chatSpeaker];
        });
    }
    function say(key) {
        notice = key;
        var c = labels();
        announce.textContent = c[key];
        paintComposer(c);
    }
    function current() { return window.location.pathname === path; }
    function visiblyOpen() { return available && dialog.open && current(); }

    function request(route, method, body) {
        if (active) return Promise.reject(new Error('request pending'));
        var request = new AbortController();
        active = request;
        // Keep the visible Send control in step with the single in-flight exchange.
        var messageExchange = method === 'GET' || route === 'messages';
        if (messageExchange) send.disabled = true;
        var deadline = setTimeout(function () { request.abort(); }, 6000);
        var opts = { method: method, mode: 'same-origin', redirect: 'error', cache: 'no-store',
            referrerPolicy: 'no-referrer', credentials: method === 'HEAD' ? 'omit' : 'same-origin',
            signal: request.signal };
        if (body) {
            opts.headers = { 'Content-Type': 'application/json' };
            opts.body = JSON.stringify(body);
        }
        function finish() {
            clearTimeout(deadline);
            if (active === request) {
                active = null;
                if (messageExchange) send.disabled = false;
            }
        }
        return fetch(endpoint + route, opts).then(function (response) {
            // A private installation can protect the entire checkout with HTTP Basic.
            // Retry only the read-only probe, sharing its deadline and exact local URL.
            if (method === 'HEAD' && route === 'availability' && response.status === 401 &&
                /^Basic[ \t]+/i.test(response.headers.get('WWW-Authenticate') || '') &&
                current() && !request.signal.aborted) {
                return fetch(endpoint + route, Object.assign({}, opts, { credentials: 'same-origin' }));
            }
            if (method === 'HEAD') return response;
            if (response.status === 404) return httpUnavailable;
            if (!response.ok) throw new Error('request failed');
            return response.json();
        }).then(function (result) { finish(); return result; }, function (err) { finish(); throw err; });
    }
    function clearTimer() {
        if (timer !== null) clearTimeout(timer);
        timer = null;
    }
    function hideChat() {
        available = false;
        entry.hidden = true;
        entry.style.display = 'none';
        clearTimer();
        start.hidden = form.hidden = consent.hidden = messages.hidden = true;
        messages.textContent = '';
        input.value = '';
        pending = null;
        say('unavailable');
        if (dialog.open) close.focus();
    }
    function scheduleRead() {
        clearTimer();
        if (visiblyOpen() && started && !pending && !document.hidden) {
            timer = setTimeout(function () { timer = null; read(); }, 15000);
        }
    }
    function read() {
        if (!visiblyOpen() || !started || pending || document.hidden || active) return;
        messages.setAttribute('aria-busy', 'true');
        request('messages?after=' + cursor, 'GET').then(function (result) {
            if (!visiblyOpen()) return;
            if (result === httpUnavailable) { hideChat(); return; }
            var page = result.messages;
            if (!Array.isArray(page) || page.length > 24) throw new Error('invalid reply');
            var last = cursor;
            page.forEach(function (m) {
                if (!m || !Number.isSafeInteger(m.seq) || m.seq <= last || m.seq > 64 ||
                    (m.author !== 'buyer' && m.author !== 'support') ||
                    typeof m.text !== 'string' || !m.text || m.text.length > 2000)
                    throw new Error('invalid reply');
                last = m.seq;
            });
            page.forEach(function (m) {
                var item = document.createElement('li'), speaker = document.createElement('strong');
                var text = document.createElement('p');
                speaker.dataset.chatSpeaker = m.author === 'buyer' ? 'buyer' : 'staff';
                speaker.textContent = labels()[speaker.dataset.chatSpeaker];
                text.textContent = m.text;
                item.appendChild(speaker);
                item.appendChild(text);
                messages.appendChild(item);
            });
            cursor = last;
            if (notice === 'retry' && !pending) say('empty');
            if (page.length) messages.scrollTop = messages.scrollHeight;
        }).catch(function () {
            if (visiblyOpen() && notice === 'empty') say('retry');
        }).then(function () {
            messages.setAttribute('aria-busy', 'false');
            scheduleRead();
        });
    }
    trigger.addEventListener('click', function () {
        if (!available || !current() || dialog.open) return;
        dialog.showModal();
        if (started) {
            input.focus();
            read();
            scheduleRead();
        } else {
            start.focus();
        }
    });
    close.addEventListener('click', function () { dialog.close(); });
    dialog.addEventListener('close', function () {
        clearTimer();
        if (available && current()) trigger.focus();
    });
    function resumeVisibleRead() {
        if (!visiblyOpen() || !started || pending || document.hidden) return;
        read();
        scheduleRead();
    }
    document.addEventListener('visibilitychange', function () {
        if (document.hidden) clearTimer();
        else resumeVisibleRead();
    });
    window.addEventListener('online', resumeVisibleRead);
    window.addEventListener('pageshow', function (event) {
        // The restored page kept the open dialog and the verified cursor.
        // Never re-open a ticket or retry an unresolved send on recovery.
        if (event.persisted) resumeVisibleRead();
    });
    window.addEventListener('pagehide', function () {
        clearTimer();
        if (active) active.abort();
    });
    start.addEventListener('click', function () {
        if (!visiblyOpen() || started || active) return;
        start.disabled = true;
        say('loading');
        request('open', 'POST').then(function (result) {
            if (!current()) return;
            if (result === httpUnavailable) { hideChat(); return; }
            if (!result || result.opened !== true) throw new Error('invalid reply');
            started = true;
            consent.hidden = start.hidden = true;
            messages.hidden = form.hidden = false;
            say('empty');
            if (dialog.open) input.focus();
            read();
        }).catch(function () { if (available && current()) say('retry'); }).then(function () {
            start.disabled = false;
        });
    });
    form.addEventListener('submit', function (event) {
        event.preventDefault();
        if (!visiblyOpen() || !started || active) return;
        if (!pending) {
            var body = input.value.trim();
            if (!body || new TextEncoder().encode(body).length > 2000) { say('invalid'); return; }
            // Match Go plainText for the actual submitted text. In Unicode
            // mode the surrogate range catches only broken UTF-16 (which
            // Go JSON would otherwise replace), not valid emoji.
            if (/[\u0000-\u0009\u000B-\u001F\u007F-\u009F\u202A-\u202E\u2066-\u2069\uD800-\uDFFF]/u.test(body)) {
                say('invalidCharacters');
                return;
            }
            var key = window.crypto.getRandomValues(new Uint8Array(16));
            if (!key.some(function (byte) { return byte !== 0; })) return;
            pending = Object.freeze({
                body: Object.freeze({ request_key: btoa(String.fromCharCode.apply(null, key))
                    .replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, ''), text: body }),
                draftRevision: draftRevision
            });
        }
        // A single unresolved send owns this control. Draft edits cannot
        // replace its intent, and polling cannot authorize another write.
        var message = pending;
        clearTimer();
        say('waiting');
        request('messages', 'POST', message.body).then(function (result) {
            if (!current()) return;
            if (result === httpUnavailable) { hideChat(); return; }
            if (!result || !Number.isSafeInteger(result.seq) || result.seq < 1 || result.seq > 64 ||
                result.author !== 'buyer' || result.text !== message.body.text) throw new Error('invalid reply');
            pending = null;
            var draft = input.value.trim();
            if (draftRevision === message.draftRevision && draft === message.body.text) {
                input.value = '';
                draft = '';
            }
            say(draft ? 'sentDraft' : 'sent');
            // A reply may have arrived just before our own message. Only
            // the ordered GET, never the POST response, advances the cursor.
            read();
        }).catch(function () { if (available && current()) say('retryMessage'); }).then(scheduleRead);
    });
    request('availability', 'HEAD').then(function (reply) {
        if (!current() || reply.status !== 204 || reply.headers.get('X-Huetix-Checkout-Support') !== 'web-v1') return;
        available = true;
        paint();
        entry.hidden = false;
        entry.style.display = '';
    }).catch(function () { /* checkout stays unchanged when support is absent */ });
}
