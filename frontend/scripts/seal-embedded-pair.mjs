// Seal both normal Huetix outputs before the stock Go embed step.
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { lstatSync, readdirSync, readFileSync, writeFileSync } from 'node:fs';

const [mode, lockPin, ...extra] = process.argv.slice(2);
assert.ok((mode === 'lock' || mode === 'seal') && extra.length === 0);
assert.match(lockPin ?? '', /^[0-9a-f]{64}$/u);
const root = new URL('../', import.meta.url);
const sha = bytes => createHash('sha256').update(bytes).digest('hex');

function read(path, max) {
  const file = new URL(path, root);
  const info = lstatSync(file);
  assert.ok(info.isFile() && info.nlink === 1 && info.size > 0 && info.size <= max, path);
  const bytes = readFileSync(file);
  assert.equal(bytes.length, info.size, path);
  return bytes;
}

function list(path) {
  const dir = new URL(path.replace(/\/$/u, ''), root);
  assert.ok(lstatSync(dir).isDirectory(), path);
  return readdirSync(dir).sort();
}

const lockWire = read('package-lock.json', 1 << 20);
assert.equal(sha(lockWire), lockPin);
const lock = JSON.parse(lockWire);
const manifest = JSON.parse(read('package.json', 32 << 10));
assert.equal(lock.lockfileVersion, 3);
assert.ok(lock.packages && Object.hasOwn(lock.packages, ''));
assert.equal(lock.packages[''].name, manifest.name);
assert.equal(lock.packages[''].version, manifest.version);
assert.ok(!manifest.workspaces);
for (const [path, entry] of Object.entries(lock.packages)) {
  if (!path) continue;
  assert.ok(path.startsWith('node_modules/') && !entry.link, path);
  const url = new URL(entry.resolved);
  assert.ok(url.origin === 'https://registry.npmjs.org' && !url.username && !url.password &&
    !url.hash && !url.search && url.pathname.endsWith('.tgz'), path);
  assert.match(entry.integrity ?? '', /^sha512-[A-Za-z0-9+/]{86}==$/u, path);
}

if (mode === 'seal') {
  const hashes = new Map();
  const put = (input, output, max) => {
    const bytes = read(input, max);
    assert.ok(!hashes.has(output), output);
    hashes.set(output, sha(bytes));
    return bytes;
  };
  const owner = {
    input: 'dist/',
    output: 'static/secure/simple-owner/',
    html: 'owner-cookie.html',
    name: /^[A-Za-z0-9_][A-Za-z0-9_.-]*-[A-Za-z0-9_-]{8,}\.(?:js|mjs|css|woff2?|ttf|png|svg|jpe?g|webp|avif|ico)$/u,
  };
  const buyer = {
    input: 'dist-buyer/',
    output: 'static/secure/simple-buyer/',
    html: 'buyer-checkout.html',
    name: /^[A-Za-z0-9][A-Za-z0-9_-]{0,95}-[A-Za-z0-9_-]{8}\.(?:css|js|svg|woff2)$/u,
  };
  assert.deepEqual(list(owner.input), ['assets', owner.html]);
  assert.deepEqual(list(buyer.input), ['assets', buyer.html, 'manifest.json']);
  function seal(box, maxHtml, maxAsset, maxCount) {
    const html = put(box.input + box.html, box.output + box.html, maxHtml);
    const names = list(box.input + 'assets/');
    assert.ok(names.length >= 2 && names.length <= maxCount, box.input);
    const assets = names.map(name => {
      assert.match(name, box.name);
      const file = 'assets/' + name;
      put(box.input + file, box.output + file, maxAsset);
      return { name, sha256: hashes.get(box.output + file) };
    });
    return { html, names, assets };
  }
  const own = seal(owner, 32 << 10, 8 << 20, 128);
  const ownerPage = own.html.toString('utf8');
  assert.ok(ownerPage.includes('<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1">'));
  const entry = /<script type="module"[^>]* src="\/owner-cookie-assets\/assets\/([^"/]+\.js)"/u.exec(ownerPage);
  assert.ok(entry && own.names.includes(entry[1]));
  assert.ok(own.names.some(name => name.endsWith('.css') && ownerPage.includes('href="/owner-cookie-assets/assets/' + name + '"')));

  const pay = seal(buyer, 8 << 10, 1 << 20, 32);
  const buyerManifest = JSON.parse(put(buyer.input + 'manifest.json', buyer.output + 'manifest.json', 16 << 10));
  assert.deepEqual(buyerManifest, {
    schema: 'huetix-buyer-v1',
    html_sha256: sha(pay.html),
    assets: pay.assets,
  });

  // sha256sum input paths are fixed ASCII and relative to the Go build root.
  const receipt = [...hashes.keys()].sort().map(path => hashes.get(path) + '  ' + path + '\n').join('');
  writeFileSync(new URL('embedded-assets.SHA256', root), receipt, { flag: 'wx', mode: 0o444 });
}
