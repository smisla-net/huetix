import {useEffect,useState} from 'react';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import {OperationsPicker as Picker,useOperation,words} from './operations-shared';
import {DataRow,Notice} from './operator-read-box';
import {rateCurrencies} from './rate-rule-model';
import type {Owner} from './owner';
import type {Lang} from './i18n';

type Rule={fiat:string;rate?:string;expires_at?:string;active:boolean;current_signing_version:number;signing_version?:number};
type Props={owner:Owner;id:string;lang:Lang;currency:string;disabled:boolean;choose:(value:string)=>void;clear:()=>void};
const validRate=/^(0|[1-9][0-9]{0,28})(\.[0-9]{1,18})?$/;

export function ManualMerchantRate({owner,id,lang,currency,choose,clear,disabled}:Props){
 const readOnly=!!owner.guest;
 const t=words(lang);
 const [rule,setRule]=useState<Rule>();
 const [loading,setLoading]=useState(true);
 const [failed,fail]=useState(false);
 const [ack,setAck]=useState(false);
 const [rate,setRate]=useState('');
 const [hours,setHours]=useState('1');
 const {operation,busy,error}=useOperation();
 const endpoint='projects/'+id+'/sdk-manual/'+currency;

 useEffect(()=>{
  const request=new AbortController();
  setRule(undefined);setAck(false);fail(false);setLoading(true);
  void owner.workspace(endpoint,request.signal).then(raw=>{
   const current=raw as Rule;
   if(request.signal.aborted)return;
   if(current.fiat!==currency||typeof current.active!=='boolean')throw new Error('Unexpected rate');
   setRule(current);setRate(current.rate??'');
  }).catch(()=>{if(!request.signal.aborted)fail(true)}).finally(()=>{if(!request.signal.aborted)setLoading(false)});
  return ()=>request.abort();
 },[currency,endpoint,owner]);

 function publish(disable=false){
  if(readOnly||busy||loading||!disable&&(!ack||!rule?.current_signing_version||!validRate.test(rate)||!/[1-9]/.test(rate)||Number(hours)<1||Number(hours)>24))return;
  void operation(async signal=>{
   const result=await owner.workspace(endpoint,signal,{fiat:currency,rate:disable?'':rate,hours:disable?0:Number(hours),confirm:true,signing_version:rule?.current_signing_version??0}) as Rule;
   if(signal.aborted)return;
   if(result.fiat!==currency||typeof result.active!=='boolean')throw new Error('Unexpected rate');
   setRule(result);setAck(false);
  });
 }

 return <details className="operations-details" data-sdk-manual data-rule-active={rule?.active??false}>
  <summary>{t('Ручной курс · USDT BSC','Manual rate · USDT BSC','手动汇率 · USDT BSC')}</summary>
  <div className="op-fields">
   <Picker label={t('Валюта счёта','Invoice currency','账单货币')} value={currency} disabled={busy||disabled} options={rateCurrencies.map(value=>({value,label:value}))}
    onChange={value=>{choose(value);clear();}}/>
   {rule&&<DataRow name={t('Текущий ключ проекта','Current project key','当前项目密钥')} value={rule.current_signing_version?'#'+rule.current_signing_version:t('Не настроен','Unconfigured','未配置')}/>}
   {rule?.rate&&<>
    <DataRow name={t('Сохранённый курс','Saved rate','保存的汇率')} value={rule.rate+' '+currency+' / USDT'}/>
    <DataRow name={t('Действует до','Expires at','截止时间')} value={rule.expires_at?.slice(0,16).replace('T',' ')+' UTC'}/>
    <DataRow name={t('Версия ключа v3','v3 key version','v3 密钥版本')} value={'#'+rule.signing_version}/>
   </>}
   {failed?<Notice error>{t('Ручной курс недоступен','Manual rate unavailable','手动汇率不可用')}</Notice>:<>
    <label className="op-field"><span>{currency} / USDT</span>
     <Input name="manual_rate" inputMode="decimal" value={rate} maxLength={48} disabled={readOnly||busy||loading} onChange={e=>{setRate(e.target.value);setAck(false);}}/>
    </label>
    <label className="op-field"><span>{t('Действует, часов','Valid for, hours','有效期，小时')}</span>
     <Input type="number" min={1} max={24} step={1} value={hours} disabled={readOnly||busy||loading} onChange={e=>{setHours(e.target.value);setAck(false);}}/>
    </label>
    <label className="hx-ops-check"><input type="checkbox" name="manual_v3_ack" checked={ack} disabled={readOnly||busy||loading} onChange={e=>setAck(e.target.checked)}/>
     {t('Получатель проекта принимает подписанные уведомления huetix-paid-v3. Текущий ключ закрепится за этим курсом.','The project endpoint accepts signed huetix-paid-v3 notifications. This rate keeps the current key.','项目接收端接受签名的 huetix-paid-v3 通知。当前密钥将与此汇率绑定。')}
    </label>
    <div className="op-actions">
     <Button type="button" variant="outline" data-sdk-manual-publish disabled={readOnly||busy||loading||!rule?.current_signing_version||!ack||!validRate.test(rate)||!/[1-9]/.test(rate)||!Number.isInteger(Number(hours))||Number(hours)<1||Number(hours)>24}
      onClick={()=>publish()}>{t('Опубликовать курс','Publish rate','发布汇率')}</Button>
     {rule?.rate&&<Button type="button" variant="outline" data-sdk-manual-disable disabled={readOnly||busy||loading} onClick={()=>publish(true)}>{t('Отключить выдачу','Pause issuance','暂停开单')}</Button>}
    </div>
   </>}
   {error&&<Notice error>{t('Курс не сохранён. Проверьте адрес BSC и текущую версию вебхука, затем откройте раздел заново.','Rate not saved. Check the BSC address and current webhook version, then reopen this section.','汇率未保存。请检查 BSC 地址与当前回调版本，然后重新打开此区域。')}</Notice>}
  </div>
 </details>;
}
