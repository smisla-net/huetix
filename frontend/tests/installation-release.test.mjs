// One local synthetic copy-authorization scenario; no browser, signed service,
// actual clipboard, Docker command, database or deployment.
import assert from 'node:assert/strict';
import test from 'node:test';
import {copyVerifiedRelease,releaseImage,readReleasePreference,snoozeReleasePreference,writeReleasePreference} from '../src/installation-release.ts';
import {parseInstallationUpdateStatus} from '../src/gateway/update-status.ts';

test('a displayed release can be copied only while the original owner and exact fresh compatible release still agree',async()=>{
 let now=Date.parse('2026-12-15T11:00:00Z');
 const immutable='registry.example.org/huetix/runtime@sha256:'+'1'.repeat(64);
 const changed='registry.example.org/huetix/runtime@sha256:'+'2'.repeat(64);
 const expires=now/1000+3600;
 const wire=(image=immutable)=>({update_state:'available',build_sha:'a'.repeat(40),installed_version:'1.4.2',candidate_version:'1.5.0',
  release:{published_at:now/1000-10,expires_at:expires,installed_schema:22,target_schema:22,image,
   history:[{version:'1.5.0',summary:'Verified release note'},{version:'1.4.2',summary:'Earlier release'}]}});
 const persisted=wire(),initial=parseInstallationUpdateStatus(persisted,now);
 const clock=()=>now;
 const signal=new AbortController().signal;
 let selected=true,session=true,fresh=initial,calls=0,hold,ready;
 const lease={current:()=>session,read:async()=>{calls++;if(hold){ready();await hold}return fresh;}};
 const clipboard=[];
 const copy={writeText:async value=>{clipboard.push(value);}};
 const image={kind:'image'};
 const command={kind:'command',service:'huetix_api'};
 const attempt=(op,access=copy,Item=undefined)=>copyVerifiedRelease(initial,op,lease,signal,()=>selected,access,Item,clock);
 assert.equal(releaseImage(initial,now),immutable);
 assert.equal(initial.release.history[0].summary,'Verified release note');
 assert.equal(await attempt(image),'copied');
 assert.equal(await attempt(command),'copied');
 assert.deepEqual(clipboard,[immutable,'docker compose pull huetix_api && docker compose up -d --no-deps huetix_api']);
 assert.equal(await attempt({kind:'command',service:'--compose-option'}),'unavailable');
 assert.equal(calls,2);

 fresh=parseInstallationUpdateStatus({...persisted,release:{...persisted.release,image:changed}},now);
 assert.equal(await attempt(command),'unavailable');
 assert.equal(await attempt(image),'unavailable');
 assert.equal(clipboard.length,2);
 const {image:_,...facts}=persisted.release;
 const highSchema=parseInstallationUpdateStatus({...persisted,release:{...facts,target_schema:23}},now);
 assert.ok(highSchema);
 assert.equal(releaseImage(highSchema,now),undefined);

 fresh=initial;
 class Item{constructor(data){this.payload=data;}}
 const browser={write:async ([item])=>{const text=await item.payload['text/plain'];clipboard.push(await text.text());}};
 let allow;
 hold=new Promise(resolve=>{allow=resolve;});
 const entered=new Promise(resolve=>{ready=resolve;});
 const pending=attempt(image,browser,Item);
 await entered;
 assert.equal(clipboard.length,2);
 selected=false;
 allow();
 assert.equal(await pending,'unavailable');
 assert.equal(clipboard.length,2);

 hold=undefined;selected=true;session=false;
 assert.equal(await attempt(image),'unavailable');
 session=true;now=expires*1000;
 assert.equal(await attempt(image),'unavailable');
 assert.equal(clipboard.length,2);

 const snooze=snoozeReleasePreference(now),saved=writeReleasePreference(snooze);
 assert.deepEqual(readReleasePreference(saved,now),snooze);
 assert.deepEqual(readReleasePreference(saved,snooze.until),{kind:'on'});
 assert.deepEqual(readReleasePreference(writeReleasePreference({kind:'muted'}),now),{kind:'muted'});
});
