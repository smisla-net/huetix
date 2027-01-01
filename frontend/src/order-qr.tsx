import {useEffect,useState} from 'react';
import {LoaderCircle,QrCode} from 'lucide-react';
import {InvoiceQr} from './checkout/invoice-qr';
import {Dialog,DialogDescription,DialogPopup,DialogTitle,DialogTrigger} from './registry/ui/dialog';
import {Button} from './registry/ui/button';
import {translate} from './project-config';
import type {Lang} from './locale';
import {withCurrentCheckoutHref,type CheckoutLinkAccess} from './owner';

// The device opening the link obtains current payment instructions from
// checkout. Never derive an amount or a wallet URI from the order summary.
export function OrderQr({lang,access,receipt,trade,ready,renew}:{
 lang:Lang;access:CheckoutLinkAccess;receipt:boolean;trade:string;ready:boolean;renew?:()=>void;
}){
 const t=translate(lang);
 const title=receipt?t('QR-код квитанции','Receipt QR code','收据二维码'):
  t('QR-код ссылки на оплату','Payment link QR code','付款链接二维码');
 const [open,setOpen]=useState(false);
 const [attempt,retry]=useState(0);
 const [result,setResult]=useState<{access:CheckoutLinkAccess;href?:string}>();
 const visible=open&&ready&&result?.access===access&&access.current()?result:undefined;
 useEffect(()=>{
  if(!open)return;
  const ctl=new AbortController(),{signal}=ctl;
  const current=()=>!document.hidden&&!signal.aborted;
  const withdraw=()=>{ctl.abort();setResult(undefined);setOpen(false)};
  const check=()=>{if(!current()||!access.current())withdraw()};
  document.addEventListener('visibilitychange',check,{signal});
  window.addEventListener('pagehide',withdraw,{signal});
  const timer=setInterval(check,1000);
  const failed=()=>{if(current())setResult({access})};
  // Even a settled receipt can lose its session in another tab. Keep the
  // existing image during a bounded recheck, never through a failed read.
  let next:number|undefined,deadline:number|undefined;
  const verify=async()=>{
   if(!current()||!access.current()){withdraw();return}
   const request=new AbortController();
   deadline=window.setTimeout(()=>{request.abort();failed()},6000);
   try{
    const ok=await withCurrentCheckoutHref(access,AbortSignal.any([signal,request.signal]),current,href=>setResult({access,href}));
    if(ok&&current())next=window.setTimeout(verify,10000);
    else failed();
   }catch{failed()}
   finally{clearTimeout(deadline)}
  };
  if(ready)void verify();
  return ()=>{ctl.abort();clearInterval(timer);clearTimeout(next);clearTimeout(deadline)};
 },[access,open,attempt,ready]);
 return <Dialog open={open} onOpenChange={next=>{setResult(undefined);setOpen(next)}}>
  {ready&&<DialogTrigger render={<Button type="button" variant="ghost" size="icon-sm" aria-label={title} title={title} data-order-qr/>}><QrCode/></DialogTrigger>}
  <DialogPopup className="order-share-dialog" bottomStickOnMobile={false}>
   <DialogTitle>{title}</DialogTitle>
   <DialogDescription>{trade}</DialogDescription>
   <div className="order-share-code" data-checkout-qr role="status">
    {visible?.href?<InvoiceQr payload={visible.href}/>:visible?
     <div className="grid justify-items-center gap-3">
      <span>{t('Ссылка недоступна','Link unavailable','链接不可用')}</span>
      <Button type="button" variant="outline" size="sm" data-retry-qr onClick={()=>{
       setResult(undefined);if(renew)renew();else retry(value=>value+1);
      }}>{t('Проверить снова','Check again','重新检查')}</Button>
     </div>:
     <LoaderCircle className="animate-spin" aria-label={t('Загрузка','Loading','加载中')}/>}
   </div>
  </DialogPopup>
 </Dialog>;
}
