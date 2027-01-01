import {useEffect,useRef,useState,type FormEvent} from 'react';
import {KeyRound} from 'lucide-react';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Input} from './registry/ui/input';
import './owner-factor-panel.css';

type Status={kind:'loading'|'unavailable'}|{kind:'ready';enabled:boolean;remaining:number};
type Stage={kind:'idle'|'setup'|'disable'|'reissue'|'disabled'}|{kind:'pair';ticket:string;secret:string}|{kind:'verify';ticket:string}|{kind:'codes';codes:string[]};
const record=(v:unknown):v is Record<string,unknown>=>typeof v==='object'&&v!==null&&!Array.isArray(v);

export function OwnerFactorPanel({owner,lang}:{owner:Owner;lang:Lang}){
 const t=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
 const [status,setStatus]=useState<Status>({kind:'loading'}),[stage,setStage]=useState<Stage>({kind:'idle'});
 const [password,setPassword]=useState(''),[code,setCode]=useState('');
 const [pending,setPending]=useState(false),[error,setError]=useState(false),[retry,setRetry]=useState(0);
 const mutation=useRef<AbortController>(null);
 useEffect(()=>{
  const read=new AbortController();
  void owner.workspace('factor',read.signal).then(reply=>{
   if(read.signal.aborted)return;
   if(record(reply)&&reply.available===true&&typeof reply.enabled==='boolean'&&
    typeof reply.recovery_remaining==='number'&&Number.isInteger(reply.recovery_remaining)&&
    reply.recovery_remaining>=0&&reply.recovery_remaining<=10){
    setStatus({kind:'ready',enabled:reply.enabled,remaining:reply.recovery_remaining});
   }else setStatus({kind:'unavailable'});
  }).catch(()=>{if(!read.signal.aborted)setStatus({kind:'unavailable'})});
  return ()=>{read.abort();mutation.current?.abort()};
 },[owner,retry]);
 function change(next:Stage){
  setPassword('');setCode('');setError(false);setStage(next);
 }
 async function submit(event:FormEvent){
  event.preventDefault();
  if(mutation.current)return;
  const active=new AbortController();
  mutation.current=active;
  setPending(true);setError(false);
  try{
   if(stage.kind==='setup'){
    setPassword('');
    const reply=await owner.workspace('factor/setup',active.signal,{password});
    if(!record(reply)||typeof reply.secret!=='string'||!/^[A-Z2-7]{32}$/.test(reply.secret)||
      typeof reply.ticket!=='string'||!/^[A-Za-z0-9_-]{60,128}$/.test(reply.ticket))throw Error();
    if(!active.signal.aborted)change({kind:'pair',secret:reply.secret,ticket:reply.ticket});
   }else if(stage.kind==='verify'||stage.kind==='reissue'){
    setCode('');
    const reply=stage.kind==='verify'
     ?await owner.workspace('factor/enable',active.signal,{ticket:stage.ticket,code})
     :await owner.workspace('factor/reissue',active.signal,{password,code:code.trim()});
    setPassword('');
    if(!record(reply)||reply.enabled!==true||!Array.isArray(reply.recovery_codes)||
      reply.recovery_codes.length!==10||!reply.recovery_codes.every(value=>typeof value==='string'&&/^(?:[A-Z2-7]{5}-){3}[A-Z2-7]{5}$/.test(value)))throw Error();
    if(!active.signal.aborted)change({kind:'codes',codes:reply.recovery_codes});
   }else if(stage.kind==='disable'){
    setPassword('');setCode('');
    const reply=await owner.workspace('factor/disable',active.signal,{password,code:code.trim()});
    if(!record(reply)||reply.enabled!==false)throw Error();
    if(!active.signal.aborted)change({kind:'disabled'});
   }
  }catch{
   if(!active.signal.aborted)setError(true);
  }finally{
   if(!active.signal.aborted){mutation.current=null;setPending(false)}
  }
 }
 return <Card className="owner-panel" data-factor aria-labelledby="owner-factor-title">
  <h2 id="owner-factor-title"><KeyRound/>{t('Двухфакторная аутентификация','Two-factor authentication','双重身份验证')}</h2>
   {status.kind==='loading'&&<p role="status">{t('Проверяем настройку…','Checking settings…','正在检查设置…')}</p>}
   {status.kind==='unavailable'&&<div className="owner-factor-actions">
    <p role="status">{t('Настройка 2FA недоступна.','Two-factor settings are unavailable.','双重身份验证设置不可用。')}</p>
    <Button type="button" variant="outline" onClick={()=>{setStatus({kind:'loading'});setRetry(retry+1)}}>{t('Повторить','Retry','重试')}</Button>
   </div>}
   {status.kind==='ready'&&stage.kind==='idle'&&<div className="owner-line">
    <span>{status.enabled?t('Включена','Enabled','已启用'):t('Выключена','Disabled','已停用')}
    {status.enabled&&<p className="installation-muted">{t('Осталось резервных кодов','Recovery codes remaining','剩余恢复码')} <span>{status.remaining}</span></p>}</span>
    {status.enabled&&<Button type="button" variant="outline" onClick={()=>change({kind:'reissue'})}>{t('Заменить резервные коды','Replace recovery codes','更换恢复码')}</Button>}
    <Button type="button" variant="outline" onClick={()=>change({kind:status.enabled?'disable':'setup'})}>
     {status.enabled?t('Отключить','Disable','停用'):t('Настроить','Set up','设置')}
    </Button>
   </div>}
    {stage.kind==='pair'&&<div>
     <p>{t('Добавьте ключ вручную в приложение-аутентификатор. Выберите TOTP, 6 цифр, 30 секунд, SHA-1.','Add the key manually in your authenticator app. Choose TOTP, 6 digits, 30 seconds, SHA-1.','在验证器应用中手动添加密钥。选择 TOTP、6 位数字、30 秒、SHA-1。')}</p>
     <code className="owner-factor-secret">{stage.secret}</code>
     <div className="owner-actions">
      <Button type="button" onClick={()=>change({kind:'verify',ticket:stage.ticket})}>{t('Продолжить','Continue','继续')}</Button>
      <Button type="button" variant="ghost" onClick={()=>change({kind:'idle'})}>{t('Отмена','Cancel','取消')}</Button>
     </div>
    </div>}
   {(stage.kind==='setup'||stage.kind==='verify'||stage.kind==='disable'||stage.kind==='reissue')&&<form className="owner-fields" onSubmit={submit}>
    {stage.kind==='reissue'&&<p>{t('Старые резервные коды будут отозваны. После сохранения войдите снова.','Previous backup codes will be revoked. Sign in again after saving.','旧恢复码将失效。保存后请重新登录。')}</p>}
    {(stage.kind==='setup'||stage.kind==='disable'||stage.kind==='reissue')&&<label className="login-field" htmlFor="factor-password">
     {t('Текущий пароль','Current password','当前密码')}
     <Input id="factor-password" type="password" autoComplete="current-password" value={password} required disabled={pending} onChange={e=>{setPassword(e.target.value);setError(false)}}/>
    </label>}
    {(stage.kind==='verify'||stage.kind==='disable'||stage.kind==='reissue')&&<label htmlFor="factor-code">
     {stage.kind!=='verify'?t('Код приложения или резервный код','Authenticator or recovery code','验证器验证码或恢复码'):t('Код приложения','Authenticator code','验证器验证码')}
     <Input id="factor-code" inputMode={stage.kind==='verify'?'numeric':'text'} autoComplete="one-time-code" spellCheck={false} autoCapitalize="none"
      value={code} pattern={stage.kind==='verify'?'[0-9]{6}':undefined} maxLength={stage.kind==='verify'?6:23}
      required disabled={pending} onChange={e=>{setCode(e.target.value);setError(false)}}/>
    </label>}
    {error&&<p role="alert" className="login-field-error">{stage.kind==='setup'?
      t('Не удалось начать настройку. Проверьте пароль.','Setup failed. Check your password.','设置失败，请检查密码。'):
      t('Не удалось подтвердить изменение. Проверьте данные и попробуйте снова.','The change could not be verified. Check your details and try again.','无法确认更改，请核对信息后重试。')}</p>}
    <div className="owner-actions">
     <Button type="submit" loading={pending} disabled={pending||stage.kind==='verify'&&code.length!==6}>{stage.kind==='setup'?t('Продолжить','Continue','继续'):t('Подтвердить','Confirm','确认')}</Button>
     <Button type="button" variant="ghost" disabled={pending} onClick={()=>change({kind:'idle'})}>{t('Отмена','Cancel','取消')}</Button>
    </div>
   </form>}
   {stage.kind==='codes'&&<>
    <p role="status">{t('Сохраните резервные коды. Каждый можно использовать один раз.','Save these one-time recovery codes.','请保存这些一次性恢复码。')}</p>
    <ul className="owner-factor-codes">{stage.codes.map(code=><li key={code}><code>{code}</code></li>)}</ul>
    <Button type="button" onClick={()=>{change({kind:'idle'});void owner.restore()}}>{t('Коды сохранены, войти снова','Codes saved, sign in again','已保存恢复码，重新登录')}</Button>
   </>}
   {stage.kind==='disabled'&&<>
    <p role="status">{t('Двухфакторная аутентификация отключена.','Two-factor authentication disabled.','双重身份验证已停用。')}</p>
    <Button type="button" onClick={()=>void owner.restore()}>{t('Войти снова','Sign in again','重新登录')}</Button>
   </>}
 </Card>;
}
