import type {DemoReportOrder} from './demo-reports.ts';
import type {DemoProject,FixtureOrder,GuestAccess,GuestInvoice} from './demo-transport.ts';
import type {OrderDetail,OrderHistoryRow} from './gateway/orders.ts';
import {convertRate} from './rate-rule-model.ts';
import type {Lang} from './locale.ts';

type Row = DemoReportOrder & {expires:string;invoice?:GuestInvoice;pinned?:boolean;estimate?:string};
type Query = {project?:string;state?:string;methods?:string[];delivery?:string;query?:string;offset?:number;from?:string;to?:string;oldest?:boolean;after_trade?:string;registry_limit?:6|10};
const utc=(stamp:string)=>new Date(stamp).toISOString().slice(0,10);
const projectKey=(index:number)=>'prj_'+index.toString(16).padStart(32,'0');
const details=new WeakMap<OrderHistoryRow,Row>();
export const guestOrder=(item:OrderHistoryRow)=>details.get(item);

function fixture(order:FixtureOrder,project:string):Row{
 const paid=order.status==='paid';
 return {
  project,trade:order.trade,external:order.id,method:order.method,
  amount:order.crypto_amount,money:order.amount_usd,original:order.amount,currency:order.currency,
  state:order.status==='pending'?'waiting':order.status,at:order.created_at,
  expires:order.expires_at,included:order.included_at,
  delivery:!paid?'not_started':order.webhook==='retry'?'retry':'acknowledged',merchant_hook:true,unread:0,
 };
}

function real(invoice:GuestInvoice,usdtRate?:string):Row{
 return {
  invoice,estimate:invoice.method.startsWith('usdt.')?invoice.amount:convertRate(usdtRate,invoice.amount_usd,2),project:invoice.recipient_ref,trade:invoice.id,external:'',method:invoice.method,
  amount:invoice.amount,money:invoice.amount_usd,original:invoice.amount_usd,currency:'USD',
  state:invoice.status==='pending'?'waiting':invoice.status,at:invoice.created_at,
  expires:invoice.expires_at,included:invoice.included_at,
  delivery:invoice.status==='paid'?'unavailable':'not_started',merchant_hook:false,unread:0,
 };
}

export function orderIndex(rows:readonly Row[],query:Query){
 const {project,state,methods,delivery,offset=0,from,to,oldest}=query;
 const search=query.query?.toLowerCase().trim();
 const result=rows.filter(row=>{
  if(project&&row.project!==project||state&&row.state!==state||methods&&!methods.includes(row.method))return false;
  if(from&&utc(row.at)<from||to&&utc(row.at)>to)return false;
  if(delivery&&(!row.merchant_hook?delivery!=='not_started':(delivery==='unconfirmed'?
     !['pending','retry','unavailable'].includes(row.delivery):row.delivery!==delivery)))return false;
  return !search||[row.trade,row.external,row.amount,row.original,row.invoice?.tx_hash,row.invoice?.address].some(value=>value?.toLowerCase().includes(search));
 });
 if(oldest)result.reverse();
 if(query.registry_limit)result.sort((a,b)=>Number(!!b.pinned)-Number(!!a.pinned)||Number(!!b.invoice)-Number(!!a.invoice));
 const start=query.after_trade?result.findIndex(row=>row.trade===query.after_trade)+1:offset;
 const counts={total:result.length,waiting:0,paid:0,cancelled:0,expired:0};
 for(const row of result)counts[row.state]++;
 return {orders:result.slice(start,start+(query.registry_limit===10?10:6)),total:result.length,counts};
}

function dayTotals(rows:readonly Row[],row:Row){
 const totals=new Map<string,{unit:string;count:number;payments:number;issued:bigint;paid:bigint}>();
 const format=(v:bigint)=>String(v/100n)+'.'+String(v%100n).padStart(2,'0');
 for(const r of rows){
  if(r.project!==row.project||utc(r.at)!==utc(row.at))continue;
  const unit=r.currency;
  const entry=totals.get(unit)??{unit,count:0,payments:0,issued:0n,paid:0n};
  const [whole,fraction='']=r.original.split('.');
  const value=BigInt(whole)*100n+BigInt(fraction.padEnd(2,'0'));
  entry.count++;
  entry.issued+=value;
  if(r.state==='paid'){entry.payments++;entry.paid+=value}
  totals.set(unit,entry);
 }
 return [...totals.values()].map(item=>({...item,issued:format(item.issued),paid:format(item.paid)}));
}

