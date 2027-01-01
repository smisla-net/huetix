import {useState,useEffect} from 'react';
import {isInvoiceMethod,type InvoiceMethod} from './ordinary-invoice-wire';
import {demoOwnerPage,type Owner} from './owner';
import {translate,type Setup} from './project-config';
import {ArrowRight,CheckCircle2,Wallet,Plug,Link2} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Card} from './registry/ui/card';
import {setupLabels} from './project-setup-i18n';
import type {Lang} from './i18n';
type Props={
 lang:Lang;owner:Owner;projectID:string;api:Setup;configured?:InvoiceMethod[];
 info?:{callback?:boolean;local?:boolean;keys?:number};
 onGroup:(group:'profile'|'payments'|'connection')=>void;onCreate?:()=>void;onLater:()=>void;
};
export function ProjectSetup({lang,owner,projectID,api,configured,info,onGroup,onCreate,onLater}:Props){
 const t=setupLabels[lang],l=translate(lang);
 const [supported,setSupported]=useState<Set<InvoiceMethod>>();
 const saved=configured?.length;
 const enabled=supported?configured?.filter(method=>supported.has(method)).length:undefined;
 useEffect(()=>{
  const ctl=new AbortController();
  void owner.workspace('projects/'+projectID+'/links',ctl.signal).then(data=>{
   const list=(data as {methods?:unknown}).methods;
   if(!ctl.signal.aborted&&api.current()&&Array.isArray(list)&&list.every(isInvoiceMethod))setSupported(new Set(list));
  }).catch(()=>{});
  return ()=>ctl.abort();
 },[api,owner,projectID]);
 const ready=!!enabled&&!!onCreate;
 return <Card className="project-setup-card" aria-labelledby="project-setup-title">
 <header className="project-setup-head"><h2 id="project-setup-title">{t.title}</h2></header>
 <div className="project-setup-tasks">
 <section className="project-setup-task" data-task="about">
 <span className="project-setup-icon setup-saved"><CheckCircle2/></span>
 <div className="project-setup-task-main"><h3>{t.about}</h3><p>{t.saved}</p></div>
 <Button variant="outline" className="project-setup-task-action" onClick={()=>onGroup('profile')}>{t.edit}</Button>
 </section>
 <section className="project-setup-task" data-task="payments">
 <span className="project-setup-icon"><Wallet/></span>
 <div className="project-setup-task-main"><h3>{t.payment}</h3>
 {saved===undefined?<p>—</p>:saved?<div className="project-setup-counts"><span>{t.configured}: <strong data-setup-configured>{saved}</strong></span><span>{t.enabled}: <strong data-setup-enabled>{enabled??'—'}</strong></span></div>:<p data-setup-empty>{t.none}</p>}
 </div>
 <Button variant={enabled?'outline':'default'} className="project-setup-task-action" onClick={()=>onGroup('payments')}>{t.configure}</Button>
 </section>
 {!(info?.local&&demoOwnerPage())&&<section className="project-setup-task" data-task="connection">
 <span className="project-setup-icon"><Plug/></span>
 <div className="project-setup-task-main"><h3>{t.integration}</h3>
 <dl className="project-setup-connection"><div><dt>{t.api}</dt><dd>{info?.keys===undefined?'—':info.keys?t.keySet:t.keyMissing}</dd></div><div><dt>{t.hook}</dt><dd>{info?.callback===undefined?'—':info.local?l('Huetix · необязательно','Huetix · optional','Huetix · 可选'):info.callback?t.hookSet:t.hookMissing}</dd></div></dl>
 {info?.callback&&!info.local&&<p>{t.hookUnverified}</p>}
 </div>
 <Button variant="outline" className="project-setup-task-action" onClick={()=>onGroup('connection')}>{t.configure}</Button>
 </section>}
 </div>
 {info?.local&&demoOwnerPage()?<section className="project-setup-manual">
 <div className="project-setup-manual-head"><span className="project-setup-icon"><Link2 size={17}/></span><div><h3>{l('Публичное демо','Public demo','公开演示')}</h3><p className="project-setup-gate">{l('После настройки адресов откройте Настройки → Публичное демо, чтобы разрешить гостям создавать счета.','After setting receiving addresses, open Settings → Public demo to allow guest invoices.','配置收款地址后，在设置 → 公开演示中允许访客创建账单。')}</p></div></div>
 </section>:<section className="project-setup-manual">
 <div className="project-setup-manual-head"><span className="project-setup-icon"><Link2 size={17}/></span><div><h3>{t.manual}</h3><p className="project-setup-gate">{enabled===undefined?t.unverified:enabled?t.manualHint:t.needMethod}</p></div></div>
 <Button data-setup-create-link variant={ready?'default':'outline'} disabled={!ready} onClick={onCreate}>{t.createLink}<ArrowRight/></Button>
 </section>}
 <footer className="project-setup-footer"><Button variant="ghost" onClick={onLater} data-setup-later>{t.later}<ArrowRight/></Button></footer>
 </Card>;
}
