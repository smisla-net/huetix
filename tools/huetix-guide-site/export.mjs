// The shell follows Solo VPS's overrides/main.html (Apache-2.0).
// All reader-facing article text comes from the Huetix embedded guide.
import {cpSync, mkdirSync, readdirSync, writeFileSync} from 'node:fs';
import {createRequire} from 'node:module';
import {join, resolve} from 'node:path';
import {fileURLToPath} from 'node:url';
import {iconNames, resourceIcons} from './nav-icons.mjs';

const require = createRequire(import.meta.url);
const {languages, labels, topics, resources, visitorLocale} = require('../../backend/gateway/ownerweb/guide/guide.js');
const here = fileURLToPath(new URL('.', import.meta.url));
if (process.argv.length !== 3) {
  throw new Error('Pass a path to an empty site directory.');
}
const output = resolve(process.argv[2]);
mkdirSync(output, {recursive: true});
if (readdirSync(output).length) throw new Error('The output directory must be empty.');

const folders = {ru: 'ru/', en: '', 'zh-Hans': 'zh/'};
const site = 'https://docs.huetix.smisla.net/';
const repo = 'https://github.com/smisla-net/huetix';
const demo = 'https://demo.huetix.smisla.net/';

const escape = value => String(value).replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
})[c]);
const pathFor = (lang, slug) => folders[lang] + (slug === 'overview' ? '' : slug + '/');
const plain = text => text.replace(/[⟦⟧]/g, '');
const definitions = new Map(topics.map(topic => [topic.slug, topic]));

