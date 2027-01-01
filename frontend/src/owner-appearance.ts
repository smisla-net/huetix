import { normalizeSupportedLocale, visitorLocale, type Lang } from './locale.ts';

const key = 'huetix.owner.appearance.v1';
export type SavedAppearance = Readonly<{lang:Lang;dark:boolean}>;
type AppearanceStore = Pick<Storage,'getItem'|'setItem'>;
const browserStore = () => window.sessionStorage;

export function readOwnerAppearance(getStore: () => AppearanceStore = browserStore): SavedAppearance {
  try {
    const raw = getStore().getItem(key);
    if (raw && raw.length <= 64) {
      const value: unknown = JSON.parse(raw);
      if (value && typeof value === 'object' && !Array.isArray(value) && Object.keys(value).length === 2 &&
          Object.hasOwn(value,'lang') && Object.hasOwn(value,'theme')) {
        const {lang,theme} = value as Record<string,unknown>;
        const supported = normalizeSupportedLocale(lang);
        if (supported && (theme === 'dark' || theme === 'light')) return {lang:supported,dark:theme === 'dark'};
      }
    }
  } catch { /* Storage can be unavailable; live appearance still works. */ }
  return {lang:visitorLocale(),dark:true};
}

export function changeOwnerLanguage(appearance: SavedAppearance, value: unknown): SavedAppearance {
  const lang = normalizeSupportedLocale(value);
  return lang && lang !== appearance.lang ? {...appearance,lang} : appearance;
}

export function saveOwnerAppearance(appearance: SavedAppearance, getStore: () => AppearanceStore = browserStore): void {
  try { getStore().setItem(key,JSON.stringify({lang:appearance.lang,theme:appearance.dark?'dark':'light'})); }
  catch { /* No persistent store is required to use the controls. */ }
}
