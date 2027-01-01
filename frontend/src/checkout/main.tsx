import '../product-version';
import '../design.css';
import './equivalents.css';
import {useState} from 'react';
import {createRoot} from 'react-dom/client';
import {CSPProvider} from '@base-ui/react/csp-provider';
import {BuyerCheckout} from './buyer-checkout';
import {BuyerPayLink,payLinkID} from './buyer-paylink';
import {checkoutID} from './reader';

const root=document.getElementById('root');
const markers=document.body.dataset;
const offerID=payLinkID(window.location);
function BuyerRoute(){
 const [issued,setIssued]=useState(false);
 if(offerID&&!issued)return <BuyerPayLink id={offerID} onOpenAmount={path=>{
  // The server fixed this link. Replace the entry so Back cannot resubmit it.
  // Only the normal checkout reader at the exact new URL can enable payment.
  try{window.history.replaceState({},'',path)}
  catch{window.location.replace(path);return}
  setIssued(true);
 }}/>;
 return <BuyerCheckout openAmount={issued}/>;
}

if (root && markers.checkoutUi==='huetix-v1' && markers.checkoutProfile==='gateway' &&
    markers.checkoutTradeBinding==='exact-v2' && (offerID||checkoutID(window.location)) &&
    !('bitcoinCheckout' in markers) && !('litecoinCheckout' in markers)) {
  createRoot(root).render(<CSPProvider disableStyleElements><BuyerRoute/></CSPProvider>);
}
