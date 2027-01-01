import {useEffect,useState} from 'react';
import {Card} from './registry/ui/card';
import {Button} from './registry/ui/button';
import {CompactHelp} from './compact-help';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import type {OrderDetail} from './gateway/orders';
import {telegramDeliveryStates,type TelegramDeliveryCounts,type TelegramDeliveryEvent} from './gateway/telegram-delivery';
import {readWorkspaceNotices,type WorkspaceNotice} from './workspace-order-evidence';
import {formatStamp} from './owner-time';

const events=['invoice.created','payment.confirmed'] as const;
type Selection={event:TelegramDeliveryEvent};
type Result={request:Selection; detail:OrderDetail; value:TelegramDeliveryCounts|null|'error'};

export function OrderTelegramDelivery({owner,detail,lang}:{owner:Owner;detail:OrderDetail;lang:Lang}){
  const t=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
  const [request,setRequest]=useState<Selection>({event:events[0]});
  const [result,setResult]=useState<Result>();
  const [all,showAll]=useState(false);
  const [workspace,setWorkspace]=useState<{detail:OrderDetail;value:WorkspaceNotice[]|'error'}>();
  const [workspaceRetry,retryWorkspace]=useState(0);
  useEffect(()=>{
    const ctl=new AbortController(),{signal}=ctl,snapshot=owner.getSnapshot();
    const commit=(value:WorkspaceNotice[]|'error')=>{
      if(!signal.aborted&&owner.getSnapshot()===snapshot)setWorkspace({detail,value});
    };
    const timeout=setTimeout(()=>{commit('error');ctl.abort()},12000);
    void owner.workspace('projects/'+detail.projectID+'/notifications/'+detail.tradeID,signal)
     .then(value=>readWorkspaceNotices(value,detail.tradeID)).then(commit,()=>commit('error')).finally(()=>clearTimeout(timeout));
    return ()=>{ctl.abort();clearTimeout(timeout)};
  },[owner,detail,workspaceRetry]);
  useEffect(()=>{
    const controller=new AbortController();
    const commit=(value:Result['value'])=>{
      if(!controller.signal.aborted)setResult({request,detail,value});
    };
    owner.telegramForDetail(detail,request.event,controller.signal).then(commit,()=>commit('error'));
    return ()=>controller.abort();
  },[owner,detail,request]);

  // A return to the same event is still a new read. Never show old counts
  // between the tab click and the effect cleanup, including on retry.
  const counts=result?.request===request&&result.detail===detail?result.value:undefined;
  const labels={
    intent_only:t('Подготовлено','Prepared','已准备'),pending:t('В очереди','Queued','排队中'),
    leased:t('В обработке','Processing','处理中'),sending:t('Отправляется','Sending','发送中'),
    retry:t('Назначен повтор','Retry scheduled','已安排重试'),unknown:t('Результат неизвестен','Outcome unknown','结果未知'),
    provider_acknowledged:t('Принято Telegram','Accepted by Telegram','Telegram 已接收'),failed:t('Ошибка отправки','Send failed','发送失败'),
    revoked:t('Отозвано','Revoked','已撤销')
  };
  const title=t('Уведомления в Telegram','Telegram notifications','Telegram 通知');
  const workspaceStatus=workspace?.detail===detail?workspace.value:undefined;
  const notices=Array.isArray(workspaceStatus)?workspaceStatus.filter(row=>row.event===(request.event==='invoice.created'?'created':'paid')):undefined;
  const workspaceLabels={
    sent:t('Отправлено','Sent','已发送'),inactive:t('Настройка больше не активна','Configuration no longer active','配置已失效'),
    exhausted:t('Лимит попыток исчерпан','Attempt limit exhausted','已达重试上限'),
    attempted:t('Были попытки отправки','Delivery attempted','已尝试发送'),queued:t('В очереди','Queued','排队中')
  };
  return <Card className="order-detail-card" data-order-telegram={detail.projectID+'/'+detail.tradeID}>
    <header className="order-detail-card-heading"><h2>{title}</h2><CompactHelp lang={lang} title={title} body={[t(
      'Список получателей фиксируется в момент события. Telegram подтверждает приём сообщения. Прочтение не отслеживается.',
      'Counts reflect destinations when the event occurred. Telegram acknowledges receipt. Read status is unavailable.',
      '数量按接收方统计。Telegram 确认接收，无法跟踪是否已读。'
    )]}/></header>
    <div className="operations-delivery" aria-busy={counts===undefined} aria-live="polite">
      <div className="operations-event-switch" role="group" aria-label={title}>
        {events.map(id=><Button key={id} size="sm" variant={request.event===id?'secondary':'ghost'} aria-pressed={request.event===id} onClick={()=>{if(request.event!==id)setRequest({event:id})}}>
          {id==='invoice.created'?t('Счёт создан','Invoice created','账单已创建'):t('Оплата подтверждена','Payment confirmed','付款已确认')}
        </Button>)}
      </div>
      {counts===undefined?<p className="sr-only">{t('Загрузка…','Loading…','加载中…')}</p>
        :counts===null?<p className="operations-hint">{t('История недоступна','History unavailable','历史记录不可用')}</p>
        :counts==='error'?<div className="support-actions"><span role="alert">{t('Не удалось загрузить историю','Could not load history','历史记录加载失败')}</span>
          <Button variant="outline" size="sm" onClick={()=>setRequest({event:request.event})}>{t('Повторить','Retry','重试')}</Button></div>
        :counts.captured===0?<p className="operations-hint">{t('Нет данных об отправке','No delivery data','暂无发送记录')}</p>
        :<><div className="operations-event-total"><strong>{t('Получатели','Recipients','接收方')} · {counts.captured}</strong>
          <Button variant="ghost" size="sm" aria-pressed={all} onClick={()=>showAll(!all)}>{all?t('Скрыть пустые','Hide empty','隐藏空项'):t('Все статусы','All statuses','所有状态')}</Button></div>
          <dl data-all={all}>{telegramDeliveryStates.map(id=><div key={id} data-count={counts[id]}><dt>{labels[id]}</dt><dd>{counts[id]}</dd></div>)}</dl>
          {counts.expired_leases>0&&<p className="operations-hint">{t('Время обработки истекло · '+counts.expired_leases,'Processing timed out · '+counts.expired_leases,'其中有 '+counts.expired_leases+' 个处理超时')}</p>}
        </>}
      {(!notices||notices.length>0)&&<section className="operations-workspace-delivery">
        <h3>{t('Каналы установки и проекта','Installation and project channels','安装实例和项目频道')}</h3>
        {workspaceStatus==='error'?<div className="support-actions"><span role="alert">{t('История каналов недоступна','Channel history is unavailable','频道历史暂不可用')}</span>
         <Button variant="outline" size="sm" onClick={()=>{setWorkspace(undefined);retryWorkspace(n=>n+1)}}>{t('Повторить','Retry','重试')}</Button></div>:
         !notices?<p role="status">{t('Загрузка…','Loading…','加载中…')}</p>:<ul className="operations-channel-list">
          {notices.map((row,index)=><li key={row.scope+'/'+row.event+'/'+index} data-channel-scope={row.scope}>
           <h4>{row.scope==='project'?t('Проект','Project','项目'):t('Установка','Installation','安装实例')}</h4>
           <dl>
            <div><dt>{t('Статус','Status','状态')}</dt><dd>{workspaceLabels[row.state]}</dd></div>
            <div><dt>{t('Попытки','Attempts','尝试次数')}</dt><dd>{row.attempts}</dd></div>
            <div><dt>{t('Время отправки','Sent at','发送时间')}</dt>
             <dd>{row.sent?<time dateTime={row.sent}>{formatStamp(row.sent,lang)}</time>:'—'}</dd></div>
           </dl>
          </li>)}
        </ul>}
      </section>}
    </div>
  </Card>
}
