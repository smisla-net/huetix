// Local currency marks; ISO codes remain the unambiguous label.
const symbols:Record<string,string>={USD:'$',EUR:'€',RUB:'₽',CNY:'¥',GBP:'£',JPY:'¥',CHF:'Fr',CAD:'C$',AUD:'A$',NZD:'NZ$',HKD:'HK$',SGD:'S$',AED:'د.إ',TRY:'₺',KZT:'₸',UAH:'₴',BYN:'Br',CLP:'CLP$',SAR:'ر.س',KWD:'د.ك',BHD:'د.ب',OMR:'ر.ع.',INR:'₹',KRW:'₩',VND:'₫',PLN:'zł',CZK:'Kč',SEK:'kr',NOK:'kr',DKK:'kr'};
export const fiatSymbol=(code:string)=>symbols[code]??'';
export const fiatLabel=(code:string)=>symbols[code]?symbols[code]+' '+code:code;

// Render the known legacy RUB invoice suffix as an ISO code.
// Never parse/re-round the amount, infer a currency from an ambiguous sign, or mutate the source.
export function fiatAmountText(value:string){
 return value.replace(/\s*₽\s*$/u,' RUB');
}

// Split a normalized invoice for typography only. Keep the amount string exact.
export function fiatAmountParts(value:string){
 const normalized=fiatAmountText(value);
 const match=/^(.*) ([A-Z]{3})$/u.exec(normalized);
 return match&&fiatSymbol(match[2])?{amount:match[1],unit:match[2]}:{amount:normalized,unit:''};
}
