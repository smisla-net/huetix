import {useEffect,useRef,useState,type FormEvent} from 'react';
import {ArrowRight,CheckCircle2,Eye,EyeOff,Terminal} from 'lucide-react';
import type {Lang} from './i18n';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import {Card} from './registry/ui/card';
import {Dialog,DialogPopup,DialogTitle,DialogDescription} from './registry/ui/dialog';
import {BrandMark} from './brand-mark';
import './owner-console.css';

type Action='setup_status'|'verify'|'apply';
type State='setup_status'|'ready'|'expired'|'used'|'stale'|'configured'|'done';
type Reply={state:State;configured?:boolean;username?:string;factor_enabled?:boolean};
type Replies={error?:{code?:string};data:Reply;code:number};
type Translator=(ru:string,en:string,zh:string)=>string;
const words=(lang:Lang):Translator=>(ru,en,zh)=>lang==='ru'?ru:lang==='en'?en:zh;

async function call(body:{action:Action;token?:string;setup?:boolean;username?:string;new_password?:string},signal:AbortSignal){
 const response=await fetch('/api/auth/recover',{
  method:'POST',mode:'same-origin',credentials:'omit',cache:'no-store',redirect:'error',signal,
  headers:{'Content-Type':'application/json','Accept':'application/json'},
  body:JSON.stringify(body),
 });
 const wire=await response.json().catch(()=>undefined) as Replies|undefined;
 if(response.status===400&&wire?.error?.code==='auth.password_reused')return 'reused' as const;
 if(response.status===400)return 'input' as const;
 if(response.status===403)return 'invalid' as const;
 if(response.status===429)return 'limited' as const;
 if(!response.ok||wire?.code!==200||!wire.data||!['setup_status','ready','expired','used','stale','configured','done'].includes(wire.data.state))throw Error();
 return wire.data;
}

export function useOwnerSetup(disabled:boolean){
 const [eligible,setEligible]=useState(false);
 useEffect(()=>{
  if(disabled)return;
  const active=new AbortController();
  void call({action:'setup_status'},active.signal).then(data=>{
   if(!active.signal.aborted)setEligible(typeof data==='object'&&data.state==='setup_status'&&data.configured===false);
  }).catch(()=>{if(!active.signal.aborted)setEligible(false)});
  return()=>active.abort();
 },[disabled]);
 return eligible&&!disabled;
}

function Command({t}:{t:Translator}){
 return <div className="hx-owner-command">
  <p>{t('В контейнере gateway для этого сайта выполните команду','In the gateway container for this site run','在此站点的 gateway 容器中运行')}</p>
  <code>/usr/local/bin/huetix-recovery</code>
  <p>{location.hostname} · {t('Скопируйте строку с hxowner_ целиком. Код действует 10 минут.','Copy the entire hxowner_ line. It expires in 10 minutes.','复制完整的 hxowner_ 行。验证码有效期为 10 分钟。')}</p>
 </div>;
}

const validPassword=(password:string)=>[...password].length>=15&&new TextEncoder().encode(password).length<=72&&!password.includes('\x00');

function consoleCode(value:string){
 const compact=value.replace(/\s/g,'');
 return compact.match(/^(?:PASS_INSTALL_VERIFIED)?(hxowner_[a-zA-Z0-9_-]{86})$/)?.[1]??value.trim();
}

type ErrorState='input'|'reused'|'invalid'|'limited'|'unavailable'|'unknown'|'length'|'mismatch';
type WizardState=Exclude<State,'setup_status'|'ready'>|'form';
const errorText=(state:ErrorState|undefined,t:Translator)=>{
 switch(state){
 case 'invalid':return t('Проверьте, что скопировали всю строку с hxowner_ из контейнера этого сайта.','Copy the full hxowner_ line from this site’s container.','请从本站容器复制完整的 hxowner_ 行。');
 case 'input':return t('Проверьте логин и новый пароль.','Check the username and new password.','请核对用户名和新密码。');
 case 'reused':return t('Этот пароль уже действует. Войдите с ним или выберите другой.','This password is already active. Sign in with it or choose another.','此密码已生效。请使用它登录或选择其他密码。');
 case 'limited':return t('Слишком много попыток. Повторите позже.','Too many attempts. Try again later.','尝试次数过多，请稍后再试。');
 case 'unavailable':return t('Сервис временно недоступен. Повторите проверку.','Service temporarily unavailable. Try again.','服务暂不可用，请重试。');
 case 'unknown':return t('Ответ потерян. Проверьте, сохранено ли изменение.','Response lost. Check whether the change was saved.','响应丢失，请核对更改是否已保存。');
 case 'length':return t('Пароль должен содержать от 15 символов до 72 байт.','Use at least 15 characters and at most 72 bytes.','密码至少需 15 个字符，最多 72 字节。');
 case 'mismatch':return t('Пароли не совпадают.','Passwords do not match.','密码不一致。');
 default:return '';
 }
};

