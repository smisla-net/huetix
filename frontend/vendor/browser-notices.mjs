import { readFileSync, readdirSync } from 'node:fs';

const read = name => readFileSync(new URL(name, import.meta.url), 'utf8').trim();
const { packages } = JSON.parse(read('../package-lock.json'));

// Publishing is opt-in. The gateway revision alone may name a private build.
// The release operator verifies public availability before supplying the pin.
export function publicSourceLinks({BUILD_SHA, HUETIX_PUBLIC_SOURCE_SHA: pin}, {command, mode}) {
  if (command !== 'build' || mode !== 'production' || pin === undefined || pin === '') return null;
  if (typeof pin !== 'string' || pin.length !== 40 || !/^[a-f0-9]{40}$/.test(pin) ||
      pin === '0'.repeat(40) || pin !== BUILD_SHA) {
    throw new Error('HUETIX_PUBLIC_SOURCE_SHA must match the full public build revision');
  }
  const repo = 'https://github.com/smisla-net/huetix';
  return {source: repo + '/tree/' + pin, license: repo + '/blob/' + pin + '/LICENSE'};
}

function sourceNotice(links) {
  return '/*! Huetix · GNU GPLv3\n' + links.source + '\n' + links.license + '\n*/';
}

// Include the notices in the entry module so the checkout remains a single
// sealed script. Multiple packages with identical terms share one copy.
export function browserNotices(links = null) {
  const entries = [
    'Huetix · GNU GPLv3\nBEpusdt · v03413 and contributors\nHuetix changes · Huetix contributors, 2026–2027',
  ];
  function add(label, path) {
    const text = read(path);
    if (!text || text.includes('*/')) throw new Error('Invalid notice in ' + path);
    entries.push(label + '\n\n' + text);
  }
  function npm(license, ...names) {
    const versions = names.map(name => name + '@' + packages['node_modules/' + name].version);
    add(versions.join(', '), 'licenses/' + license + '-LICENSE.txt');
  }
  add('SnowAdmin web template', '../LICENSE');
  add('COSS UI and Origin UI', 'UI-COMPONENTS-LICENSE');
  add('Web3 Icons', 'WEB3ICONS-LICENSE.txt');
  add('Circle Flags', '../src/assets/rate-fiat-flags/LICENSE.md');
  add('Project Nayuki', 'licenses/NAYUKI-QRCODEGEN-LICENSE.txt');
  add('Lean QR', 'licenses/LEAN-QR-LICENSE.txt');
  npm('react', 'react', 'react-dom', 'scheduler', 'use-sync-external-store');
  npm('base-ui-react', '@base-ui/react', '@base-ui/utils');
  npm('floating-ui', '@floating-ui/core', '@floating-ui/dom', '@floating-ui/react-dom', '@floating-ui/utils');
  npm('babel-runtime', '@babel/runtime');
  npm('reselect', 'reselect');
  npm('lucide-react', 'lucide-react');
  npm('daypicker-react', '@daypicker/react', 'react-day-picker');
  npm('date-fns', 'date-fns');
  npm('date-fns-tz', '@date-fns/tz');
  npm('class-variance-authority', 'class-variance-authority');
  npm('clsx', 'clsx');
  npm('fontsource-variable-inter', '@fontsource-variable/inter');
  npm('tailwindcss', 'tailwindcss');
  npm('tailwind-merge', 'tailwind-merge');
  npm('tw-animate-css', 'tw-animate-css');
  npm('vite-core', 'vite');
  npm('rollup-core', 'rollup');
  const notice = '/*! Huetix browser notices\n\n' + entries.join('\n\n---\n\n') + '\n*/';
  return links ? notice + '\n' + sourceNotice(links) : notice;
}

if (process.argv[2] === '--verify-notices') {
  // Without the build environment, the full common notice is still verifiable.
  const links = publicSourceLinks(process.env, {command:'build', mode:'production'});
  const required = [browserNotices()];
  if (links) required.push(sourceNotice(links));
  for (const name of ['dist', 'dist-buyer']) {
    const directory = '../' + name + '/assets/';
    const entries = readdirSync(new URL(directory, import.meta.url))
      .filter(file => file.endsWith('.js'))
      .filter(file => {
        const script = read(directory + file);
        return required.every(notice => script.includes(notice));
      });
    if (entries.length !== 1) throw new Error('Missing or duplicated browser notices in ' + name);
  }
}
