// Synthetic in-memory HTTP capture from the ordinary mounted Gin buyer router.
import assert from 'node:assert/strict';
import {execFileSync} from 'node:child_process';
import {createHash} from 'node:crypto';
import {readFile} from 'node:fs/promises';
import {fileURLToPath, pathToFileURL} from 'node:url';

const {chromium} = await import(pathToFileURL(process.env.HUETIX_CHECKOUT_PLAYWRIGHT_PATH).href);
const capture = JSON.parse(await readFile(process.argv[2], 'utf8'));
assert.equal(capture.Profile, 'off');
assert.deepEqual(capture.Pages, {});
const data = capture.OrdinaryInfo.data;
const origin = 'https://pay.example.org';
let activeTrade = data.trade_id;
let pathname = '/pay/checkout/' + activeTrade;
let html = capture.OrdinaryPage;
const policy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'";
assert.equal(Object.keys(capture.Assets).length, 4);
for (const [url, body] of Object.entries(capture.Assets)) {
    assert.equal(url.split('/')[3], createHash('sha256').update(body).digest('hex'));
}

const browser = await chromium.launch({
    executablePath: process.env.HUETIX_CHECKOUT_CHROMIUM,
    args: ['--no-proxy-server', '--disable-background-networking', '--host-resolver-rules=MAP * ~NOTFOUND'],
});
try {
    const page = await browser.newPage({locale: 'ru-RU', serviceWorkers: 'block', viewport: {width: 320, height: 825}});
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => {if (message.type() === 'error' && !message.text().includes('404')) errors.push(message.text());});
    await page.clock.install({time: new Date((capture.Time + 2) * 1000)});
    await page.addInitScript(() => {
        globalThis.copied = [];
        Object.defineProperty(navigator, 'clipboard', {value: {writeText: async text => copied.push(text)}});
    });
    let result = capture.OrdinaryInfo, reads = 0;
    await page.route('**/*', async route => {
        const {origin: host, pathname: path, search} = new URL(route.request().url());
        if (host === origin && !search) {
            if (path === pathname && route.request().method() === 'GET') {
                return route.fulfill({contentType: 'text/html', body: html, headers: {'Content-Security-Policy': policy}});
            }
            if (Object.hasOwn(capture.Assets, path) && route.request().method() === 'GET') {
                return route.fulfill({contentType: path.endsWith('.css') ? 'text/css' : 'text/javascript', body: capture.Assets[path]});
            }
            if (path === '/api/v1/pay/info' && route.request().method() === 'POST') {
                assert.deepEqual(route.request().postDataJSON(), {trade_id: activeTrade});
                reads++;
                return route.fulfill({json: result});
            }
            if (path === pathname + '/support/availability' && route.request().method() === 'HEAD') {
                return route.fulfill({status: 404});
            }
        }
        errors.push(route.request().method() + ' ' + path);
        return route.abort();
    });
    const state = value => page.locator('#payment[data-state="' + value + '"]').waitFor();
    await page.goto(origin + pathname);
    await state('waiting');
    assert.equal(await page.locator('#amount').textContent(), '12.31 USDT');
    assert.equal(await page.locator('#address').textContent(), data.token);
    assert.ok(await page.locator('#qr svg').isVisible());
    const qrBitmap = await page.locator('#qr svg').evaluate(svg => {
        const size = svg.viewBox.baseVal.width;
        const canvas = document.createElement('canvas');
        canvas.width = canvas.height = 240;
        const ctx = canvas.getContext('2d');
        ctx.fillStyle = 'white';
        ctx.fillRect(0, 0, 240, 240);
        const scale = Math.floor(240 / size);
        ctx.scale(scale, scale);
        ctx.fillStyle = 'black';
        ctx.fill(new Path2D(svg.querySelector('path').getAttribute('d')));
        const pixels = ctx.getImageData(0, 0, 240, 240).data;
        const image = [];
        for (let i = 0; i < pixels.length; i += 4) image.push(pixels[i]);
        return image;
    });
    const expectedQR = 'ethereum:0x55d398326f99059ff775485246999027b3197955@56/transfer?address=' + data.token + '&uint256=' + data.actual_amount_raw;
    const decodedQR = execFileSync('python3', ['-I', '-B', fileURLToPath(new URL('./testdata/qr.py', import.meta.url)), String(expectedQR.length)],
        {input: Buffer.from(qrBitmap), encoding: 'utf8'});
    assert.equal(decodedQR.trim(), expectedQR);

    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await page.locator('#copy-amount').click();
    await page.locator('#copy-address').click();
    assert.deepEqual(await page.evaluate(() => copied), ['12.31', data.token]);

    for (const mismatched of [
        {...data, trade_id: 'HUIREGTEST10000001'},
        {...data, trade_type: 'bitcoin.btc'},
        {...data, token: '0x' + '2'.repeat(40)},
        {...data, actual_amount_raw: '12300000000000000000'},
    ]) {
        result = {status_code: 200, data: mismatched};
        const before = reads;
        await page.clock.runFor(5100);
        await state('unverified');
        assert.ok(reads > before);
        assert.equal(await page.locator('#qr svg').count(), 0);
        assert.equal(await page.locator('#copy-amount').isVisible(), false);
    }
    // A deadline closes payment. A matching late Paid update remains readable.
    result = capture.OrdinaryInfo;
    await page.clock.setSystemTime(new Date((capture.Time + 1201) * 1000));
    await page.clock.runFor(5100);
    await state('expired');
    assert.match(await page.locator('#status').textContent(), /продолжаем проверять сеть/);
    result = {status_code: 200, data: {...data, status: 2}};
    await page.locator('#retry').click();
    await state('paid');
    const before = reads;
    await page.clock.runFor(31000);
    assert.equal(reads, before);
    function terms(info) {
        // Reuse the mounted shell and its actual modules. Only the saved
        // public projection and polling replies are synthetic for each rail.
        activeTrade = info.trade_id;
        pathname = '/pay/checkout/' + activeTrade;
        const escaped = JSON.stringify(info).replaceAll('&', '&amp;').replaceAll('"', '&#34;').replaceAll('<', '&lt;');
        html = capture.OrdinaryPage.replace(/data-saved="[^"]*"/, 'data-saved="' + escaped + '"');
        result = {status_code: 200, data: info};
    }

    const padded = {
        ...data, trade_id: 'HXEXACTDECIMAL0001', actual_amount: '12.31000000000000000100',
        actual_amount_raw: '12310000000000000001',
    };
    terms(padded);
    await page.clock.setSystemTime(new Date((capture.Time + 2) * 1000));
    await page.goto(origin + pathname);
    await state('waiting');
    assert.equal(await page.locator('#amount').textContent(), padded.actual_amount + ' USDT');
    await page.locator('#copy-amount').click();
    assert.equal(await page.evaluate(() => copied.at(-1)), padded.actual_amount);
    result = {status_code: 200, data: {...padded, confirmation_state: 'confirming'}};
    await page.locator('#retry').click();
    await state('confirming');
    result = {status_code: 200, data: padded};
    await page.reload();
    await state('unverified');
    assert.equal(await page.locator('#qr svg').count(), 0);

    const tonOwner = 'UQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA';
    const ton = {...data, trade_id: 'HXEXACTDECIMAL0002', trade_type: 'usdt.ton',
        network: {network: 'ton', crypto: 'USDT', name: 'USDT (TON)'}, token: tonOwner,
        actual_amount: '1.000000000', actual_amount_raw: '1000000', memo: '12345678', memo_required: true,
        payment_uri: 'ton://transfer/' + tonOwner + '?jetton=EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs&amount=1000000&text=12345678'};
    terms(ton);
    await page.goto(origin + pathname);
    await state('waiting');
    assert.equal(await page.locator('#amount').textContent(), '1.000000000 USDT');
    assert.equal(await page.locator('#memo').textContent(), '12345678');

    const inexact = {...ton, trade_id: 'HXEXACTDECIMAL0003', actual_amount: '1.000000001'};
    terms(inexact);
    await page.goto(origin + pathname);
    await state('unverified');
    assert.equal(await page.locator('#qr svg').count(), 0);

    for (const [index, [method, network, address]] of [
        ['bitcoin.btc', 'bitcoin:main', 'bc1qv0338pkrh9hjke6z0vh8eukmwtzu67l5cx796q'],
        ['litecoin.ltc', 'litecoin:main', 'ltc1qv0338pkrh9hjke6z0vh8eukmwtzu67l5wc796q'],
        ['bitcoin.btc', 'bitcoin:regtest', 'bcrt1qv0338pkrh9hjke6z0vh8eukmwtzu67l5ecv877'],
    ].entries()) {
        const coin = method === 'bitcoin.btc' ? 'BTC' : 'LTC';
        const invoice = {...data, trade_id: 'HXBLOCKWINDOW0000' + index, trade_type: method, network,
            token: address, actual_amount: '0.00000500', actual_amount_raw: '500',
            last_eligible_height: 122, checked_height: 121, required_confirmations: 2, confirmations: 0, issue: ''};
        terms(invoice);
        // Exceed the saved wall estimate before opening this block-based invoice.
        await page.clock.setSystemTime(new Date((capture.Time + 1201) * 1000));
        await page.goto(origin + pathname);
        await state('waiting');
        assert.ok(await page.locator('#qr svg').isVisible());
        await page.clock.runFor(5100);
        await state('waiting');
        await page.locator('#copy-amount').click();
        assert.equal(await page.evaluate(() => copied.at(-1)), '0.00000500');
        assert.equal(await page.locator('#amount').textContent(), '0.00000500 ' + coin);

        result = {status_code: 200, data: {...invoice, issue: 'source_unavailable'}};
        await page.locator('#retry').click();
        await state('unverified');
        result = {status_code: 200, data: invoice};
        await page.locator('#retry').click();
        await state('waiting');

        result = {status_code: 200, data: {...invoice, issue: 'ambiguous'}};
        await page.locator('#retry').click();
        await state('review');
        result = {status_code: 200, data: invoice};
        await page.reload();
        await state('unverified');
        assert.equal(await page.locator('#qr svg').count(), 0);

        result = {status_code: 200, data: {...invoice, status: 3, checked_height: 122}};
        await page.locator('#retry').click();
        await state('expired');
        assert.equal(await page.locator('#qr svg').count(), 0);
        result = {status_code: 200, data: invoice};
        await page.reload();
        await state('expired');

        const paid = {...invoice, status: 2, checked_height: 123, confirmations: 2};
        result = {status_code: 200, data: paid};
        await page.locator('#retry').click();
        await state('paid');
        for (const issue of ['reorg', 'source_unavailable']) {
            result = {status_code: 200, data: {...paid, issue, confirmations: 0}};
            await page.clock.runFor(31000);
            await state('paidReview');
            assert.match(await page.locator('#status').textContent(), /Платёж записан.*Не платите повторно/);
            assert.equal(await page.locator('#qr svg').count(), 0);
            result = {status_code: 200, data: paid};
            await page.locator('#retry').click();
            await state('paid');
        }
    }

    const bnb = {...data, trade_id: 'HXRECEIPTTEST00001', trade_type: 'bsc.bnb',
        network: {network: 'bsc', crypto: 'BNB', name: 'BNB (BSC)'}, actual_amount: '0.00001667',
        actual_amount_raw: '16670000000000'};
    terms(bnb);
    await page.clock.setSystemTime(new Date((capture.Time + 2) * 1000));
    await page.goto(origin + pathname);
    await state('waiting');
    assert.ok(await page.locator('#qr svg').isVisible());
    assert.ok(await page.locator('#bnb-warning').isVisible());
    assert.match(await page.locator('#bnb-warning').textContent(), /с другого адреса, без данных.*ровно 21\s000.*не отправляйте BNB/);
    await page.locator('#sent').click();
    await state('confirming');
    result = {status_code: 200, data: {...bnb, status: 3}};
    await page.locator('#retry').click();
    await state('expired');
    assert.equal(await page.locator('#qr svg').count(), 0);

    for (const [index, [method, coin, decimals, contract]] of [
        ['ethereum.eth', 'ETH', 18, null],
        ['usdt.erc20', 'USDT', 6, '0xdac17f958d2ee523a2206206994597c13d831ec7'],
        ['usdc.erc20', 'USDC', 6, '0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48'],
    ].entries()) {
        const invoice = {...data, trade_id: 'HXRECEIPTTEST0001' + index, trade_type: method,
            network: 'ethereum-mainnet', chain_id: 1, crypto: coin, decimals, token_contract: contract,
            actual_amount: '0.11', actual_amount_raw: '11' + '0'.repeat(decimals - 2), payment_contract: 'ethereum-amount-v1'};
        if (method === 'ethereum.eth') invoice.ethereum_native_payment_profile = 'eip7702-direct-v1';
        terms(invoice);
        await page.goto(origin + pathname);
        await state('waiting');
        const paid = {...invoice, status: 2, tx_hash: '0x' + 'f'.repeat(64)};
        paid.trade_url = 'https://etherscan.io/tx/' + paid.tx_hash;
        const malformed = [
            {...invoice, status: 2},
            {...paid, trade_url: 'https://etherscan.invalid/tx/' + paid.tx_hash},
            {...paid, tx_hash: '0x' + 'g'.repeat(64)},
            {...paid, token: '0x' + '2'.repeat(40)},
            {...paid, status: 1},
        ];
        for (const data of malformed) {
            result = {status_code: 200, data};
            const before = reads;
            await Promise.all([
                page.waitForResponse(origin + '/api/v1/pay/info'),
                page.locator('#retry').click(),
            ]);
            await state('unverified');
            assert.ok(reads > before);
            assert.equal(await page.locator('#qr svg').count(), 0);
            assert.equal(await page.locator('#receipt-link').getAttribute('href'), null);
        }
        if (method === 'usdc.erc20') {
            result = {status_code: 200, data: {...invoice, ethereum_observation_held: true}};
            await page.locator('#retry').click();
            await state('unverified');
            await page.waitForFunction(() => Boolean(history.state?.huetixCheckoutUsdcObservationHeld));
            // Omission is a nullable watcher result. Only an explicit false
            // may make this exact, still-open order payable again.
            result = {status_code: 200, data: invoice};
            await Promise.all([page.waitForResponse(origin + '/api/v1/pay/info'), page.reload()]);
            await state('unverified');
            assert.equal(await page.evaluate(() => history.state?.huetixCheckoutUsdcObservationHeld), invoice.trade_id);
            assert.equal(await page.locator('#qr svg').count(), 0);
            result = {status_code: 200, data: {...invoice, ethereum_observation_held: false}};
            await page.locator('#retry').click();
            await state('waiting');
            result = {status_code: 200, data: {...invoice, ethereum_observation_held: true}};
            await page.locator('#retry').click();
            await state('unverified');
            await page.waitForFunction(() => Boolean(history.state?.huetixCheckoutUsdcObservationHeld));
        }
        if (method !== 'usdt.erc20') {
            const hint = method === 'ethereum.eth' ? 'network_confirmed' : 'confirming';
            const late = {...invoice, status: 3, confirmation_state: hint};
            result = {status_code: 200, data: late};
            await page.locator('#retry').click();
            await state('confirming');
            assert.equal(await page.locator('#qr svg').count(), 0);
            result = {status_code: 200, data: {...invoice, status: 3}};
            await page.locator('#retry').click();
            await state('expired');
            result = {status_code: 200, data: late};
            await page.locator('#retry').click();
            await state('confirming');
        }
        result = {status_code: 200, data: paid};
        await page.locator('#retry').click();
        await state('paid');
        assert.equal(await page.locator('#receipt-link').getAttribute('href'), paid.trade_url);
        assert.ok(await page.locator('#receipt-link').isVisible());
    }
    const tron = {...data, trade_id: 'HXLATECONFIRM00001', trade_type: 'usdt.trc20', network: 'tron-mainnet',
        chain_id: null, token: 'TF17BgPaZYbz8oxbjhriubPDsA7ArKoLX3', actual_amount: '0.11', actual_amount_raw: '110000'};
    terms(tron);
    await page.goto(origin + pathname);
    await state('waiting');
    result = {status_code: 200, data: {...tron, status: 3, confirmation_state: 'confirming'}};
    await page.locator('#retry').click();
    await state('confirming');
    assert.equal(await page.locator('#qr svg').count(), 0);
    result = {status_code: 200, data: {...tron, status: 3}};
    await page.locator('#retry').click();
    await state('expired');
    result = {status_code: 200, data: {...tron, status: 2}};
    await page.locator('#retry').click();
    await state('paid');
    assert.deepEqual(errors, []);
    console.log('PASS mounted ordinary checkout, narrow viewport, QR and copying, mismatched terms, exact padded BSC/TON amounts, reload hold, UTXO cutoff and review, BNB gas guidance, USDC holds, authoritative expiry, late TRON/Ethereum confirmation and Ethereum receipts');
} finally {
    await browser.close();
}
