import assert from 'node:assert/strict';
import test from 'node:test';
import {browserNotices, publicSourceLinks} from '../vendor/browser-notices.mjs';

const build = {command:'build', mode:'production'};
const revision = '0123456789abcdef'.repeat(2) + '01234567';
const approved = {BUILD_SHA:revision, HUETIX_PUBLIC_SOURCE_SHA:revision};

test('a private build or development server never advertises a build revision', () => {
  for (const links of [
    publicSourceLinks({}, build),
    publicSourceLinks({BUILD_SHA:revision}, build),
    publicSourceLinks({...approved, HUETIX_PUBLIC_SOURCE_SHA:''}, build),
    publicSourceLinks(approved, {...build, command:'serve'}),
    publicSourceLinks(approved, {...build, mode:'development'}),
  ]) {
    assert.equal(links, null);
    const notice = browserNotices(links);
    assert.ok(!notice.includes(revision));
    assert.match(notice, /Huetix · GNU GPLv3/);
    assert.match(notice, /BEpusdt · v03413 and contributors/);
    assert.match(notice, /Copyright \(c\) 2024 兔子先森Ace/);
  }
});

test('the public build pins the source and license to one immutable repository revision', () => {
  const links = publicSourceLinks(approved, build);
  assert.deepEqual(links, {
    source:'https://github.com/smisla-net/huetix/tree/' + revision,
    license:'https://github.com/smisla-net/huetix/blob/' + revision + '/LICENSE',
  });
  const notice = browserNotices(links);
  assert.ok(notice.includes(browserNotices()));
  assert.ok(notice.includes(links.source));
  assert.ok(notice.includes(links.license));
});

test('invalid or mismatched public pins fail without printing either revision', () => {
  const invalid = ['0'.repeat(40), revision.toUpperCase(), revision.slice(0, 7), revision + '\n',
    ' ' + revision, revision + '/LICENSE', 'https://example.org/', 'g'.repeat(40)];
  for (const env of [
    {HUETIX_PUBLIC_SOURCE_SHA:revision},
    {...approved, BUILD_SHA:'1'.repeat(40)},
    ...invalid.map(pin => ({BUILD_SHA:pin, HUETIX_PUBLIC_SOURCE_SHA:pin})),
  ]) {
    assert.throws(() => publicSourceLinks(env, build), {
      message:'HUETIX_PUBLIC_SOURCE_SHA must match the full public build revision',
    });
  }
});
