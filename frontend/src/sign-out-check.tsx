import {useState} from 'react';
import {RefreshCw} from 'lucide-react';
import type {Lang} from './i18n';
import {BrandMark} from './brand-mark';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import { tr } from './login-screen';
import type {Owner} from './owner';

export function SignOutCheck({lang,owner,onResume,onConfirmed}:{lang:Lang;owner:Owner;onConfirmed:()=>void;onResume:()=>void}){
 const t=(ru:string,en:string,zh:string)=>tr(lang,ru,en,zh);
 const [state,setState]=useState<'unknown'|'checking'|'offline'|'active'|'ended'>('unknown');
 async function check(){
  if(state==='checking')return;
  setState('checking');
  await owner.restore();
  const kind=owner.getSnapshot().kind;
  setState(kind==='authenticated'?'active':kind==='anonymous'?'ended':'offline');
 }
 return <main className="login-page"><div className="login-center">
  <div className="login-brand brand"><BrandMark/>Huetix</div>
  <Card className="login-card" data-logout-check={state}>
   <h1 aria-live="polite">{state==='ended'?t('Сеанс завершён','Signed out','已退出'):state==='active'?t('Сеанс ещё активен','Still signed in','会话仍有效'):t('Выход не подтверждён','Sign-out unconfirmed','尚未确认退出')}</h1>
   {state==='ended'?<Button onClick={onConfirmed}>{t('Ко входу','Back to sign in','返回登录')}</Button>:
    state==='active'?<Button onClick={onResume}>{t('Вернуться в кабинет','Return to dashboard','返回管理界面')}</Button>:<>
    <p role="status" className="op-muted">{state==='offline'?t('Нет связи с сервером. Повторите проверку позже.','Server unavailable. Check again later.','无法连接服务器，请稍后重试。'):t('Связь прервалась. Данные скрыты до проверки сеанса.','The connection was interrupted. Your data stays hidden until the session is checked.','连接中断。会话检查完成前将隐藏数据。')}</p>
    <Button disabled={state==='checking'} loading={state==='checking'} onClick={check}><RefreshCw size={16}/>{t('Проверить сеанс','Check session','检查会话')}</Button>
   </>}
  </Card>
 </div></main>;
}
