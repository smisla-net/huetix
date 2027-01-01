import assert from 'node:assert/strict';
import { webcrypto } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import vm from 'node:vm';

const source = await readFile(new URL('../backend/gateway/orderhttp/compatible/chat.mjs', import.meta.url), 'utf8');
const html = await readFile(new URL('../backend/gateway/orderhttp/compatible/checkout.html', import.meta.url), 'utf8');
const id = 'Abc123Abc123Abc123';
const task = '/pay/checkout/' + id;

class Element {
    constructor() {
        this.hidden = false;
        this.style = {};
        this.dataset = {};
        this.value = '';
        this.children = [];
        this.textContent = '';
        this.events = new Map();
        this.attrs = new Map();
    }
    getAttribute(key) { return this.attrs.get(key) ?? null; }
    setAttribute(key, value) { this.attrs.set(key, String(value)); }
    addEventListener(type, fn) { this.events.set(type, fn); }
    event(type, fields = {}) { this.events.get(type)?.({ preventDefault() {}, ...fields }); }
    appendChild(node) { this.children.push(node); }
    querySelectorAll() { return []; }
    focus() {}
    showModal() { this.open = true; }
    close() { this.open = false; this.event('close'); }
}

const flush = () => new Promise(resolve => setImmediate(resolve));
const reply = (status, json, version) => ({ status, ok: status >= 200 && status < 300,
    headers: { get: key => key === 'X-Huetix-Checkout-Support' ? version : null },
    json: async () => json,
});

function setup(fetcher, pathname = task, crypto = webcrypto, language = 'en') {
    const ids = Object.fromEntries(Array.from(html.matchAll(/id="(checkoutChat\w+|simpleCheckoutChatEntry)"/g), m => [m[1], new Element()]));
    ids.simpleCheckoutChatEntry.hidden = true;
    ids.simpleCheckoutChatEntry.style.display = 'none';
    ids.checkoutChatForm.hidden = true;
    const document = new Element();
    document.body = new Element();
    document.documentElement = new Element();
    document.body.setAttribute('data-checkout-trade-binding', 'exact-v2');
    document.body.setAttribute('data-checkout-profile', 'gateway');
    document.getElementById = name => ids[name];
    document.createElement = () => new Element();
    const calls = [];
    const timers = new Map();
    let next = 0;
    const set = (fn, ms) => { timers.set(++next, { fn, ms }); return next; };
    const clear = handle => timers.delete(handle);
    const sandbox = Object.assign(new Element(), {
        isSecureContext: true, crypto, location: { pathname }, navigator: { language: 'en-US' },
        document, TextEncoder, AbortController, btoa,
        fetch: async (url, opts) => {
            const call = { url, opts, data: opts.body ? JSON.parse(opts.body) : null };
            calls.push(call);
            return fetcher(call);
        },
        setTimeout: set, clearTimeout: clear, setInterval: set, clearInterval: clear,
    });
    sandbox.window = sandbox;
    vm.runInNewContext(source.replace('export function', 'function') + '\nofferCheckoutChat(' + JSON.stringify(id) + ',' + JSON.stringify(language) + ');', sandbox);
    return {ids, calls, document, timers, windowUI: sandbox};
}

test('absence, invalid availability marker and alternate URL keep the buyer chat silent', async () => {
    assert.match(html, /id="simpleCheckoutChatEntry"[^>]*\bhidden/);
    for (const initial of [reply(404), reply(204, null, 'wrong')]) {
        const h = setup(() => initial);
        await flush();
        assert.equal(h.ids.simpleCheckoutChatEntry.hidden, true);
        assert.equal(h.calls.length, 1);
        assert.equal(h.calls[0].opts.credentials, 'omit');
        h.ids.checkoutChatTrigger.event('click');
        assert.equal(h.calls.length, 1);
        assert.equal(h.ids.checkoutChatDialog.open, undefined);
    }
    const bad = setup(() => reply(204, null, 'web-v1'), task + '/');
    await flush();
    assert.equal(bad.calls.length, 0);
});

