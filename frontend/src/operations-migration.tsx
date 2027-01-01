import {useEffect, useRef, useState} from 'react';
import {Archive, ArrowRight, Database, Download, FolderOpen, RefreshCw} from 'lucide-react';
import {Button} from './registry/ui/button';
import {SelectButton} from './registry/ui/select';
import {Input} from './registry/ui/input';
import {Box, DataRow, Notice, Tabs} from './operator-read-box';
import type {Lang} from './i18n';
import type {Owner} from './owner';
import {OperationsPicker as Picker, OperationsToggle as Toggle, saveDownload, useOperation, words} from './operations-shared';

type Project = {project_id: string; name: string};
type Group = {source_group: string; source_rows: number; mappable: boolean};
type Fact = {ID: string; ProjectID: string; Decision: string; Reason: string; LegacyState: string; Fiat: string;
 source_group?: string; mappable?: boolean; archive_batch_id?: string; last_stored_source_fiat: string; last_stored_source_asset: string; Created: string};
type Batch = {id: string; added: number; already: number; archived: string};
type Review = {projection_sha256: string; review_sha256: string; groups: Group[];
 closed_history_review: {History: Fact[] | null; SourceOrderRows: number}};
type Preview = {projects: Project[]; preview: Review};
type FileData = {projection: string} | {sqlite: string};

const isEligible = (f: Fact) => f.Decision === 'historical_only' || f.Decision === 'already_recorded';
const iso = (value: string, lang: Lang) => new Date(value).toLocaleString(lang, {timeZone: 'UTC'});

function toBase64(file: File): Promise<string> {
 return new Promise((resolve, reject) => {
  const reader = new FileReader();
  reader.onload = () => typeof reader.result === 'string' ? resolve(reader.result.split(',', 2)[1]) : reject(new Error());
  reader.onerror = reject;
  reader.onabort = reject;
  reader.readAsDataURL(file);
 });
}