function render(lang, topic, index, docs) {
  const page = pathFor(lang, topic.slug);
  const root = '../'.repeat(page.split('/').length - 1);
  const asset = name => root + 'assets/ui/' + name;
  const local = text => Array.isArray(text) ? text[languages.indexOf(lang)] : text;
  const text = value => escape(local(value));
  const prose = value => local(value).split(/[⟦⟧]/).map((part, i) =>
    i % 2 ? '<code>' + escape(part) + '</code>' : escape(part)).join('');
  const icon = name => '<svg class="glyph" aria-hidden="true"><use href="' + asset('icons.svg') + '#' + name + '"/></svg>';
  const home = topic.slug === 'overview';
  const pathTo = (slug, language = lang) => root + pathFor(language, slug) || './';
  const title = text(topic.title);
  const intro = prose(topic.lead);
  const overviewActions = home ? `
    <div class="intro-actions">
      <a href="${pathTo('install')}">${text(definitions.get('install').title)}</a>
      <a href="${demo}">${text(labels.openDemo)}</a>
    </div>
    <aside class="admonition warning"><p class="admonition-title">${text(labels.beta)}</p><p>${text(labels.betaNotice)}</p></aside>` : '';
  const demoAction = topic.slug === 'demo' ? '<p><a href="' + demo + '">' + text(labels.openDemo) + '</a></p>' : '';

  docs.push({location: page, title: local(topic.title), text: plain(local(topic.lead))});
  const outline = [];
  const sections = topic.steps.map(([heading, detail, command, after], i) => {
    const id = 'step-' + (i + 1);
    const headingText = text(heading);
    outline.push('<a href="#' + id + '">' + headingText + '</a>');
    const example = command?.text ?? command;
    docs.push({location: page + '#' + id, title: local(heading),
      text: plain([detail, example, after]
        .filter(Boolean).map(local).join(' '))});
    const codeLanguage = command?.label?.startsWith('JSON') ? 'json' : 'bash';
    const snippet = example ? '<div class="highlight"><pre tabindex="0"><code class="language-' + codeLanguage + '">' +
      escape(example) + '</code></pre></div>' : '';
    const link = definitions.get(topic.related?.[i]);
    return `<section>
      <h2 id="${id}">${headingText}<a class="headerlink" href="#${id}" aria-label="${text(labels.permalink)} · ${headingText}">#</a></h2>
      <p>${prose(detail)}</p>
      ${snippet}
      ${after ? '<p>' + prose(after) + '</p>' : ''}
      ${link ? '<p><a href="' + pathTo(link.slug) + '">' + text(link.title) + '</a></p>' : ''}
    </section>`;
  }).join('\n');
  const footerLinks = home ? `<nav class="resources" aria-label="${text(labels.resources)}">${resources.map(([href, label, name]) =>
    '<a href="' + (name === 'book' ? pathTo('overview') : escape(href)) + '">' +
    icon(resourceIcons[name]) + text(label) + '</a>').join('')}</nav>` : '';
  let group;
  const navigation = topics.map(item => {
    const heading = group === item.group ? '' : '<h2>' + text(labels[item.group]) + '</h2>';
    group = item.group;
    return heading + '<a href="' + pathTo(item.slug) + '"' +
      (item === topic ? ' aria-current="page"' : '') + '>' + icon(iconNames[item.slug]) + text(item.title) + '</a>';
  }).join('\n');
  const toc = outline.join('\n');
  const translations = languages.map(language =>
    '<link rel="alternate" hreflang="' + language + '" href="' + pathTo(topic.slug, language) + '">').join('\n');
  const pagination = [
    [topics[index - 1], 'prev', labels.previous, 'ArrowLeft'],
    [topics[index + 1], 'next', labels.next, 'ArrowRight'],
  ].map(([item, rel, label, symbol]) => {
    if (!item) return '';
    const body = '<div><small>' + text(label) + '</small>' + text(item.title) + '</div>';
    return '<a href="' + pathTo(item.slug) + '" rel="' + rel + '">' +
      (rel === 'prev' ? icon(symbol) + body : body + icon(symbol)) + '</a>';
  }).join('\n');
  const issues = ['Сообщить об ошибке', 'Report an issue', '报告问题'];
  const nativeNames = ['Русский', 'English', '简体中文'];
  return `<!doctype html>
<html lang="${lang}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<meta name="description" content="${escape(plain(local(topic.lead)))}">
<title>${title} · Huetix</title>
<link rel="canonical" href="${site + page}">
${translations}
<link rel="icon" href="${asset('mark.svg')}">
<script src="${asset('boot.js')}" data-root="${root || './'}"></script>
<link rel="stylesheet" href="${asset('main.css')}">
<noscript><link rel="stylesheet" href="${asset('no-js.css')}"></noscript>
</head>
<body data-topic="${topic.slug}" data-index="${root}search/search_index.js">
<a class="skip" href="#main">${text(labels.skip)}</a>
<header class="topbar">
  <div class="brand-area">
    <button id="browse" type="button" aria-label="${text(labels.menu)}" aria-haspopup="dialog">${icon('Menu')}</button>
    <a class="brand" href="${pathTo('overview')}"><img width="32" height="32" src="${asset('mark.svg')}" alt="">Huetix</a>
    <a class="version" href="${repo}/releases">${text(labels.beta)}</a>
  </div>
  <div class="crumbs">
    <a href="${pathTo('overview')}">${text(labels.title)}</a>${icon('ChevronRight')}<span>${title}</span>
  </div>
  <div id="tools" data-repo="${repo}">
    ${languages.filter(language => language !== lang).map(language =>
      '<a href="' + pathTo(topic.slug, language) + '" hreflang="' + language + '" lang="' + language + '">' +
      nativeNames[languages.indexOf(language)] + '</a>').join(' ')}
  </div>
</header>
<aside id="rail"><nav id="topics" aria-label="${text(labels.menu)}">${navigation}</nav></aside>
<dialog id="mobile-nav" aria-label="${text(labels.menu)}">
  <form method="dialog"><strong>${text(labels.title)}</strong><button aria-label="${text(['Закрыть', 'Close', '关闭'])}">×</button></form>
</dialog>
<div class="reading-area">
  <main id="main" tabindex="-1">
    <details class="mobile-index"><summary>${icon('List')} ${text(labels.outline)}</summary><nav>${toc}</nav></details>
    <article class="md-content__inner ${home ? 'overview' : 'guide'}">
      <h1>${home ? 'Huetix' : title}</h1>
      <p${home ? ' data-guide-home' : ''}>${intro}</p>
      ${overviewActions}
      ${demoAction}
      <div${topic.slug === 'start' ? ' id="steps"' : ''}>${sections}</div>
      ${topic.note ? '<aside class="admonition"><p>' + prose(topic.note) + '</p></aside>' : ''}
      ${footerLinks}
    </article>
    <nav class="pager" aria-label="${text(labels.menu)}">${pagination}</nav>
    <footer class="guide-credit"><a href="https://smisla.net/">${text(labels.studio)}</a>
      <details class="huetix-license"><summary>${text(labels.licenseTitle)}</summary><p>${text(labels.licenseTerms)}</p></details>
      <span>${text(labels.beta)}</span>
    </footer>
  </main>
  <aside class="page-toc">
    <h2>${icon('List')} ${text(labels.outline)}</h2>
    <nav aria-label="${text(labels.outline)}">${toc}</nav>
    <a href="${repo}/issues">${icon('MessageCircle')}${text(issues)}</a>
  </aside>
</div>
<script type="module" src="${asset('docs.js')}"></script>
</body>
</html>`;
}

