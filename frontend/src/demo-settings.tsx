import {useEffect,useRef,useState} from 'react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Input} from './registry/ui/input';
import {Select,SelectItem,SelectPopup,SelectTrigger,SelectValue} from './registry/ui/select';
import {demoOwnerPage,type Owner} from './owner';
import type {Lang} from './i18n';
import {demoLocalReceipt,translate} from './project-config';
import './demo-settings.css';

type Option={method:string;address:string;callback:string;version:number};
type Selection=Option&{min_usd:string;max_usd:string};
type Project={id:string;name:string;options:Option[]};
type Snapshot={origin:string;revision:number;project:string;enabled:boolean;methods:Selection[];projects:Project[]};
type Write={revision:number;enabled:false}|{revision:number;enabled:true;project:string;methods:Selection[]};

export const demoSettingsTitle=(lang:Lang)=>translate(lang)('Публичное демо','Public demo','公开演示');

function cents(value:string){
 if(!/^\d{1,5}(?:\.\d{1,2})?$/.test(value))return undefined;
 const [whole,fraction='']=value.split('.');
 const result=Number(whole)*100+Number(fraction.padEnd(2,'0'));
 return result>=1&&result<=1_000_000?result:undefined;
}
function validLimits(option:Selection){
 const min=cents(option.min_usd),max=cents(option.max_usd);
 return min!==undefined&&max!==undefined&&min<=max;
}
function sameOption(a:Option,b:Option){
 return a.method===b.method&&a.address===b.address&&a.callback===b.callback&&a.version===b.version;
}
function sameSelection(a:Selection,b:Selection){
 return sameOption(a,b)&&cents(a.min_usd)===cents(b.min_usd)&&cents(a.max_usd)===cents(b.max_usd);
}
function confirmed(current:Snapshot,write:Write){
 if(current.enabled!==write.enabled||current.revision<write.revision)return false;
 return !write.enabled||(current.project===write.project&&current.methods.length===write.methods.length&&
  write.methods.every(method=>current.methods.some(item=>sameSelection(item,method))));
}
function validOption(option:Option){
 return !!option&&typeof option.method==='string'&&!!option.method&&typeof option.address==='string'&&!!option.address&&
  typeof option.callback==='string'&&Number.isSafeInteger(option.version)&&option.version>=0;
}
function uniqueMethods(options:Option[]){return new Set(options.map(o=>o.method)).size===options.length;}
function parse(raw:unknown):Snapshot{
 const row=raw as Snapshot;
 if(!row||typeof row.origin!=='string'||!Number.isSafeInteger(row.revision)||row.revision<0||typeof row.project!=='string'||
  typeof row.enabled!=='boolean'||!Array.isArray(row.methods)||!row.methods.every(option=>validOption(option)&&validLimits(option))||
  !uniqueMethods(row.methods)||!Array.isArray(row.projects)||!row.projects.every(project=>!!project&&typeof project.id==='string'&&!!project.id&&
   typeof project.name==='string'&&Array.isArray(project.options)&&project.options.every(validOption)&&uniqueMethods(project.options))||
  new Set(row.projects.map(p=>p.id)).size!==row.projects.length)throw new Error('invalid_demo_settings');
 const url=new URL(row.origin);
 if(!['https:','http:'].includes(url.protocol)||url.origin!==row.origin||url.username||url.password)throw new Error('invalid_demo_origin');
 return row;
}

