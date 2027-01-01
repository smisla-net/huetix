import assert from 'node:assert/strict';
import test from 'node:test';
import {walletAssetLabel,projectWalletAccess,walletAddressPreview,walletReceiptAmount} from '../src/project-wallet-model.ts';

test('only non-live guest projects can display portfolio balance fixtures',()=>{
 const guest={liveProjects:new Set(['live','historical'])};
 assert.equal(projectWalletAccess('live',guest),'private');
 assert.equal(projectWalletAccess('historical',guest),'private');
 assert.equal(projectWalletAccess('fixture',guest),'fixture');
 assert.equal(projectWalletAccess('live'),'owner');
});

test('wallet receipts preserve exact method-specific precision and asset identity',()=>{
 assert.deepEqual(walletReceiptAmount('usdt.bep20','934020120000000000000000000000000001'),{
  coin:'USDT',network:'BNB Smart Chain',decimals:18,amount:'934020120000000000.000000000000000001',
 });
 assert.deepEqual(walletReceiptAmount('usdt.erc20','1250001'),{
  coin:'USDT',network:'Ethereum',decimals:6,amount:'1.250001',
 });
 assert.equal(walletAssetLabel('TON'),'GRAM');
 assert.equal(walletAssetLabel('USDT'),'USDT');
 assert.deepEqual(walletReceiptAmount('ton.gram','1'),{
  coin:'GRAM',network:'TON',decimals:9,amount:'0.000000001',
 });
 assert.deepEqual(walletReceiptAmount('usdt.ton','1000001'),{
  coin:'USDT',network:'TON',decimals:6,amount:'1.000001',
 });
 assert.equal(walletReceiptAmount('bitcoin.btc','1')?.amount,'0.00000001');
 assert.equal(walletReceiptAmount('litecoin.ltc','0')?.amount,'0');
 assert.deepEqual(walletReceiptAmount('usdc.trc20','2450000'),{
  coin:'USDC',network:'TRON',decimals:6,amount:'2.45',
 });
 assert.equal(walletReceiptAmount('ethereum.erc20','1'),undefined);
 assert.equal(walletReceiptAmount('constructor','1000000'),undefined);
 assert.equal(walletReceiptAmount('usdt.bep20','1.25'),undefined);
});

test('wallet address previews preserve existing demo masks and only shorten full addresses',()=>{
 assert.equal(walletAddressPreview('0x4b26…C09a'),'0x4b26…C09a');
 assert.equal(walletAddressPreview('demo-prefix...suffix'),'demo-prefix...suffix');
 assert.equal(walletAddressPreview('fixture-addr'),'fixture-addr');
 assert.equal(walletAddressPreview('demo-address-with-an-unmasked-suffix'),'demo-ad…suffix');
});
