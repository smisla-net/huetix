import assert from 'node:assert/strict';
import test from 'node:test';
import {channelChanged,type ChannelOptions} from '../src/channel-options.ts';

const project:ChannelOptions={enabled:true,chat:'12345',created:true,paid:true,commands:true};
const duty:ChannelOptions={enabled:true,chat:'-10012345',created:false,paid:false,commands:false,down:true};

test('reverting optional Telegram settings leaves the project channel and duty channel unchanged',()=>{
 for(const saved of [project,duty]){
  for(const fields of [
   {topic:''},
   {recipients:[]},
   {paused:false,links:false,partial:false,restored:false},
   {locale:'ru',delay:0,token:''},
  ]){
   assert.equal(channelChanged({...saved,...fields},saved),false);
  }
 }
});

test('effective destination, credential, events and enabled state changes can still be saved',()=>{
 for(const saved of [project,duty]){
  for(const fields of [
   {chat:'98765'},
   {topic:'17'},
   {recipients:['-10054321']},
   {locale:'zh'},
   {paused:true},
   {paid:!saved.paid},
   {token:'a newly entered token'},
   {enabled:false},
  ]){
   assert.equal(channelChanged({...saved,...fields},saved),true);
  }
 }
 assert.equal(channelChanged({...duty,delay:5},duty),true);
 assert.equal(channelChanged({...project,commands:false},project),true);
 assert.equal(channelChanged({...project,links:true},project),true);
 const saved={...duty,topic:'17',recipients:['-10054321']};
 assert.equal(channelChanged({...saved,topic:''},saved),true);
 assert.equal(channelChanged({...saved,recipients:[]},saved),true);
});
