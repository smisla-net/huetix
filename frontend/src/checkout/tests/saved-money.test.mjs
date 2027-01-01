// Both guards apply to the first exact buyer response, not just a later change of terms.
import assert from 'node:assert/strict';
import test from 'node:test';
import {readBuyerInfo} from '../additional-rails.ts';
import {paymentPayload} from '../invoice.ts';
import {id,trx,trc,usdc} from './rail-data.mjs';

const first=data=>readBuyerInfo({status_code:200,data},id);
function manual(fiat,fiat_scale,money,fiat_minor) {
  return {...usdc,trade_type:'usdt.bep20',network:{network:'bsc',crypto:'USDT',name:'Bsc'},
    token_contract:'0x55d398326f99059ff775485246999027b3197955',
    fiat_schema:'huetix-bsc-usdt-checkout-v3',fiat,fiat_scale,money,fiat_minor,
    rate:money,rate_unit:fiat+'/USDT',amount_policy:'bsc-usdt-manual-fiat-cent-half-up-v2',
    actual_amount:'1.00',actual_amount_raw:'1000000000000000000'};
}

test('MANUAL v2: all thirty saved denominations, no alternative scale or unknown currency',async()=>{
  const groups=[
    [0,'2459','2459','CLP JPY KRW VND'],
    [2,'12.30','1230','AED AUD BYN CAD CHF CNY CZK DKK EUR GBP HKD INR KZT NOK NZD PLN RUB SAR SEK SGD TRY UAH USD'],
    [3,'0.036','36','BHD KWD OMR'],
  ];
  const seen=new Set();
  for (const [scale,money,minor,codes] of groups) {
    for (const code of codes.split(' ')) {
      const valid=await first(manual(code,scale,money,minor));
      assert.equal(valid.terms.invoice,money+' '+code);
      assert.equal(valid.terms.amount,'1.00');
      assert.ok(paymentPayload(valid,Date.now()).endsWith('&uint256=1000000000000000000'));
      seen.add(code);
      for (const [other,spelling,otherMinor] of groups)
        if (other!==scale) assert.equal(await first(manual(code,other,spelling,otherMinor)),null);
    }
  }
  assert.equal(seen.size,30);
  for(const wrong of [manual('KWD',2,'0.36','36'),manual('JPY',2,'24.59','2459'),
      manual('ZZZ',2,'12.30','1230'),manual('ZZZ',undefined,'12','12')])
    assert.equal(await first(wrong),null);
});

function allocation(row,base_amount,amount,raw,adjustment_amount='0.00') {
  return {...row,base_amount,adjustment_amount,amount,actual_amount:amount,amount_raw:raw,actual_amount_raw:raw};
}

test('TRON v1: internally consistent allocation still needs the saved USD/asset rate',async()=>{
  assert.equal(await first(allocation(trx,'42.00','42.02','42020000','0.02')),null);
  assert.equal(await first(allocation(trc,'12.31','12.31','12310000')),null);
  for(const row of [trx,trc]) {
    const valid=await first(row);
    assert.equal(valid.terms.amount,row.actual_amount);
    assert.equal(valid.terms.raw,row.actual_amount_raw);
    assert.equal(paymentPayload(valid,Date.now()),row.token);
    assert.equal(await first({...row,rate:'0'}),null);
    assert.equal(await first({...row,rate:'2'}),null);
  }
});

test('TRON v1: exact half-cent tie, either side beyond float precision and one-cent minimum',async()=>{
  for(const row of [trx,trc]) {
    for(const [money,rate,base,raw] of [
      ['1.00','8','0.13','130000'],
      ['1.00','7.99999999999999999999999999','0.13','130000'],
      ['1.00','8.00000000000000000000000001','0.12','120000'],
      ['0.01','1000','0.01','10000'],
    ]) {
      const snapshot={...row,money,rate};
      const valid=await first(allocation(snapshot,base,base,raw));
      assert.equal(valid.terms.rate,rate);
      assert.equal(valid.terms.amount,base);
      const other=base==='0.13'?['0.12','120000']:['0.13','130000'];
      assert.equal(await first(allocation(snapshot,other[0],other[0],other[1])),null);
    }
  }
});
