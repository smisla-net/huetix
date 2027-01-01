// Local synthetic buyer projection only. Never a checkout URL or a source for the UI.
export const id='BuyerTestFixture01';
const at=Math.floor(Date.now()/1000)-30;
const stamp=seconds=>new Date(seconds*1000).toISOString().replace('.000Z','Z');
const common={trade_id:id,status:1,reselect:false,fiat:'USD',money:'12.30',
  created_at:at,expired_at:at+1200,created_at_utc:stamp(at),expired_at_utc:stamp(at+1200)};
export const usdc={...common,trade_type:'usdc.bep20',network:{network:'bsc',crypto:'USDC',name:'USDC (BEP20)'},
  token:'0x'+'2'.repeat(40),chain_id:56,token_contract:'0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d',
  decimals:18,amount_policy:'m0-usdc-cent-allocation-v1',actual_amount:'12.310000000000000000',
  actual_amount_raw:'12310000000000000000'};
export const bnb={...usdc,trade_type:'bsc.bnb',network:{network:'bsc',crypto:'BNB',name:'BNB (BSC)'},
  token_contract:null,amount_policy:'bsc-bnb-rounded-up-reserve-v1',actual_amount:'0.02050001',
  actual_amount_raw:'20500010000000000'};
const owner='UQBTU1NTU1NTU1NTU1NTU1NTU1NTU1NTU1NTU1NTU1NTUxFo';
const memo='19584260';
export const master='EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs';
export const gram={...common,trade_type:'ton.gram',network:{network:'ton',crypto:'GRAM',name:'GRAM (TON)'},
  chain_id:null,network_global_id:-239,token_contract:null,decimals:9,token:owner,address_raw:'0:'+'53'.repeat(32),
  amount_policy:'ton-invoice-exact-v1',payment_contract:'ton-memo-v1',matching_policy:'ton-invoice-memo-v1',
  memo_required:true,memo,actual_amount:'2.123456789',actual_amount_raw:'2123456789',
  payment_uri:'ton://transfer/'+owner+'?amount=2123456789&text='+memo};
export const jetton={...gram,trade_type:'usdt.ton',network:{network:'ton',crypto:'USDT',name:'USDT (TON)'},
  token_contract:master,decimals:6,actual_amount:'12.300001',actual_amount_raw:'12300001',
  payment_uri:'ton://transfer/'+owner+'?jetton='+master+'&amount=12300001&text='+memo};
const recipient='TETK3PZ6nXV39WT7PwfviU9beWm95cwKRo';
export const trx={...common,trade_type:'tron.trx',network:'tron-mainnet',mode:'fixed',crypto:'TRX',
  chain_id:null,tron_chain_id:'0x2b6653dc',token_contract:null,decimals:6,token:recipient,address:recipient,
  address_raw:'41'+'31'.repeat(20),memo:null,memo_required:false,amount_policy:'tron-asset-cent-allocation-v1',
  payment_contract:'tron-amount-v1',rate:'0.30',rate_unit:'USD/TRX',quote_source:'offline:synthetic-trx-v1',
  quote_observed_at:stamp(at-1),base_amount:'41.00',adjustment_amount:'0.02',amount:'41.02',amount_raw:'41020000',
  actual_amount:'41.02',actual_amount_raw:'41020000',created_at_ms:at*1000+123,expires_at_ms:(at+1200)*1000+123,
  created_at_utc:stamp(at).replace('Z','.123Z'),expired_at_utc:stamp(at+1200).replace('Z','.123Z')};
export const trc={...trx,trade_type:'usdt.trc20',crypto:'USDT',token_contract:'TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t',
  rate:'1',rate_unit:'USD/USDT',quote_source:'offline:synthetic-usdt-v1',base_amount:'12.30',adjustment_amount:'0.00',
  actual_amount:'12.30',amount:'12.30',amount_raw:'12300000',actual_amount_raw:'12300000'};
export const rails=[usdc,bnb,gram,jetton,trx,trc];
