import {BetaTag,ProductLinks} from './product-links';
import {BrandMark} from './brand-mark';
import {StaffDesk} from './staff-desk';
import {useEffect,useRef,useState,type FormEvent} from 'react';
import {Check,Eye,EyeOff,Languages,Moon,Sun,TriangleAlert} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {Input} from './registry/ui/input';
import {Menu,MenuTrigger,MenuPopup,MenuItem} from './registry/ui/menu';
import {labels,languageKeys,languageNames,type Lang} from './i18n';
import {loginLabels} from './login-i18n';
import {LoginFactorForm} from './login-factor-form';
import {ConsoleRecovery,FirstOwnerSetup,useOwnerSetup} from './owner-console';
import type {Owner, OwnerSessionView} from './owner';
export const tr=(l:Lang,ru:string,en:string,zh:string)=>l==='ru'?ru:l==='en'?en:zh;
export type Appearance={lang:Lang;dark:boolean;setLang:(lang:Lang)=>void;setDark:(dark:boolean)=>void};
export function LoginScreen({lang,dark,setLang,setDark,owner,session,onAttempt}:Appearance & {onAttempt:()=>void;owner:Owner;session:OwnerSessionView}){
 const [username,setUsername]=useState(''),[password,setPassword]=useState('');
 const [visible,setVisible]=useState(false),[operation,setOperation]=useState<'login'|'check'|null>(null);
 const [factorPrompt,setFactorPrompt]=useState(()=>owner.factorRequired());
 const [staff,showStaff]=useState(false),[settingUp,setSettingUp]=useState(false);
 const setupAvailable=useOwnerSetup(factorPrompt||settingUp||session.kind!=='anonymous');
 const [missing,setMissing]=useState({username:false,password:false});
 const [error,setError]=useState<'invalid'|'unavailable'|null>(session.kind==='anonymous'&&session.problem==='invalid'?'invalid':null);
 const [expired,setExpired]=useState(session.kind==='anonymous'&&session.problem==='expired');
 const locked=owner.limited();
 const pending=operation!==null,recovery=session.kind==='unavailable'&&!locked;
 const fieldsDisabled=pending||locked||recovery;
 const userRef=useRef<HTMLInputElement>(null),passRef=useRef<HTMLInputElement>(null);
 const t=loginLabels[lang],common=labels[lang];
 useEffect(()=>{
   document.title='Huetix · '+t.title;
   if(session.kind==='anonymous'&&session.problem==='expired')setExpired(true);
 },[session,t.title]);
 const showFactor=factorPrompt&&session.kind!=='unavailable';
 async function submit(e:FormEvent){
  e.preventDefault();
  // Lost login responses can still set the cookie. Reconcile through info
  // before accepting another password. Do not replay the login POST.
  if(!pending&&recovery){
   setOperation('check');setPassword('');setVisible(false);setFactorPrompt(false);
   try{await owner.restore()}finally{setOperation(null)}
   return;
  }
  if(pending||locked||owner.getSnapshot().kind!=='anonymous')return;
  setError(null);setExpired(false);
  const fields={username:!username.trim(),password:!password};
  setMissing(fields);
  if(fields.username||fields.password){(fields.username?userRef:passRef).current?.focus();return;}
  setOperation('login');setVisible(false);
   setPassword('');
   onAttempt();
   try{await owner.login(username.trim(),password)}finally{setOperation(null)}
   const next=owner.getSnapshot();
   if(owner.factorRequired()){
     setFactorPrompt(true);
   }else if(next.kind==='anonymous'&&next.problem==='invalid'){
     setError('invalid');
     requestAnimationFrame(()=>passRef.current?.focus());
   }
 }
 if(settingUp)return <FirstOwnerSetup lang={lang} exit={()=>setSettingUp(false)}/>;
 if(staff)return <StaffDesk lang={lang} exit={()=>showStaff(false)}/>;
 return <main className="login-page">
 <header className="login-header">
 <div className="login-controls">
 <Button variant="ghost" size="icon" aria-label={dark?common.light:common.dark} title={dark?common.light:common.dark} onClick={()=>setDark(!dark)}>{dark?<Sun/>:<Moon/>}</Button>
 <Menu><MenuTrigger render={<Button variant="ghost" size="icon" aria-label={common.language} title={common.language}/> }><Languages/></MenuTrigger><MenuPopup align="end">{languageKeys.map(code=><MenuItem key={code} onClick={()=>setLang(code)}><span className="flex-1">{languageNames[code]}</span>{code===lang&&<Check/>}</MenuItem>)}</MenuPopup></Menu>
 </div>
 </header>
 <div className="login-center">
 <div className="login-brand brand"><BrandMark/><span>Huetix</span><BetaTag lang={lang}/></div>
 <Card className="login-card" aria-labelledby="login-title">
 <h1 id="login-title">{showFactor?tr(lang,'Подтверждение входа','Verify sign-in','验证登录'):t.title}</h1>
 {showFactor?<LoginFactorForm owner={owner} lang={lang} onAttempt={onAttempt} onBack={()=>{
   owner.cancelFactor();setFactorPrompt(false);setError(null);requestAnimationFrame(()=>passRef.current?.focus());
 }}/> : <><form className="login-form" onSubmit={submit} noValidate autoComplete="on">
 {expired&&<div className="login-notice" role="status"><TriangleAlert size={16}/><span>{t.expired}</span></div>}
 {recovery&&<div className="login-notice login-error-notice" role="alert" data-login-error="unavailable"><TriangleAlert size={16}/><span>{t.unavailable}</span></div>}
 {locked&&<div className="login-notice login-error-notice" role="alert" data-login-limited><TriangleAlert size={16}/>{t.limited}</div>}{error&&!locked&&<div className="login-notice login-error-notice" role="alert" data-login-error={error}><TriangleAlert size={16}/><span>{t[error]}</span></div>}
 <div className="login-field"><label htmlFor="login-username">{t.username}</label><Input id="login-username" name="username" ref={userRef} size="lg" autoComplete="username" spellCheck={false} autoCapitalize="none" value={username} disabled={fieldsDisabled} aria-invalid={missing.username} aria-describedby={missing.username?'login-user-error':undefined} onChange={e=>{setUsername(e.target.value);setMissing(m=>({...m,username:false}));setError(null)}}/>{missing.username&&<span className="login-field-error" id="login-user-error">{t.required}</span>}</div>
 <div className="login-field"><label htmlFor="login-password">{t.password}</label><div className="login-password-row"><Input id="login-password" name="password" ref={passRef} size="lg" autoComplete="current-password" type={visible?'text':'password'} value={password} disabled={fieldsDisabled} placeholder={locked?'•••••••••••':undefined} className={locked?'[&_input::placeholder]:text-foreground':undefined} aria-invalid={missing.password} aria-describedby={missing.password?'login-pass-error':undefined} onChange={e=>{setPassword(e.target.value);setMissing(m=>({...m,password:false}));setError(null)}}/><Button type="button" className="login-reveal" variant="ghost" size="icon" aria-label={visible?t.hide:t.show} title={visible?t.hide:t.show} aria-pressed={visible} disabled={fieldsDisabled} onClick={()=>setVisible(v=>!v)}>{visible?<EyeOff/>:<Eye/>}</Button></div>{missing.password&&<span className="login-field-error" id="login-pass-error">{t.required}</span>}</div>
 <Button type="submit" size="lg" className="login-submit" loading={pending} disabled={locked||pending||session.kind!=='anonymous'&&!recovery} aria-busy={pending}>{operation==='check'?t.checking:pending?t.pending:session.kind==='unavailable'?t.check:t.submit}</Button>
 </form><ConsoleRecovery lang={lang} onStaff={()=>{setPassword('');showStaff(true)}} disabled={pending}/>{setupAvailable&&<Button variant="outline" disabled={pending} onClick={()=>{setPassword('');setSettingUp(true)}}>{tr(lang,'Задать пароль через консоль','Set password via console','通过控制台设置密码')}</Button>}</>}
 </Card>
 <ProductLinks lang={lang}/>
 </div>
 </main>;
}