test('a Basic challenge retries only the exact availability probe once under its original deadline', async () => {
    const challenge = value => ({ status: 401, headers: {
        get: key => key === 'WWW-Authenticate' ? value : null,
    } });
    for (const [second, visible] of [[reply(204, null, 'web-v1'), true], [reply(204), false],
        [challenge('Basic realm="private"'), false], [reply(403), false]]) {
        const h = setup(({ opts }) => opts.credentials === 'omit' ? challenge('basic realm="private"') : second);
        await flush();
        assert.equal(h.ids.simpleCheckoutChatEntry.hidden, !visible);
        assert.deepEqual(h.calls.map(c => c.opts.credentials), ['omit', 'same-origin']);
        for (const { url, opts, data } of h.calls) {
            assert.equal(url, task + '/support/availability');
            assert.equal(opts.method, 'HEAD');
            assert.equal(opts.mode, 'same-origin');
            assert.equal(opts.redirect, 'error');
            assert.equal(opts.cache, 'no-store');
            assert.equal(opts.referrerPolicy, 'no-referrer');
            assert.equal(opts.signal, h.calls[0].opts.signal);
            assert.equal(data, null);
        }
    }
    for (const value of [null, 'Bearer', 'BasicOther realm="private"']) {
        const h = setup(() => challenge(value));
        await flush();
        assert.equal(h.calls.length, 1);
        assert.equal(h.ids.simpleCheckoutChatEntry.hidden, true);
    }
});

test('buyer explicitly starts, retries the same message, and sees ordered plain-text replies', async () => {
    const typed = '<strong>Buyer text</strong>';
    let sent = 0;
    let revoked = false;
    const h = setup(({ url, opts }) => {
        assert.ok(url.startsWith(task + '/support/'));
        assert.equal(opts.mode, 'same-origin');
        assert.equal(opts.redirect, 'error');
        assert.equal(opts.referrerPolicy, 'no-referrer');
        if (opts.method === 'HEAD') return reply(204, null, 'web-v1');
        if (url.endsWith('/open')) return reply(201, { opened: true });
        if (opts.method === 'POST') {
            if (++sent === 1) return reply(503);
            return reply(200, { seq: 2, author: 'buyer', text: typed });
        }
        if (revoked) return reply(404);
        assert.ok(url.endsWith('after=0'), 'POST response must never jump the read cursor');
        return reply(200, { messages: sent < 2 ? [] : [
            { seq: 1, author: 'support', text: 'Earlier reply' }, { seq: 2, author: 'buyer', text: typed }
        ] });
    });
    await flush();
    const { ids } = h;
    assert.equal(ids.simpleCheckoutChatEntry.hidden, false);
    ids.checkoutChatTrigger.event('click');
    assert.equal(h.calls.length, 1, 'showing consent must not create a ticket');
    ids.checkoutChatStart.event('click');
    await flush();
    assert.equal(h.calls[1].opts.method, 'POST');
    assert.equal(h.calls[1].data, null);
    assert.equal(ids.checkoutChatForm.hidden, false);

    ids.checkoutChatText.value = typed;
    ids.checkoutChatForm.event('submit');
    await flush();
    assert.match(ids.checkoutChatStatus.textContent, /try again/);
    assert.equal(ids.checkoutChatText.value, typed);
    ids.checkoutChatForm.event('submit');
    await flush();
    const sends = h.calls.filter(call => call.opts.method === 'POST' && call.data);
    assert.equal(sends.length, 2);
    assert.match(sends[0].data.request_key, /^[A-Za-z0-9_-]{22}$/);
    assert.deepEqual(sends[0].data, sends[1].data);
    assert.equal(ids.checkoutChatText.value, '');
    assert.equal(ids.checkoutChatMessages.children[0].children[1].textContent, 'Earlier reply');
    assert.equal(ids.checkoutChatMessages.children[1].children[1].textContent, typed);

    revoked = true;
    const nextPoll = [...h.timers.values()].find(t => t.ms === 15000);
    assert.ok(nextPoll);
    nextPoll.fn();
    await flush();
    assert.equal(ids.checkoutChatForm.hidden, true);
    assert.equal(ids.simpleCheckoutChatEntry.hidden, true);
    assert.match(ids.checkoutChatStatus.textContent, /no longer available/i);
});

