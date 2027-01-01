import {useEffect,useRef,useState,type FormEvent} from 'react';
import {TriangleAlert} from 'lucide-react';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';

type Result=Awaited<ReturnType<Owner['finishFactor']>>;

export function LoginFactorForm({owner,lang,onAttempt,onBack}:{owner:Owner;lang:Lang;onAttempt:()=>void;onBack:()=>void}){
 const t=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
 const [recovery,setRecovery]=useState(false),[code,setCode]=useState('');
 const [inFlight,setInFlight]=useState(false),[result,setResult]=useState<Result>();
 const abort=useRef<AbortController>(null),field=useRef<HTMLInputElement>(null);
 useEffect(()=>()=>abort.current?.abort(),[]);
 useEffect(()=>{
  function back(e:KeyboardEvent){if(e.key==='Escape'&&!abort.current)onBack()}
  window.addEventListener('keydown',back);
  return()=>window.removeEventListener('keydown',back);
 },[onBack]);
 const error=result==='expired'?t('Срок подтверждения истёк. Введите пароль снова.','Verification expired. Enter your password again.','验证已过期，请重新输入密码。'):
   result==='invalid'?t('Код неверен, истёк или уже использован.','The code is incorrect, expired or already used.','验证码不正确、已过期或已使用。'):
   result==='limited'?t('Слишком много попыток. Подождите и попробуйте ещё раз.','Too many attempts. Wait before trying again.','尝试次数过多，请稍后再试。'):undefined;
 async function submit(e:FormEvent){
  e.preventDefault();
  if(abort.current||result==='expired'||(recovery?!/^[A-Z2-7-]{20,23}$/i.test(code.trim()):!/^[0-9]{6}$/.test(code.trim())))return;
  const active=new AbortController();
  abort.current=active;
  setResult(undefined);setInFlight(true);setCode('');
  onAttempt();
  const next=await owner.finishFactor(code.trim(),active.signal);
  if(active.signal.aborted)return;
  abort.current=null;
  setInFlight(false);setResult(next);
  requestAnimationFrame(()=>field.current?.focus());
 }
 return <form className="owner-factor" onSubmit={submit}>
  {error&&<div className="login-notice login-error-notice" role="alert"><TriangleAlert size={16}/><span>{error}</span></div>}
  {result!=='expired'&&<>

    <label htmlFor="login-factor-code">{recovery?t('Резервный код','Recovery code','恢复码'):t('Код приложения','Authenticator code','验证器验证码')}</label>
    <Input id="login-factor-code" ref={field} pattern={recovery?'[a-zA-Z2-7\\-]{20,23}':'[0-9]{6}'} inputMode={recovery?'text':'numeric'} autoComplete={recovery?'off':'one-time-code'}
     spellCheck={false} autoCapitalize="none" maxLength={recovery?23:6} value={code} required disabled={inFlight} aria-invalid={result==='invalid'}
     onChange={e=>{setCode(e.target.value);setResult(undefined)}}/>
   <Button type="submit" loading={inFlight} disabled={inFlight}>{t('Подтвердить','Verify','验证')}</Button>
   <Button type="button" variant="ghost" disabled={inFlight} onClick={()=>{setRecovery(!recovery);setCode('');setResult(undefined);field.current?.focus()}}>
    {recovery?t('Ввести код приложения','Use authenticator','使用验证器'):t('Использовать резервный код','Use a recovery code','使用恢复码')}
   </Button>
  </>}
  <button type="button" className={result==='expired'?undefined:'sr-only focus:not-sr-only'} disabled={inFlight} onClick={onBack}>{t('Ко входу','Back to sign in','返回登录')}</button>
 </form>;
}
