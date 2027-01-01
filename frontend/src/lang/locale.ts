export type AdminLocale = "en" | "ru" | "zh-CN";
export const LOCALE_STORAGE_KEY = "huetix.admin.locale";
export const THEME_STORAGE_KEY = "theme-config";
export interface LocaleStorage {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

export function normalizeLocale(value: unknown): AdminLocale | undefined {
  if (typeof value !== "string") return undefined;
  // Simplified only: finite script/region aliases, plus upstream's legacy zhCN.
  // Bare zh and traditional/unspecified regional variants are not claimed as translated.
  if (["zhcn", "zh-cn", "zh-sg", "zh-hans", "zh-hans-cn", "zh-hans-sg"].includes(value.trim().toLowerCase())) return "zh-CN";
  const match = /^(en|ru)(?:-[a-z0-9]+)*$/i.exec(value.trim());
  return match?.[1].toLowerCase() as AdminLocale | undefined;
}

// Access to the storage object itself can throw in restricted browsers.
export function browserStorage(): LocaleStorage | undefined {
  try {
    return typeof localStorage === "undefined" ? undefined : localStorage;
  } catch {
    return undefined;
  }
}

export function readStorage(storage: LocaleStorage | undefined, key: string): string | null {
  try {
    return storage?.getItem(key) ?? null;
  } catch {
    return null;
  }
}

export function saveLocale(storage: LocaleStorage | undefined, locale: AdminLocale): boolean {
  try {
    if (!storage) return false;
    storage.setItem(LOCALE_STORAGE_KEY, locale);
    return true;
  } catch {
    return false;
  }
}

function parseObject(value: string | null): Record<string, unknown> {
  try {
    const parsed: unknown = value ? JSON.parse(value) : undefined;
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
      return Object.fromEntries(
        Object.entries(parsed).filter(([key]) => !["__proto__", "constructor", "prototype"].includes(key))
      );
    }
  } catch {
    /* A malformed preference is not an application failure. */
  }
  return {};
}

export function resolveLocale(storage: LocaleStorage | undefined, languages: readonly string[]): AdminLocale {
  const explicit = normalizeLocale(readStorage(storage, LOCALE_STORAGE_KEY));
  if (explicit) return explicit;
  const legacy = normalizeLocale(parseObject(readStorage(storage, THEME_STORAGE_KEY)).language);
  if (legacy) {
    saveLocale(storage, legacy);
    return legacy;
  }
  return languages.map(normalizeLocale).find((value): value is AdminLocale => !!value) ?? "en";
}

export function browserLanguages(): readonly string[] {
  if (typeof navigator === "undefined") return [];
  return navigator.languages?.length ? navigator.languages : [navigator.language];
}

// Only the theme serializer changes. Auth and remember-password storage stay separate.
// Pinia theme hydration otherwise admits arbitrary JSON types for native
// Boolean controls. Do not coerce "false" (truthy) or silently persist a
// repair: omitting only malformed known keys lets existing store defaults win.
const themeBooleanKeys = [
  "collapsed",
  "desktopCollapsed",
  "refreshPage",
  "darkMode",
  "isAccordion",
  "isBreadcrumb",
  "isFooter",
  "debugPrevention",
  "colorWeakMode",
  "grayMode",
  "asideDark"
] as const;

export function deserializeTheme(value: string): Record<string, unknown> {
  const result = parseObject(value);
  delete result.language;
  for (const key of themeBooleanKeys) {
    if (Object.prototype.hasOwnProperty.call(result, key) && typeof result[key] !== "boolean") {
      delete result[key];
    }
  }
  return result;
}

export const themePersistence = {
  key: THEME_STORAGE_KEY,
  storage: {
    getItem: (key: string) => readStorage(browserStorage(), key),
    setItem: (key: string, value: string) => {
      try {
        browserStorage()?.setItem(key, value);
      } catch {
        /* In-memory theme still works. */
      }
    }
  },
  serializer: {
    deserialize: deserializeTheme,
    serialize: (state: Record<string, unknown>) =>
      JSON.stringify(Object.fromEntries(Object.entries(state).filter(([key]) => key !== "language")))
  }
};
