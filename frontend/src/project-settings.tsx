import {useEffect, useRef, useState, type FormEvent} from 'react';
import {ArrowLeft,History,ChevronRight,Search,Check,CheckCircle2,CircleHelp, Copy, Eye, EyeOff, KeyRound, RefreshCw, Webhook} from 'lucide-react';
import {Button} from './registry/ui/button';
import {Input} from './registry/ui/input';
import {Dialog, DialogPopup, DialogTitle, DialogDescription} from './registry/ui/dialog';
import {Card} from './registry/ui/card';
import icons from './coin-icons';
import type {Lang} from './i18n';
import {automaticNetworks, bscMethods, methods, networks, problem, readSettings, demoLocalReceipt, receiver, stateLabels, translate,
  type AutomaticNetwork, type Network, type Settings, type Setup} from './project-config';
import {ProjectAPIError, validAutomaticLimits, validBSCRPCURL, type AutomaticReceiver, type ProjectCredential,
  type ProjectCallback} from './owner-cookie/project-api.ts';
import {tronScanText,tronTRX,tronUSDT} from './owner-cookie/tron-project';
import {utxoScript} from './gateway/utxo-method.ts';
import {NetworkSourceEditor,networkSourceLabel,sourceDetails} from './network-sources';
import {demoOwnerPage,type Owner} from './owner';
import {CompactHelp} from './compact-help';
import {OperationsPicker} from './operations-shared';
import {ProjectCheck} from './project-check';
import {Integration} from './operations-sdk';
import {CoinImage} from './orders-screen';
import {guestRecipientMethods} from './demo-settings-data';
import {invoiceMethods,type InvoiceMethod} from './ordinary-invoice-wire';
import './project-settings.css';

type Action = 'webhook'|'issue'|'revoke'|'usdc'|Network;
type Editor = {kind:Action; id?:string; title:string; hint:string};
type Props = {api:Setup; lang:Lang};

export function CopyButton({value,lang,caption}:{value:string;lang:Lang;caption?:string}){
  const [copy,setCopy]=useState<'success'|'failed'>();
  const t=translate(lang);
  useEffect(()=>{
    if(copy){const timer=setTimeout(()=>setCopy(undefined),2500);return()=>clearTimeout(timer);}
  },[copy]);
  const label=caption??t('Копировать','Copy','复制');
  return <Button type="button" className={caption?undefined:"pricing-copy"} variant={caption?"outline":"ghost"} size={caption?"sm":"icon-sm"} aria-label={label} title={label} onClick={async()=>{
    try{await navigator.clipboard.writeText(value);setCopy('success');}catch{setCopy('failed');}
  }}>{copy==='success'?<Check/>:<Copy/>}{caption}<span role="status" className={copy==='failed'?'':'sr-only'}>
    {copy==='success'?t('Скопировано','Copied','已复制'):copy==='failed'?t('Выделите вручную','Select manually','请手动选择'):''}
  </span></Button>;
}

