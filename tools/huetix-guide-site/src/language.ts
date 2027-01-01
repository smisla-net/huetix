/* Adapted from the Solo VPS documentation UI for Huetix. See SOLO-VPS-LICENSE. */
export const language = document.documentElement.lang;
export const t = (en: string, ru: string, zh: string) =>
  language === "zh-Hans" ? zh : language === "ru" ? ru : en;
