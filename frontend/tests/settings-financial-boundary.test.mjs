// One synthetic ordinary-owner transport scenario. No browser, backend, provider or payment.
import assert from 'node:assert/strict';
import test from 'node:test';
import {createOwner,financialReportHash} from '../src/owner.ts';
import {nativeReportSuffix} from '../src/financial-report-wire.ts';
import {projectOverviewActivityLease} from '../src/project-overview-activity.ts';
import {originalCurrencyCSVName,originalCurrencyReportSuffix} from '../src/gateway/original-currency-report.ts';
import {installationUpdateStatusAccept} from '../src/gateway/update-status.ts';

test('ordinary owner reads local release status and one project report, discarding a previous selection',async t=>{
 const origin='https://cabinet.example.org',checkout='https://pay.example.org',csrf='0'.repeat(64);
 const a='prj_'+'a'.repeat(32),b='prj_'+'b'.repeat(32),range={from:'2026-12-01',to:'2026-12-09'};
 const begin=range.from+'T00:00:00Z',end=range.to+'T00:00:00Z';
 const path='/api/admin/projects/'+a,native=path+nativeReportSuffix(range),fiat=path+originalCurrencyReportSuffix(range);
 const release='/api/admin/update-status',methods=[],reportPaths=[];
 let hash='#/settings';
 const fixedBuild='1'.repeat(40),saved='2026-12-10T12:01:00Z';
 const excludes=['legacy_installations','manual_marks_without_payment_effect','unmatched_transfers'];
 const row={method:'usdt.bep20',network:'bsc',asset:'USDT',decimals:18,invoice_count:1,
  invoiced_atomic:'110000000000000000',invoiced_amount:'0.11',payment_count:1,paid_atomic:'110000000000000000',paid_amount:'0.11'};
 const totals={from:begin,to:end,invoice_time_basis:'created_at',payment_time_basis:'verified_block_inclusion',
  coverage:'simple_m0_linked_finalized_effects',excludes,delegated_ethereum_evidence:false,totals:[row]};
 const csv='row_kind,from_utc,to_utc,invoice_time_basis,payment_time_basis,coverage,excludes,delegated_ethereum_evidence,method,network,asset,decimals,invoice_count,invoiced_atomic,invoiced_amount,payment_count,paid_atomic,paid_amount\r\n'+
  ['total',begin,end,'created_at','verified_block_inclusion',totals.coverage,excludes.join(';'),'false',...Object.values(row)].join(',')+'\r\n';
 const currency={view:'original_currency_v3',from:begin,to:end,as_of:saved,coverage:'saved_usd_and_manual_original_currency',
  invoice_time_basis:'created_at',booking_time_basis:'verified_block_inclusion',status_time_basis:'current_at_snapshot',
  currency_totals:[{currency:'JPY',scale:0,invoiced_original:{count:0,minor:'0',amount:'0'},
   booked_original:{count:1,minor:'145',amount:'145'},issued_order_statuses:{waiting:0,expired:0,cancelled:0,booked_verified:0,paid_without_verified_effect:0}},
   {currency:'USD',scale:2,invoiced_original:{count:1,minor:'11',amount:'0.11'},
   booked_original:{count:1,minor:'11',amount:'0.11'},issued_order_statuses:{waiting:0,expired:0,cancelled:0,booked_verified:1,paid_without_verified_effect:0}}]};
 const originalCSV='view,from_utc,to_utc,as_of_utc,coverage,currency,scale,invoice_time_basis,booking_time_basis,status_time_basis,invoiced_count,invoiced_minor,invoiced_amount,booked_count,booked_minor,booked_amount,waiting,expired,cancelled,booked_verified,paid_without_verified_effect\r\n'+
  ['original_currency_v3',begin,end,saved,currency.coverage,'JPY',0,'created_at','verified_block_inclusion','current_at_snapshot',0,0,'0',1,145,'145',0,0,0,0,0].join(',')+'\r\n'+
  ['original_currency_v3',begin,end,saved,currency.coverage,'USD',2,'created_at','verified_block_inclusion','current_at_snapshot',1,11,'0.11',1,11,'0.11',0,0,0,1,0].join(',')+'\r\n';
 let cache='no-store';
 const response=(route,value,status=200,headers={})=>{
  const body=typeof value==='string'?value:JSON.stringify(value);
  const reply=new Response(body,{status,headers:{'Content-Type':'application/json','Cache-Control':cache,...headers}});
  return Object.defineProperties(reply,{type:{value:'basic'},url:{value:origin+route}});
 };
 const active={state:'authenticated',csrf_token:csrf,expires_at:'2030-12-12T08:00:00Z',
  payment_capability:{kind:'ordinary-pg-owner-payment-v1',owner_origin:origin,checkout_origin:checkout}};
 let logged=false,hold,began;
 const fetcher=async(route,init)=>{
  const ok=(data,headers)=>response(route,{code:200,data},200,headers);
  methods.push(init.method+':'+route);
  assert.equal(init.credentials,'same-origin');assert.equal(init.redirect,'error');assert.equal(init.mode,'same-origin');
  assert.equal(init.cache,'no-store');
  if(route==='/runtime')return response(route,{runtime_mode:'gateway',build_sha:fixedBuild,source:{},payment_ready:false});
  if(route==='/api/auth/info')return logged?ok(active):response(route,{code:403,error:{code:'auth.session_expired'}},403);
  if(route==='/api/auth/login'){
   assert.equal(init.method,'POST');assert.equal(JSON.parse(init.body).password,'synthetic');
   logged=true;
   return ok(active);
  }
  assert.ok(logged);assert.equal(init.method,'GET');assert.equal(init.body,undefined);
  assert.equal(init.headers['X-Huetix-CSRF'],csrf);assert.ok(!Object.hasOwn(init.headers,'Authorization'));
  if(route==='/api/admin/projects')return ok({items:[a,b].map(project_id=>({project_id,name:'Twin',state:'active'}))});
  if(route===release){
   assert.equal(init.headers.Accept,installationUpdateStatusAccept);
   return ok({update_state:'not_configured',build_sha:fixedBuild},{Vary:'Accept'});
  }
  reportPaths.push(route);
  if(route===fiat){
   if(init.headers.Accept==='text/csv')return response(route,originalCSV,200,{Vary:'Accept','Content-Type':'text/csv; charset=utf-8',
    'Content-Disposition':'attachment; filename="'+originalCurrencyCSVName+'"'});
   assert.equal(init.headers.Accept,'application/json');
   return ok(currency,{Vary:'Accept'});
  }
  if(route===native){
   if(hold){began();await hold}
   if(init.headers.Accept==='text/csv')return response(route,csv,200,{Vary:'Accept','Content-Type':'text/csv; charset=utf-8',
    'Content-Disposition':'attachment; filename="huetix-project-report.csv"'});
   assert.equal(init.headers.Accept,'application/json');
   return ok(totals,{Vary:'Accept'});
  }
  throw Error('unexpected GET');
 };
 const owner=createOwner({ownerOrigin:origin,fetcher,readSurface:()=>({href:origin+'/login'+hash,marker:'ordinary-owner-https-cookie-v1'}),
  clock:()=>Date.parse(saved)});
 t.after(()=>owner.dispose());
 const signal=new AbortController().signal;
 await owner.restore();
 assert.equal(owner.getSnapshot().kind,'anonymous');
 assert.equal(owner.installationUpdateStatusLease(),undefined);
 await owner.login('owner','synthetic');
 await new Promise(setImmediate);
 assert.equal(owner.getSnapshot().kind,'authenticated');
 assert.equal(methods.some(x=>x.endsWith(release)),false);
 for(const policy of ['no-store','private, no-store']){
  cache=policy;
  assert.deepEqual(await owner.installationUpdateStatusLease().read(signal),{state:'not_configured',buildSHA:fixedBuild});
 }
 assert.equal(owner.financialReportLease(a),undefined);
 hash=financialReportHash;
 assert.equal(owner.financialReportLease(a),undefined);
 owner.selectProject(a);
 const view=owner.financialReportLease(a);
 assert.equal(owner.financialReportLease(b),undefined);
 const original=await view.original(range,signal);
 assert.equal(original.kind,'ready');
 assert.equal(original.report.rows.find(row=>row.currency==='USD').booked.amount,'0.11');
 assert.deepEqual(await view.originalCSV(range,signal),{kind:'ready',csv:originalCSV});
 assert.equal(projectOverviewActivityLease(owner,b),undefined);
 const projectActivity=projectOverviewActivityLease(owner,a);
 const date={from:'2026-12-01',to:'2026-12-08'}; // UI includes the last day; normal report query ends at the next midnight.
 assert.deepEqual(await projectActivity.read(null,signal),{kind:'unavailable',reason:'range'});
 const issued=await projectActivity.read(date,signal);
 assert.equal(issued.kind,'issued-cohort');
 assert.equal(issued.projectID,a);
 assert.equal(issued.asOf,saved);
 assert.deepEqual(issued.range,range);
 assert.equal(issued.basis,'created_at_utc_status_at_snapshot');
 // The JPY row had a real booking but its invoice was issued before this range.
 assert.deepEqual(issued.counts,{total:1,waiting:0,paid:1,expired:0,cancelled:0,verifiedPaid:1,paidWithoutVerifiedEffect:0});
 assert.equal(issued.otherFields.completeAllRailRegistry,'not-proven');
 assert.equal(issued.otherFields.paidIssueDayChart,'unavailable');
 assert.equal((await view.native(range,signal)).totals[0].invoiced_amount,'0.11');
 assert.equal(await view.nativeCSV(range,signal),csv);
 let finish;
 hold=new Promise(r=>{finish=r});
 const entered=new Promise(r=>{began=r});
 const pending=view.native(range,signal);
 await entered;
 owner.selectProject(b);
 assert.equal(view.current(),false);
 finish();
 await assert.rejects(pending);
 assert.deepEqual(reportPaths,[fiat,fiat,fiat,native,native,native]);
 owner.selectProject(a);
 assert.equal(view.current(),false);
 await assert.rejects(view.nativeCSV(range,signal));
 const reopened=owner.financialReportLease(a);
 assert.equal(reopened.current(),true);
 hash='#/orders';
 assert.equal(projectOverviewActivityLease(owner,a),undefined);
 assert.equal(reopened.current(),false);
 assert.equal(owner.financialReportLease(a),undefined);
 hash=financialReportHash;
 assert.equal(reopened.current(),false);
 await assert.rejects(reopened.originalCSV(range,signal));
 assert.equal(projectActivity.current(),false);
 assert.deepEqual(await projectActivity.read(date,signal),{kind:'unavailable',reason:'scope'});
 assert.equal(reportPaths.length,6);
 assert.deepEqual(methods.filter(x=>x.startsWith('POST:')),['POST:/api/auth/login']);
});
