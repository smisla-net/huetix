import {useEffect,useRef,useState,type FormEvent} from 'react';
import {installationLabels} from './installation-i18n';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {Button} from './registry/ui/button';

import {Input} from './registry/ui/input';
import './owner-factor-panel.css';

type Settings={configured:boolean;factor_enabled:boolean};
const isSettings=(value:unknown):value is Settings=>value!==null&&typeof value==='object'&&
 'configured' in value&&typeof value.configured==='boolean'&&
 'factor_enabled' in value&&typeof value.factor_enabled==='boolean';

export function SetupOwnerPanel({owner,lang}:{owner:Owner;lang:Lang}){
 const t=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
 const [settings,setSettings]=useState<Settings>(),[unavailable,setUnavailable]=useState(false),[retry,setRetry]=useState(0);
 const [opened,setOpened]=useState(false),[changed,setChanged]=useState(false),[pending,setPending]=useState(false);
 const [current,setCurrent]=useState(''),[password,setPassword]=useState(''),[repeat,setRepeat]=useState(''),[code,setCode]=useState('');
 const [error,setError]=useState<'length'|'mismatch'|'failed'>();
 const mutation=useRef<AbortController>(null);
 useEffect(()=>{
  const request=new AbortController();
  void owner.workspace('setup-owner',request.signal).then(value=>{
   if(request.signal.aborted)return;
   if(isSettings(value))setSettings(value);else setUnavailable(true);
  }).catch(()=>{if(!request.signal.aborted)setUnavailable(true)});
  return ()=>{request.abort();mutation.current?.abort()};
 },[owner,retry]);
 const clear=()=>{setCurrent('');setPassword('');setRepeat('');setCode('')};
 async function submit(event:FormEvent){
  event.preventDefault();
  if(!settings||mutation.current)return;
  if([...password].length<12||new TextEncoder().encode(password).length>72){setError('length');return}
  if(password!==repeat){setError('mismatch');return}
  const request=new AbortController();
  mutation.current=request;
  setPending(true);setError(undefined);clear();
  try{
   const result=await owner.workspace('setup-owner',request.signal,{
    current_password:current,new_password:password,...(settings.factor_enabled?{code:code.trim()}:{}),
   });
   if(result===null||typeof result!=='object'||!('configured' in result)||result.configured!==true)throw Error();
   if(!request.signal.aborted)setChanged(true);
  }catch{
   if(!request.signal.aborted)setError('failed');
  }finally{
   if(!request.signal.aborted){mutation.current=null;setPending(false)}
  }
 }
 const labels=installationLabels[lang];
 return <div className="installation-security-password">
   <h3>{settings?.configured&&!opened?<button type="button" className="cursor-pointer hover:underline focus-visible:underline" title={t('Сменить пароль','Change password','更改密码')} onClick={()=>setOpened(true)}>{labels.password}</button>:labels.password}</h3>
   {settings?.configured&&!opened&&<p className="installation-muted">{labels.passwordHint}</p>}
   {!settings&&!unavailable&&<p role="status">{t('Проверяем настройку…','Checking settings…','正在检查设置…')}</p>}
   {unavailable&&<div className="owner-factor-actions">
    <p role="status">{t('Настройка пароля недоступна.','Password settings are unavailable.','密码设置不可用。')}</p>
    <Button type="button" variant="outline" onClick={()=>{setUnavailable(false);setRetry(retry+1)}}>{t('Повторить','Retry','重试')}</Button>
   </div>}
   {settings&&!settings.configured&&!opened&&<div className="owner-factor-actions">
    <p>{t('Задайте новый пароль владельца. Начальный пароль из настроек установки перестанет действовать.','Set a new owner password. The initial password set during installation will stop working.','请设置新的所有者密码。安装时设置的初始密码将失效。')}</p>
    <Button type="button" variant="outline" onClick={()=>setOpened(true)}>{t('Задать пароль владельца','Set owner password','设置所有者密码')}</Button>
   </div>}
   {settings&&opened&&!changed&&<form className="owner-factor-form" onSubmit={submit}>
    <p>{t('После сохранения нужно войти снова. Другие сеансы тоже завершатся.','You’ll sign in again after saving. Other sessions will also end.','保存后需要重新登录，其他会话也将结束。')}</p>
    <label className="login-field" htmlFor="setup-owner-current">
     {settings.configured?t('Текущий пароль','Current password','当前密码'):t('Начальный пароль владельца','Initial owner password','初始所有者密码')}
     <Input id="setup-owner-current" autoComplete="current-password" type="password" value={current} required disabled={pending} onChange={e=>setCurrent(e.target.value)}/>
    </label>
    <label className="login-field" htmlFor="setup-owner-new">
     {t('Новый пароль','New password','新密码')}
     <Input id="setup-owner-new" type="password" autoComplete="new-password" value={password} required disabled={pending} onChange={e=>setPassword(e.target.value)}/>
    </label>
    <label className="login-field" htmlFor="setup-owner-repeat">
     {t('Повторите новый пароль','Confirm new password','确认新密码')}
     <Input id="setup-owner-repeat" type="password" autoComplete="new-password" value={repeat} required disabled={pending} onChange={e=>setRepeat(e.target.value)}/>
    </label>
    {settings.factor_enabled&&<label className="login-field" htmlFor="setup-owner-code">
     {t('Код приложения или резервный код','Authenticator or recovery code','验证器验证码或恢复码')}
     <Input id="setup-owner-code" autoComplete="one-time-code" spellCheck={false} autoCapitalize="none" maxLength={23}
      value={code} required disabled={pending} onChange={e=>setCode(e.target.value)}/>
    </label>}
    {error&&<p role="alert" className="login-field-error">{error==='length'?
      t('Используйте не менее 12 символов и не более 72 байт.','Use at least 12 characters and no more than 72 bytes.','请使用至少 12 个字符，且不超过 72 字节。'):
      error==='mismatch'?t('Новые пароли различаются.','The new passwords do not match.','两次输入的新密码不一致。'):
      t('Сохранение не подтверждено. Проверьте пароль и код. После сбоя соединения попробуйте войти с новым паролем.','Could not confirm the change. Check your password and code. If the connection dropped, try signing in with the new password.','无法确认更改。请检查密码和验证码。如果连接中断，请尝试使用新密码登录。')}</p>}
    <div className="owner-factor-actions">
     <Button type="submit" loading={pending} disabled={pending}>{t('Сохранить пароль','Save password','保存密码')}</Button>
     <Button type="button" variant="ghost" disabled={pending} onClick={()=>{setOpened(false);setError(undefined);clear()}}>{t('Отмена','Cancel','取消')}</Button>
    </div>
   </form>}
   {changed&&<>
    <p role="status">{t('Пароль сохранён. Войдите снова с новым паролем.','Password saved. Sign in again with the new password.','密码已保存，请使用新密码重新登录。')}</p>
    <Button type="button" onClick={()=>void owner.restore()}>{t('Ко входу','Back to sign in','返回登录')}</Button>
   </>}
 </div>;
}
