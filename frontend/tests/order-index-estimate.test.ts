import assert from 'node:assert/strict';
import test from 'node:test';
import {orderIndexEstimate} from '../src/order-index-estimate.ts';

const now=Date.parse('2026-01-01T00:00:00Z');
const order={method:'tron.trx',amount:'105.248001',money:'39.90',original:'37.05',currency:'EUR'};
const quote=(rate:string,age=0)=>({rate,source:'fixture',observed:new Date(now-age).toISOString()});
const usdt={'usdt.bep20':quote('1.01')};
const market={...usdt,'tron.trx':quote('0.4')};
const issued={source:'issue',amount:'39.90',unit:'USD'};
const converted={source:'market',amount:'41.68',unit:'USDT',expiresAt:now+300_001};

test('missing or stale market displays the issued USD amount',()=>{
 for(const incomplete of [{},usdt,{'tron.trx':market['tron.trx']},
  {...market,'tron.trx':quote('0.4',360_000)},{...market,'usdt.bep20':quote('1.01',360_000)}]){
  assert.deepEqual(orderIndexEstimate(order,incomplete,false,now),issued);
 }
});

test('fresh estimates use the payable amount and direct USDT keeps exact precision',()=>{
 assert.deepEqual(orderIndexEstimate(order,market,false,now),converted);
 assert.deepEqual(orderIndexEstimate({...order,method:'usdt.trc20'}, {},false,now),
  {source:'exact',amount:'105.248001',unit:'USDT'});
});

test('a converted amount is rounded only once, in USDT',()=>{
 const quotes={'bsc.bnb':quote('402.050249999999999999'),'usdt.bep20':quote('1.005')};
 assert.deepEqual(orderIndexEstimate({...order,amount:'0.1',method:'bsc.bnb'},quotes,false,now),
  {...converted,amount:'40.00'});
});

test('a cached conversion expires at the earliest observation boundary and can recover',()=>{
 const quotes={...market,'usdt.bep20':quote('1.01',1_000)};
 const expiresAt=now+299_001;
 assert.deepEqual(orderIndexEstimate(order,quotes,false,expiresAt-1),{...converted,expiresAt});
 assert.deepEqual(orderIndexEstimate(order,quotes,false,expiresAt),issued);
 const refreshed={...market,'usdt.bep20':quote('1.01',-299_001)};
 assert.deepEqual(orderIndexEstimate(order,refreshed,false,expiresAt),converted);
});

test('real guest rows use their own estimate, while pinned examples use the showcase market',()=>{
 assert.deepEqual(orderIndexEstimate({...order,estimate:'39.50'},market,true,now),
  {source:'guest',amount:'39.50',unit:'USDT'});
 assert.deepEqual(orderIndexEstimate(order,market,true,now),issued);
 assert.deepEqual(orderIndexEstimate({...order,pinned:true},market,true,now),converted);
});