export function ImportPanel({owner, lang}: {owner: Owner; lang: Lang}) {
 const t = words(lang),readOnly=!!owner.guest;
 const [tab, setTab] = useState<'plan' | 'batches'>('plan');
 const [step, setStep] = useState(0);
 const [file, setFile] = useState<File>();
 const filePicker=useRef<HTMLInputElement>(null);
 const [showOptions,configure]=useState(false);
 const [source, setSource] = useState<FileData>();
 const [origin, setOrigin] = useState('');
 const [offset, setOffset] = useState('0');
 const [single, setSingle] = useState(false);
 const [inspected, setInspected] = useState<Preview>();
 const [review, setReview] = useState<Review>();
 const [mapping, setMapping] = useState<Record<string,string>>({});
 const [exceptions, setExceptions] = useState<Record<string,string>>({});
 const [mappingPage, setMappingPage] = useState(0);
 const [one, setOne] = useState(false);
 const [selection, setSelection] = useState<string[]>([]);
 const [confirmed, confirm] = useState(false);
 const [attempted, setAttempted] = useState(false);
 const [batchID, setBatchID] = useState('');
 const [result, setResult] = useState<Batch>();
 const [batches, setBatches] = useState<Batch[]>();
 const [oldHistory, setHistory] = useState<{facts: Fact; project: string}[]>();
 const [page, setPage] = useState(0);
 const header = useRef<HTMLDivElement>(null);
 const {busy, error, operation} = useOperation();
 const sqlite = !!file && !file.name.toLowerCase().endsWith('.json');
 const validSource = !!file && /^[a-f0-9]{32}$/.test(origin) &&
  file.size > 0 && file.size <= (sqlite ? 16 : 4) * 1024 ** 2 &&
  (!sqlite || (single && /^-?\d{1,3}$/.test(offset) && Math.abs(Number(offset)) <= 840));
 const supported = inspected?.preview.groups.filter(g => g.mappable) ?? [];
 const assignments = supported.flatMap(g => {
  const project = mapping[one ? 'all' : g.source_group];
  return project ? [{group: g.source_group, project}] : [];
 });
 const facts = review?.closed_history_review.History ?? [];
 const steps = [t('Источник','Source','来源'), t('Назначение','Mapping','分配'), t('Проверка','Preview','预览'), t('Итог','Result','结果')];
 const projects = inspected?.projects ?? [];
 const allEligible = facts.filter(isEligible);
 const visible = facts.slice(page * 20, (page + 1) * 20);
 const options = projects.map(p=>({value:p.project_id,label:p.name}));
 const unassigned = {value:'',label:t('Оставить без назначения','Leave unassigned','不分配')};
 const sources = inspected?.preview.closed_history_review.History ?? [];
 const mappable = sources.filter(row=>row.mappable);
 const unknown = sources.filter(row=>row.source_group==='__unassigned__');
 const exceptionItems=Object.entries(exceptions).map(([id,project])=>({id,project}));
 const assigned=mappable.filter(row=>exceptions[row.ID]??mapping[one?'all':row.source_group??'']).length;
 const selectedProjects=[...new Set(facts.filter(row=>selection.includes(row.ID)).map(row=>row.ProjectID))];
 const conflicts=facts.filter(row=>['prior_snapshot_conflict','live_target_reference_exists','merchant_reference_reused','same_trade_id_conflicting_rows'].includes(row.Reason));
 const statusText = (f: Fact) => {
  if (f.Decision === 'historical_only') return t('К переносу','Ready to archive','待归档');
  if (f.Decision === 'already_recorded') return t('Уже в архиве','Already archived','已归档');
  if (f.Decision === 'pending_old_system') return t('Открыт в BEpusdt','Open in BEpusdt','在 BEpusdt 待处理');
  if (f.Reason === 'live_target_reference_exists' || f.Reason === 'prior_snapshot_conflict') return t('Конфликт назначения','Mapping conflict','映射冲突');
  return t('Пропущено','Excluded','已排除')+' · '+f.Reason;
 };
 useEffect(() => {
  if (step > 0) {
   header.current?.focus({preventScroll: true});
   header.current?.scrollIntoView({block:'start'});
  }
 }, [step]);

 function clearReview() {
  setReview(undefined); setSelection([]); confirm(false); setAttempted(false); setBatchID(''); setPage(0);
 }
 function reset() {
  setStep(0); setMapping({}); setExceptions({}); setMappingPage(0); setSource(undefined); setInspected(undefined); setResult(undefined); clearReview();
 }
 function start() {
  if (readOnly || !validSource || !file) return;
  void operation(async signal => {
   const payload: FileData = sqlite ? {sqlite: await toBase64(file)} : {projection: await file.text()};
   if (signal.aborted) return;
   const data = await owner.workspace('archive-preview', signal, {action: 'inspect', origin, offset: Number(offset), single_shop: single, ...payload}) as Preview;
   if (!signal.aborted) { setInspected(data); setSource(payload); }
  });
 }
 function preview() {
  if (readOnly || !source || !(assignments.length || exceptionItems.some(item=>item.project))) return;
  void operation(async signal => {
   const data = await owner.workspace('archive-preview', signal, {action: 'review', origin, ...source,
    mappings: assignments, exceptions: exceptionItems, offset: Number(offset), single_shop: single}) as Preview;
   if (!signal.aborted) {
    clearReview();
    setReview(data.preview);
    setSelection((data.preview.closed_history_review.History ?? []).filter(isEligible).slice(0,128).map(row=>row.ID));
    setStep(2);
   }
  });
 }
 function apply(){
  if (readOnly || !source || !review || !confirmed || !selection.length) return;
  void operation(async signal=>{
   const plan={origin,...source,mappings:assignments,exceptions:exceptionItems,review:review.review_sha256,
    selected:selection,offset:Number(offset),single_shop:single};
   const prepared=await owner.workspace('archive-preview',signal,{action:'prepare',...plan}) as {id:string};
   if(signal.aborted)return;
   setBatchID(prepared.id);
   setAttempted(true);
   const saved=await owner.workspace('archive-preview',signal,{action:'commit',...plan}) as Batch;
   if(signal.aborted)return;
   if(saved.id!==prepared.id)throw new Error('archive result mismatch');
   await readback(prepared.id,signal);
  });
 }
 async function readback(id:string,signal:AbortSignal){
  const result=await owner.workspace('archive-preview',signal,{action:'readback',batch:id}) as {batch:Batch};
  if(!signal.aborted && result.batch.id===id){
   setResult(result.batch);
   setStep(3);
   setAttempted(false);
  }
 }
 function openArchive() {
  setTab('batches');
  void operation(async signal => {
   // Never display partial reconciliation counts or CSV during paging.
   async function pages<T>(action:'batches'|'history'){
    const all:T[]=[];
    let before='';
    do{
     const response=await owner.workspace('archive-preview',signal,{action,before}) as Record<typeof action,T[]>&{next:string};
     if(!Array.isArray(response[action])||typeof response.next!=='string'||response.next&&(!/^[a-f0-9]{64}$/.test(response.next)||response.next===before))throw Error();
     all.push(...response[action]);
     before=response.next;
    }while(before&&!signal.aborted);
    return all;
   }
   const batches=await pages<Batch>('batches');
   const history=await pages<{facts:Fact;project:string}>('history');
   if (!signal.aborted) { setBatches(batches); setHistory(history); }
  });
 }
 function pick(id: string, checked: boolean) {
  confirm(false);
  setSelection(old => checked ? [...old, id].slice(0,128) : old.filter(item => item !== id));
 }
 return <div className="op-work operations-tools" data-workspace="import" data-ready="true" data-migration-step={step}>
  <h2>{t('Перенос BEpusdt','BEpusdt migration','BEpusdt 迁移')}</h2>
  <Tabs label={t('Архив BEpusdt','BEpusdt archive','BEpusdt 归档')} value={tab}
   onChange={value => { if (busy) return; if (value === 'batches') openArchive(); else setTab(value); }}
   options={[{value:'plan',label:t('План переноса','Migration plan','迁移计划')},{value:'batches',label:readOnly?t('Архив','Archive','归档'):t('Сверка пакетов','Batch review','批次核对')}]}/>
  {error && <Notice error>{attempted
   ? t('Результат записи не подтверждён. Повторите проверку того же пакета или откройте сверку пакетов.','Write outcome is unknown. Check the same batch again or look in Batch review.','写入结果未确认。请重试同一批次或查看批次核对。')
   : t('Не удалось прочитать копию или архив. Проверьте файл, идентификатор, смещение времени и подключение.','Could not read the snapshot or archive. Check the file, ID, time offset and connection.','无法读取副本或归档。请核对文件、标识、时差和连接。')}</Notice>}
  {tab==='batches'?<ArchiveReview readOnly={readOnly} lang={lang} busy={busy} batches={batches} history={oldHistory} refresh={openArchive}/>:<fieldset className="guest-pane op-work" disabled={readOnly}>
   <div className="op-step" ref={header} tabIndex={-1} aria-label={t('Шаги переноса','Migration steps','迁移步骤')}>
    {steps.map((name,i) => <span key={name} aria-current={i===step?'step':undefined}>{i>0 && ' / '}{i===step?<b>{name}</b>:name}</span>)}
   </div>
   {step===0 && <Box title={t('Копия BEpusdt','BEpusdt snapshot','BEpusdt 快照')}>
    <div className="op-field">
     <span id="migration-file-label">{t('Файл архива','Archive file','归档文件')}</span>
     <input hidden ref={filePicker} type="file" accept=".json,.sqlite,.sqlite3,.db" disabled={readOnly||busy}
      onChange={event=>{
       if(readOnly)return;
       const picked=event.target.files?.[0];
       if(!picked)return;
       reset();setOrigin('');setOffset('0');setSingle(false);configure(false);setFile(picked);
       event.target.value='';
      }}/>
     <SelectButton data-slot="select-trigger" aria-labelledby="migration-file-label migration-file" disabled={readOnly||busy} onClick={()=>filePicker.current?.click()}>
      <span id="migration-file">{file?.name??t('Выберите файл','Choose file','选择文件')}</span>
     </SelectButton>
    </div>
    {showOptions&&!inspected&&<>
    <p className="op-muted">{t('Выберите проверенную JSON-проекцию или завершённую SQLite-копию с данными WAL в основном файле. SQLite подойдёт для переноса истории одного магазина.','Choose a reviewed JSON projection or a closed SQLite backup with WAL resolved. SQLite import is for a single store.','请选择已审核的 JSON 投影或已合并 WAL 的 SQLite 副本。SQLite 导入适用于单店铺。')}</p>
    <label className="op-field"><span>{t('ID исходной установки','Source installation ID','源安装标识')}</span>
     <Input value={origin} maxLength={32} autoComplete="off" spellCheck={false} disabled={busy} onChange={event=>{reset();setOrigin(event.target.value.trim().toLowerCase());}}/>
    </label>
    <p className="op-muted">{sqlite
     ? t('Создайте ID один раз. Сохраните его и используйте для следующих копий этой установки.','Generate the ID once. Keep it for future snapshots of this installation.','只生成一次标识。今后该安装的备份请继续使用此标识。')
     : t('Введите 32 шестнадцатеричных символа ID из доверенного источника.','Enter the 32-character hexadecimal ID from your trusted inventory.','请输入可信来源的 32 位十六进制标识。')}</p>
    {sqlite && <>
     <Button variant="outline" size="sm" disabled={busy || !!origin} onClick={()=>setOrigin(Array.from(crypto.getRandomValues(new Uint8Array(16)),n=>n.toString(16).padStart(2,'0')).join(''))}>{t('Создать ID','Generate ID','生成标识')}</Button>
     <label className="op-field"><span>{t('Смещение от UTC в минутах','UTC offset in minutes','UTC 偏移分钟')}</span>
      <Input inputMode="numeric" maxLength={4} value={offset} disabled={busy} onChange={event=>{reset();setOffset(event.target.value);}}/>
     </label>
     <label className="hx-ops-check"><input type="checkbox" checked={single} disabled={busy}
      onChange={event=>{reset();setSingle(event.target.checked);}}/>{t('В копии один магазин, время и целостность проверены','The backup contains one store and I checked its clock and integrity','此备份仅包含一个店铺，时间与完整性已确认')}</label>
    </>}
    </>}
    {inspected && <><DataRow name={t('Счета','Invoices','账单')} value={inspected.preview.closed_history_review.SourceOrderRows}/>
     <DataRow name={t('Тип переноса','Transfer type','迁移类型')} value={t('Отдельный архив','Separate archive','独立归档')}/></>}
    <div className="op-actions">{inspected
     ? <Button onClick={()=>setStep(1)}>{t('Назначить проекты','Map projects','分配项目')}<ArrowRight size={15}/></Button>
     : <Button disabled={busy||!file||showOptions&&!validSource} loading={busy} onClick={()=>showOptions?start():configure(true)}><FolderOpen size={15}/>{t('Проверить копию','Inspect snapshot','检查快照')}</Button>}
    </div>
   </Box>}
   {step === 1 && <Box title={t('Распределение по проектам','Project mapping','项目映射')}>
    <Tabs label={t('Правило','Rule','规则')} value={one?'one':'groups'} onChange={value=>{setOne(value==='one');setMapping({});setExceptions({});}}
     options={[{value:'groups',label:t('По группам','By group','按组')},{value:'one',label:t('В один проект','One project','同一项目')}]}/>
    <div className="op-mapping">{(one?['all']:supported.map(group=>group.source_group)).map(group=><Picker key={group}
     label={group==='all'?t('Целевой проект','Target project','目标项目'):group} value={mapping[group]??''}
     onChange={next=>setMapping({...mapping,[group]:next})} disabled={busy} options={[unassigned,...options]}/>)}</div>
    {unknown.length>0&&<section className="migration-options" data-ungrouped>
     <h3>{t('Без магазина','Unconfirmed store','商店未确认')} · {unknown.length}</h3>
     <p className="op-muted">{t('Счета без магазина не попадут в архив.','Invoices without a store will be excluded.','没有商店的账单将被排除。')}</p>
     {unknown.slice(0,20).map(row=><DataRow key={row.ID} name={row.ID.slice(0,12)} value={statusText(row)}/>)}
    </section>}
    {mappable.length>0&&<section className="migration-options">
     <h3>{t('Исключения по счетам','Invoice exceptions','逐笔例外')}{exceptionItems.length>0&&' · '+exceptionItems.length}</h3>
     <div className="op-work op-mapping">{mappable.slice(mappingPage*20,(mappingPage+1)*20).map(row=>{
      const assignedProject=options.find(option=>option.value===mapping[one?'all':row.source_group??'']);
      const inherited=(row.source_group??'')+' · '+(assignedProject?.label??unassigned.label);
      return <Picker key={row.ID} label={row.ID.slice(0,12)} value={exceptions[row.ID]??'inherit'}
       options={[{value:'inherit',label:inherited},unassigned,...options]} disabled={busy}
       onChange={value=>setExceptions(current=>{const next={...current};if(value==='inherit')delete next[row.ID];else next[row.ID]=value;return next;})}/>;
     })}</div>
     {mappable.length>20&&<div className="op-actions">
      <Button variant="outline" disabled={busy||mappingPage===0} onClick={()=>setMappingPage(mappingPage-1)}>{t('Назад','Previous','上一页')}</Button>
      <span>{mappingPage+1} / {Math.ceil(mappable.length/20)}</span>
      <Button variant="outline" disabled={busy||(mappingPage+1)*20>=mappable.length} onClick={()=>setMappingPage(mappingPage+1)}>{t('Вперёд','Next','下一页')}</Button>
     </div>}
    </section>}
    <div className="migration-count" role="status">
     {!projects.length?t('Сначала создайте проект в разделе «Проекты».','Create a project in Projects first.','请先在项目页面创建项目。'):
      t('Назначено счетов','Invoices assigned','已分配账单')+' · '+assigned}
    </div>
    <div className="op-actions"><Button variant="outline" disabled={busy} onClick={()=>setStep(0)}>{t('Назад','Back','返回')}</Button>
     <Button disabled={busy||!(assignments.length||exceptionItems.some(item=>item.project))} loading={busy} onClick={preview}>
      {t('К проверке','Preview mapping','查看预览')}<ArrowRight size={15}/>
     </Button>
    </div>
   </Box>}
   {step===2&&attempted&&<Box title={t('Ожидается сверка','Readback pending','等待核对')}>
    <p role="status">{t('Прочитайте результат сохранения выбранного пакета.','Read the saved result for the selected batch.','读取所选批次的已保存结果。')}</p>
    <div className="op-actions">
     <Button disabled={busy||!batchID} loading={busy} onClick={()=>void operation(signal=>readback(batchID,signal))}>
      {t('Прочитать результат','Read result','读取结果')}
     </Button>
     {error&&<Button variant="outline" disabled={busy} onClick={apply}>{t('Повторить тот же пакет','Retry same batch','重试同一批次')}</Button>}
    </div>
   </Box>}
   {step===2&&!attempted&&<>
   <Box title={t('Пакет','Batch','批次')}>
    <div className="op-fields">
     <DataRow name={t('Проверенная копия','Verified snapshot','已核对快照')} value={file?.name??'—'}/>
     <Picker label={t('Счета в пакете','Invoices in batch','批次中的账单')} value={selection.length===1&&allEligible.slice(0,128).some(row=>row.ID===selection[0])?selection[0]:selection.length===Math.min(allEligible.length,128)?'all':'selected'}
      disabled={busy} options={[
       {value:'all',label:t('Все назначенные','All mapped','全部已分配')+' · '+Math.min(allEligible.length,128)},
       {value:'selected',label:t('Выбрано по списку','Selected from list','已从列表选择')+' · '+selection.length},
       ...allEligible.slice(0,128).map(row=>({value:row.ID,label:row.ID.slice(0,12)}))
      ]} onChange={value=>{if(value!=='selected'){setSelection(value==='all'?allEligible.slice(0,128).map(row=>row.ID):[value]);confirm(false);}}}/>
    </div>
    <DataRow name={t('Проекты','Projects','项目')} value={options.filter(item=>selectedProjects.includes(item.value)).map(item=>item.label).join(', ')||'—'}/>
   </Box>
   <div className="op-metrics">
    <Box><span className="op-kpi-label">{t('К переносу','To archive','待归档')}</span><strong className="op-big">{facts.filter(row=>row.Decision==='historical_only'&&selection.includes(row.ID)).length}</strong></Box>
    <Box><span className="op-kpi-label">{t('Пропущено','Excluded','已排除')}</span><strong className="op-big">{facts.length-selection.length}</strong></Box>
   </div>
   <Box title={t('Предпросмотр архива','Archive preview','归档预览')}>
    <DataRow name={t('Доступно для переноса','Eligible invoices','可归档账单')} value={allEligible.length}/>
    <DataRow name={t('Выбрано в пакет','Batch selection','批次选择')} value={selection.length+' / 128'}/>
    <p className="op-muted">{t('Суммы записаны в исходной копии. Перенос сохраняет историю и не создаёт счета, зачисления и вебхуки.','Amounts are those recorded in the snapshot. Import creates archive records without invoices, credits or webhooks.','金额来自源副本。导入仅创建历史记录。')}</p>
    {allEligible.length > 0 && <Button variant="outline" disabled={busy || attempted} onClick={()=>{setSelection(allEligible.slice(0,128).map(f=>f.ID));confirm(false);}}>{t('Выбрать доступные','Select eligible','选择可归档账单')}</Button>}
    {visible.map((f,i) => <div className="op-item" key={f.ID+'-'+i}>
     <label className="hx-ops-check"><input type="checkbox" checked={selection.includes(f.ID)}
      disabled={busy || attempted || !isEligible(f) || (selection.length===128 && !selection.includes(f.ID))}
      onChange={event=>pick(f.ID,event.target.checked)}/><span><strong>{f.ID.slice(0,12)||'—'}</strong><small>{[f.source_group,statusText(f)].filter(Boolean).join(' · ')}</small></span></label>
     <strong>{f.last_stored_source_fiat} {f.Fiat}</strong>
    </div>)}
    {facts.length>20 && <div className="op-actions">
     <Button variant="outline" disabled={!page} onClick={()=>setPage(page-1)}>{t('Назад','Previous','上一页')}</Button>
     <span>{page+1} / {Math.ceil(facts.length/20)}</span>
     <Button variant="outline" disabled={(page+1)*20>=facts.length} onClick={()=>setPage(page+1)}>{t('Вперёд','Next','下一页')}</Button>
    </div>}
    {conflicts.length>0&&<Notice error>{t('Спорные счета исключены. Проверьте назначения.','Conflicting invoices are excluded. Check the mapping.','有冲突的账单已排除。请检查映射。')}</Notice>}
    <Toggle checked={confirmed} disabled={!selection.length||busy} onChange={()=>confirm(!confirmed)}
     label={t('Подтверждаю назначение в архив','Confirm archive mapping','确认归档映射')}/>
    <div className="op-actions">
     <Button variant="outline" disabled={busy} onClick={()=>{clearReview();setStep(1);}}>{t('К назначениям','Back to mapping','返回映射')}</Button>
     <Button disabled={busy || !confirmed || !selection.length} loading={busy} onClick={apply}><Database size={15}/>
      {t('Согласовать план','Approve plan','确认计划')}</Button>
    </div>
   </Box></>}
   {step===3 && result && <Box title={t('Результат сверки','Readback result','核对结果')}>
    <DataRow name={t('Добавлено','Added','已添加')} value={result.added}/>
    <DataRow name={t('Уже в архиве','Already archived','已归档')} value={result.already}/>
    <DataRow name={t('Конфликты назначения','Mapping conflicts','映射冲突')} value={conflicts.length}/>
    <DataRow name={t('Денежные зачисления','Payment credits','入账记录')} value="0"/>
    <DataRow name={t('Пакет','Batch','批次')} value={<code>{result.id}</code>}/>
    <div className="op-actions"><Button onClick={openArchive}><Archive size={15}/>{t('Архив','Archive','归档')}</Button>
     <Button variant="outline" onClick={reset}>{t('Проверить ещё раз','Check again','重新检查')}</Button></div>
   </Box>}
  </fieldset>}
 </div>;
}

