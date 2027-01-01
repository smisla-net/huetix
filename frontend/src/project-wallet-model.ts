import {receiptDecimal} from './financial-report-wire.ts';
import {ratePairs} from './rate-rule-model.ts';

// Balances and cached quotes retain TON as their lookup key.
export const walletAssetLabel=(coin:string)=>coin==='TON'?'GRAM':coin;

const receiptMethods=new Map(ratePairs.filter(pair=>pair.fiat==='USD').map(pair=>[pair.method,{
 coin:walletAssetLabel(pair.coin),network:pair.network,decimals:pair.assetDecimals,
}]));
// The TRON contract preserves this historical six-decimal receipt method.
receiptMethods.set('usdc.trc20',{coin:'USDC',network:'TRON',decimals:6});

export function projectWalletAccess(projectID:string,guest?:{liveProjects:ReadonlySet<string>}){
 return !guest?'owner':guest.liveProjects.has(projectID)?'private':'fixture';
}

export function walletReceiptAmount(method:string,atomic:string){
 const metadata=receiptMethods.get(method);
 if(!metadata||!/^\d+$/.test(atomic))return undefined;
 return {...metadata,amount:receiptDecimal(BigInt(atomic),metadata.decimals)};
}

export function walletAddressPreview(address:string){
 return address.length<=16||address.includes('…')||address.includes('...')?address:
  address.slice(0,7)+'…'+address.slice(-6);
}
