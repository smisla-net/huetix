import type {Owner} from './owner.ts';
import {ProjectAPIError,type SourceNetwork} from './owner-cookie/project-api.ts';
import type {Lang} from './i18n.ts';

// Recognize only the server-created destination for the selected owner project.
export function demoLocalReceipt(destination?:string,project?:string|null){
  if(!destination||!project)return false;
  try{
    const url=new URL(destination);
    // A callback already saved under the former path stays visible as a local receipt.
    return url.protocol==='https:'&&!url.port&&!url.username&&!url.password&&!url.search&&!url.hash&&
      (url.pathname==='/api/portal/demo-local/'+project||url.pathname==='/api/coss/demo-local/'+project);
  }catch{return false;}
}

export type Setup = NonNullable<ReturnType<Owner['projectSettings']>>;
export type Network = SourceNetwork;
export const networks = [
  {id:'bsc', title:'BNB Smart Chain', icon:'BNB', hint:'0x…'},
  {id:'tron', title:'TRON', icon:'TRX', hint:'T…'},
  {id:'ethereum', title:'Ethereum', icon:'ETH', hint:'0x…'},
  {id:'ton', title:'TON', icon:'TON', hint:'UQ… / EQ… / 0:…'},
] as const;
export const automaticNetworks = [
  {id:'bitcoin', title:'Bitcoin', asset:'BTC', unit:'sat', hint:'bc1q…'},
  {id:'litecoin', title:'Litecoin', asset:'LTC', unit:'litoshi', hint:'ltc1q…'},
] as const;
export type AutomaticNetwork = typeof automaticNetworks[number];

export const translate = (lang:Lang) => (ru:string,en:string,zh:string) =>
  lang==='ru'?ru:lang==='en'?en:zh;

export function problem(error:unknown,lang:Lang) {
  const t=translate(lang);
  switch(error instanceof ProjectAPIError?error.kind:'uncertain'){
    case 'invalid':return t('Проверьте формат данных.','Check the format of the values.','请检查输入格式。');
    case 'denied':return t('Доступ изменился. Войдите заново.','Access changed. Sign in again.','权限已更改，请重新登录。');
    case 'conflict':return t('Адрес занят или настройки уже изменились. Обновите данные.','Address in use or settings have changed. Refresh to check.','地址已被使用或设置已更改，请刷新。');
    default:return t('Результат не подтверждён. Обновите данные перед повторной записью.','Result unconfirmed. Refresh before trying another write.','结果未确认。再次提交前请刷新。');
  }
}

// A source may be unavailable while the rest of this project remains usable.
// Keep failures distinct from empty settings returned by an authorized read.
export async function readSettings(api:Setup, signal:AbortSignal) {
  async function read<T>(fn?: (signal:AbortSignal)=>Promise<T>) {
    try { return await fn?.(signal); } catch { return undefined; }
  }
  const [callback, credentials, address, observation, usdc, bsc, ton, jetton, tron, ethereum, bitcoin, litecoin, networkSources] = await Promise.all([
    read(api.callback), read(api.credentials), read(api.address), read(api.bscObservation), read(api.bscUSDC),
    read(api.bscSettings),
    read(api.tonReadiness), read(api.tonUSDTReadiness), read(api.tronReadiness), read(api.ethereumReadiness),
    read(signal=>api.automaticReceiver?.('bitcoin',signal)??Promise.resolve(null)),
    read(signal=>api.automaticReceiver?.('litecoin',signal)??Promise.resolve(null)),
    read(api.networkSources),
  ]);
  return {callback, credentials, address, observation, usdc, bsc, ton, jetton, tron, ethereum, bitcoin, litecoin, networkSources};
}
export type Settings = Awaited<ReturnType<typeof readSettings>>;
export function receiver(data:Settings,id:Network) {
  if(id==='bsc')return data.address;
  if(id==='ton')return data.ton ? data.ton.owner?.address??null : undefined;
  return data[id]?.address;
}

