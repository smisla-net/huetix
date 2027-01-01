// Run against a compiled buyer bundle. All requests are intercepted; no
// real order, wallet provider, or support service is contacted.
import assert from 'node:assert/strict';
import {mkdirSync, readFileSync} from 'node:fs';
import {createRequire} from 'node:module';
import path from 'node:path';
import {fileURLToPath} from 'node:url';
import qr from '../../vendor/qrcodegen.js';
import {trx} from './rail-data.mjs';

const {chromium}=createRequire(import.meta.url)('playwright');
const dist=process.env.DIST||fileURLToPath(new URL('../../../dist-buyer',import.meta.url));
const stock=fileURLToPath(new URL('../../../../backend/gateway/orderhttp/compatible/',import.meta.url));
const origin='https://checkout.invalid';
const checkout='/pay/checkout/'+trx.trade_id;
const csp="default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'";
const languages=[
 ['ru-RU','Поддержка магазина','Пример беседы','Как узнать статус платежа?','В QR только адрес','Адрес отправителя'],
 ['en-US','Store support','Example conversation','How can I check the payment status?','Address-only QR','The sender address'],
 ['zh-CN','商店客服','对话示例','在哪里查看付款状态？','二维码仅包含收款地址','发送地址必须'],
];

// This path represents exactly the saved address, with no amount in the QR.
const size=qr.QrCode.encodeText(trx.token,qr.QrCode.Ecc.MEDIUM);
let addressPixels='';
for(let y=0;y<size.size;y++){
 for(let x=0;x<size.size;x++){
  if(size.getModule(x,y))addressPixels+='M'+(x+4)+' '+(y+4)+'h1v1h-1z';
 }
}

function stockPage(demo,pin){
 const values={
  CSS:'/compat/checkout.css',Script:'/compat/checkout.mjs',DemoRecipient:'Fixture store',PublicSourceSHA:pin,
  Terms:JSON.stringify(trx).replaceAll('&','&amp;').replaceAll('"','&quot;'),
 };
 return readFileSync(path.join(stock,'checkout.html'),'utf8')
  .replace(/{{if \.Demo}}([\s\S]*?){{end}}/g,(_,content)=>{
   const [yes,no='']=content.split('{{else}}');
   return demo?yes:no;
  })
  .replace(/{{if \.PublicSourceSHA}}([\s\S]*?){{end}}/g,(_,content)=>pin?content:'')
  .replace(/{{\.(\w+)}}/g,(_,key)=>values[key]);
}

