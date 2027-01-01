import {useEffect,useState} from 'react';
import {KeyRound,Webhook} from 'lucide-react';
import {Card} from './registry/ui/card';
import {Button} from './registry/ui/button';
import type {Lang} from './i18n';
import {translate} from './project-config';

type AccessSummary={active:boolean;read:boolean;create:boolean};
type Summary={webhook:boolean;version:number;ton_memo:boolean;keys:AccessSummary[]};

export function StaffIntegration({lang,read}:{lang:Lang;read:(signal:AbortSignal)=>Promise<unknown>}){
 const t=translate(lang);
 const [data,show]=useState<Summary>(),[error,fail]=useState(false),[attempt,retry]=useState(0);
 useEffect(()=>{
  let current:AbortController|undefined;
  const update=()=>{
   current?.abort();
   if(document.hidden){show(undefined);return}
   const ctl=new AbortController();current=ctl;
   const deadline=setTimeout(()=>{if(!ctl.signal.aborted){ctl.abort();show(undefined);fail(true)}},8000);
   read(ctl.signal).then(raw=>{
    if(ctl.signal.aborted)return;
    const view=raw as Summary;
    if(typeof view?.webhook!=='boolean'||typeof view.ton_memo!=='boolean'||!Number.isSafeInteger(view.version)||
       !Array.isArray(view.keys)||view.keys.some(k=>typeof k.active!=='boolean'||typeof k.read!=='boolean'||typeof k.create!=='boolean'))throw Error();
    show(view);fail(false);
   }).catch(()=>{if(!ctl.signal.aborted){show(undefined);fail(true)}}).finally(()=>clearTimeout(deadline));
  };
  update();
  const timer=setInterval(update,15000);
  document.addEventListener('visibilitychange',update);
  return()=>{current?.abort();clearInterval(timer);document.removeEventListener('visibilitychange',update)};
 },[read,attempt]);
 const title=t('Подключение магазина','Store integration','商店集成');
 return <div className="integration-settings-page" data-live-connection data-integration-view>
  <header className="integration-settings-heading"><h2>{title}</h2><span className="integration-settings-tag">{t('Только чтение','Read only','只读')}</span></header>
  {!data?error?<div role="alert">{t('Нет доступа или не удалось загрузить данные','Access denied or unable to load data','无权访问或数据加载失败')}
   <Button variant="outline" onClick={()=>retry(n=>n+1)}>{t('Повторить','Retry','重试')}</Button></div>:<p role="status">{t('Загрузка…','Loading…','正在加载…')}</p>:
   <div className="pricing-connection-grid">
    <Card className="integration-settings-card pricing-webhook-card">
     <header><Webhook size={18}/><h3>{t('Подписанный вебхук','Signed webhook','签名回调')}</h3></header>
     <p>{data.webhook?t('Настроен','Configured','已配置'):t('Не настроен','Not configured','未配置')}</p>
     {data.webhook&&<dl className="access-facts"><div><dt>{t('Версия','Version','版本')}</dt><dd>#{data.version}</dd></div>
      {data.ton_memo&&<div><dt>TON</dt><dd>Memo</dd></div>}</dl>}
    </Card>
    <Card className="integration-settings-card pricing-keys-card">
     <header><KeyRound size={18}/><h3>{t('Ключи API','API keys','API 密钥')} · {data.keys.length}</h3></header>
     {!data.keys.length&&<p>{t('Ключей пока нет','No keys yet','暂无密钥')}</p>}
     {data.keys.map((key,i)=><article key={i} className="integration-settings-key project-security-key pricing-key-card">
      <header><KeyRound size={19}/><div className="project-security-key-title"><strong>{t('Ключ','Key','密钥')} {i+1}</strong></div>
       <span className={'integration-settings-key-status '+(key.active?'contract-ok':'contract-muted')}>{key.active?t('Активен','Active','有效'):t('Отозван','Revoked','已撤销')}</span></header>
      <div>{[key.read?t('Чтение заказов','Read orders','读取订单'):'',key.create?t('Создание счетов','Create invoices','创建账单'):''].filter(Boolean).join(' · ')}</div>
     </article>)}
    </Card>
   </div>}
 </div>
}
