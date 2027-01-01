import {useEffect,useRef,useState} from 'react';
import {ArrowRight,Languages,Moon,Sun,Expand,Settings2,ImagePlus,Monitor,Palette,RotateCcw,Slash,Smartphone,Store} from 'lucide-react';
import {BrandMark} from './brand-mark';
import {Menu,MenuTrigger,MenuPopup,MenuItem} from './registry/ui/menu';
import {selectedSupportProject} from './project-support-read';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Input} from './registry/ui/input';
import {Dialog,DialogPopup,DialogTitle,DialogTrigger,DialogDescription} from './registry/ui/dialog';
import {ChoiceSelect} from './choice-select';
import {languageNames,type Lang} from './i18n';
import {Picture,photoData,type Brand} from './checkout-contact';
import {methodLabels} from './payment-methods-i18n';
import {invoiceMethods,isInvoiceMethod,type InvoiceMethod} from './ordinary-invoice-wire';
import type {Owner} from './owner';
import type {Preferences} from './workspace';
import './owner-workspace.css';
import './brand-preview.css';
import './project-guest-locks.css';

const colors:Record<string,string>={blue:'#497aef',green:'#11a487',purple:'#a465cf',orange:'#d9833e'};
type Props={owner:Owner;projectID:string;lang:Lang;draft:Preferences;saved:Preferences;change:(patch:Partial<Preferences>)=>void;note:string;pending:boolean;error:boolean;save:()=>void;reset:()=>void};
export function AppearancePanel({owner,projectID,lang,draft,saved,change,note,pending,error,save,reset}:Props){
 const t=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
 const readOnly=!!owner.guest;
 const merchant=selectedSupportProject(owner.getSnapshot())?.name||'Huetix';
 const fileInput=useRef<HTMLInputElement>(null);
 const [badPhoto,fail]=useState(false);
 const changed=JSON.stringify(draft)!==JSON.stringify(saved);
 const swatches=[['',t('Без цвета','No color','无颜色')],['blue',t('Синий','Blue','蓝色')],['green',t('Зелёный','Green','绿色')],['purple',t('Фиолетовый','Purple','紫色')],['orange',t('Оранжевый','Orange','橙色')]];
 const [methods,setMethods]=useState<InvoiceMethod[]>();
 useEffect(()=>{
  const c=new AbortController();
  owner.workspace('projects/'+projectID+'/links',c.signal).then(value=>{
   const list=(value as {methods?:unknown}).methods;
   if(!c.signal.aborted)setMethods(Array.isArray(list)?list.filter(isInvoiceMethod):[]);
  }).catch(()=>{if(!c.signal.aborted)setMethods([])});
  return ()=>c.abort();
 },[owner,projectID]);
 const more=t('Поддержка и возврат','Support and return','支持和返回');
 return <Card className="owner-panel" data-project-brand data-guest-project-lock={readOnly||undefined}>
  <h2><Palette/>{t('Оформление страницы оплаты','Checkout appearance','付款页外观')}<Dialog>
    <DialogTrigger render={<button type="button" className="ml-auto inline-flex items-center justify-center size-5 text-muted-foreground hover:text-foreground" aria-label={more} title={more}/> }><Settings2 size={16}/></DialogTrigger>
    <DialogPopup className="op-dialog"><DialogTitle>{more}</DialogTitle><DialogDescription className="sr-only">{merchant}</DialogDescription>
     <fieldset className="owner-fields" disabled={readOnly||pending}>
    <label className="owner-check"><input type="checkbox" checked={draft.purpose} onChange={e=>change({purpose:e.target.checked})}/>{t('Показывать номер заказа','Show order number','显示订单号')}</label>
     <div className="owner-fields">
      <label>{t('Вернуться в магазин','Return to store','返回商店')}<Input type="url" maxLength={512} placeholder="https://" value={draft.return_url??''} onChange={e=>change({return_url:e.target.value})}/></label>
      <label className="owner-check"><input type="checkbox" checked={draft.support} onChange={e=>change({support:e.target.checked})}/>{t('Чат поддержки','Support chat','支持聊天')}</label>
      <label className="owner-check"><input type="checkbox" checked={draft.audience} onChange={e=>change({audience:e.target.checked})}/>{t('Считать запросы страницы оплаты','Count checkout requests','统计付款请求')}</label>
     </div>
     </fieldset>
     <Button disabled={readOnly||pending||!changed} onClick={save}>{t('Опубликовать','Publish','发布')}</Button>
     {error?<p role="alert">{t('Не удалось сохранить настройки.','Unable to save settings.','保存失败。')}</p>:note&&<output>{note}</output>}
    </DialogPopup>
   </Dialog></h2>
  <fieldset className="owner-split" disabled={pending}>
   <fieldset className="owner-fields" disabled={readOnly}>
    <label>{t('Название на странице оплаты','Checkout name','付款页名称')}<Input data-brand-title maxLength={64} value={draft.title} placeholder={merchant} onChange={e=>change({title:e.target.value})}/></label>
    <ChoiceSelect disabled={readOnly||pending} value={draft.language} label={t('Язык по умолчанию','Default language','默认语言')} lang={lang} options={[{value:'',label:t('Язык браузера','Browser language','浏览器语言')},...Object.entries(languageNames).map(([key,label])=>({value:key==='zh-Hans'?'zh':key,label}))]} onChange={language=>change({language})}/>
    <div className="owner-field"><span>{t('Акцент','Accent','强调色')}</span>
     <div className="owner-actions" role="group" aria-label={t('Акцент','Accent','强调色')}>
      {swatches.map(([color,label])=><button key={color} type="button" className="owner-swatch" data-accent={color||'none'} aria-label={label} title={label} aria-pressed={draft.accent===color} style={{backgroundColor:colors[color]}} onClick={()=>change({accent:color})}>{!color&&<Slash size={14} aria-hidden/>}</button>)}
     </div>
    </div>
    <div className="brand-upload">
     <input hidden ref={fileInput} type="file" accept="image/png,image/jpeg,image/webp" onChange={e=>{const file=e.target.files?.[0];if(file){fail(false);void photoData(file,192).then(logo=>change({logo})).catch(()=>fail(true))}e.target.value=''}}/>
     <Button variant="outline" type="button" onClick={()=>fileInput.current?.click()}><ImagePlus size={16}/>{draft.logo?t('Заменить логотип','Replace logo','更换标志'):t('Загрузить логотип','Upload logo','上传标志')}</Button>
     {draft.logo&&<Button type="button" variant="ghost" onClick={()=>change({logo:''})}>{t('Убрать','Remove','移除')}</Button>}
    </div>
    {badPhoto&&<p role="alert">{t('Не удалось загрузить логотип','Could not load logo','加载失败')}</p>}
    <label className="owner-check"><input type="checkbox" checked={!draft.hide_purpose} onChange={e=>change({hide_purpose:!e.target.checked})}/>{t('Показывать назначение платежа','Show payment purpose','显示付款用途')}</label>

   </fieldset>
   <Preview brand={{...draft,title:draft.title||merchant}} lang={lang} methods={methods}/>
  </fieldset>
  <div className="owner-actions">
   <Button data-workspace-submit disabled={readOnly||!changed||pending} onClick={save}>{t('Опубликовать','Publish','发布')}</Button>
   <Button variant="outline" onClick={reset} disabled={readOnly||pending||!changed&&!error}>{t('Сбросить изменения','Reset changes','重置更改')}</Button>
   {saved.previous&&<Button variant="ghost" disabled={readOnly||pending} onClick={()=>change({return_url:'',help_url:'',...saved.previous})}>{t('Предыдущая версия','Previous version','上一版')}</Button>}
  </div>


  {error?<p role="alert">{t('Не удалось сохранить. Проверьте HTTPS-ссылки и обновите данные.','Check the HTTPS links and reload settings.','请检查 HTTPS 链接并刷新。')}</p>:note&&<output data-workspace-saved>{note}</output>}
 </Card>
}