test('visible support resumes its existing read cursor after reconnect or page restoration without resending', async () => {
    const reads = [];
    const h = setup(({ url, opts }) => {
        if (opts.method === 'HEAD') return reply(204, null, 'web-v1');
        if (url.endsWith('/open')) return reply(201, { opened: true });
        if (opts.method === 'POST') return reply(503);
        return new Promise(resolve => reads.push(resolve));
    });
    await flush();
    const { ids, document, windowUI } = h;
    const after = () => h.calls.filter(c => c.opts.method === 'GET').map(c => c.url.split('after=')[1]);
    const posts = () => h.calls.filter(c => c.opts.method === 'POST');
    windowUI.event('online');
    windowUI.event('pageshow', { persisted: true });
    assert.deepEqual(after(), []);
    assert.equal(posts().length, 0);

    ids.checkoutChatTrigger.event('click');
    ids.checkoutChatStart.event('click');
    await flush();
    assert.deepEqual(after(), ['0']);
    reads.shift()(reply(200, { messages: [{ seq: 1, author: 'support', text: 'First reply' }] }));
    await flush();
    document.hidden = true;
    document.event('visibilitychange');
    windowUI.event('online');
    assert.deepEqual(after(), ['0']);

    document.hidden = false;
    windowUI.event('online');
    windowUI.event('online');
    windowUI.event('pageshow', { persisted: true });
    assert.deepEqual(after(), ['0', '1'], 'only one ordered read while recovery is in flight');
    reads.shift()(reply(200, { messages: [{ seq: 2, author: 'support', text: 'New reply' }] }));
    await flush();
    assert.equal(ids.checkoutChatMessages.children[1].children[1].textContent, 'New reply');

    windowUI.event('pagehide');
    assert.ok(![...h.timers.values()].some(t => t.ms === 15000));
    windowUI.event('pageshow', { persisted: false });
    assert.deepEqual(after(), ['0', '1']);
    windowUI.event('pageshow', { persisted: true });
    assert.deepEqual(after(), ['0', '1', '2']);
    reads.shift()(reply(200, { messages: [] }));
    await flush();

    ids.checkoutChatText.value = 'Keep the pending draft.';
    ids.checkoutChatForm.event('submit');
    await flush();
    assert.equal(posts().length, 2, 'one explicit open plus the one attempted send');
    windowUI.event('online');
    windowUI.event('pageshow', { persisted: true });
    assert.deepEqual(after(), ['0', '1', '2']);
    assert.equal(posts().length, 2, 'recovery must not open or replay an ambiguous message');
    assert.equal(ids.checkoutChatText.value, 'Keep the pending draft.');
    ids.checkoutChatClose.event('click');
    windowUI.event('online');
    assert.deepEqual(after(), ['0', '1', '2']);
});

test('locally invalid characters never reserve a retry or send the original after correction', async () => {
    let keys = 0;
    const crypto = { getRandomValues(a) { keys++; return webcrypto.getRandomValues(a); } };
    const corrected = 'Первая строка 👩‍💻\nNormal second line';
    const h = setup(({ url, opts, data }) => {
        if (opts.method === 'HEAD') return reply(204, null, 'web-v1');
        if (url.endsWith('/open')) return reply(201, { opened: true });
        if (opts.method === 'GET') return reply(200, { messages: [] });
        assert.equal(data.text, corrected, 'a rejected draft must not become the original retry');
        return reply(200, { seq: 1, author: 'buyer', text: data.text });
    }, task, crypto);
    await flush();
    const { ids } = h;
    const text = ids.checkoutChatText, form = ids.checkoutChatForm, send = ids.checkoutChatSend;
    const posts = () => h.calls.filter(c => c.opts.method === 'POST' && c.data);
    ids.checkoutChatTrigger.event('click');
    ids.checkoutChatStart.event('click');
    await flush();
    const before = h.calls.length;
    for (const forbidden of ['\t', '\u0085', '\u202E', '\u2066', '\uD800']) {
        const draft = 'Part' + forbidden + 'of a draft';
        text.value = draft;
        text.event('input');
        form.event('submit');
        await flush();
        assert.equal(keys, 0);
        assert.equal(h.calls.length, before);
        assert.equal(posts().length, 0);
        assert.equal(text.value, draft);
        assert.equal(send.textContent, 'Send');
        assert.equal(send.formNoValidate, false);
        assert.match(ids.checkoutChatStatus.textContent, /control characters/);
    }
    assert.ok([...h.timers.values()].some(timer => timer.ms === 15000), 'the transcript stays on its read schedule');

    text.value = corrected;
    text.event('input');
    form.event('submit');
    await flush();
    assert.equal(keys, 1);
    assert.equal(posts().length, 1);
    assert.match(posts()[0].data.request_key, /^[A-Za-z0-9_-]{22}$/);
    assert.equal(posts()[0].data.text, corrected);
    assert.equal(text.value, '');
    assert.equal(send.textContent, 'Send');
});

