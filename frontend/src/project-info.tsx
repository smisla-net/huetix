import {useEffect,useRef,useState,type FormEvent} from 'react';
import {CheckCircle2,Globe2,LockKeyhole} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Input} from './registry/ui/input';
import type {Owner} from './owner';
import type {Lang} from './i18n';
import './project-domain.css';

type Info={name:string;domain:string;checkout_origin:string};
const isInfo=(value:unknown):value is Info=>
 typeof value==='object'&&value!==null&&'name' in value&&typeof value.name==='string'&&
 'domain' in value&&typeof value.domain==='string'&&'checkout_origin' in value&&typeof value.checkout_origin==='string';

export function ProjectInfo({owner,projectID,lang,domainOnly=false,scroll=false,support='',updateSupport}:{owner:Owner;projectID:string;lang:Lang;domainOnly?:boolean;scroll?:boolean;support?:string;updateSupport?:(value:string)=>Promise<void>}){
 const readOnly=!!owner.guest;
 const t=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
 const [help,setHelp]=useState(support);
 useEffect(()=>setHelp(support),[support]);
 const [saved,setSaved]=useState<Info>(),[name,setName]=useState(''),[domain,setDomain]=useState('');
 const [error,setError]=useState<'invalid'|'unknown'|'read'|'used'|'stale'>(),[pending,setPending]=useState(false),[confirmed,setConfirmed]=useState(false);
 const [needsReload,setNeedsReload]=useState(false);
 const [refresh,setRefresh]=useState(0),request=useRef<AbortController>(null);
 const path='projects/'+projectID+'/about';
 function apply(value:Info){setSaved(value);setName(value.name);setDomain(value.domain)}
 useEffect(()=>{
  const active=new AbortController();
  setError(undefined);setPending(true);setConfirmed(false);
  void owner.workspace(path,active.signal).then(value=>{
   if(!isInfo(value))throw Error();
   if(!active.signal.aborted)apply(value);
  }).catch(()=>{if(!active.signal.aborted)setError('read')}).finally(()=>{if(!active.signal.aborted)setPending(false)});
  return()=>{active.abort();request.current?.abort();request.current=null};
 },[path,owner,refresh]);
 const card=useRef<HTMLDivElement>(null);
 const loaded=!!saved;
 useEffect(()=>{
  if(!scroll||!loaded||!window.matchMedia('(max-width: 799px)').matches)return;
  const frame=requestAnimationFrame(()=>card.current?.scrollIntoView({block:'start',behavior:'instant'}));
  return ()=>cancelAnimationFrame(frame);
 },[scroll,loaded,projectID]);
 const changed=saved&&(saved.domain!==domain.trim()||!domainOnly&&(saved.name!==name.trim()||help.trim()!==support));
 async function save(event?:FormEvent){
  event?.preventDefault();
  if(readOnly||!saved||!changed||!name.trim()||pending||request.current)return;
  if(/[:/\\@%?#\s]/.test(domain.trim())){
   setError('invalid');
   return;
  }
  const active=new AbortController();request.current=active;
  setError(undefined);setPending(true);setConfirmed(false);
  try{
   if(domainOnly||saved.name!==name.trim()){
   const result=await owner.workspace(path,active.signal,{
    name:domainOnly?saved.name:name.trim(),domain:domain.trim(),previous_name:saved.name,previous_domain:saved.domain,
   });
   if(!isInfo(result))throw Error();
   if(!active.signal.aborted){apply(result);if(result.name!==saved.name)setNeedsReload(true)}
   }
   if(!active.signal.aborted&&updateSupport&&help.trim()!==support)await updateSupport(help.trim());
   if(!active.signal.aborted)setConfirmed(true);
  }catch(reason){
   const code=reason instanceof Error?reason.message:'';
   if(!active.signal.aborted)setError(code==='project.domain_used'?'used':code==='project.settings_changed'?'stale':code==='project.domain_invalid'?'invalid':'unknown');
  }finally{
   if(request.current===active){request.current=null;setPending(false)}
  }
 }
 if(domainOnly&&saved){
  const input=domain,invalid=!!error,status=error==='unknown'||error==='read'?'error':error;
  let defaultHost=t('Домен','Domain','域名');
  try {
   const origin=new URL(saved.checkout_origin);
   if(origin.protocol==='https:')defaultHost=origin.host;
  } catch { /* Without a valid origin, retain the localized label. */ }
  const edit=(host:string)=>{setError(undefined);setDomain(host)};
  return <Card ref={card} className="owner-panel hx-domain" data-project-domain>
   <h2><Globe2/>{t('Домен страницы оплаты','Checkout domain','付款页域名')}</h2>
   <div className="hx-domain-line">
    <div className="hx-domain-field">
     <LockKeyhole size={15} aria-hidden/><span>https://</span>
     <Input unstyled id="project-domain-input" placeholder={defaultHost} autoComplete="off" inputMode="url" autoCapitalize="off" spellCheck={false}
       aria-label={t('Домен','Domain','域名')} aria-invalid={invalid} aria-describedby="domain-help domain-result"
       disabled={readOnly||pending} maxLength={253} value={input} onChange={e=>edit(e.target.value.replace(/^https:\/\//i,''))}
       onKeyDown={e=>{if(e.key==='Enter'){e.preventDefault();if(changed)save()}}}/>
    </div>
    <Button type="button" data-save-domain disabled={readOnly||!changed||pending} onClick={()=>void save()}>{t('Сохранить','Save','保存')}</Button>
    {changed&&<Button type="button" variant="outline" disabled={pending} onClick={()=>edit(saved.domain)}>{t('Отмена','Cancel','取消')}</Button>}
   </div>
   <div className="hx-domain-info">
    <span id="domain-result" role={invalid?'alert':'status'} data-error={invalid}>
     {status==='used'?t('Домен уже занят другим проектом','Another project uses this domain','该域名已由其他项目使用'):
      status==='invalid'?t('Введите публичный домен без пути или порта','Enter a public domain without a path or port','输入公共域名，不包括路径或端口'):
      status==='error'?t('Не удалось сохранить домен','Could not save domain','无法保存域名'):
      status==='stale'?t('Домен изменён в другой вкладке','Domain changed in another tab','其他标签页已修改域名'):
      changed?(input.trim()?t('Только для новых ссылок','Only for new links','仅限新链接'):
       t('Новые ссылки будут на домене Huetix','New links will use the Huetix domain','新链接将使用 Huetix 域名')):
      saved.domain?<><CheckCircle2 size={15} aria-hidden/>{t('Новые ссылки','New links','新链接')} · {saved.domain}/pay/link/…</>:
      t('Используется домен Huetix','Using the Huetix domain','使用 Huetix 域名')}
    </span>
    {status==='stale'?<Button variant="ghost" type="button" size="sm" onClick={()=>{setRefresh(x=>x+1)}}>{t('Обновить','Reload','刷新')}</Button>:
    saved.domain&&!changed&&<Button type="button" variant="ghost" size="sm" disabled={readOnly||pending} onClick={()=>edit('')}>{t('Вернуть домен Huetix','Use Huetix domain','恢复 Huetix 域名')}</Button>}
   </div>
   <p id="domain-help" className="operations-hint">{t(
    'Настройте публичный DNS и HTTPS на прокси. Новая ссылка перенаправит покупателя на основной домен оплаты. Для действующих ссылок сохраняйте прежний домен.',
    'Configure public DNS and HTTPS on your proxy. A new link redirects buyers to the main checkout domain. Keep the old domain online while its links are active.',
    '请在代理上配置公共 DNS 和 HTTPS。新链接会将买家跳转到主付款域名。旧链接仍有效时，请保持旧域名可用。')}</p>
 </Card>;
}
 return <Card className="project-form-card project-about-form" data-project-name>
  {!saved&&pending&&<p role="status">{t('Загрузка…','Loading…','正在加载…')}</p>}
  {saved&&<form onSubmit={save}>
   <div className="project-field">
    <label htmlFor="project-name">{t('Название магазина','Store name','店铺名称')}</label>
    <Input id="project-name" autoComplete="off" value={name} onChange={e=>{setName(e.target.value);setConfirmed(false)}} maxLength={128} required disabled={readOnly||pending}/>
   </div>
   {updateSupport&&<div className="project-field">
    <label htmlFor="project-help">{t('Ссылка поддержки','Support URL','支持链接')}<span>{t('Необязательно','Optional','可选')}</span></label>
    <Input id="project-help" type="url" autoComplete="off" maxLength={512} value={help} onChange={e=>{setHelp(e.target.value);setConfirmed(false)}} disabled={readOnly||pending}/>
   </div>}
   <div className="project-form-actions">
    <Button type="submit" disabled={readOnly||!changed||pending||!name.trim()}>{t('Сохранить','Save','保存')}</Button>
    <Button type="button" variant="outline" disabled={!changed||pending} onClick={()=>{apply(saved);setHelp(support);setError(undefined)}}>{t('Отмена','Cancel','取消')}</Button>
   </div>
   {confirmed&&<p role="status">{t('Настройки сохранены','Settings saved','设置已保存')}</p>}
   {needsReload&&<Button type="button" variant="outline" onClick={()=>location.reload()}>{t('Обновить название в кабинете','Refresh project name in the cabinet','刷新控制台项目名称')}</Button>}
  </form>}
  {error==='invalid'&&<p role="alert" className="login-field-error">{t('Введите публичный домен без пути или порта.','Enter a public domain without a path or port.','请输入公共域名，不包括路径或端口。')}</p>}
  {(error&&error!=='invalid')&&<div>
   <p role="alert" className="login-field-error">{error==='read'?t('Не удалось загрузить данные.','Could not load project details.','无法加载项目资料。'):
    t('Изменение не подтверждено. Домен может быть занят. Проверьте текущие настройки.','Change not confirmed. The domain may be in use. Check the saved settings.','修改未确认，域名可能已被使用。请检查设置。')}</p>
   <Button variant="outline" type="button" disabled={pending} onClick={()=>setRefresh(value=>value+1)}>{t('Обновить','Reload','刷新')}</Button>
  </div>}
 </Card>;
}