async function check(browser,{locale,width,demo,compatible,labels,compatiblePin}){
 const context=await browser.newContext({locale,timezoneId:'UTC',viewport:{width,height:840},serviceWorkers:'block'});
 const page=await context.newPage();
 page.setDefaultTimeout(7000);
 const [title,notice,question,caption,sender]=labels;
 const pin=compatible?compatiblePin:process.env.HUETIX_PUBLIC_SOURCE_SHA;
 const unexpected=[], errors=[];
 let paid=false;
 page.on('pageerror',error=>errors.push(error.message));
 await page.addInitScript(()=>{
  window.violations=[];
  document.addEventListener('securitypolicyviolation',event=>window.violations.push(event.violatedDirective));
 });
 try{
  await context.route('**/*',async route=>{
   const request=route.request(), url=new URL(request.url());
   const fail=()=>{unexpected.push(url.pathname);return route.abort()};
   if(url.origin!==origin)return fail();
   if(url.pathname===checkout&&request.method()==='GET'){
    const html=compatible?stockPage(demo,pin):readFileSync(path.join(dist,'buyer-checkout.html'),'utf8')
     .replace('</head>',(demo?'<meta name="huetix-demo" content="payment"><meta name="huetix-demo-recipient" content="Fixture store">':'')+'</head>');
    return route.fulfill({contentType:'text/html',headers:{'content-security-policy':csp},body:html});
   }
   if(url.pathname.startsWith('/checkout/official/assets/ui/assets/'))
    return route.fulfill({path:path.join(dist,'assets',path.basename(url.pathname))});
   if(url.pathname.startsWith('/compat/'))
    return route.fulfill({path:path.join(stock,path.basename(url.pathname)),contentType:url.pathname.endsWith('.css')?'text/css':'text/javascript'});
   if(url.pathname==='/api/v1/pay/info'&&request.method()==='POST'){
    assert.deepEqual(request.postDataJSON(),{trade_id:trx.trade_id});
    return route.fulfill({json:{status_code:200,data:{...trx,status:paid?2:1}},headers:{'cache-control':'no-store'}});
   }
   if(!demo&&url.pathname.startsWith('/api/portal/checkout/'+trx.trade_id+'/')&&request.method()==='GET'&&
    ['/brand','/audience'].some(suffix=>url.pathname.endsWith(suffix)))return route.fulfill({status:404});
   return fail();
  });
  await page.goto(origin+checkout);
  const qrCaption=page.locator(compatible?'#qr-label':'[data-address-only-qr]');
  const senderNote=page.locator(compatible?'#sender-note':'[data-payment-sender-note]');
  await qrCaption.waitFor({state:'visible'});
  assert.ok((await qrCaption.textContent()).startsWith(caption));
  assert.ok((await senderNote.textContent()).startsWith(sender));
  assert.equal(await page.getByText(caption,{exact:false}).count(),1);
  assert.equal(await page.getByText(sender,{exact:false}).count(),1);
  if(!compatible)assert.equal(await page.locator('.checkout-qr path').getAttribute('d'),addressPixels);

  const license=page.locator('details.huetix-license');
  const label={'ru-RU':'О программе и лицензии','en-US':'About and license','zh-CN':'关于与许可证'}[locale];
  const summary=license.locator('summary');
  assert.equal((await summary.innerText()).trim(),label);
  await summary.focus();
  await page.keyboard.press('Enter');
  const terms=await license.locator('p:visible').innerText();
  for(const name of ['© BEpusdt','2026–2027','Huetix','GNU GPLv3','LICENSE'])assert.ok(terms.includes(name),name);
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  await page.keyboard.press('Enter');
  assert.equal(await license.locator('p:visible').count(),0);

  if(pin!==undefined){
   const repo='https://github.com/smisla-net/huetix';
   const links=page.locator(compatible?'.checkout-source-links a':'.checkout-footer a');
   const names={'ru-RU':['Исходный код','Лицензия GPLv3'],'en-US':['Source code','GPLv3 license'],'zh-CN':['源代码','GPLv3 许可证']}[locale];
   assert.deepEqual(await links.evaluateAll(nodes=>nodes.map(a=>[a.href,a.innerText.trim(),a.target,a.rel])),pin?[
    [repo+'/tree/'+pin,names[0],'_blank','noopener noreferrer'],
    [repo+'/blob/'+pin+'/LICENSE',names[1],'_blank','noopener noreferrer'],
   ]:[]);
   if(pin){
    await links.first().focus();
    await page.keyboard.press('Tab');
    assert.ok(await links.last().evaluate(a=>document.activeElement===a));
    assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
   }
  }

  const support=page.locator('[data-demo-checkout-help]');
  if(!demo){
   assert.equal(await support.count(),0);
   assert.equal(await page.locator('meta[name=huetix-demo]').count(),0);
  }else{
   await support.click();
   const panel=page.getByRole('dialog',{name:title,exact:true});
   await panel.getByText(question,{exact:true}).waitFor();
   assert.ok((await panel.textContent()).includes(notice));
   assert.equal(await panel.locator('textarea,input,form,[contenteditable]').count(),0);
   assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
   if(process.env.OUT&&!compatible){
    mkdirSync(process.env.OUT,{recursive:true});
    await panel.screenshot({path:path.join(process.env.OUT,'demo-help-'+locale+'-'+width+'.png'),animations:'disabled'});
   }
   await page.keyboard.press('Escape');
   await panel.waitFor({state:'hidden'});
   assert.ok(await support.evaluate(node=>document.activeElement===node));
   paid=true;
   await page.evaluate(()=>window.dispatchEvent(new Event('online')));
   await qrCaption.waitFor({state:'hidden'});
   assert.equal(await senderNote.isVisible(),false);
  }
  assert.deepEqual(await page.evaluate(()=>window.violations),[]);
  assert.deepEqual(unexpected,[]);
  assert.deepEqual(errors,[]);
  console.log('PASS',compatible?'compatible':'workspace',locale,width,demo?'demo':'ordinary');
 }finally{
  await context.close();
 }
}

const browser=await chromium.launch({executablePath:process.env.CHROMIUM_PATH});
try{
 for(const [locale,...labels] of languages){
  for(const width of [390,1440])await check(browser,{locale,width,demo:true,compatible:false,labels});
 }
 const [locale,...labels]=languages[1];
 await check(browser,{locale,width:390,demo:false,compatible:false,labels});
 const fixturePin='0123456789abcdef0123456789abcdef01234567';
 for(const [locale,...labels] of languages){
  for(const demo of [true,false]){
   const compatiblePin=demo?fixturePin:'';
   await check(browser,{locale,width:390,demo,compatible:true,labels,compatiblePin});
  }
 }
}finally{
 await browser.close();
}
