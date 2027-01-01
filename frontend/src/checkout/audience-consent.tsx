import {useEffect,useState} from 'react';
import {Button} from '../registry/ui/button';
import './audience-consent.css';
import type {Lang} from '../i18n';

type Consent={ticket:string;mode:'device'|'country'|'both'};
function privacySignal(){
 return navigator.doNotTrack==='1'||(navigator as Navigator&{globalPrivacyControl?:boolean}).globalPrivacyControl===true;
}

export function AudienceConsent({trade,lang}:{trade:string;lang:Lang}){
 const [permission,setPermission]=useState<Consent>();
 const [declined,decline]=useState(false);
 const [pending,busy]=useState(false);
 const [failed,fail]=useState(false);
 const endpoint='/api/portal/checkout/'+trade+'/audience';
 useEffect(()=>{
  if(!/^[A-Za-z0-9]{18}$/.test(trade)||privacySignal())return;
  const controller=new AbortController();
  let requested=false;
  const request=()=>{
   if(requested||document.visibilityState!=='visible')return;
   requested=true;
   void fetch(endpoint,{signal:controller.signal,cache:'no-store',credentials:'omit',redirect:'error',mode:'same-origin'})
    .then(async result=>result.status===200?result.json():undefined).then(response=>{
     const p=response?.data;
     if(!controller.signal.aborted&&response?.code===200&&p&&typeof p.ticket==='string'&&p.ticket.length<=512&&
      ['device','country','both'].includes(p.mode))setPermission(p);
    }).catch(()=>{});
  };
  const frame=requestAnimationFrame(request);
  document.addEventListener('visibilitychange',request);
  return()=>{controller.abort();cancelAnimationFrame(frame);document.removeEventListener('visibilitychange',request)};
 },[endpoint,trade]);

 if(!permission||declined)return null;
 const t=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='zh-Hans'?zh:en;
 const collected=permission.mode==='both'?t('страну и тип устройства','country and device category','国家和设备类别'):
  permission.mode==='device'?t('тип устройства','device category','设备类别'):t('страну','country','国家');
 async function consent(){
  if(!permission||pending||privacySignal()||document.visibilityState!=='visible')return;
  busy(true);fail(false);
  try{
   const response=await fetch(endpoint,{method:'POST',mode:'same-origin',credentials:'omit',redirect:'error',
    headers:{'Content-Type':'application/json'},body:JSON.stringify({ticket:permission.ticket,consent:true}),
    cache:'no-store',signal:AbortSignal.timeout(1500)});
   if(response.status!==204)throw Error();
   decline(true);
  }catch{fail(true)}
  finally{busy(false)}
 }
 return <aside className="checkout-audience-consent">
  <p>{t('Для статистики можно учесть ','For checkout statistics, share ','用于结账统计，可分享')+collected+
    t('. Это не влияет на платёж.','. This does not affect payment.','。此操作不影响付款。')}</p>
  <div>
   <Button type="button" variant="outline" size="sm" disabled={pending} onClick={()=>void consent()}>{t('Разрешить','Allow','允许')}</Button>
   <Button type="button" variant="ghost" size="sm" onClick={()=>decline(true)} disabled={pending}>{t('Пропустить','Skip','跳过')}</Button>
  </div>
  {failed&&<small role="status">{t('Статистика недоступна','Statistics unavailable','统计不可用')}</small>}
 </aside>;
}