function EditorForm({api,lang,editor,settings,close,saved}:Props & {
  editor:Editor;settings?:Settings;close:()=>void;saved:(confirmed:boolean)=>void;
}){
  const t=translate(lang), {kind}=editor, network=networks.find(n=>n.id===kind);
  const prior=network&&settings?receiver(settings,network.id):'';
  const hook=settings?.callback;
  const local=demoLocalReceipt(hook?.destination,api.projectID);
  const credential=settings?.credentials?.find(c=>c.id===editor.id);
  const [value,setValue]=useState(kind==='webhook'?(local?'':hook?.destination??''):prior??'');
  const [key,setKey]=useState('');
  const [visible,setVisible]=useState(false);
  const [optIn,setOptIn]=useState(kind==='webhook'?!local&&!!hook?.tonContract:
    kind==='tron'?!!settings?.tron?.callbackCompatible:kind==='ethereum'?!!settings?.ethereum?.callbackCompatible:false);
  const [confirmed,setConfirmed]=useState(false);
  const [busy,setBusy]=useState(false), [error,setError]=useState(''), [unknown,setUnknown]=useState(false);
  const [issued,setIssued]=useState<ProjectCredential>();
  const pending=useRef<AbortController|null>(null);
  const active=useRef(true);
  useEffect(()=>{active.current=true;return()=>{active.current=false;pending.current?.abort();};},[]);
  const dismiss=()=>{if(!pending.current){if(issued||unknown)saved(!!issued);else close();}};
  const changed=!!prior && value.trim()!==prior;
  const check=(changed||(local&&!!network))?t('Я проверил адрес и сеть получения.','I verified the receiving address and network.','我已核对收款地址和网络。'):
    kind==='webhook'?t('Ключ сохранён в магазине.','I saved the key in my shop.','已在商店保存密钥。'):
    kind==='usdc'&&!settings?.usdc?.enabled&&!local?t('Магазин поддерживает подписанные уведомления USDC в BSC.','My shop supports signed BSC USDC callbacks.','商店支持 BSC USDC 签名回调。'):'';
  const field=kind==='issue'?t('Название ключа','Key name','密钥名称'):kind==='webhook'?t('URL вебхука','Webhook URL','回调 URL'):
    t('Адрес получения','Receiving address','收款地址');
  async function submit(event:FormEvent) {
    event.preventDefault();
    if(pending.current||unknown||issued||!api.current()||(check&&!confirmed))return;
    const controller=new AbortController(),signal=controller.signal;
    pending.current=controller;setBusy(true);setError('');
    const live=()=>active.current&&!signal.aborted&&api.current();
    try{
      const text=value.trim();
      switch(kind){
        case 'webhook':await api.saveCallback(text,key,signal,optIn,hook);break;
        case 'issue':{
          const result=await api.issue(text,signal);
          if(live())setIssued(result);
          return;
        }
        case 'revoke':if(!credential)return;await api.revoke(credential.id,signal);break;
        case 'bsc':await api.setAddress(text,signal);break;
        case 'usdc':await api.setBSCUSDC!(!settings?.usdc?.enabled,signal,settings?.bsc?.revision);break;
        case 'ton':await api.setTONAddress!(text,signal);break;
        case 'tron':await api.setTRONAddress!(text,local||optIn,signal);break;
        case 'ethereum':await api.setEthereumAddress!(text,local||optIn,signal);break;
      }
      if(live())saved(true);
    }catch(reason){
      if(live()){
        setError(problem(reason,lang));
        const known=reason instanceof Error&&'kind' in reason&&['invalid','conflict','denied'].includes(String(reason.kind));
        if(!known)setUnknown(true);
      }
    }finally{
      pending.current=null;
      if(active.current)setBusy(false);
    }
  }
  const cancel=t('Отмена','Cancel','取消'),done=t('Готово','Done','完成');
  return <Dialog open onOpenChange={open=>{if(!open)dismiss();}}>
    <DialogPopup showCloseButton={false} className="hx-config-dialog">
      <DialogTitle>{issued?t('Сохраните ключ магазина','Save your store key','保存商店密钥'):editor.title}</DialogTitle>
      <DialogDescription>{issued?t('Секрет показывается один раз. Он даёт доступ к созданию и чтению заказов.','This secret is shown once. It allows creating and reading orders.','密钥仅显示一次，可用于创建与读取订单。'):editor.hint}</DialogDescription>
      {issued?<div className="hx-settings-form">
        <div className="hx-key"><code data-store-secret>{issued.secret}</code><CopyButton lang={lang} value={issued.secret}/></div>
        <Button size="lg" data-close-secret onClick={dismiss}>{done}</Button>
      </div>:<form className="hx-settings-form" onSubmit={submit} autoComplete="off">
        {kind==='revoke'?<strong>{credential?.label}</strong>:kind!=='usdc'&&<label className="hx-field">{field}
          <Input nativeInput size="lg" autoFocus required name={kind} disabled={busy||unknown} spellCheck={false}
            maxLength={kind==='issue'?64:kind==='webhook'?2048:100}
            placeholder={network?.hint??(kind==='webhook'?'https://':'')}
            autoCapitalize="none" value={value} onChange={e=>{setValue(e.target.value);setConfirmed(false);}}/>
        </label>}
        {kind==='webhook'&&<>
          <div className="hx-field">
            <div className="hx-inline"><label htmlFor="hx-callback-key">{t('Ключ подписи','Signing key','签名密钥')}</label>
              <Button variant="link" size="sm" disabled={busy||unknown} onClick={()=>{
                setKey(Array.from(crypto.getRandomValues(new Uint8Array(32)),n=>n.toString(16).padStart(2,'0')).join(''));
                setConfirmed(false);
              }}>{t('Сгенерировать','Generate','生成')}</Button>
            </div>
            <div className="hx-inline">
              <Input nativeInput id="hx-callback-key" size="lg" required type={visible?'text':'password'} autoComplete="new-password"
                minLength={16} maxLength={256} spellCheck={false} value={key} disabled={busy||unknown}
                onChange={e=>{setKey(e.target.value);setConfirmed(false);}}/>
              <Button variant="ghost" size="icon-lg" aria-pressed={visible}
                aria-label={t('Показать ключ','Reveal key','显示密钥')} onClick={()=>setVisible(!visible)}>{visible?<EyeOff/>:<Eye/>}</Button>
              {key&&<CopyButton value={key} lang={lang}/>}
            </div>
          </div>
          {hook&&<p>{t('После смены вебхука заново подтвердите TRON и Ethereum. Сохраните старый ключ для ранее созданных счетов.',
            'After rotating the webhook, reconfirm TRON and Ethereum. Keep the old key for previous invoices.',
            '更换回调后请重新确认 TRON 和 Ethereum，保留旧密钥以处理历史账单。')}</p>}
        </>}
        {(kind==='webhook'||!local&&(kind==='tron'||kind==='ethereum'))&&<label className="hx-check">
          <input type="checkbox" name="contract" checked={optIn} disabled={busy||unknown||(!!network&&!hook)} onChange={e=>setOptIn(e.target.checked)}/>
          {kind==='webhook'?t('Магазин поддерживает вебхуки TON с обязательным комментарием.','My shop accepts TON callbacks with the required memo.','商店支持带必填备注的 TON 回调。'):
            !hook?t('Сначала сохраните вебхук магазина.','Save a store webhook first.','请先保存商店回调。'):
            t('Включить подписанные уведомления и приём в ','Enable signed callbacks and acceptance on ','启用签名回调及收款 ')+network?.title}
        </label>}
        {check&&<label className="hx-check"><input name="verified" disabled={busy||unknown} type="checkbox" required checked={confirmed} onChange={e=>setConfirmed(e.target.checked)}/>{check}</label>}
        {error&&<p role="alert">{error}</p>}
        <div className="hx-actions"><Button variant="outline" size="lg" disabled={busy} onClick={dismiss}>{unknown?done:cancel}</Button>
          {!unknown&&<Button type="submit" size="lg" variant={kind==='revoke'?'destructive':'default'} loading={busy}
            disabled={(!!check&&!confirmed)||(!['revoke','usdc'].includes(kind)&&!value.trim())}>
            {kind==='revoke'?t('Отозвать','Revoke','撤销'):kind==='issue'?t('Выпустить ключ','Issue key','生成密钥'):t('Сохранить','Save','保存')}
          </Button>}
        </div>
      </form>}
    </DialogPopup>
  </Dialog>;
}

function BSCRPCForm({api,lang,revision,close,saved}:Props & {
  revision:number;
  close:()=>void;
  saved:(confirmed:boolean)=>void;
}) {
  const t=translate(lang);
  const [valid,setValid]=useState(false);
  const [busy,setBusy]=useState(false);
  const [error,setError]=useState<ProjectAPIError['kind']>();
  const pending=useRef<AbortController|null>(null);
  useEffect(()=>()=>pending.current?.abort(),[]);
  const reload=error==='conflict'||error==='unavailable'||error==='uncertain';
  const fieldProblem=t('Укажите полный публичный HTTPS URL BSC Mainnet.','Enter the full public BSC Mainnet HTTPS URL.','请输入完整的 BSC 主网公开 HTTPS URL。');
  const invalid=error==='invalid';
  const dismiss=()=>{
    if(!pending.current){if(reload)saved(false);else close();}
  };
  async function submit(event:FormEvent<HTMLFormElement>){
    event.preventDefault();
    if(pending.current||reload||!api.current()||!api.setBSCSettings)return;
    const url=new FormData(event.currentTarget).get('rpc_url');
    if(typeof url!=='string'||!validBSCRPCURL(url.trim())){setError('invalid');return;}
    const controller=new AbortController(),signal=controller.signal;
    pending.current=controller;
    setBusy(true);
    setError(undefined);
    try{
      await api.setBSCSettings({revision,rpc_url:url.trim()},signal);
      if(!signal.aborted&&api.current())saved(true);
    }catch(reason){
      if(!signal.aborted&&api.current())setError(reason instanceof ProjectAPIError?reason.kind:'uncertain');
    }finally{
      pending.current=null;
      if(!signal.aborted)setBusy(false);
    }
  }
  return <Dialog open onOpenChange={open=>{if(!open)dismiss();}}>
    <DialogPopup className="hx-config-dialog" showCloseButton={false}>
      <DialogTitle>{t('RPC для BNB Smart Chain','BNB Smart Chain RPC','BNB Smart Chain RPC')}</DialogTitle>
      <DialogDescription>{t('Один HTTPS RPC основной сети BSC (chain ID 56) для USDT, USDC и BNB во всех проектах.',
        'One BSC mainnet HTTPS RPC (chain ID 56) serves USDT, USDC and BNB across all projects.',
        '所有项目的 USDT、USDC 和 BNB 共用一个 BSC 主网 HTTPS RPC（链 ID 56）。')}</DialogDescription>
      <form className="hx-settings-form hx-bsc-rpc-form" autoComplete="off" onSubmit={submit}>
        <label className="hx-field">{t('HTTPS URL провайдера','Provider HTTPS URL','服务商 HTTPS URL')}
          <Input nativeInput autoFocus required name="rpc_url" type="password" size="lg" autoComplete="new-password"
            inputMode="url" autoCapitalize="none" spellCheck={false} maxLength={2048} placeholder="https://"
            disabled={busy||reload} aria-invalid={invalid} aria-describedby={invalid?'bsc-rpc-error':undefined}
            onChange={event=>{setValid(validBSCRPCURL(event.target.value.trim()));if(invalid)setError(undefined);}}/>
        </label>
        {error&&<p role="alert" id="bsc-rpc-error">{invalid?fieldProblem:problem(new ProjectAPIError(error),lang)}</p>}
        <div className="hx-actions">
          <Button variant="outline" disabled={busy} onClick={dismiss}>{reload?t('Обновить','Refresh','刷新'):t('Закрыть','Close','关闭')}</Button>
          <Button type="submit" loading={busy} disabled={!valid||reload}>{t('Сохранить','Save','保存')}</Button>
        </div>
      </form>
    </DialogPopup>
  </Dialog>;
}

