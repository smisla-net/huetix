import assert from 'node:assert/strict';
import {execFileSync, spawnSync} from 'node:child_process';
import {createHash} from 'node:crypto';
import {copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import test from 'node:test';
import {runInNewContext} from 'node:vm';

const root = new URL('../', import.meta.url);
const read = relative => readFileSync(new URL(relative, root));
const hash = bytes => createHash('sha256').update(bytes).digest('hex');

test('both frontend entry points share the public product version marker', () => {
  const document = {documentElement: {dataset: {}}};
  runInNewContext(read('src/product-version.ts').toString(), {document});
  assert.deepEqual(document.documentElement.dataset, {huetixVersion: '0.0.1'});
  for (const entry of ['src/main.tsx', 'src/checkout/main.tsx']) {
    assert.match(read(entry).toString(), /import '(?:\.\/|\.\.\/)product-version'/);
  }
});

test('the checkout seal and embed receipt bind the same public asset contract', t => {
  const work = mkdtempSync(join(tmpdir(), 'huetix-frontend-contract-'));
  t.after(() => rmSync(work, {recursive: true, force: true}));
  for (const dir of ['scripts', 'dist/assets', 'dist-buyer/assets']) mkdirSync(join(work, dir), {recursive: true});
  for (const file of ['package.json', 'package-lock.json', 'scripts/seal-buyer.mjs', 'scripts/seal-embedded-pair.mjs']) {
    copyFileSync(new URL(file, root), join(work, file));
  }
  const assets = ['entry-ABCD1234.js', 'view-ABCD1234.css'];
  const markup = path => `<script type="module" src="${path}/${assets[0]}"></script><link rel="stylesheet" href="${path}/${assets[1]}">`;
  for (const file of assets) writeFileSync(join(work, 'dist/assets', file), 'synthetic asset');
  writeFileSync(join(work, 'dist/owner-cookie.html'),
    '<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1">' + markup('/owner-cookie-assets/assets'));
  const buyerHTML = join(work, 'dist-buyer/buyer-checkout.html');
  writeFileSync(buyerHTML, markup('/checkout/official/assets/ui/assets') +
    '<body data-checkout-profile="gateway" data-checkout-ui="huetix-v1"><div id="root"></div></body>');
  writeFileSync(join(work, 'dist-buyer/assets', assets[0]), '"huetix-buyer-web-chat-v1"; "huetix-buyer-web-chat-lifecycle-v3";');
  writeFileSync(join(work, 'dist-buyer/assets', assets[1]), 'body{}');
  execFileSync(process.execPath, [join(work, 'scripts/seal-buyer.mjs')]);
  const manifest = JSON.parse(readFileSync(join(work, 'dist-buyer/manifest.json')));
  const html = readFileSync(buyerHTML);
  assert.equal(manifest.schema, 'huetix-buyer-v1');
  assert.equal(manifest.html_sha256, hash(html));
  assert.match(html.toString(), /data-checkout-support-client="web-v1" data-checkout-support-lifecycle-client="v3"/);
  const pin = hash(readFileSync(join(work, 'package-lock.json')));
  execFileSync(process.execPath, [join(work, 'scripts/seal-embedded-pair.mjs'), 'seal', pin]);
  assert.ok(readFileSync(join(work, 'embedded-assets.SHA256'), 'utf8').includes(`${hash(html)}  static/secure/simple-buyer/buyer-checkout.html\n`));

  // A validly named artifact with different bytes must not acquire another seal.
  writeFileSync(join(work, 'dist-buyer/assets', assets[1]), 'body{color:red}');
  rmSync(join(work, 'embedded-assets.SHA256'));
  const failed = spawnSync(process.execPath, [join(work, 'scripts/seal-embedded-pair.mjs'), 'seal', pin]);
  assert.equal(failed.status, 1);
  assert.match(failed.stderr.toString(), /Expected values to be strictly deep-equal/);
});