test('an ambiguous send survives draft edits and polling; a separate submit sends the revised draft', async t => {
    assert.match(html, /<textarea id="checkoutChatText"[^>]*\brequired\b/);
    assert.match(html, /<button[^>]*\btype="submit" id="checkoutChatSend"/);
    for (const committed of [true, false]) {
        await t.test(committed ? 'committed before a broken ACK' : 'not committed', async () => {
            const original = 'Original message';
            const edited = 'A new draft, not a retry';
            const stored = new Map();
            let finishFirst;
            const first = new Promise(resolve => { finishFirst = resolve; });
            let writes = 0;
            const h = setup(({ url, opts, data }) => {
                if (opts.method === 'HEAD') return reply(204, null, 'web-v1');
                if (url.endsWith('/open')) return reply(201, { opened: true });
                if (opts.method === 'GET') {
                    const after = Number(url.split('?after=')[1]);
                    return reply(200, { messages: [...stored.values()].filter(m => m.seq > after) });
                }
                const save = () => {
                    const known = stored.get(data.request_key);
                    if (known) { assert.equal(known.text, data.text); return known; }
                    const row = { seq: stored.size + 1, author: 'buyer', text: data.text };
                    stored.set(data.request_key, row);
                    return row;
                };
                if (++writes === 1) {
                    if (committed) save();
                    return first;
                }
                return reply(200, save());
            });
            await flush();
            const { ids } = h;
            const field = ids.checkoutChatText, submit = ids.checkoutChatForm, send = ids.checkoutChatSend;
            const post = () => h.calls.filter(c => c.opts.method === 'POST' && c.data);
            const edit = text => { field.value = text; field.event('input'); };
            ids.checkoutChatTrigger.event('click');
            ids.checkoutChatStart.event('click');
            await flush();
            const queuedPoll = [...h.timers.values()].find(timer => timer.ms === 15000);
            assert.ok(queuedPoll);
            edit(' ' + original + ' ');
            submit.event('submit');
            edit(edited);
            submit.event('submit');
            assert.equal(post().length, 1, 'submit while active must not queue a write');
            if (committed) finishFirst({ ...reply(200), json: async () => { throw new Error('lost response body'); } });
            else finishFirst(reply(503));
            await flush();
            assert.equal(field.value, edited);
            assert.equal(send.textContent, 'Retry original');
            assert.equal(send.formNoValidate, true);
            assert.equal(stored.size, committed ? 1 : 0);
            assert.match(ids.checkoutChatStatus.textContent, /resend the original/);

            const readCount = h.calls.filter(c => c.opts.method === 'GET').length;
            assert.equal([...h.timers.values()].some(timer => timer.ms === 15000), false);
            queuedPoll.fn(); // A timer callback already queued before submit must not take over.
            h.document.event('visibilitychange');
            await flush();
            assert.equal(h.calls.filter(c => c.opts.method === 'GET').length, readCount);
            assert.equal(post().length, 1, 'background activity never resends or promotes a draft');
            assert.equal(send.textContent, 'Retry original', 'repaint preserves the pending retry mode');
            assert.equal(send.formNoValidate, true);
            assert.equal(send.disabled, false);

            if (committed) edit(''); // The existing native submit must also work with a cleared draft.
            submit.event('submit');
            assert.equal(post().length, 2);
            assert.deepEqual(post()[1].data, post()[0].data);
            assert.equal(post()[1].data.text, original);
            if (committed) edit(edited); // Edit while the retry ACK is in flight.
            await flush();
            assert.equal(stored.size, 1);
            assert.equal(field.value, edited);
            assert.equal(send.textContent, 'Send');
            assert.equal(send.formNoValidate, false);
            assert.match(ids.checkoutChatStatus.textContent, /send the edited draft as a new message/);
            assert.equal(post().length, 2, 'ACK must not send the edited draft');

            submit.event('submit');
            await flush();
            assert.equal(post().length, 3);
            assert.equal(post()[2].data.text, edited);
            assert.notEqual(post()[2].data.request_key, post()[0].data.request_key);
            assert.equal(stored.size, 2);
            assert.equal(field.value, '');
            assert.equal(ids.checkoutChatMessages.children.length, 2);
        });
    }
});