export function DemoSettings({owner,lang}:{owner:Owner;lang:Lang}){
 const t=translate(lang);
 const [saved,setSaved]=useState<Snapshot>();
 const [project,setProject]=useState(''),[selected,setSelected]=useState<Selection[]>([]),[approved,setApproved]=useState(false);
 const [busy,setBusy]=useState(false),[failed,setFailed]=useState(false),[updated,setUpdated]=useState(false);
 const request=useRef<AbortController|null>(null);
 async function load(write?:Write){
  if(request.current||!demoOwnerPage())return;
  const ctl=new AbortController();request.current=ctl;setBusy(true);setFailed(false);setUpdated(false);setApproved(false);
  try{
   const current=parse(await owner.workspace('demo',ctl.signal,write));
   if(ctl.signal.aborted)return;
   if(write&&!confirmed(current,write))throw new Error('unconfirmed_demo_write');
   const available=current.projects.find(p=>p.id===current.project)??current.projects[0];
   setSaved(current);setProject(available?.id??'');
   setSelected(available?.id===current.project?current.methods.filter(method=>available.options.some(option=>sameOption(method,option))):[]);
   setUpdated(!!write);
  }catch{if(!ctl.signal.aborted)setFailed(true);}
  finally{if(request.current===ctl){request.current=null;setBusy(false);}}
 }
 useEffect(()=>{
  setSaved(undefined);setProject('');setSelected([]);void load();
  return ()=>{request.current?.abort();request.current=null;};
 },[owner]);
 if(!demoOwnerPage())return null;
 const options=saved?.projects.find(item=>item.id===project)?.options??[];
 const stale=!!saved?.methods.some(method=>!saved.projects.find(item=>item.id===saved.project)?.options.some(option=>sameOption(method,option)));
 function changeProject(value:string){setProject(value);setSelected([]);setApproved(false);setUpdated(false);}
 function toggle(option:Option,checked:boolean){
  setSelected(previous=>checked?[...previous,{...option,min_usd:'0.01',max_usd:'1.00'}]:previous.filter(item=>item.method!==option.method));
  setApproved(false);setUpdated(false);
 }
 function limit(method:string,key:'min_usd'|'max_usd',value:string){
  setSelected(previous=>previous.map(item=>item.method===method?{...item,[key]:value}:item));setApproved(false);setUpdated(false);
 }
 const canSave=!!saved&&!busy&&!failed&&approved&&!!project&&selected.length>0&&selected.every(validLimits);
 return <Card className="installation-card demo-settings" data-demo-settings>
  <header className="installation-card-head"><h2>{demoSettingsTitle(lang)}</h2></header>
  <div className="installation-body">
   <p>{t('Публичное демо создаёт реальные счета проекта. Разрешайте только реквизиты, которые вы проверили.','The public demo creates real project invoices. Enable only the payment details you have verified.','公开演示会创建真实项目账单。请仅启用您已核实的付款信息。')}</p>
   {saved&&<>
    <div className="demo-settings-status"><strong>{saved.enabled?t('Демо включено','Demo enabled','演示已启用'):t('Демо остановлено','Demo stopped','演示已停止')}</strong>
     <a href={saved.origin} target="_blank" rel="noopener noreferrer">{saved.origin}</a>
    </div>
    <Button type="button" variant="destructive-outline" data-demo-stop disabled={busy} onClick={()=>void load({revision:saved.revision,enabled:false})}>{t('Остановить создание счетов','Stop creating invoices','停止创建账单')}</Button>
    {stale&&<div role="alert" className="demo-settings-warning">
      <strong>{t('Реквизиты изменились. Проверьте и подтвердите их заново.','Saved payment details have changed. Review and approve them again.','已保存的付款信息发生变化，请重新核实并确认。')}</strong>
      {saved.methods.filter(method=>!saved.projects.find(item=>item.id===saved.project)?.options.some(option=>sameOption(method,option))).map(method=><div key={method.method} className="demo-settings-pins"><span>{method.method}</span><code>{method.address}</code><code>{demoLocalReceipt(method.callback,saved.project)?t('Подтверждение в Huetix','Huetix confirmation','Huetix 确认'):method.callback}</code></div>)}
    </div>}
    {saved.projects.length===0?<p>{t('Создайте проект и настройте адреса получения.','Create a project and configure its receiving addresses.','请先创建项目并配置收款地址。')}</p>:<>
     <label htmlFor="demo-project">{t('Проект','Project','项目')}</label>
     <Select items={saved.projects.map(p=>({value:p.id,label:p.name}))} value={project} disabled={busy} onValueChange={v=>{if(v)changeProject(v)}}>
      <SelectTrigger id="demo-project"><SelectValue/></SelectTrigger><SelectPopup>{saved.projects.map(p=><SelectItem key={p.id} value={p.id}>{p.name}</SelectItem>)}</SelectPopup>
     </Select>
     {options.length===0&&<p>{t('Нет доступных способов оплаты. Проверьте настройки проекта.','No eligible payment methods. Check the project configuration.','没有可用的支付方式，请检查项目配置。')}</p>}
     {options.map(option=>{
      const choice=selected.find(item=>item.method===option.method);
      return <fieldset key={option.method} className="demo-settings-method" disabled={busy}>
       <legend><label className="demo-settings-check"><input type="checkbox" checked={!!choice} onChange={event=>toggle(option,event.target.checked)}/><strong>{option.method}</strong></label></legend>
       <div className="demo-settings-pins"><span>{t('Адрес получателя','Recipient address','收款地址')}</span><code>{option.address}</code>{demoLocalReceipt(option.callback,project)?<><span>{t('Подтверждение','Confirmation','确认')}</span><code>Huetix</code></>:<><span>{t('URL обратного вызова','Callback URL','回调网址')}</span><code>{option.callback}</code></>}</div>
       {choice&&<div className="demo-settings-limits">
        <label>{t('Мин., USD','Min, USD','最低金额 (USD)')}<Input nativeInput inputMode="decimal" value={choice.min_usd} aria-invalid={!validLimits(choice)} onChange={event=>limit(option.method,'min_usd',event.target.value)}/></label>
        <label>{t('Макс., USD','Max, USD','最高金额 (USD)')}<Input nativeInput inputMode="decimal" value={choice.max_usd} aria-invalid={!validLimits(choice)} onChange={event=>limit(option.method,'max_usd',event.target.value)}/></label>
       </div>}
      </fieldset>;
     })}
     {selected.length>0&&<>
      <p className="demo-settings-hint">{t('Допустимый диапазон: 0,01–10 000 USD на один счёт.','Allowed amount range per invoice: 0.01–10,000 USD.','每张账单允许金额为 0.01–10,000 USD。')}</p>
      <label className="demo-settings-check"><input type="checkbox" checked={approved} disabled={busy} onChange={event=>setApproved(event.target.checked)}/>{selected.every(option=>demoLocalReceipt(option.callback,project))?t('Я подтверждаю указанные адреса получателей и лимиты выбранных способов оплаты.','I approve the exact receiving addresses and limits shown for the selected payment methods.','我确认所选支付方式显示的完整收款地址及金额限制。'):t('Я подтверждаю указанные адреса получателей, полные URL обратных вызовов и лимиты выбранных способов оплаты.','I approve the exact recipient addresses, full callback URLs and limits shown for the selected payment methods.','我确认所选支付方式显示的完整收款地址、回调网址及金额限制。')}</label>
      <Button type="button" data-demo-save disabled={!canSave} onClick={()=>void load({revision:saved.revision,enabled:true,project,methods:selected})}>{t('Подтвердить и включить демо','Approve and enable demo','确认并启用演示')}</Button>
     </>}
    </>}
   </>}
   {busy&&<p role="status">{t('Загрузка…','Loading…','正在加载…')}</p>}
   {updated&&<p role="status">{t('Настройки сохранены.','Settings saved.','设置已保存。')}</p>}
   {failed&&<p role="alert">{t('Результат не подтверждён. Обновите данные.','Result unconfirmed. Reload before approving changes.','结果未确认。请刷新后再确认更改。')}</p>}
   <Button type="button" variant="outline" disabled={busy} onClick={()=>void load()}>{t('Обновить','Reload','刷新')}</Button>
  </div>
 </Card>;
}