function BSCControls({api,lang,data,editUSDC,saved,editSource,loading,readOnly}:Props & {
  data:Settings;
  editUSDC:()=>void;
  saved:(confirmed:boolean)=>void;
  editSource:(trigger:HTMLButtonElement)=>void;
  loading:boolean;
  readOnly:boolean;
}) {
  const t=translate(lang),labels=stateLabels(lang);
  const [rpcOpen,setRPCOpen]=useState(false);
  const [busy,setBusy]=useState<'usdt'|'bnb'>();
  const [error,setError]=useState<ProjectAPIError['kind']>();
  const pending=useRef<AbortController|null>(null);
  useEffect(()=>()=>pending.current?.abort(),[]);
  const bsc=data.bsc;
  const canWrite=!!bsc&&!!api.setBSCSettings;
  const mustReload=error==='conflict'||error==='unavailable'||error==='uncertain';
  const locked=loading||!!busy||mustReload;
  const canReceive=!!data.address&&!!data.callback;
  const source=data.networkSources?.bsc;
  async function setMethod(asset:'usdt'|'bnb',enabled:boolean){
    if(readOnly||!bsc||!api.setBSCSettings||pending.current||locked||!api.current())return;
    const controller=new AbortController(),signal=controller.signal;
    pending.current=controller;
    setBusy(asset);
    setError(undefined);
    try{
      const input=asset==='usdt'?{usdt_enabled:enabled}:{bnb_enabled:enabled};
      await api.setBSCSettings({revision:bsc.revision,...input},signal);
      if(!signal.aborted&&api.current())saved(true);
    }catch(reason){
      if(!signal.aborted&&api.current())setError(reason instanceof ProjectAPIError?reason.kind:'uncertain');
    }finally{
      pending.current=null;
      if(!signal.aborted)setBusy(undefined);
    }
  }
  return <>
    <div className="hx-inline hx-bsc-rpc">
      <div className="hx-body">
        <strong>{t('Общий RPC','Shared RPC','共享 RPC')}</strong>
        <small>{source?networkSourceLabel(lang,source.state):bsc?.configured?t('Сохранён для всех проектов','Saved for all projects','已为所有项目保存'):
          bsc?t('Один источник для всей сети BSC','One source for the entire BSC network','BSC 网络共用一个来源'):labels.check}</small>
      </div>
      <Button size="sm" variant="outline" data-edit="bsc-rpc" data-open-source="bsc" disabled={readOnly||(!source&&!canWrite)||locked}
        aria-haspopup="dialog" onClick={event=>source?editSource(event.currentTarget as HTMLButtonElement):setRPCOpen(true)}>
        {bsc?.configured?t('Изменить','Edit','编辑'):t('Настроить','Configure','配置')}
      </Button>
    </div>
    <ul className="hx-bsc-methods">{bscMethods(data).map(({id,name,state,enabled})=>{
      const action=enabled?t('Выключить','Disable','停用'):t('Включить','Enable','启用');
      const canEnable=id==='usdt'||(canReceive&&(id==='bnb'?bsc?.bnbAvailable&&bsc.configured:data.usdc?.issuance_enabled));
      const canChange=id==='usdc'?!!api.setBSCUSDC:canWrite;
      return <li key={id} data-bsc-method={id} data-method-enabled={enabled}>
        <div><strong>{name}</strong><span data-state={state}>{labels[state]}</span></div>
        <Button size="sm" variant="outline" aria-label={action+' '+name}
          data-bsc-toggle={id} data-edit={id==='usdc'?'usdc':undefined} loading={busy===id}
          disabled={readOnly||locked||!canChange||enabled===undefined||(!enabled&&!canEnable)}
          onClick={()=>id==='usdc'?editUSDC():void setMethod(id,!enabled)}>{action}</Button>
      </li>;
    })}</ul>
    <p>{t('Переключатели управляют новыми счетами. После проверки для BNB закрепляется один адрес на проект.',
      'These controls apply to new invoices. BNB uses one verified address per project.',
      '开关仅影响新账单。每个项目使用一个已验证的 BNB 地址。')}</p>
    {error&&<p role="alert">{problem(new ProjectAPIError(error),lang)}</p>}
    {mustReload&&<Button size="sm" variant="outline" onClick={()=>saved(false)}>{t('Обновить','Refresh','刷新')}</Button>}
    {rpcOpen&&bsc&&<BSCRPCForm api={api} lang={lang} revision={bsc.revision} close={()=>setRPCOpen(false)}
      saved={confirmed=>{setRPCOpen(false);saved(confirmed);}}/>}
  </>;
}

