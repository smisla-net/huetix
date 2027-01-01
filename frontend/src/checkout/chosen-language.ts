import type {Lang} from '../locale.ts';

const appearanceKey='huetixBuyerAppearanceV1';

type BuyerAppearance={language?:Lang;dark:boolean};

function knownLanguage(value:unknown):value is Lang {
 return value==='ru'||value==='en'||value==='zh-Hans';
}

export function readBuyerAppearance():BuyerAppearance {
 try {
  const saved:unknown=JSON.parse(sessionStorage.getItem(appearanceKey)??'null');
  if(saved&&typeof saved==='object'){
   const dark='dark' in saved&&typeof saved.dark==='boolean'?saved.dark:true;
   const language='chosen' in saved&&saved.chosen===true&&'lang' in saved&&knownLanguage(saved.lang)?saved.lang:undefined;
   return {language,dark};
  }
 }catch { /* Appearance preferences are optional. */ }
 return {dark:true};
}

export function buyerLanguage(explicit:Lang|undefined,brand:unknown,fallback:Lang):Lang {
 return explicit??(brand==='zh'?'zh-Hans':knownLanguage(brand)?brand:fallback);
}

export function saveBuyerAppearance(lang:Lang,dark:boolean,chosen:boolean) {
 try { sessionStorage.setItem(appearanceKey,JSON.stringify({lang,dark,chosen})); }
 catch { /* UI continues without persisting preferences. */ }
}
