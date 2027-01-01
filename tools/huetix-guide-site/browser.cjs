const assert = require('node:assert/strict');
const { existsSync, statSync } = require('node:fs');
const { join, resolve } = require('node:path');
const { chromium } = require('playwright');
const { languages, topics } = require('../../backend/gateway/ownerweb/guide/guide.js');

assert.equal(process.argv.length, 3, 'Pass the exported site directory.');
const output = resolve(process.argv[2]);
const base = 'https://guide.example.org/documentation/';
const folders = { ru: 'ru/', en: '', 'zh-Hans': 'zh/' };
const home = { ru: 'Знакомство', en: 'Meet Huetix', 'zh-Hans': '认识 Huetix' };
const policy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'";

async function check(browser, width, lang) {
  const locale = {ru:width === 390 ? 'en-KZ' : 'en-US', en:'en-US', 'zh-Hans':'zh-CN'}[lang];
  const timezoneId = lang === 'ru' && width === 1440 ? 'Europe/Moscow' : 'UTC';
  const context = await browser.newContext({
    locale, timezoneId, viewport: { width, height: 900 }, colorScheme: 'light', serviceWorkers: 'block',
  });
  const page = await context.newPage();
  const errors = [];
  const pathFor = slug => new URL(folders[lang] + (slug === 'overview' ? '' : slug + '/'), base).href;
  page.setDefaultTimeout(6500);
  page.on('pageerror', error => errors.push(error.message));
  page.on('console', message => {
    if (message.type() === 'error') errors.push(message.text());
  });
  await context.route('**/*', route => {
    const url = route.request().url();
    if (!url.startsWith(base)) {
      errors.push('Unexpected network request ' + url);
      return route.abort();
    }
    let pathname = new URL(url).pathname.slice('/documentation/'.length);
    if (pathname.endsWith('/') || !pathname) pathname += 'index.html';
    const path = join(output, pathname);
    if (!path.startsWith(output + '/') || !existsSync(path) || !statSync(path).isFile()) {
      errors.push('Missing asset ' + pathname);
      return route.fulfill({status: 404});
    }
    return route.fulfill({path, headers: {'content-security-policy': policy}});
  });
  try {
    await page.goto(base);
    await page.waitForURL(pathFor('overview'));
    await page.locator('.language-trigger').waitFor();
    await page.evaluate(() => document.fonts.ready);
    assert.equal(await page.locator('html').getAttribute('lang'), lang);
    assert.equal((await page.locator('#topics a[aria-current]').textContent()).trim(), home[lang]);
    assert.equal(await page.locator('h1').textContent(), 'Huetix');
    assert.match(await page.locator('.warning').textContent(), /0\.0\.1/);
    assert.equal(await page.locator('#topics a').count(), topics.length);
    const expectedLinks = {
      ru: ['Сайт Huetix', 'GitHub', 'Открыть демо', 'Документация'],
      en: ['Huetix website', 'GitHub', 'Open demo', 'Documentation'],
      'zh-Hans': ['Huetix 官网', 'GitHub', '打开演示', '使用文档'],
    };
    const links = await page.locator('.resources a').evaluateAll(anchors =>
      anchors.map(a => [a.href, a.textContent.trim()]));
    assert.deepEqual(links, [
      'https://smisla.net/huetix/', 'https://github.com/smisla-net/huetix', 'https://demo.huetix.smisla.net/', pathFor('overview'),
    ].map((href, i) => [href, expectedLinks[lang][i]]));
    const legal = page.locator('.guide-credit details.huetix-license');
    await legal.locator('summary').click();
    const licenseNotice = await legal.locator('p:visible').innerText();
    for (const word of ['© BEpusdt', '2026–2027', 'Huetix', 'GNU GPLv3', 'LICENSE']) assert.ok(licenseNotice.includes(word));
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await legal.locator('summary').click();
    assert.equal(await page.locator('.guide-credit a').getAttribute('href'), 'https://smisla.net/');
    assert.equal(await page.locator('.guide-credit a').textContent(), {
      ru: 'Проект студии смысла.нет', en: 'A project by smisla.net studio', 'zh-Hans': 'smisla.net 工作室出品',
    }[lang]);
    const geometry = await page.evaluate(() => {
      const header = document.querySelector('.topbar').getBoundingClientRect();
      const article = document.querySelector('main').getBoundingClientRect();
      return {header: header.height, left: article.left, scroll: document.documentElement.scrollWidth};
    });
    assert.equal(geometry.header, width <= 700 ? 64 : 76);
    const referenceLeft = {390: 20, 1440: 387.34375};
    assert.ok(Math.abs(geometry.left - referenceLeft[width]) < 1, 'article aligns with the reference shell');
    assert.equal(geometry.scroll, width);
    if (lang === 'ru' && process.env.OUT) await page.screenshot({path: join(process.env.OUT, 'public-overview-' + width + '.png')});

    const languageButton = page.locator('.language-trigger');
    await languageButton.focus();
    await page.keyboard.press('Enter');
    const menu = page.getByRole('menu');
    await menu.waitFor();
    assert.equal(await menu.getByRole('menuitem').count(), 3);
    const bounds = await menu.boundingBox();
    assert.ok(bounds.x >= 0 && bounds.x + bounds.width <= width + 1);
    if (lang === 'ru' && process.env.OUT) await page.screenshot({path: join(process.env.OUT, 'public-language-' + width + '.png')});
    await page.keyboard.press('Home');
    await page.keyboard.press('ArrowDown');
    assert.equal(await menu.getByRole('menuitem').nth(1).evaluate(link => link === document.activeElement), true);
    await page.keyboard.press('Escape');
    await menu.waitFor({state: 'hidden'});
    await page.locator('.language-trigger:focus').waitFor();
    assert.equal(await languageButton.evaluate(button => button === document.activeElement), true);

    if (width < 1000) {
      await page.locator('#browse').click();
      const drawer = page.locator('#mobile-nav');
      await drawer.waitFor();
      assert.equal(await drawer.locator('#topics a').count(), topics.length);
      if (lang === 'ru' && process.env.OUT) await page.screenshot({path: join(process.env.OUT, 'public-navigation-' + width + '.png')});
      await page.keyboard.press('Escape');
      await drawer.waitFor({state: 'hidden'});
      await page.locator('#rail #topics').waitFor({state: 'attached'});
      assert.equal(await page.locator('#rail #topics').count(), 1);
    }

    await page.goto(base + '#' + lang + '/orders/step-4');
    await page.waitForURL(pathFor('orders') + '#step-4');
    assert.equal(await page.locator('h2:target').getAttribute('id'), 'step-4');
    await page.locator('.language-trigger').click();
    const alternate = lang === 'en' ? 'ru' : 'en';
    await page.locator('[role=menu] a[lang="' + alternate + '"]').click();
    await page.waitForURL(base + folders[alternate] + 'orders/#step-4');
    assert.equal(await page.locator('html').getAttribute('lang'), alternate);
    await page.goto(base);
    await page.waitForURL(base + folders[alternate]);
    assert.equal(await page.locator('html').getAttribute('lang'), alternate);
    await page.goto(base + '#' + lang + '/missing/step-4');
    await page.waitForURL(pathFor('overview') + (lang === 'en' ? '?lang=en' : ''));
    assert.equal(await page.locator('html').getAttribute('lang'), lang);
    await page.goto(base + '#' + lang + '/orders/step-99');
    await page.waitForURL(pathFor('orders'));
    await page.goto(base + folders[alternate]);
    await page.locator('.language-trigger').click();
    await page.locator('[role=menu] a[lang="' + lang + '"]').click();
    await page.waitForURL(pathFor('overview'));
    await page.goto(base);
    await page.waitForURL(pathFor('overview'));
    await page.locator('.search-trigger').waitFor();
    const indexLoad = page.waitForRequest(request =>
      request.url() === base + 'search/search_index.js' && request.resourceType() === 'script');
    await page.keyboard.press('/');
    await indexLoad;
    const input = page.getByRole('combobox');
    await input.fill('eth_getBlockTransactionCountByHash');
    const result = page.getByRole('option').filter({has: page.locator('svg')}).first();
    await page.waitForFunction(url => document.querySelector('[role=option]')?.href === url,
      pathFor('networks') + '#step-9');
    assert.equal(await result.getAttribute('href'), pathFor('networks') + '#step-9');
    await input.fill('QR');
    await page.waitForFunction(url => document.querySelector('[role=option]')?.href === url,
      pathFor('orders') + '#step-4');
    assert.equal(await result.getAttribute('href'), pathFor('orders') + '#step-4');
    if (lang === 'ru' && process.env.OUT) await page.screenshot({path: join(process.env.OUT, 'public-search-' + width + '.png')});
    await input.press('Enter');
    await page.waitForURL(pathFor('orders') + '#step-4');
    if (width <= 1339) {
      await page.locator('.mobile-index summary').click();
      await page.locator('.mobile-index a').first().click();
      assert.equal(await page.locator('.mobile-index').getAttribute('open'), null);
    }
    await page.locator('#tools button').last().click();
    assert.equal(await page.locator('html').getAttribute('class'), 'dark');
    await page.goto(pathFor('install'));
    assert.equal(await page.locator('html').getAttribute('class'), 'dark');
    const code = page.locator('.highlight pre code').first();
    assert.match(await code.textContent(), /docker compose exec -T gateway huetix-recovery/);
    await page.locator('.highlight button').first().waitFor();
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width);
    if (lang !== 'en') {
      await context.addInitScript(() => {
        Object.defineProperty(window, 'localStorage', {get() { throw new DOMException('Disabled', 'SecurityError') }});
      });
      await page.goto(pathFor('overview'));
      await page.locator('.language-trigger').click();
      await page.locator('[role=menu] a[lang=en]').click();
      await page.waitForURL(base + '?lang=en');
      await page.reload();
      await page.locator('.language-trigger').waitFor();
      assert.equal(await page.locator('html').getAttribute('lang'), 'en');
    }
    assert.deepEqual(errors, []);
    console.log('PASS', width, lang, 'public home, keyboard, search, drawers, legacy anchors, themes and CSP');
  } finally {
    await context.close();
  }
}

(async () => {
  const browser = await chromium.launch({headless: true, executablePath: process.env.CHROMIUM_PATH});
  try {
    for (const width of [390, 1440]) {
      for (const lang of languages) await check(browser, width, lang);
    }
    const offline = await browser.newContext({javaScriptEnabled: false});
    try {
      const page = await offline.newPage();
      await page.goto('file://' + join(output, 'ru/install/index.html'));
      assert.ok(await page.locator('#topics a[aria-current]').isVisible());
      assert.ok(await page.getByRole('heading', {level: 1}).isVisible());
    } finally {
      await offline.close();
    }
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