function AutomaticSettingsForm({api,lang,rail,value,callback,close,saved}:Props & {
  rail:AutomaticNetwork;
  value:AutomaticReceiver;
  callback:ProjectCallback|null;
  close:()=>void;
  saved:(confirmed:boolean)=>void;
}) {
  const t=translate(lang);
  const [address,setAddress]=useState(value.address);
  const [minimum,setMinimum]=useState(value.minimum),[maximum,setMaximum]=useState(value.maximum);
  const [confirmations,setConfirmations]=useState(String(value.confirmations));
  const [enabled,setEnabled]=useState(value.enabled);
  const [verified,setVerified]=useState(false),[busy,setBusy]=useState(false);
  const [error,setError]=useState<ProjectAPIError['kind']>();
  const pending=useRef<AbortController|null>(null);
  useEffect(()=>()=>pending.current?.abort(),[]);

  const verifyAddress=!value.address || (enabled&&!value.enabled);
  const needsReload=error==='conflict'||error==='uncertain'||error==='unavailable';
  const validConfirmations=/^[1-9][0-9]{0,2}$/.test(confirmations) && Number(confirmations)>=2 && Number(confirmations)<=144;
  const validAddress=!!utxoScript(address,value.network);
  const validLimits=validAutomaticLimits(rail.id,minimum,maximum);
  const callbackVersion=callback?.version??0;
  const currentBinding=value.callbackVersion===callbackVersion;
  const dismiss=()=>{
    if(pending.current)return;
    if(needsReload)saved(false);
    else close();
  };
  async function submit(event:FormEvent) {
    event.preventDefault();
    if(pending.current||needsReload||!api.current()||!api.setAutomaticReceiver||
       !validAddress||!validLimits||!validConfirmations||(verifyAddress&&!verified)||
       !currentBinding||(enabled&&!callback))return;
    const controller=new AbortController(),signal=controller.signal;
    pending.current=controller;
    setBusy(true);
    setError(undefined);
    try{
      await api.setAutomaticReceiver(rail.id,{address,callbackVersion,enabled,minimum,maximum,
        confirmations:Number(confirmations),revision:value.revision},signal);
      if(!signal.aborted&&api.current())saved(true);
    }catch(reason){
      if(!signal.aborted&&api.current())setError(reason instanceof ProjectAPIError?reason.kind:'uncertain');
    }finally{
      pending.current=null;
      if(!signal.aborted)setBusy(false);
    }
  }
  return <Dialog open onOpenChange={open=>{if(!open)dismiss();}}>
    <DialogPopup className="hx-config-dialog" showCloseButton={false}>
      <DialogTitle>{rail.title}</DialogTitle>
      <DialogDescription>{t('Используйте выделенный проекту адрес SegWit v0 (P2WPKH) в основной сети. Сохранённый адрес закрепляется за проектом.',
        'Use a dedicated mainnet SegWit v0 (P2WPKH) address. Saving binds the address to this project.',
        '请使用此项目专用的主网 SegWit v0（P2WPKH）地址。保存后地址将绑定到此项目。')}</DialogDescription>
      <form className="hx-settings-form hx-utxo-form" onSubmit={submit} autoComplete="off">
        <label className="hx-field">{t('Адрес получения','Receiving address','收款地址')}
          <Input nativeInput required name="address" size="lg" value={address} placeholder={rail.hint}
            autoCapitalize="none" spellCheck={false} readOnly={!!value.address} disabled={busy||needsReload}
            maxLength={43} aria-invalid={!!address&&!validAddress} onChange={event=>{
              setAddress(event.target.value.trim());
              setVerified(false);
            }}/>
        </label>
        <div className="hx-limits">
          <label className="hx-field">{t('Минимум','Minimum','最小值')} ({rail.unit})
            <Input nativeInput required name="minimum" inputMode="numeric" pattern="[0-9]+" maxLength={16}
              value={minimum} onChange={event=>setMinimum(event.target.value)}
              aria-invalid={!validLimits} disabled={busy||needsReload}/>
          </label>
          <label className="hx-field">{t('Максимум','Maximum','最大值')} ({rail.unit})
            <Input nativeInput required name="maximum" inputMode="numeric" pattern="[0-9]+" maxLength={16}
              value={maximum} onChange={event=>setMaximum(event.target.value)}
              aria-invalid={!validLimits} disabled={busy||needsReload}/>
          </label>
        </div>
        <label className="hx-field">{t('Подтверждения (2–144)','Confirmations (2–144)','确认数（2–144）')}
          <Input nativeInput required name="confirmations" inputMode="numeric" pattern="[0-9]+" maxLength={3}
            value={confirmations} onChange={event=>setConfirmations(event.target.value)}
            aria-invalid={!validConfirmations} disabled={busy||needsReload}/>
        </label>
        <label className="hx-check">
          <input type="checkbox" name="enabled" checked={enabled} disabled={busy||needsReload||(!callback&&!enabled)}
            onChange={event=>{setEnabled(event.target.checked);setVerified(false);}}/>
          {t('Выставлять новые счета','Allow new invoices','允许创建新账单')}
        </label>
        {!callback&&<p>{t('Сначала сохраните вебхук, чтобы включить выдачу. Настройки адреса можно сохранить сейчас.',
          'Save a webhook first to enable invoices. You can save the address now.',
          '启用开票前请先保存回调。现在可以先保存地址。')}</p>}
        {verifyAddress&&<label className="hx-check">
          <input type="checkbox" name="verified" checked={verified} required disabled={busy||needsReload}
            onChange={event=>setVerified(event.target.checked)}/>
          {t('Я проверил адрес и сеть получения.','I verified the receiving address and network.','我已核对收款地址和网络。')}
        </label>}
        {!currentBinding&&<p role="alert">{t('Вебхук изменился. Закройте окно и обновите настройки.',
          'The webhook changed. Close this dialog and refresh settings.','回调已变更。关闭对话框并刷新设置。')}</p>}
        {error&&<p role="alert">{problem(new ProjectAPIError(error),lang)}</p>}
        <div className="hx-actions">
          <Button variant="outline" disabled={busy} onClick={dismiss}>{needsReload?t('Обновить','Refresh','刷新'):t('Закрыть','Close','关闭')}</Button>
          <Button type="submit" loading={busy} disabled={!validAddress||!validLimits||!validConfirmations||
            (verifyAddress&&!verified)||(!callback&&enabled)||!currentBinding||needsReload}>
            {t('Сохранить','Save','保存')}
          </Button>
        </div>
      </form>
    </DialogPopup>
  </Dialog>;
}

