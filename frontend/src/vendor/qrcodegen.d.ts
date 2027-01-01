interface EncodedQr{size:number;getModule(x:number,y:number):boolean}
declare const qr:{QrCode:{Ecc:{MEDIUM:object};encodeText(text:string,ecc:object):EncodedQr}};
export default qr;