type State = 'check'|'missing'|'source'|'pending'|'callback'|'ready'|'bound'|'quote'|'held'|'off'|'observed';
type Method = {name:string; state:State};
export function methods(d:Settings,id:Network):readonly Method[] {
  const address=receiver(d,id);
  const status=(enabled:boolean|undefined,compatible:boolean|undefined,receiving:boolean|null|undefined,quote?:boolean):State=>{
    if(address===undefined || d.callback===undefined || enabled===undefined)return 'check';
    if(!address)return 'missing';
    if(!compatible || !d.callback)return 'callback';
    if(!enabled)return 'source';
    if(!receiving)return 'pending';
    return quote===false?'quote':'ready';
  };
  if(id==='bsc'&&!d.bsc)return [
    {name:'USDT · BEP-20',state:address&&d.callback&&d.observation?.address===address&&d.observation.prerequisites?'observed':
      status(d.observation?true:undefined,!!d.callback,false)},
  ];
  if(id==='bsc')return bscMethods(d);
  if(id==='ton')return (['USDT · TON','GRAM'] as const).map((name,i)=>{
    const m=i?d.ton:d.jetton;
    return {name,state:status(m?.issuanceEnabled,m?.callbackCompatible,m?.receivingReady&&m.sourceState==='ready')};
  });
  const project=d[id];
  const rows = id==='tron' ? [['USDT · TRC-20',d.tron?.usdt],['TRX',d.tron?.trx]] as const :
    [['USDT · ERC-20',d.ethereum?.usdt],['USDC · ERC-20',d.ethereum?.usdc],['ETH',d.ethereum?.eth]] as const;
  return rows.map(([name,m])=>({name,state:status(m?.issuance_enabled,project?.callbackCompatible,m?.receiving_ready,m?.quote_ready)}));
}

export function bscMethods(d:Settings) {
  const prerequisites = d.address===undefined||d.callback===undefined?'check':
    !d.address?'missing':!d.callback?'callback':null;
  return [
    {id:'usdt',name:'USDT · BEP-20',enabled:d.bsc?.usdtEnabled,
      state:!d.bsc?'check':!d.bsc.usdtEnabled?'off':
        prerequisites??(d.observation?.address===d.address&&d.observation?.prerequisites?'observed':!d.bsc.configured?'source':'pending')},
    {id:'usdc',name:'USDC · BEP-20',enabled:d.usdc?.enabled,
      state:!d.usdc?'check':!d.usdc.enabled?'off':
        prerequisites??(d.usdc.held?'held':!d.bsc?.configured||!d.usdc.issuance_enabled?'source':
          d.usdc.address===d.address&&d.usdc.enrolled&&d.usdc.receiving_ready?'ready':'pending')},
    {id:'bnb',name:'BNB',enabled:d.bsc?.bnbEnabled,
      state:!d.bsc?'check':!d.bsc.bnbAvailable?'bound':!d.bsc.bnbEnabled?'off':
        prerequisites??(d.bsc.bnbReady?'ready':!d.bsc.configured?'source':'pending')},
  ] as const;
}


export function stateLabels(lang:Lang):Record<State,string>{
  const t=translate(lang);
  return {
    check:t('Нет данных','Unavailable','无数据'),missing:t('Нужен адрес','Address required','需要地址'),
    source:t('Выдача выключена','Issuance off','未启用'),
    pending:t('Проверка сети','Network check','检查网络'),callback:t('Настройте вебхук','Set up webhook','设置回调'),
    observed:t('Сеть синхронизирована','Network synced','网络已同步'),
    ready:t('Проверки пройдены','Checks passed','检查通过'),
    bound:t('Адрес BNB уже закреплён','BNB address already assigned','BNB 地址已绑定'),
    quote:t('Нет курса','Quote unavailable','无汇率'),held:t('Приостановлен','On hold','已暂停'),off:t('Не подключено','Disconnected','未连接')
  };
}