function AutomaticRailCard({api,lang,rail,value,callback,saved,readOnly,guestAvailable}:Props & {
  rail:AutomaticNetwork;
  value:AutomaticReceiver|undefined;
  readOnly:boolean;
  callback:Settings['callback'];
  guestAvailable?:boolean;
  saved:(confirmed:boolean)=>void;
}) {
  const [editing,setEditing]=useState(false);
  const t=translate(lang),labels=stateLabels(lang);
  const state=guestAvailable!==undefined?(guestAvailable?'ready':'off'):!value?(readOnly?'missing':'check'):!value.address?'missing':!callback||callback.version!==value.callbackVersion?'callback':
    !value.enabled?'off':!value.watching?'pending':!value.rateUSD?'quote':value.ready?'ready':'held';
  return <Card className="hx-chain" data-network={rail.id}
    data-utxo-saved={value?String(value.revision>0):undefined} data-utxo-enabled={value?String(value.enabled):undefined}>
    <div className="hx-inline">
      <h3><img alt="" width="28" height="28" src={icons[rail.asset]}/>{rail.title}</h3>
      <Button size="sm" variant="outline" data-edit={rail.id} disabled={readOnly||!value||callback===undefined||!api.setAutomaticReceiver}
        onClick={()=>setEditing(true)}>
        {value?.address?t('Изменить','Edit','编辑'):t('Настроить','Configure','配置')}
      </Button>
    </div>
    <div className="hx-address">
      {value?.address?<><code>{value.address}</code><CopyButton value={value.address} lang={lang}/></>:
        <span>{guestAvailable!==undefined?'—':value||readOnly?t('Адрес не задан','No address yet','未设置地址'):labels.check}</span>}
    </div>
    <dl>
      <div><dt>{rail.asset}</dt><dd data-state={state}>{labels[state]}</dd></div>
      <div>
        <dt>{t('Автокурс','Automatic rate','自动汇率')}</dt>
        <dd>{guestAvailable!==undefined?'—':value?.rateUSD?<>{value.rateUSD} USD/{rail.asset}</>:labels.quote}</dd>
      </div>
    </dl>
    {value?.observedAt&&<p>{t('Курс на','Rate as of','汇率时间')} <time dateTime={value.observedAt}>{value.observedAt.replace('T',' ').replace(/\.(\d+)Z$/,'Z').replace(/Z$/,' UTC')}</time></p>}
    {editing&&value&&callback!==undefined&&<AutomaticSettingsForm api={api} lang={lang} rail={rail} value={value}
      callback={callback} close={()=>setEditing(false)} saved={confirmed=>{setEditing(false);saved(confirmed);}}/>}
  </Card>;
}

type RailID=Network|AutomaticNetwork['id'];
function guestNetworkCoins(offered:readonly InvoiceMethod[],network:RailID){
 return offered.map(method=>invoiceMethods[method].split(' · '))
  .filter(([,chain])=>chain.toLowerCase()===network).map(([coin])=>coin);
}

function PaymentNetworkList({data,lang,search,change,open,heading,readOnly,offered}:{readOnly:boolean;heading:React.ReactNode;
 data:Settings;lang:Lang;offered?:InvoiceMethod[];search:string;change:(q:string)=>void;open:(id:RailID)=>void;
}){
 const t=translate(lang),labels=stateLabels(lang);
 const query=t('Сеть или монета','Network or asset','网络或币种');
 const active=t('Активна','Active','已启用');
 const rows=[
  ...(['bsc','ton','tron','ethereum'] as const).map(id=>{
   const item=networks.find(row=>row.id===id)!;
   const address=receiver(data,id),states=methods(data,id).map(m=>m.state);
   const ready=states.some(s=>s==='ready');
   const status=address===undefined?labels.check:!address?labels.missing:
    !data.callback?labels.callback:!data.networkSources?.[id]?.configured?networkSourceLabel(lang,data.networkSources?.[id]?.state):
    ready?active:states.includes('observed')?labels.observed:labels[states.find(s=>s!=='off')??'off'];
   return {...item,assets:sourceDetails[id].assets,status,ready};
  }),
  ...automaticNetworks.filter(item=>readOnly||data[item.id]!==null).map(item=>{
   const value=data[item.id],ready=!!value?.enabled&&!!value.ready&&!!data.callback&&data.callback.version===value.callbackVersion;
   return {...item,assets:item.asset,icon:item.asset,ready,status:!value?(readOnly?labels.missing:labels.check):!value.address?labels.missing:
    !data.callback||data.callback.version!==value.callbackVersion?labels.callback:!value.enabled?labels.off:ready?active:labels.pending};
  }),
 ].map(item=>{
  if(!offered)return item;
  const coins=guestNetworkCoins(offered,item.id);
  return {...item,assets:coins.join(' · '),ready:coins.length>0,status:coins.length?active:labels.off};
 }).filter(item=>[item.id,item.title,item.assets].join(' ').toLowerCase().includes(search.trim().toLowerCase()));
 return <>
  <div className="project-pane-head">{heading}<div className="order-search"><Search size={16}/><Input type="search"
   aria-label={query} placeholder={query} value={search} onChange={event=>change(event.target.value)}/></div></div>
  {rows.length?<Card className="checkout-preview-networks" data-network-list="project">
    {rows.map(item=><Button key={item.id} variant="ghost" className="checkout-preview-network" data-open-network={item.id} data-project-network={item.id} onClick={()=>open(item.id)}>
      <CoinImage coin={item.icon}/>
      <span className="checkout-preview-network-id"><strong>{item.title}</strong><span>{item.assets||'—'}</span></span>
      <span className="checkout-preview-network-state" data-tone={item.ready?'ready':'neutral'}>{item.status}</span><ChevronRight aria-hidden="true" size={17}/>
    </Button>)}
  </Card>:<p role="status">{t('Нет подходящих сетей','No matching networks','找不到匹配的网络')}</p>}
 </>;
}

