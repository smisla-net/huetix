import {memo} from 'react';
import qr from '../vendor/qrcodegen.js';

// The QR matrix uses a four-module quiet zone. Local SVG nodes
// avoid injecting strings or requiring data: in img-src.
export const InvoiceQr=memo(function InvoiceQr({payload}:{payload:string}){
 const code=qr.QrCode.encodeText(payload,qr.QrCode.Ecc.MEDIUM);
 const pixels:string[]=[];
 for(let y=0;y<code.size;y++)for(let x=0;x<code.size;x++){
  if(code.getModule(x,y))pixels.push('M'+(x+4)+' '+(y+4)+'h1v1h-1z');
 }
 const dimension=code.size+8;
 return <svg aria-hidden="true" width={220} height={220} viewBox={'0 0 '+dimension+' '+dimension} shapeRendering="crispEdges">
  <rect width="100%" height="100%" fill="white"/>
  <path d={pixels.join('')} fill="black"/>
 </svg>;
});