function messages(lang:Lang){
 const text=(ru:string,en:string,zh:string)=>lang==='ru'?ru:lang==='en'?en:zh;
 return [
  [text('Как узнать статус платежа?','How can I check the payment status?','在哪里查看付款状态？'),
   text('Откройте ту же ссылку. На странице оплаты отобразится текущий статус счёта.','Open the same link. The payment page shows the current invoice status.','请重新打开同一链接。付款页面会显示账单的当前状态。')],
  [text('Как выбрать сеть для перевода?','Which network should I use?','转账应选择哪个网络？'),
   text('Выберите сеть, указанную в счёте рядом с валютой.','Use the network shown next to the currency on the invoice.','请选择账单币种旁显示的网络。')],
  [text('Как проверить, поступил ли мой платёж?','How can I check whether my payment arrived?','如何确认我的付款已到账？'),
   text('Статус счёта обновится после подтверждения в сети.','The invoice status updates after network confirmation.','网络确认后账单状态会自动更新。')],
 ];
}

const networks:Record<FixtureOrder['method'],string>={
 'usdt.bep20':'bsc','usdc.bep20':'bsc','bsc.bnb':'bsc','usdt.ton':'ton','ton.gram':'ton',
 'usdt.trc20':'tron','tron.trx':'tron','usdt.erc20':'ethereum','usdc.erc20':'ethereum','ethereum.eth':'ethereum',
 'bitcoin.btc':'bitcoin','litecoin.ltc':'litecoin',
};
function exampleAddress(method:FixtureOrder['method'],receivers:GuestAccess['wallet']['example_receivers']){
 const addresses=new Set(receivers?.filter(row=>networks[row.method]===networks[method]).map(row=>row.address));
 return addresses.size===1?[...addresses][0]:undefined;
}