const csv=(rows:string[][])=>'\ufeff'+rows.map(row=>row.map(value=>'"'+(/^[=+@\-\t\r]/.test(value)?"'":'')+value.replaceAll('"','""')+'"').join(',')).join('\r\n');

function ArchiveReview({lang,busy,batches,history,refresh,readOnly}:{
 lang:Lang;busy:boolean;readOnly:boolean;batches?:Batch[];history?:{facts:Fact;project:string}[];refresh:()=>void;
}){
 const t=words(lang);
 const [project,setProject]=useState('');
 const [batch,setBatch]=useState('all');
 const [state,setState]=useState('all');
 const [coverage,setCoverage]=useState('all');
 const [search,setSearch]=useState('');
 const [page,setPage]=useState(0);
 const inventory=history??[];
 const titles:Record<string,string>={
  recorded_paid:t('Отмечено оплаченным','Marked paid','标记为已付款'),
  expired:t('Истёк','Expired','已过期'),
  cancelled:t('Отменён','Cancelled','已取消'),
  failed:t('Ошибка','Failed','失败')
 };
 const projects=[...new Map(inventory.map(row=>[row.facts.ProjectID,row.project])).entries()];
 const scoped=inventory.filter(row=>!project||row.facts.ProjectID===project);
 const included=(row:Fact)=>!!row.archive_batch_id&&(batch==='all'||row.archive_batch_id===batch);
 const verified=scoped.filter(row=>included(row.facts));
 const filtered=scoped.filter(({facts})=>(state==='all'||facts.LegacyState===state)
  &&(coverage==='all'||included(facts)===(coverage==='inside'))&&facts.ID.includes(search.trim().toLowerCase()));
 const totals=new Map<string,{month:string;state:string;fiat:string;scale:number;minor:bigint;count:number}>();
 for(const {facts} of verified){
  const month=facts.Created.slice(0,7), key=[month,facts.LegacyState,facts.Fiat].join('/');
  const [whole,fraction='']=facts.last_stored_source_fiat.split('.');
  if(!/^\d+$/.test(whole)||!/^\d*$/.test(fraction))continue;
  const current=totals.get(key)??{month,state:facts.LegacyState,fiat:facts.Fiat,minor:0n,count:0,scale:fraction.length};
  if(current.scale!==fraction.length)continue;
  if(facts.LegacyState==='recorded_paid')current.minor+=BigInt(whole+fraction);
  current.count++;
  totals.set(key,current);
 }
 const monthly=[...totals.values()].sort((a,b)=>(a.month+a.state+a.fiat).localeCompare(b.month+b.state+b.fiat));
 const money=(row:typeof monthly[number])=>{
  if(row.state!=='recorded_paid')return '';
  if(row.scale===0)return String(row.minor);
  const digits=String(row.minor).padStart(row.scale+1,'0');
  return digits.slice(0,-row.scale)+'.'+digits.slice(-row.scale);
 };
 const exportRows=()=>saveDownload('bepusdt-coverage.csv',csv([
  ['project_id','opaque_id','created_utc','legacy_status','coverage','batch'],
  ...filtered.map(({facts})=>[facts.ProjectID,facts.ID,facts.Created,facts.LegacyState,
   included(facts)?'confirmed':'outside_checked_batches',facts.archive_batch_id??''])
 ]),'text/csv;charset=utf-8');
 const exportMonths=()=>saveDownload('bepusdt-months.csv',csv([
  ['month_utc','legacy_status','currency','count','recorded_paid'],
  ...monthly.map(row=>[row.month,row.state,row.fiat,String(row.count),money(row)])
 ]),'text/csv;charset=utf-8');
 const pageCount=Math.max(1,Math.ceil(filtered.length/8));
 const currentPage=Math.min(page,pageCount-1);
 const outside=t('Вне пакетов','Outside batches','批次外');
 const all=t('Все проекты','All projects','所有项目');
 return <>
  <Box title={t('Сверка архива','Archive reconciliation','归档核对')}>
   {projects.length===1?<DataRow name={t('Проект','Project','项目')} value={projects[0][1]}/>:
    <Picker label={t('Проект','Project','项目')} value={project} onChange={value=>{setProject(value);setPage(0);}}
     options={[{value:'',label:all},...projects.map(([value,label])=>({value,label}))]}/>}
   <DataRow name={t('Всего в архиве','Archived invoices','已归档账单')} value={history?scoped.length:'—'}/>
   <DataRow name={t('Остался открыт в BEpusdt','Still open in BEpusdt','BEpusdt 中待处理')} value={<span title={t('В архив попадают только закрытые счета','Only closed invoices are archived','仅归档已关闭账单')}>—</span>}/>
   <Picker label={t('Подтверждённые пакеты','Confirmed batches','已确认批次')} value={batch} onChange={value=>{setBatch(value);setPage(0);}}
    options={[{value:'all',label:batches?.length===2&&!project?t('Оба пакета','Both batches','两个批次')+' · '+batches.map(item=>item.added).reverse().join(' + '):t('Все пакеты','All batches','全部批次')},...(batches??[]).map(item=>({value:item.id,label:item.id.slice(0,12)+' · '+item.added}))]}/>
   <DataRow name={t('Проверено в архиве','Verified in archive','已核对归档')} value={history?verified.length:'—'}/>
   <DataRow name={outside} value={history?scoped.length-verified.length:'—'}/>
   {batch!=='all'&&<p className="op-muted">{t('Перед повтором проверьте счета вне выбранного пакета.','Verify records outside the selected batch before retrying.','重试前请核对所选批次以外的账单。')}</p>}
   <div className="op-actions"><Button variant="outline" disabled={busy} loading={busy} onClick={refresh}><RefreshCw size={15}/>
    {t('Прочитать результат','Read result','读取结果')}</Button></div>
  </Box>
  {history&&<>
   <Box title={t('Заказы BEpusdt','BEpusdt orders','BEpusdt 订单')}>
    <div className="op-fields">
     <label className="op-field"><span>{t('Часть ID','Partial ID','部分 ID')}</span><Input type="search" disabled={readOnly} value={search} maxLength={64}
      onChange={event=>{setSearch(event.target.value);setPage(0);}}/></label>
     <Picker label={t('Прежний статус','Legacy status','原状态')} value={state} onChange={value=>{setState(value);setPage(0);}}
      options={[{value:'all',label:t('Все статусы','All statuses','全部状态')},...Object.entries(titles).map(([value,label])=>({value,label}))]}/>
     <Picker label={t('Сверка','Coverage','核对')} value={coverage} onChange={value=>{setCoverage(value);setPage(0);}}
      options={[{value:'all',label:t('Все закрытые','All closed','全部已关闭')},{value:'inside',label:t('Проверены','Confirmed','已确认')},{value:'outside',label:outside}]}/>
    </div>
    <div data-archive-results={filtered.length}>
     {filtered.slice(currentPage*8,(currentPage+1)*8).map(({facts})=><div key={facts.ID} className="op-item">
      <div><strong>{facts.ID.slice(0,12)}</strong><small>{iso(facts.Created,lang)} UTC</small></div>
      <div><strong>{titles[facts.LegacyState]??facts.LegacyState}</strong><small>{included(facts)?t('Пакет','Batch','批次')+' '+facts.archive_batch_id?.slice(0,12):outside}</small></div>
     </div>)}
     {!filtered.length&&<p className="op-empty">{t('Нет совпадений','No matches','没有匹配项')}</p>}
    </div>
    <div className="op-actions">
     <Button variant="outline" disabled={!currentPage} onClick={()=>setPage(currentPage-1)}>{t('Назад','Previous','上一页')}</Button>
     <span>{currentPage+1} / {pageCount}</span>
     <Button variant="outline" disabled={currentPage+1>=pageCount} onClick={()=>setPage(currentPage+1)}>{t('Далее','Next','下一页')}</Button>
     <Button disabled={readOnly||!filtered.length||busy} onClick={exportRows}><Download size={15}/>{t('CSV всех страниц','All pages CSV','全部页面 CSV')} · {filtered.length}</Button>
    </div>
   </Box>
   <Box title={t('Месяц создания','Creation month','创建月份')+' · UTC'}>
    <p className="op-muted">{t('Суммы отражают исторические отметки об оплате в BEpusdt и исключены из текущих поступлений.','Totals reflect historical BEpusdt paid markers and are excluded from current receipts.','金额只反映 BEpusdt 历史付款标记，不计入当前收入。')}</p>
    {monthly.map(row=><div className="op-item" key={row.month+row.fiat+row.state}>
     <div><strong>{new Intl.DateTimeFormat(lang,{year:'numeric',month:'short',timeZone:'UTC'}).format(new Date(row.month+'-01T00:00:00Z'))} · {row.fiat}</strong><small>{titles[row.state]}</small></div>
     <div><strong>{money(row)?money(row)+' '+row.fiat:'—'}</strong><small>{t('Заказов','Orders','订单')} · {row.count}</small></div>
    </div>)}
    <div className="op-actions"><Button variant="outline" disabled={readOnly||!monthly.length||busy} onClick={exportMonths}><Download size={15}/>{t('CSV по месяцам','Monthly CSV','按月 CSV')}</Button></div>
   </Box>
  </>}
 </>;
}
