import assert from 'node:assert/strict';
import test from 'node:test';
import {createOwner} from '../src/owner.ts';
import {parsePublicReleases,publicBuildURL,publicReleasesPath,publicReleasesURL} from '../src/gateway/public-releases.ts';

const published_at=1798022710,synced_at=published_at+60,commit_sha='1'.repeat(40);
const entry={tag:'v0.0.1',published_at,prerelease:true,commit_sha};
const wire=(data)=>({code:200,data});

test('public releases distinguish empty, cached failures, and explicit public build references',()=>{
 assert.equal(publicReleasesURL,'https://github.com/smisla-net/huetix/releases');
 const empty=parsePublicReleases(wire({state:'current',releases:[],synced_at}));
 assert.deepEqual(empty,{state:'current',releases:[],syncedAt:synced_at});
 const cached=parsePublicReleases(wire({state:'unavailable',releases:[entry],synced_at}));
 assert.equal(cached.state,'unavailable');
 assert.equal(cached.releases[0].prerelease,true);
 assert.equal(publicBuildURL(commit_sha,cached),'https://github.com/smisla-net/huetix/commit/'+commit_sha);
 assert.equal(publicBuildURL('2'.repeat(40),cached),undefined);
 assert.equal(publicBuildURL(commit_sha,empty),undefined);
 for(const data of [
  {state:'current',releases:[]},
  {state:'disabled',releases:[],synced_at},
  {state:'pending',releases:[entry]},
  {state:'unavailable',releases:[entry]},
  {state:'current',synced_at,releases:[entry,entry]},
  {state:'current',synced_at,releases:[{...entry,tag:'v0.0.1\n'}]},
  {state:'current',synced_at,releases:[{...entry,tag:'https://elsewhere.example/0.0.1'}]},
  {state:'current',synced_at,releases:[{...entry,html_url:'https://elsewhere.example'}]},
  {state:'current',synced_at,releases:[{...entry,commit_sha:'0'.repeat(40)}]},
 ]){
  assert.equal(parsePublicReleases(wire(data)),undefined);
 }
});

test('owner settings read cached releases and explicitly refresh with CSRF',async t=>{
 const origin='https://cabinet.example.org',csrf='0'.repeat(64),calls=[];
 let hash='#/settings',logged=false,responseStatus=200,cache='no-store',hold,entered;
 const active={state:'authenticated',csrf_token:csrf,expires_at:'2030-12-12T08:00:00Z'};
 const response=(route,value,status=200)=>{
  const reply=new Response(JSON.stringify(value),{status,headers:{'Content-Type':'application/json','Cache-Control':cache}});
  return Object.defineProperties(reply,{type:{value:'basic'},url:{value:origin+route}});
 };
 const fetcher=async(route,init)=>{
  assert.equal(init.credentials,'same-origin');assert.equal(init.redirect,'error');assert.equal(init.mode,'same-origin');
  assert.equal(init.cache,'no-store');
  if(route==='/runtime')return response(route,{runtime_mode:'gateway',build_sha:commit_sha,source:{},payment_ready:false});
  if(route==='/api/auth/info')return logged?response(route,wire(active)):response(route,{code:403,error:{code:'auth.session_expired'}},403);
  if(route==='/api/auth/login'){logged=true;return response(route,wire(active));}
  if(route==='/api/admin/projects')return response(route,wire({items:[]}));
  assert.equal(init.headers['X-Huetix-CSRF'],csrf);
  assert.equal(init.body,undefined);
  assert.equal(init.headers.Accept,'application/json');
  calls.push([init.method,route]);
  if(hold){entered();await hold;}
  return response(route,wire({state:'current',releases:[],synced_at}),responseStatus);
 };
 const owner=createOwner({ownerOrigin:origin,fetcher,readSurface:()=>({href:origin+'/login'+hash,marker:'ordinary-owner-https-cookie-v1'}),
  clock:()=>synced_at*1000});
 t.after(()=>owner.dispose());
 const signal=new AbortController().signal;
 await owner.restore();
 assert.equal(owner.publicReleasesLease(),undefined);
 await owner.login('owner','synthetic');
 await new Promise(setImmediate);
 assert.equal(owner.getSnapshot().kind,'authenticated');
 assert.deepEqual(calls,[]);
 const lease=owner.publicReleasesLease();
 assert.deepEqual(await lease.read(false,signal),{state:'current',releases:[],syncedAt:synced_at});
 cache='private, no-store';
 assert.deepEqual(await lease.read(true,signal),{state:'current',releases:[],syncedAt:synced_at});
 assert.deepEqual(calls,[['GET',publicReleasesPath],['POST',publicReleasesPath+'/refresh']]);
 cache='private';
 await assert.rejects(lease.read(false,signal));
 cache='no-store';
 // Older gateway during rollback: absence of the new route fails closed.
 responseStatus=404;
 await assert.rejects(lease.read(false,signal));
 responseStatus=200;
 let finish;
 hold=new Promise(resolve=>{finish=resolve;});
 const requested=new Promise(resolve=>{entered=resolve;});
 const pending=lease.read(true,signal);
 await requested;
 hash='#/overview';
 assert.equal(lease.current(),false);
 assert.equal(owner.publicReleasesLease(),undefined);
 finish();
 await assert.rejects(pending);
});