function useConsoleRequest(){
 const [pending,setPending]=useState(false);
 const current=useRef<AbortController>(null);
 useEffect(()=>()=>current.current?.abort(),[]);
 const cancel=()=>{current.current?.abort();current.current=null;setPending(false)};
 const run=async(body:Parameters<typeof call>[0],onReply:(reply:Awaited<ReturnType<typeof call>>)=>void,onError:()=>void)=>{
  if(current.current)return;
  const active=new AbortController();
  current.current=active;
  setPending(true);
  try{
   const response=await call(body,active.signal);
   if(!active.signal.aborted)onReply(response);
  }catch{
   if(!active.signal.aborted)onError();
  }finally{
   if(current.current===active){current.current=null;setPending(false);}
  }
 };
 return {pending,run,cancel};
}

export function FirstOwnerSetup({lang,exit}:{lang:Lang;exit:()=>void}){
 const t=words(lang);
 const [token,setToken]=useState(''),[username,setUsername]=useState('');
 const [password,setPassword]=useState(''),[repeat,setRepeat]=useState('');
 const [reveal,setReveal]=useState(false),[state,setState]=useState<WizardState>('form'),[error,setError]=useState<ErrorState>();
 const {pending,run,cancel}=useConsoleRequest();
 const validResult=(result:Awaited<ReturnType<typeof call>>)=>{
  if(typeof result==='string'){setError(result);return}
  if(result.state==='ready'&&result.username){setUsername(result.username);setError(undefined);return}
  if(result.state==='setup_status'||result.state==='ready'){setError('unavailable');return}
  setError(undefined);setState(result.state);
  if(['done','used','configured'].includes(result.state)){setToken('');setUsername('')}
 };
 function apply(event:FormEvent){
  event.preventDefault();
  if(pending||!token)return;
  if(!username){
   void run({action:'verify',setup:true,token},validResult,()=>setError('unavailable'));
   return;
  }
  if(!validPassword(password)){setError('length');return}
  if(password!==repeat){setError('mismatch');return}
  setError(undefined);setReveal(false);
  setPassword('');setRepeat('');
  void run({action:'apply',setup:true,token:token.trim(),username:username.trim(),new_password:password},validResult,()=>setError('unknown'));
 }
 const complete=state==='done'||state==='used'||state==='configured';
 const title=t('Настроить Huetix','Set up Huetix','设置 Huetix');
 return <main className="login-page access-setup">
  <header className="login-header"/>
  <div className="login-center">
   <div className="login-brand brand"><BrandMark/><span>Huetix</span></div>
   <Card className="login-card" aria-labelledby="first-owner-title">
    <h1 id="first-owner-title">{title}</h1>
    {complete?<>
     <div className="access-note hx-owner-note" role="status"><CheckCircle2 size={16}/>{state==='configured'
      ?t('Huetix уже настроен.','Huetix is already configured.','Huetix 已配置。')
      :t('Настройка завершена.','Setup complete.','设置完成。')}</div>
     <Button onClick={exit}>{t('Перейти ко входу','Go to sign in','前往登录')}<ArrowRight size={16}/></Button>
    </>:<form className="login-form" onSubmit={apply}>
     {error!=='invalid'&&<details className="hx-setup-help">
      <summary className="access-note">{t('Возьмите одноразовый код в локальной консоли сервера Huetix.','Get the one-time code from the local Huetix server console.','从 Huetix 服务器本地控制台获取一次性代码。')}</summary>
      <Command t={t}/>
     </details>}
     {(state==='expired'||state==='stale')&&<p className="login-field-error" role="alert">{t('Получите новый код в консоли.','Get a new code from the console.','请从控制台获取新验证码。')}</p>}
     {error&&<div className="access-note" role="alert">{error==='invalid'?t('Код не принят. Проверьте код в локальной консоли.','Code rejected. Check the code in the local console.','代码未通过。请检查本地控制台中的代码。'):errorText(error,t)}</div>}
     <label className="access-field">{t('Одноразовый код','One-time code','一次性验证码')}
      <Input name="setup-code" type="password" disabled={pending&&!!username} autoComplete="one-time-code" spellCheck={false} aria-invalid={error==='invalid'||state==='expired'} required value={token} maxLength={256} onChange={e=>{
       const code=consoleCode(e.target.value);
       cancel();setToken(code);setUsername('');setState('form');setError(undefined);
       if(/^hxowner_[a-zA-Z0-9_-]{86}$/.test(code))void run({action:'verify',setup:true,token:code},validResult,()=>setError('unavailable'));
      }}/>
     </label>
     <label className="access-field">{t('Логин','Username','用户名')}
      <Input name="username" autoComplete="username" readOnly value={username}/>
     </label>
     <label className="access-field">{t('Пароль','Password','密码')}
      <div className="login-password-row">
       <Input name="new-password" placeholder={t('От 15 символов','At least 15 characters','至少 15 个字符')} type={reveal?'text':'password'} autoComplete="new-password" required value={password} disabled={pending} onChange={e=>setPassword(e.target.value)}/>
       <Button type="button" variant="ghost" size="icon" className="login-reveal" aria-label={reveal?t('Скрыть пароль','Hide password','隐藏密码'):t('Показать пароль','Show password','显示密码')} onClick={()=>setReveal(!reveal)}>{reveal?<EyeOff/>:<Eye/>}</Button>
      </div>
     </label>
     <label className="access-field">{t('Повтор пароля','Repeat password','确认密码')}
      <Input name="confirm-password" type="password" autoComplete="new-password" required value={repeat} disabled={pending} onChange={e=>setRepeat(e.target.value)}/>
     </label>
     {error==='unknown'&&<Button type="button" variant="outline" disabled={pending} onClick={()=>void run({action:'verify',token:token.trim(),setup:true},validResult,()=>setError('unavailable'))}>{t('Проверить состояние','Check setup status','检查设置状态')}</Button>}
     <Button type="submit" loading={pending}>{t('Настроить','Set up','设置')}</Button>

     <Button type="button" variant="ghost" onClick={exit}>{t('Ко входу','Back to sign in','返回登录')}</Button>
    </form>}
   </Card>
  </div>
 </main>;
}