const index = [];
for (const lang of languages) {
  for (const [pos, topic] of topics.entries()) {
    const html = render(lang, topic, pos, index);
    const directory = join(output, pathFor(lang, topic.slug));
    mkdirSync(directory, {recursive: true});
    writeFileSync(join(directory, 'index.html'), html);
  }
}
mkdirSync(join(output, 'search'));
writeFileSync(join(output, 'search/search_index.js'), 'export default ' + JSON.stringify(index) + ';\n');
const assets = join(output, 'assets/ui');
cpSync(join(here, 'ui-build'), assets, {recursive: true});
cpSync(join(here, '../../backend/gateway/ownerweb/guide/mark.svg'), join(assets, 'mark.svg'));
const routes = Object.fromEntries(topics.map(topic => [topic.slug, topic.steps.length]));
const boot = `// Share the installed guide's browser-language and time-zone rules.
${visitorLocale.toString()}
const folders = ${JSON.stringify(folders)};
let theme = matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
try { theme = localStorage.getItem('huetix.guide.theme') || theme; } catch {}
document.documentElement.classList.toggle('dark', theme === 'dark');
const guideRoot = new URL(document.currentScript.dataset.root, location.href);
function followLegacyFragment() {
  const fragment = /^#(ru|en|zh-Hans)\\/([a-z]+)(?:\\/(step-\\d+|steps))?$/.exec(location.hash);
  if (!fragment) return;
  const [, lang, requested, section] = fragment;
  const routes = ${JSON.stringify(routes)};
  const slug = Object.hasOwn(routes, requested) ? requested : 'overview';
  const validSection = (section === 'steps' && slug === 'start') ||
    (/^step-[1-9]\\d*$/.test(section) && Number(section.slice(5)) <= routes[slug]);
  const prefix = folders[lang];
  const page = new URL(prefix + (slug === 'overview' ? '' : slug + '/'), guideRoot);
  if (lang === 'en' && slug === 'overview') page.search = '?lang=en';
  page.hash = slug === requested && validSection ? section : '';
  location.replace(page);
}
window.addEventListener('hashchange', followLegacyFragment);
if (location.hash && /^#(ru|en|zh-Hans)\\//.test(location.hash)) {
  followLegacyFragment();
} else if (location.pathname === guideRoot.pathname) {
  let choice;
  try { choice = localStorage.getItem('huetix.guide.locale'); } catch {}
  const lang = Object.hasOwn(folders, choice) ? choice : visitorLocale();
  if (location.search === '?lang=en') {
    if (lang === 'en') history.replaceState(null, '', guideRoot.pathname + location.hash);
  } else if (!location.hash) {
    if (folders[lang]) location.replace(new URL(folders[lang] + location.search, guideRoot));
  }
}
`;
writeFileSync(join(assets, 'boot.js'), boot);
writeFileSync(join(assets, 'no-js.css'), `
#rail { display: block; position: static; width: auto; height: auto }
.reading-area { margin: 0 }
#browse { display: none }
#tools { flex-wrap: wrap; min-width: 0 }
`);
console.log(`Wrote ${languages.length * topics.length} pages to ${output}`);