test('invalid HTTP success bodies do not acknowledge a send or masquerade as HTTP 404', async t => {
    const original = 'Retain this original';
    const edited = 'Retain the edited draft';
    const ack = seq => ({ seq, author: 'buyer', text: original });
    for (const [label, malformed, terminal] of [
        ['negative sequence', ack(-1), 200],
        ['zero sequence', ack(0), 200],
        ['out-of-range sequence', ack(65), 200],
        ['spoofed refusal', { unavailable: true }, 404],
    ]) {
        await t.test(label, async () => {
            let sends = 0;
            const h = setup(({ url, opts }) => {
                if (opts.method === 'HEAD') return reply(204, null, 'web-v1');
                if (url.endsWith('/open')) return reply(201, { opened: true });
                if (opts.method === 'GET') return reply(200, { messages: [] });
                return ++sends === 1 ? reply(200, malformed) : reply(terminal, ack(terminal === 200 ? 64 : 1));
            });
            await flush();
            const { ids } = h;
            const input = ids.checkoutChatText, form = ids.checkoutChatForm, send = ids.checkoutChatSend;
            const post = () => h.calls.filter(c => c.opts.method === 'POST' && c.data);
            const edit = text => { input.value = text; input.event('input'); };
            ids.checkoutChatTrigger.event('click');
            ids.checkoutChatStart.event('click');
            await flush();
            edit(original);
            form.event('submit');
            edit(edited);
            await flush();
            assert.equal(post().length, 1);
            assert.equal(input.value, edited);
            assert.equal(form.hidden, false, 'malformed JSON is not a privacy-preserving HTTP denial');
            assert.equal(send.textContent, 'Retry original');
            assert.equal(send.formNoValidate, true);

            form.event('submit');
            await flush();
            assert.deepEqual(post().map(c => c.data), [post()[0].data, post()[0].data]);
            assert.equal(post()[1].data.text, original);
            assert.equal(input.value, terminal === 404 ? '' : edited);
            assert.equal(form.hidden, terminal === 404);
            assert.equal(ids.simpleCheckoutChatEntry.hidden, terminal === 404);
            assert.equal(send.formNoValidate, false);
            if (terminal === 404) {
                form.event('submit');
                assert.equal(post().length, 2, 'actually denied chat cannot resume');
            }
        });
    }
});

test('deferred message reads disable Send without queuing a write and restore it after errors', async () => {
    const draft = 'Keep this message while replies load.';
    const reads = [];
    const h = setup(({ url, opts }) => {
        if (opts.method === 'HEAD') return reply(204, null, 'web-v1');
        if (url.endsWith('/open')) return reply(201, { opened: true });
        if (opts.method === 'POST') return reply(200, { seq: 1, author: 'buyer', text: draft });
        return new Promise(resolve => reads.push(resolve));
    });
    await flush();
    const { ids } = h;
    const send = ids.checkoutChatSend;
    const messages = ids.checkoutChatMessages;
    const writes = () => h.calls.filter(c => c.opts.method === 'POST' && c.data);
    assert.ok(!send.disabled, 'availability is not a message exchange');
    ids.checkoutChatTrigger.event('click');
    ids.checkoutChatStart.event('click');
    await flush();
    assert.equal(reads.length, 1);
    assert.equal(send.disabled, true);
    assert.equal(messages.getAttribute('aria-busy'), 'true');
    ids.checkoutChatText.value = draft;
    ids.checkoutChatForm.event('submit');
    assert.equal(writes().length, 0);
    assert.equal(ids.checkoutChatText.value, draft);

    reads.shift()(reply(503));
    await flush();
    assert.equal(send.disabled, false);
    assert.equal(messages.getAttribute('aria-busy'), 'false');
    assert.equal(ids.checkoutChatText.value, draft);
    assert.equal(writes().length, 0, 'a rejected click is never queued');

    ids.checkoutChatForm.event('submit');
    await flush();
    assert.equal(writes().length, 1);
    assert.equal(reads.length, 1);
    assert.equal(send.disabled, true, 'the post-send read must retain the disabled control');
    assert.equal(messages.getAttribute('aria-busy'), 'true');
    reads.shift()(reply(200, { messages: [] }));
    await flush();
    assert.equal(send.disabled, false);
    assert.equal(messages.getAttribute('aria-busy'), 'false');
    assert.equal(writes().length, 1);

    const poll = [...h.timers.values()].find(t => t.ms === 15000);
    assert.ok(poll);
    poll.fn();
    await flush();
    assert.equal(send.disabled, true);
    reads.shift()(reply(404));
    await flush();
    assert.equal(ids.checkoutChatForm.hidden, true);
    assert.equal(ids.simpleCheckoutChatEntry.hidden, true);
    assert.equal(messages.getAttribute('aria-busy'), 'false');
    assert.equal(writes().length, 1);
});

test('compatible checkout chat localizes its controls without opening a ticket', async () => {
    const h = setup(() => reply(204, null, 'web-v1'), task, webcrypto, 'ru');
    await flush();
    assert.equal(h.ids.simpleCheckoutChatEntry.hidden, false);
    assert.equal(h.ids.checkoutChatTrigger.textContent, 'Чат с поддержкой');
    assert.equal(h.ids.checkoutChatStart.textContent, 'Начать чат');
    assert.equal(h.calls.length, 1);
    assert.equal(h.calls[0].opts.method, 'HEAD');
});
