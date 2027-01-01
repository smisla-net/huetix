// Current supported networks only. Choose the explorer by network, never by coin.
export const explorers = {
  bsc: {name:'BscScan',address:'https://bscscan.com/address/',transaction:'https://bscscan.com/tx/'},
  ton: {name:'Tonviewer',address:'https://tonviewer.com/',transaction:'https://tonviewer.com/transaction/'},
  tron: {name:'TRONSCAN',address:'https://tronscan.org/#/address/',transaction:'https://tronscan.org/#/transaction/'},
  ethereum: {name:'Etherscan',address:'https://etherscan.io/address/',transaction:'https://etherscan.io/tx/'},
} as const;
export type ReferenceKind='address'|'transaction';
export function explorerReference(network:string,kind:ReferenceKind,value:string) {
  if(!value || !Object.hasOwn(explorers,network))return undefined;
  const explorer=explorers[network as keyof typeof explorers];
  return {name:explorer.name,href:explorer[kind]+encodeURIComponent(value)};
}
export function splitReference(value:string,edge=8) {
  if(value.length<=edge*2)return {start:value,middle:'',end:''};
  return {start:value.slice(0,edge),middle:value.slice(edge,-edge),end:value.slice(-edge)};
}
