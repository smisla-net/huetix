const usdPattern = /^(?:0|[1-9][0-9]{0,28})(?:\.[0-9]{1,2})?$/;

function positiveCents(value:string):bigint|undefined{
 if(!usdPattern.test(value))return;
 const [whole,decimal='']=value.split('.');
 const cents=BigInt(whole)*100n+BigInt(decimal.padEnd(2,'0'));
 return cents>0n?cents:undefined;
}

export function demoInvoiceAmountAllowed(value:string,minUSD:string,maxUSD:string):boolean{
 const amount=positiveCents(value), min=positiveCents(minUSD), max=positiveCents(maxUSD);
 return amount!==undefined && min!==undefined && max!==undefined && min<=amount && amount<=max;
}
