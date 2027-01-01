import { normalizeLocale, type AdminLocale } from './lang/locale.ts';

// Keep the approved Huetix labels and tags independent of the stock catalog slug.
export const languageNames = Object.freeze({ru:'Русский',en:'English','zh-Hans':'简体中文'});
export type Lang = keyof typeof languageNames;
export const languageKeys: readonly Lang[] = Object.freeze(Object.keys(languageNames) as Lang[]);
const stockAliases = {ru:'ru',en:'en','zh-CN':'zh-Hans'} satisfies Record<AdminLocale,Lang>;

export function normalizeSupportedLocale(value: unknown): Lang | undefined {
  const locale = normalizeLocale(value);
  return locale ? stockAliases[locale] : undefined;
}

export const guestPaymentPurpose:Record<Lang,string>={
 ru:'Реальный перевод без покупки',
 en:'Real transfer without a purchase',
 'zh-Hans':'真实转账，不涉及购买',
};

// The primary browser locale is the visitor's preference. A secondary language
// is often installed by the OS and must not override an unrelated primary one.
const russianRegions = new Set(['AM','AZ','BY','KZ','KG','MD','RU','TJ','TM','UZ']);
const russianDefaults = new Set(['ru','hy','az','be','kk','ky','tg','tk','uz']);
const chineseZones = new Set(['Asia/Shanghai','Asia/Urumqi','Asia/Chongqing','Asia/Chungking','Asia/Harbin','Asia/Kashgar','PRC']);
const russianZones = new Set([
  'Asia/Yerevan','Asia/Baku','Europe/Minsk','Asia/Bishkek','Asia/Almaty','Asia/Qyzylorda','Asia/Qostanay',
  'Asia/Aqtobe','Asia/Aqtau','Asia/Atyrau','Asia/Oral','Europe/Chisinau','Europe/Tiraspol','Europe/Kaliningrad',
  'Europe/Moscow','Europe/Kirov','Europe/Volgograd','Europe/Astrakhan','Europe/Saratov','Europe/Ulyanovsk',
  'Europe/Samara','Asia/Yekaterinburg','Asia/Omsk','Asia/Novosibirsk','Asia/Barnaul','Asia/Tomsk',
  'Asia/Novokuznetsk','Asia/Krasnoyarsk','Asia/Irkutsk','Asia/Chita','Asia/Yakutsk','Asia/Khandyga',
  'Asia/Vladivostok','Asia/Ust-Nera','Asia/Magadan','Asia/Sakhalin','Asia/Srednekolymsk','Asia/Kamchatka',
  'Asia/Anadyr','Asia/Dushanbe','Asia/Ashgabat','Asia/Ashkhabad','Asia/Samarkand','Asia/Tashkent',
]);
const visitorZone = (() => {
  try { return Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch { return ''; }
})();

export function visitorLocale(languages: readonly string[] = typeof navigator === 'undefined'
  ? [] : navigator.languages?.length ? navigator.languages : [navigator.language], zone = visitorZone): Lang {
  for (const tag of languages) {
    try {
      const {language,region} = new Intl.Locale(tag);
      if (region === 'CN') return 'zh-Hans';
      if (region && russianRegions.has(region)) return 'ru';
      if (language === 'zh') return 'zh-Hans';
      if (language === 'ru' || (!region && russianDefaults.has(language))) return 'ru';
      break;
    } catch { /* Skip malformed tags. */ }
  }
  if (chineseZones.has(zone)) return 'zh-Hans';
  return russianZones.has(zone) ? 'ru' : 'en';
}
