// Close the normal build output before it can be embedded in an opted-in image.
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { lstatSync,readdirSync,readFileSync,writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
const root=fileURLToPath(new URL('../dist-buyer/', import.meta.url));
const prefix='/checkout/official/assets/ui/assets/';
const sha=b=>createHash('sha256').update(b).digest('hex');
const read=(path,max)=>{
  const file=root+path, stat=lstatSync(file);
  assert.ok(stat.isFile()&&stat.size>0&&stat.size<=max);
  const bytes=readFileSync(file);assert.equal(bytes.length,stat.size);return bytes;
};
assert.deepEqual(readdirSync(root).sort(),['assets','buyer-checkout.html']);
assert.ok(lstatSync(root+'assets').isDirectory());
const original=read('buyer-checkout.html',8192),markup=original.toString('utf8');
const names=readdirSync(root+'assets').sort();
assert.ok(names.length>=2&&names.length<=32);
for(const kind of ['.js','.css']){
 const entries=names.filter(k=>k.endsWith(kind));
 assert.equal(entries.length,1);
 assert.ok(markup.includes((kind==='.js'?'src':'href')+'="'+prefix+entries[0]+'"'));
}
assert.ok(markup.includes('<div id="root"></div>'));
// Build-only admission: add capability attributes to the real body only if
// the sole compiled JS includes each independently runtime-used marker once.
// The final HTML (not the pre-marker template) is hashed into the seal.
const capabilities=[
 ['data-checkout-support-client','web-v1','huetix-buyer-web-chat-v1'],
 ['data-checkout-support-lifecycle-client','v3','huetix-buyer-web-chat-lifecycle-v3'],
];
const javascript=read('assets/'+names.find(name=>name.endsWith('.js')),1048576).toString('utf8');
for(const [key,,marker] of capabilities){
 assert.equal(markup.includes(key),false);
 assert.equal(javascript.split(marker).length,2);
}
const bodyTags=markup.match(/<body(?:\s[^>]*|)>/gu);
assert.equal(bodyTags?.length,1);
const tag=bodyTags[0];
assert.ok(tag.includes(' data-checkout-ui="huetix-v1"')&&tag.includes(' data-checkout-profile="gateway"'));
const attrs=capabilities.map(([key,value])=>' '+key+'="'+value+'"').join('');
const projection=markup.replace(tag,()=>tag.slice(0,-1)+attrs+'>');
const html=Buffer.from(projection,'utf8');
assert.ok(html.length>0&&html.length<=8192);
const assets=names.map(name=>{
 assert.match(name,/^[A-Za-z0-9][A-Za-z0-9_-]{0,95}-[A-Za-z0-9_-]{8}\.(css|js|svg|woff2)$/u);
 return {name,sha256:sha(read('assets/'+name,1048576))};
});
const out={schema:'huetix-buyer-v1',html_sha256:sha(html),assets};
writeFileSync(root+'buyer-checkout.html',html,{flag:'r+'});
assert.ok(read('buyer-checkout.html',8192).equals(html));
writeFileSync(root+'manifest.json',JSON.stringify(out,null,2)+'\n',{flag:'wx'});
console.log('Sealed Huetix buyer output: one HTML, '+assets.length+' public static assets.');