type RecoveryStage='help'|'code'|'target'|'password'|'expired'|'used'|'stale'|'unknown'|'done';

export function ConsoleRecovery({lang,onStaff,disabled}:{lang:Lang;onStaff:()=>void;disabled:boolean}){
 const t=words(lang);
 const [open,setOpen]=useState(false),[stage,setStage]=useState<RecoveryStage>('help'),[target,setTarget]=useState<Reply>();
 const [token,setToken]=useState(''),[password,setPassword]=useState(''),[repeat,setRepeat]=useState('');
 const [error,setError]=useState<ErrorState>();
 const {pending,run,cancel}=useConsoleRequest();
 function close(){
  cancel();setOpen(false);setStage('help');setToken('');setPassword('');setRepeat('');setError(undefined);setTarget(undefined);
 }
 const goToCode=()=>{setStage('code');setToken('');setError(undefined)};
 function result(reply:Awaited<ReturnType<typeof call>>){
  if(typeof reply==='string'){setError(reply);return}
  if(reply.state==='ready'){
   if(typeof reply.username!=='string'||typeof reply.factor_enabled!=='boolean'){setError('unavailable');return}
   setTarget(reply);setStage('target');
  }else if(reply.state==='expired'||reply.state==='stale'||reply.state==='used'||reply.state==='done'){
   if(reply.state==='used'||reply.state==='done')setToken('');
   setStage(reply.state);
  }else{setError('unavailable');return}
  setError(undefined);
 }
 function verify(event?:FormEvent){
  event?.preventDefault();
  setError(undefined);
  void run({action:'verify',token:token.trim()},result,()=>setError('unavailable'));
 }
 function apply(event:FormEvent){
  event.preventDefault();
  if(!validPassword(password)){setError('length');return}
  if(password!==repeat){setError('mismatch');return}
  setPassword('');setRepeat('');setError(undefined);
  void run({action:'apply',token:token.trim(),new_password:password},result,()=>setStage('unknown'));
 }
 const signIn=<Button variant={stage==='done'||stage==='used'?'default':'ghost'} type="button" onClick={close}>{t('Ко входу','Back to sign in','返回登录')}</Button>;
 return <div className="access-recovery">
  <Button variant="ghost" type="button" onClick={()=>setOpen(true)}>{t('Не получается войти?','Can’t sign in?','无法登录？')}</Button>
  <Dialog open={open} onOpenChange={v=>{if(!v)close()}}>
   <DialogPopup className="pricing-recovery-dialog" closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
    <div className="sheet-head">
     <DialogTitle>{stage==='help'?t('Восстановление доступа','Recover access','恢复访问'):t('Локальное восстановление','Local recovery','本地恢复')}</DialogTitle>
     <DialogDescription>{stage==='help'?t('Для смены забытого пароля нужен доступ к серверу Huetix.','Resetting a forgotten password requires access to the Huetix server.','重置密码需要访问 Huetix 服务器。'):t('Консоль владельца','Owner console','所有者控制台')}</DialogDescription>
    </div>
    <section className="op-work op-recovery">
     {stage==='help'&&<>
      <p>{t('Если потеряно приложение-аутентификатор, войдите с паролем и резервным кодом 2FA.','If you lost your authenticator, sign in with your password and a two-factor recovery code.','如果无法使用验证器，请使用密码和双重验证恢复码登录。')}</p>
      <div className="op-actions"><Button variant="outline" onClick={goToCode}><Terminal size={15}/>{t('Проверить установку','Verify installation','验证实例')}</Button>{signIn}</div>
      <Button variant="outline" disabled={disabled} onClick={()=>{close();onStaff()}}>{t('Рабочее место сотрудника','Staff workspace','员工工作区')}</Button>
     </>}
     {stage==='code'&&<form className="op-work" onSubmit={verify}>
      <Command t={t}/>
      <label className="access-field">{t('Одноразовый код','One-time code','一次性验证码')}
       <Input type="password" autoComplete="off" required value={token} maxLength={256} disabled={pending} onChange={e=>{setToken(consoleCode(e.target.value));setError(undefined)}}/>
      </label>
      <div className="op-actions"><Button type="submit" loading={pending}>{t('Проверить установку','Verify installation','验证实例')}</Button>{signIn}</div>
     </form>}
     {stage==='target'&&target&&<>
      <div className="op-row"><span>{t('Установка','Installation','实例')}</span><strong title={location.hostname}>Huetix</strong></div>
      <div className="op-row"><span>{t('Владелец','Owner','所有者')}</span><strong>{target.username}</strong></div>
      <div className="op-row"><span>{t('Двухфакторная защита','Two-factor sign-in','双重验证')}</span><strong>{target.factor_enabled?t('Сохраняется','Retained','保留'):t('Отключена','Disabled','未启用')}</strong></div>
      <div className="op-actions"><Button autoFocus onClick={()=>setStage('password')}>{t('Подтвердить установку','Confirm installation','确认实例')}<ArrowRight size={14}/></Button>{signIn}</div>
     </>}
     {stage==='password'&&<form className="op-work" onSubmit={apply}>
      <label className="access-field">{t('Новый пароль','New password','新密码')}<Input type="password" autoComplete="new-password" required value={password} disabled={pending} onChange={e=>setPassword(e.target.value)}/></label>
      <label className="access-field">{t('Повтор пароля','Repeat password','确认密码')}<Input type="password" autoComplete="new-password" required value={repeat} disabled={pending} onChange={e=>setRepeat(e.target.value)}/></label>
      <div className="op-actions"><Button type="submit" loading={pending}>{t('Подтвердить смену','Confirm change','确认变更')}</Button>{signIn}</div>
     </form>}
     {(stage==='expired'||stage==='stale')&&<>
      <p role="alert" className="op-notice is-error"><span>{t('Срок локального подтверждения истёк.','Local confirmation expired.','本地确认已过期。')}</span></p>
      <div className="op-actions"><Button autoFocus onClick={goToCode}>{t('Повторно проверить установку','Verify installation again','重新验证实例')}</Button>{signIn}</div>
     </>}
     {stage==='unknown'&&<>
      <p role="alert">{errorText('unknown',t)}</p>
      <div className="op-actions"><Button variant="outline" loading={pending} onClick={()=>verify()}>{t('Проверить результат','Read attempt receipt','读取操作回执')}</Button>{signIn}</div>
     </>}
     {(stage==='used'||stage==='done')&&<>
      <p role="status">{stage==='used'?t('Найден результат этой попытки. Пароль уже изменён.','Attempt receipt found. The password has changed.','已找到回执，密码已更改。'):t('Смена пароля подтверждена.','Password change confirmed.','密码变更已确认。')}</p>
      <dl className="hx-owner-console-facts">
       <div><dt>{t('Прежние сеансы','Prior sessions','旧会话')}</dt><dd>{t('Отозваны','Revoked','已撤销')}</dd></div>
       <div><dt>{t('Двухфакторная защита','Two-factor sign-in','双重验证')}</dt><dd>{t('Настройки сохранены','Settings retained','设置已保留')}</dd></div>
      </dl>
      <div className="op-actions">{signIn}</div>
     </>}
     {error&&<p role="alert" className="login-field-error">{errorText(error,t)}</p>}
    </section>
   </DialogPopup>
  </Dialog>
 </div>;
}