export function PaymentSettings({api,lang,projectName,projectID,owner,initial,back,onReport,onOrders}:Props & {
  projectName:string;projectID:string;owner:Owner;initial:'networks'|'store';back:()=>void;onReport:()=>void;onOrders:()=>void;
}) {
  const readOnly=!!owner.guest;
  const offered=owner.guest?.liveProjects.has(projectID)?guestRecipientMethods(owner.guest.access.wallet,projectID):undefined;
  const [page,setPage]=useState<'networks'|'store'|RailID>(initial);
  const [search,setSearch]=useState('');
  const directory=page==='networks',store=page==='store';
  const backRef=useRef<HTMLButtonElement>(null);
  const open=(next:typeof page)=>{
    if(!api.current())return;
    setPage(next);setNotice(false);
    requestAnimationFrame(()=>{
      backRef.current?.focus({preventScroll:true});
      window.scrollTo(0,0);
    });
  };
  const [data,setData]=useState<Settings>();
  const [editor,setEditor]=useState<Editor>();
  const [sourceEditor,setSourceEditor]=useState<{network:Network;trigger:HTMLButtonElement}>();
  const [refresh,setRefresh]=useState(0);
  const [loading,setLoading]=useState(true);
  const [notice,setNotice]=useState(false);
  const [localBusy,setLocalBusy]=useState(false),[localError,setLocalError]=useState(false);
  const t=translate(lang),states=stateLabels(lang);
  useEffect(()=>{
    const controller=new AbortController();
    setLoading(true);
    void readSettings(api,controller.signal).then(snapshot=>{
      if(!controller.signal.aborted&&api.current()){setData(snapshot);setLoading(false);}
    });
    return ()=>controller.abort();
  },[api,refresh]);
  const reload=()=>{setNotice(false);setData(undefined);setRefresh(n=>n+1);};
  const edit=(kind:Action,title:string,hint:string,id?:string)=>{if(readOnly)return;setNotice(false);setEditor({kind,title,hint,id});};
  const setup=t('Настроить','Configure','配置'),change=t('Изменить','Edit','编辑');
  const title=t('Приём платежей','Payments','收款');
  const local=demoLocalReceipt(data?.callback?.destination,projectID);
  async function enableLocal() {
    if(readOnly||localBusy||data?.callback!==null)return;
    setLocalBusy(true);setLocalError(false);
    const ctrl=new AbortController();
    try{await api.saveCallback('','',ctrl.signal,false,null);if(api.current())reload();}
    catch{if(api.current())setLocalError(true);}
    finally{if(api.current())setLocalBusy(false);}
  }
  const connection=local?t('Подтверждение платежей','Payment confirmation','支付确认'):t('Подключение магазина','Store integration','商店集成');
  return <div className={readOnly?"project-context-page guest-pane":"project-context-page"} data-guest-readonly={readOnly||undefined} data-project-id={projectID} data-project-view={store?'connection':'payments'} aria-busy={loading} data-payment-page={page}>
    <header className="project-context-header">
     <button type="button" ref={backRef} className="project-context-back" data-project-back data-store-back={store||undefined} data-network-back={!directory&&!store||undefined}
      data-methods-back={directory||undefined} onClick={()=>directory||store?back():open('networks')}><ArrowLeft size={19}/><span>{directory||store?projectName:title}</span></button>
    </header>
    <div className="project-context-pane">
    {notice&&<p className="hx-success" role="status"><Check size={17}/>{t('Изменения сохранены','Changes saved','变更已保存')}</p>}
    {!data?<p role="status">{t('Проверяем настройки…','Checking configuration…','正在检查配置…')}</p>:<>
      {directory&&<PaymentNetworkList offered={offered} readOnly={readOnly} data={data} lang={lang} search={search} change={setSearch} open={open} heading={<>
       <h2 className="project-view-title" id="project-section-title" tabIndex={-1}>{title}</h2>
       <ProjectCheck {...{lang,api,owner,projectID,onReport,onOrders}} name={projectName}/>
      </>}/>}
      {!directory&&!store&&<div>
        {networks.filter(n=>n.id===page).map(n=>{
          const address=receiver(data,n.id);
          const coins=offered&&guestNetworkCoins(offered,n.id);
          const rails=coins?coins.map(name=>({name,state:'ready' as const})):[...methods(data,n.id)];
          if(!coins&&(n.id==='ton'||n.id==='tron'||n.id==='ethereum'))rails.unshift(rails.pop()!);
          const source=data.networkSources?.[n.id],verified=source?.state==='ready';
          const ready=rails.filter(r=>r.state==='ready').length;
          const fieldTitle=n.id==='ton'?t('Публичный адрес владельца TON','Public TON owner address','TON 所有者公开地址'):t('Адрес получения','Receiving address','收款地址');
          const hint=n.id==='ton'?t('Укажите адрес владельца в TON mainnet. Комментарий к счёту обязателен.',
            'Enter the TON mainnet owner address. A payment memo is required.','输入 TON 主网所有者地址。付款时必须填写备注。'):
            t('Укажите публичный адрес для этого проекта в основной сети. Не вводите приватный ключ или seed-фразу.',
              'Use a dedicated public mainnet address. Never enter a private key or seed phrase.','请使用项目专用的主网公开地址，切勿输入私钥或助记词。');
          const reserveHint=t('См. настройки сети TON','See TON network settings','请查看 TON 网络设置');
          const refreshLabel=t('Обновить','Refresh','刷新'),none=t('Не настроен','Not configured','未配置');
          const fact=(label:string,ok:boolean)=><span className={ok?'access-state access-good':'access-state access-unknown'}>
           {ok?<CheckCircle2 size={15}/>:<CircleHelp size={15}/>}{label}</span>;
          return <Card key={n.id} className="nr-card nr-project" data-network={n.id} data-network-panel={n.id}
             data-rpc-configured={n.id==='bsc'?data.bsc?.configured:undefined}>
            <header className="nr-header"><CoinImage coin={n.icon}/><div><h2>{n.title}</h2><p>Mainnet</p></div>
             <span className="nr-count">{t('Доступно','Available','可用')} {ready}{!offered&&'/'+rails.length}</span></header>
            <dl className="access-facts access-network-facts" data-access-network={n.id}>
             <div><dt>{t('Источник','Source','来源')}</dt><dd>{offered?'—':fact(verified?t('Настроен','Configured','已配置'):networkSourceLabel(lang,source?.state),verified)}</dd></div>
             <div><dt>{t('Адрес','Address','地址')}</dt><dd>{offered?'—':fact(ready?t('Готов','Ready','就绪'):address===undefined?states.check:address?t('Не подтверждён','Unverified','未验证'):none,!!ready)}</dd></div>
             {n.id==='ton'&&<div><dt>{t('Резерв','Backup','备用')}</dt><dd>{reserveHint}</dd></div>}
             <div><dt>{local?t('Подтверждение платежей','Payment confirmation','支付确认'):t('Вебхуки','Webhooks','Webhook')}</dt><dd>{offered?'—':local?fact('Huetix',true):fact(data.callback===null?none:states.check,false)}</dd></div>
            </dl>
            <section className="legacy-order-enrollment">
             <div className="legacy-order-section-head"><div><h3>{fieldTitle}</h3></div><div className="payment-inline-actions">
              <CompactHelp lang={lang} title={fieldTitle} body={[hint]}/>
              <Button variant="outline" size="icon-sm" data-enroll-read disabled={loading} aria-label={refreshLabel} title={refreshLabel} onClick={reload}><RefreshCw size={14}/></Button>
             </div></div>
             <div className="hx-address hx-project-recipient"><code className="legacy-order-address project-security-enroll-address" data-enroll-address>
              {offered?'—':address?<><span className="chain-edge">{address.slice(0,8)}</span><span>{address.slice(8,-8)}</span><span className="chain-edge">{address.slice(-8)}</span></>:address===undefined?states.check:none}
             </code></div>
             <Button variant="outline" data-edit={n.id} data-enroll-edit disabled={readOnly||address===undefined||data.callback===undefined}
               onClick={()=>edit(n.id,n.title,hint)}>{address?t('Изменить адрес','Change address','更改地址'):t('Добавить адрес','Add address','添加地址')}</Button>
             <RecipientHistory owner={owner} projectID={projectID} lang={lang} network={n.id} rails={rails.map(r=>r.name)} />
            {!offered&&n.id==='bsc'&&data.bsc?<BSCControls key={api.projectID} api={api} lang={lang} data={data} loading={loading} readOnly={readOnly}
              editSource={trigger=>setSourceEditor({network:n.id,trigger})}
              editUSDC={()=>edit('usdc','USDC · BEP-20',
                data.usdc?.enabled?t('Выключить выдачу новых счетов USDC?','Disable new USDC invoices?','关闭新 USDC 账单？'):
                local?t('Включить USDC для этого адреса?','Enable USDC for this address?','启用此地址的 USDC？'):t('Использовать этот адрес и вебхук для USDC?','Use this address and webhook for USDC?','将此地址和回调用于 USDC？'))}
              saved={confirmed=>{reload();setNotice(confirmed);}}/>:<>
              <section className="detail-group" data-network-observation={n.id}>
               <div className="detail-group-heading"><h3>{t('Состояние приёма','Payment status','签发准备情况')}</h3>
                <Button variant="outline" size="sm" data-refresh-observation disabled={loading} onClick={reload}><RefreshCw size={14}/>{refreshLabel}</Button></div>
               <div role="status" aria-busy={loading} className="detail-group-rows">
                {rails.map(r=>{
                 const native=r.name==='GRAM',ton=native?data.ton:data.jetton;
                 const enabled=r.state==='ready';
                 const scan=n.id==='tron'&&data.tron?tronScanText(data.tron,r.name==='TRX'?tronTRX:tronUSDT,lang==='zh-Hans'?'zh-CN':lang):undefined;
                 return <section className="detail-group-result" key={r.name} data-scan-state={r.state}>
                  <div className="detail-group-heading"><strong>{native?'TON':r.name.split(' · ')[0]}</strong>
                   <span data-warning={!enabled} data-state={r.state}>{enabled?t('Приём включён','Enabled','允许签发'):states[r.state]}</span></div>
                  {!offered&&scan&&<p className="hx-note" data-tron-scan>{scan}</p>}
                  {!offered&&n.id==='ton'&&<dl className="detail-group-rows">
                   <div><dt>{t('Источник','Source','数据源')}</dt><dd>{ton?.sourceState==='ready'?t('Отвечает основной','Primary online','主源正常'):networkSourceLabel(lang,source?.state)}</dd></div>
                   <div><dt>{t('Резерв','Backup','备用')}</dt><dd>{reserveHint}</dd></div>
                   <div><dt>{t('Приём','Receiving','收款')}</dt><dd>{ton?.receivingReady?t('Доступен','Available','可用'):states[r.state]}</dd></div>
                   <div><dt>{local?t('Подтверждение платежей','Payment confirmation','支付确认'):t('Вебхук','Webhook','Webhook')}</dt><dd>{local?'Huetix':ton?.callbackCompatible?t('Совместим','Compatible','兼容'):t('Совместимость не подтверждена','Compatibility unverified','兼容性未确认')}</dd></div>
                  </dl>}
                 </section>
                })}
               </div>
              </section>
              <div className="hx-inline hx-project-source">
               <div className="hx-body"><strong>{t('Источник сети','Network source','网络数据源')}</strong><small>{offered?'—':networkSourceLabel(lang,source?.state)}</small></div>
               <Button size="sm" variant="outline" data-open-source={n.id} aria-haspopup="dialog" disabled={readOnly||!source||loading}
                  onClick={event=>setSourceEditor({network:n.id,trigger:event.currentTarget as HTMLButtonElement})}>{source?.configured?change:setup}</Button>
              </div>
             </>}
            </section>
          </Card>;
        })}
        {automaticNetworks.filter(rail=>rail.id===page).map(rail=>(readOnly||data[rail.id]!==null)&&<AutomaticRailCard key={rail.id} api={api} lang={lang} readOnly={readOnly}
          guestAvailable={offered&&guestNetworkCoins(offered,rail.id).length>0} rail={rail} value={data[rail.id]??undefined} callback={data.callback}
          saved={confirmed=>{reload();setNotice(confirmed);}}/>)}
      </div>}
      {store&&<div>
       <div className="integration-settings-page" data-live-connection>
        <header className="integration-settings-heading"><h2 id="project-section-title" tabIndex={-1}>{connection}</h2></header>
        {local&&<Card className="integration-settings-card pricing-webhook-card" data-local-confirmation>
          <header><CheckCircle2 size={18}/><h3>{t('Подтверждение внутри Huetix','Confirmation within Huetix','Huetix 内部确认')}</h3></header>
          <p>{t('Статусы платежей обновляются автоматически. Укажите адреса получения в настройках сетей.','Payment statuses are updated automatically. Set receiving addresses in network settings.','支付状态会自动更新。请在网络设置中填写收款地址。')}</p>
          <Button variant="outline" onClick={()=>open('networks')}>{t('Приём платежей','Payments','收款')}</Button>
         </Card>}{!(local&&demoOwnerPage())&&<div className="pricing-connection-grid">
         <Card className="integration-settings-card pricing-webhook-card">
          <header><Webhook size={18}/><h3>{t('Подписанный вебхук','Signed webhook','签名回调')}</h3>
           <CompactHelp lang={lang} title={t('О вебхуках','About webhooks','关于 Webhook')}
            body={[t('Подтверждения оплаты отправляются на HTTPS-адрес магазина. Проверяйте подпись до исполнения заказа.','Payment confirmations are sent to your HTTPS endpoint. Verify the signature before fulfilling the order.','支付确认将发送至商店的 HTTPS 地址。履行订单前请验证签名。')]}/>
          </header>
          <div className="payment-details-webhook-body"><div className="payment-details-webhook-destination"><div className="project-hook-address">
            <span>{t('HTTPS-адрес получателя','Receiver HTTPS URL','HTTPS 回调地址')}</span>
            {data.callback&&!local&&<CopyButton lang={lang} value={data.callback.destination}/>}
          </div>
          <code data-callback-destination>{offered?'—':local?t('Не настроен · Huetix','Not configured · Huetix','未配置 · Huetix'):data.callback?.destination??(data.callback===undefined?states.check:t('Не настроен','Not configured','未配置'))}</code>
          </div>
          <dl className="payment-details-webhook-facts"><div><dt>{t('Ключ подписи','Signing key','签名密钥')}</dt><dd>
           <span>{offered?'—':data.callback&&!local?t('Ключ настроен','Key configured','已设置'):data.callback===undefined?states.check:t('Не настроен','Not configured','未配置')}</span>
           {data.callback&&!local&&<span className="payment-details-signing-version" data-signing-version>#{data.callback.version}</span>}
          </dd></div>{data.callback?.tonContract&&<div><dt>TON</dt><dd>Memo</dd></div>}</dl>
          </div>
          <Button data-edit="webhook" data-edit-callback disabled={readOnly||data.callback===undefined} variant={data.callback?'outline':'default'}
            onClick={()=>edit('webhook',t('Вебхук магазина','Store webhook','商店回调'),t('Публичный адрес HTTPS без порта и параметров. Ключ подписи от 16 до 256 символов.','Use a public HTTPS URL without a port or query and a 16–256 character signing key.','使用不含端口和参数的公共 HTTPS 地址，签名密钥需为 16–256 个字符。'))}>{data.callback&&!local?t('Заменить','Replace','替换'):setup}</Button>
         </Card>
         <Card className="integration-settings-card pricing-keys-card">
          <header><KeyRound size={18}/><h3>{t('API-ключи магазина','Store API keys','商店 API 密钥')}</h3>
           <Button size="sm" variant="outline" data-edit="issue" disabled={readOnly||!data.credentials}
            onClick={()=>edit('issue',t('Новый ключ','New key','新密钥'),t('Укажите, где будет использоваться ключ.','Name the integration that will use this key.','请填写使用该密钥的集成名称。'))}>
            {t('Создать ключ','Create key','创建密钥')}</Button>
          </header>
          {!data.credentials?<p role="alert">{states.check}</p>:data.credentials.length?<div className="integration-settings-key-list">
           {data.credentials.map(c=><article className="integration-settings-key project-security-key pricing-key-card" key={c.id} data-merchant-key={c.id} data-key-state={c.state}>
            <header><KeyRound size={19}/><div className="project-security-key-title"><strong>{c.label}</strong><code className="project-credential-id" tabIndex={0} title={c.id}>{c.id}</code></div>
             <span className={'integration-settings-key-status '+(c.state==='active'?'contract-ok':'contract-muted')}>{c.state==='active'?t('Активен','Active','有效'):t('Отозван','Revoked','已撤销')}</span>
             {c.state==='active'&&<Button size="sm" variant="outline" data-revoke data-revoke-key disabled={readOnly} onClick={()=>edit('revoke',t('Отозвать ключ?','Revoke key?','撤销密钥？'),
              t('Магазин сразу потеряет доступ по этому ключу.','The shop will immediately lose access with this key.','商店将立即无法使用此密钥。'),c.id)}>
              {t('Отозвать','Revoke','撤销')}</Button>}
            </header>
            <div className="integration-settings-scopes">{c.scopes.map(scope=><span key={scope}>{scope==='orders:create'?t('Создание счетов','Create invoices','创建账单'):scope==='orders:read'?t('Чтение заказов','Read orders','读取订单'):scope}</span>)}</div>
           </article>)}
          </div>:<p data-no-store-keys>{t('Нет ключей','No keys','没有密钥')}</p>}
         </Card>
        </div>}
        {!local&&(!data.credentials||data.callback===undefined)&&<Button variant="outline" onClick={reload}><RefreshCw/>{t('Обновить','Refresh','刷新')}</Button>}
       </div>
       {!(local&&demoOwnerPage())&&<Integration key={refresh} owner={owner} lang={lang} id={projectID} checkout=""/>}
      </div>}
    </>}
    {!offered&&data?.callback===null&&<Card className="integration-settings-card pricing-webhook-card">
      <h3>{t('Принимайте платежи без вебхука','Accept payments without a webhook','无需回调即可收款')}</h3>
      <Button loading={localBusy} data-enable-local disabled={readOnly} onClick={()=>void enableLocal()}>{t('Включить подтверждение Huetix','Enable Huetix confirmation','启用 Huetix 确认')}</Button>
      {localError&&<p role="alert">{states.check}</p>}
    </Card>}
    {editor&&<EditorForm api={api} lang={lang} editor={editor} settings={data} close={()=>setEditor(undefined)}
      saved={confirmed=>{setEditor(undefined);reload();setNotice(confirmed);}}/>}
    {sourceEditor&&data?.networkSources&&
      <NetworkSourceEditor key={sourceEditor.network} lang={lang} selection={sourceEditor} sources={data.networkSources}
        api={api} closeAfterSave={sourceEditor.network==='bsc'}
        onSources={networkSources=>setData(old=>old?{...old,networkSources}:old)}
        onClose={()=>setSourceEditor(undefined)} onSaved={()=>setRefresh(n=>n+1)}/>}
   </div>
  </div>;
}


type RecipientPage={network:Network;items:{address:string;active:boolean}[];total:number};
function RecipientHistory({owner,projectID,network,lang,rails}:{
 owner:Owner;projectID:string;network:Network;lang:Lang;rails:string[];
}){
 const t=translate(lang),title=t('История адресов','Address history','地址历史');
 const [open,show]=useState(false),[offset,seek]=useState(0),[choice,choose]=useState(rails[0]);
 const [page,setPage]=useState<RecipientPage|null>(),[attempt,retry]=useState(0);
 useEffect(()=>{
  if(!open)return;
  const ctl=new AbortController();
  setPage(undefined);
  void owner.workspace('projects/'+projectID+'/recipient-history',ctl.signal,{network,offset}).then(raw=>{
   const data=raw as RecipientPage;
   if(data.network!==network||!Number.isSafeInteger(data.total)||data.total<0||
    !Array.isArray(data.items)||data.items.length!==Math.max(0,Math.min(data.total-offset,50))||
    data.items.some(r=>!r.address||typeof r.address!=='string'||typeof r.active!=='boolean'))throw new Error();
   if(!ctl.signal.aborted)setPage(data);
  }).catch(()=>{if(!ctl.signal.aborted)setPage(null)});
  return ()=>ctl.abort();
 },[owner,projectID,network,open,offset,attempt]);
 return <><Button variant="outline" type="button" size="sm" data-recipient-history disabled={owner.guest?.liveProjects.has(projectID)}
  onClick={()=>{seek(0);choose(rails[0]);setPage(undefined);show(true)}}><History size={15}/>{title}</Button>
 <Dialog open={open} onOpenChange={show}><DialogPopup className="payment-offer-payment-dialog" initialFocus={false} closeProps={{'aria-label':t('Закрыть','Close','关闭')}}>
 <DialogTitle>{title}</DialogTitle><div className="detail-group-address-body">
 <OperationsPicker label={t('Способ','Method','方式')} options={rails.map(value=>({value,label:value==='GRAM'?'TON':value}))} value={choice} onChange={v=>{choose(v);seek(0)}}/>
 {page===null?<Button variant="outline" onClick={()=>retry(n=>n+1)}>{t('Повторить','Retry','重试')}</Button>:!page?
 <p role="status">{t('Загрузка…','Loading…','加载中…')}</p>:<>
 <div className="detail-group-history" key={choice+offset} tabIndex={0}>{page.items.map((row,i)=><article key={row.address}>
 <div className="detail-group-heading"><strong>{t('Адрес','Address','地址')} {i+offset+1}</strong>
 <span data-active={row.active}>{row.active?t('Действует','Active','使用中'):t('Прежний','Previous','历史')}</span></div><code>{row.address}</code>
 <CopyButton value={row.address} lang={lang} caption={t('Скопировать адрес','Copy address','复制地址')}/>
 </article>)}</div>
 <div className="detail-group-heading"><span role="status">{page.items.length?((offset+1)+'–'+(offset+page.items.length)+' / '+page.total):t('Адресов нет','No addresses','暂无地址')}</span>
 {offset>0&&<Button variant="outline" size="sm" onClick={()=>seek(offset-50)}>{t('Назад','Previous','上一页')}</Button>}
 {offset+page.items.length<page.total&&<Button variant="outline" size="sm" data-recipients-next onClick={()=>seek(offset+50)}>{t('Далее','Next','下一页')}</Button>}</div>
 </>}</div></DialogPopup></Dialog></>;
}