export function demoCatalog(guest:GuestAccess,language:()=>Lang){
 const data=guest.showcase;
 const projects:DemoProject[]=data.projects.map((item,i)=>({...item,id:projectKey(i+1)}));
 const fromFixture=(row:FixtureOrder)=>{
  const p=projects[data.projects.findIndex(p=>p.id===row.project)];
  if(!p)throw new Error('Unknown project');
  return fixture(row,p.id);
 };
 const fixtures=data.orders.map(fromFixture);
 const liveProjects=new Set<string>();
 const recipients:DemoProject[]=[];
 for(const {recipient_ref:id,recipient:name} of [guest.wallet,...guest.wallet.invoices]){
  if(!id||liveProjects.has(id))continue;
  liveProjects.add(id);
  recipients.push({id,name,domain:new URL(guest.wallet.checkout_origin).hostname});
 }
 projects.unshift(...recipients);
 const project=projects[0];
 const timeline=()=>[...guest.wallet.invoices.map(invoice=>real(invoice,guest.wallet.usdt_rate)),...fixtures]
  .sort((a,b)=>Date.parse(b.at)-Date.parse(a.at));
 const pinned=(data.pinned_orders??[]).map(order=>{
  const row=fromFixture(order);
  return {...row,pinned:true,project:guest.wallet.example_receivers?.length?guest.wallet.recipient_ref:row.project};
 });
 const rows=()=>[...pinned,...timeline()].sort((a,b)=>Date.parse(b.at)-Date.parse(a.at));
 const name=(row:Row)=>row.invoice?.recipient??projects.find(p=>p.id===row.project)!.name;
 const conversations=fixtures.slice(0,9).map((row,i)=>{
  row.unread=i%3===0?1:0;
  return {row,id:'msg_'+(i+1).toString().padStart(32,'0'),index:i,closed:i%3===2};
 });
 function inbox(projectID?:string,lang=language()){
  const scripts=messages(lang);
  return conversations.filter(({row})=>!projectID||row.project===projectID).map(({row,id,index,closed})=>{
   const waiting=!!row.unread;
   return {id,project:row.project,name:name(row),trade:row.trade,closed,waiting,unread:row.unread,
    last:scripts[index%scripts.length][waiting?0:1],touched:row.at,opened:row.at};
  });
 }
 function reply(projectID:string|undefined,body?:{id?:string;action?:string},lang=language()){
  const item=conversations.find(({id})=>id===body?.id);
  if(!item||body?.action!=='read'||projectID&&item.row.project!==projectID)throw new Error('Unavailable');
  const {row,index,closed}=item;
  const scripts=messages(lang);
  return {closed,messages:scripts[index%scripts.length].slice(0,row.unread?1:2).map((text,i)=>({
   id:index*2+i+1,buyer:!i,sent:row.at,seen:!row.unread,text,photo:'',
  }))};
 }
 function detail(row:Row):OrderDetail{
  const invoice=row.invoice;
  const publicAddress=row.pinned&&row.project===guest.wallet.recipient_ref?exampleAddress(row.method,guest.wallet.example_receivers):undefined;
  const item:OrderDetail={
   projectID:row.project,tradeID:row.trade,externalOrderID:row.external,payment:row.state,delivery:row.delivery,
   createdAt:row.at,expiresAt:row.expires,money:row.money,amount:row.amount,address:invoice?.address??publicAddress??'',
   txHash:invoice?.tx_hash??null,checkoutURL:invoice?.checkout_url??null,
  };
  details.set(item,row);
  return item;
 }
 function facts(projectID:string,body?:{trade?:string;day?:string}){
  const list=rows(),row=list.find(r=>r.project===projectID&&r.trade===body?.trade);
  if(!row||utc(row.at)!==body?.day)throw new Error('Unavailable');
  return {trade:row.trade,state:row.state,merchant_hook:row.merchant_hook,at:row.at,checked:new Date().toISOString(),
   original:row.original,currency:row.currency,delivery:row.delivery,attempts:row.merchant_hook&&row.state==='paid'?1:0,
   acknowledged:row.merchant_hook&&row.delivery==='acknowledged'?row.included:null,
   included:row.included,totals:dayTotals(row.pinned?pinned:timeline(),row),threads:inbox(projectID).filter(v=>v.trade===row.trade).map(v=>({...v,unread:!!v.unread})),
  };
 }
 function activity(){
  const list=timeline();
  const compact=(row:Row)=>({project:row.project,name:projects.find(p=>p.id===row.project)!.name,trade:row.trade,
   method:row.method,amount:row.amount,money:row.money,state:row.state,at:row.at});
  const latest=list.filter((row):row is Row&{included:string}=>row.state==='paid'&&!!row.included&&Number.isFinite(Date.parse(row.included)))
   .sort((a,b)=>Date.parse(b.included)-Date.parse(a.included)||b.trade.localeCompare(a.trade))[0];
  return {recent:list.slice(0,8).map(compact),waiting:String(list.filter(row=>row.state==='waiting').length),
   last_paid:latest?{...compact(latest),at:latest.included}:null};
 }
 // Only the three illustrated projects have portfolio fixtures. Balances
 // of the live recipient are never requested or inferred from guest payments.
 function balances(projectID?:string){
  const accounts=[
   {network:'bsc',amounts:{USDT:'1548.25',USDC:'146',BNB:'0.52'},address:'0x4b26…C09a'},
   {network:'ton',amounts:{USDT:'892.46',TON:'52.1'},address:'UQBk…7vxK'},
   {network:'tron',amounts:{USDT:'732.60',TRX:'1120'},address:'TAhS…t8Lh'},
  ];
  const wallets=accounts.flatMap((wallet,i)=>{
   const p=projects.find(item=>item.id===projectKey(i+1));
   return p&&(!projectID||projectID===p.id)?[{...wallet,name:p.name,project:p.id}]:[];
  });
  return {at:new Date().toISOString(),more:false,wallets};
 }
 return {projects,project,liveProjects,rows,timeline,detail,facts,inbox,reply,activity,balances};
}