function Preview({brand,lang,methods}:{brand:Brand;lang:Lang;methods?:InvoiceMethod[]}){
 const t=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
 const title=t('Предпросмотр','Preview','预览'),full=t('Открыть предпросмотр','Open preview','打开预览'),restart=t('Начать заново','Restart preview','重新预览');
 const [opened,open]=useState(false),[phone,setPhone]=useState(false),[refresh,setRefresh]=useState(0);
 const [selectedLanguage,setLocale]=useState<Lang>();
 const [dark,changeTheme]=useState(()=>document.documentElement.classList.contains('dark'));
 const locale=selectedLanguage??(brand.language==='zh'?'zh-Hans':brand.language==='en'||brand.language==='ru'?brand.language:lang);
 const name=brand.title||'Huetix';
 // A settings preview has no invoice. Never borrow a customer's order for it.
 const description=[
  brand.purpose&&t('Номер заказа','Order number','订单号'),
  !brand.hide_purpose&&t('Назначение платежа','Payment purpose','付款用途'),
 ].filter(Boolean).join(' · ');
 return <div className="owner-brand-preview checkout-preview-preview" style={{borderTopColor:colors[brand.accent]}}>
  {brand.logo?<Picture value={brand.logo}/>:<Store aria-hidden/>}
  <strong>{name}</strong>
  <b data-preview-invoice>—</b>
  {description&&<span>{description}</span>}
  <Dialog open={opened} onOpenChange={open}>
   <DialogTrigger render={<Button variant="outline" type="button" data-open-checkout-preview/>}><Expand size={15}/>{full}</DialogTrigger>
   <DialogPopup className="checkout-preview-preview-popup" data-checkout-preview>
    <header>
     <DialogTitle>{title}</DialogTitle>
     <DialogDescription className="sr-only">{name}</DialogDescription>
     <div className="checkout-preview-preview-views" role="group" aria-label={t('Устройство','Device','设备')}>
      {([[false,Monitor,t('Компьютер','Desktop','电脑')],[true,Smartphone,t('Телефон','Phone','手机')]] as const).map(([mobile,Icon,label])=>
       <Button type="button" size="icon-sm" variant="ghost" key={label} title={label} aria-label={label} aria-pressed={phone===mobile} onClick={()=>setPhone(mobile)}><Icon size={16}/></Button>
      )}
     </div>
     <Button type="button" size="icon" variant="ghost" aria-label={restart} title={restart} onClick={()=>setRefresh(n=>n+1)} data-preview-restart><RotateCcw size={16}/></Button>
    </header>
    <div className="checkout-preview-preview-stage" data-phone={phone}>
     {opened&&<div className={dark?"hx-preview-document dark":"hx-preview-document"} key={refresh}>
      <div className="checkout-page payment-methods-page"><div className="checkout-shell">
       <div role="banner" className="checkout-header">
        <div className="brand"><BrandMark/><span>Huetix</span></div>
        <div className="checkout-controls">
         <Button variant="ghost" size="icon" aria-label={t('Изменить тему','Change theme','切换主题')} onClick={()=>changeTheme(!dark)}>{dark?<Sun/>:<Moon/>}</Button>
         <Menu><MenuTrigger render={<Button variant="ghost" size="icon" aria-label={t('Язык','Language','语言')}/> }><Languages/></MenuTrigger>
          <MenuPopup align="end">{(Object.keys(languageNames) as Lang[]).map(item=><MenuItem key={item} onClick={()=>setLocale(item)}>{languageNames[item]}</MenuItem>)}</MenuPopup>
         </Menu>
        </div>
       </div>
       <Card className="checkout-card payment-methods-card" data-checkout-accent={brand.accent}>
        {brand.logo&&<Picture value={brand.logo}/>}<h1 className="checkout-merchant">{name}</h1>
        <div className="methods-invoice"><strong data-preview-invoice>—</strong>{description&&<span>{description}</span>}</div>
        <PreviewMethods methods={methods} lang={locale}/>
       </Card>
       <footer className="checkout-footer"><span>Powered by Huetix</span></footer>
      </div></div>
     </div>}
    </div>
   </DialogPopup>
  </Dialog>
 </div>
}

function PreviewMethods({lang,methods}:{lang:Lang;methods?:InvoiceMethod[]}){
 const [coin,select]=useState(''),[rail,choose]=useState('');
 const m=methodLabels[lang],choices=methods?.map(id=>({id,parts:invoiceMethods[id].split(' · ')}));
 if(!choices?.length)return <div className="methods-empty" role="status">{methods?m.emptyTitle:'…'}</div>;
 return <section className="methods-body"><h2>{m.title}</h2>
  <div className="pricing-method-selects">
   <ChoiceSelect lang={lang} label={m.coin} placeholder={m.chooseCoin} value={coin} onChange={v=>{select(v);choose('')}} options={Array.from(new Set(choices.map(c=>c.parts[0]))).map(value=>({value,label:value}))}/>
   <ChoiceSelect lang={lang} label={m.network} placeholder={m.chooseNetwork} disabled={!coin} value={rail} onChange={choose} options={choices.filter(c=>c.parts[0]===coin).map(c=>({value:c.id,label:c.parts[1]}))}/>
  </div>
  <div className="method-continue"><Button size="lg" disabled>{lang==='ru'?'Подтвердить способ':lang==='en'?'Confirm method':'确认支付方式'}<ArrowRight size={16}/></Button></div>
 </section>
}
