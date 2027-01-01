import {lateChecks} from './late-checks.ts';
import {readBuyerInfo} from './additional-rails.ts';
import {beforeWallDeadline,sameTerms,type Observation,type Terms} from './invoice.ts';
import type {UTXOProgress} from './utxo.ts';

const path='/api/v1/pay/info';
const seenKey='huetixCheckoutTransferPreviouslySeen';
const sentKey='huetixCheckoutAlreadySentTONUSDT';
const heldKey='huetixCheckoutUsdcObservationHeld';
const expiredKey='huetixCheckoutExpiredTerms';
const terminalKey='huetixCheckoutTerminalTrade';
export type View = {
  terms?:Terms;
  state:Observation['state']|'unknown'|'held'|'lost'|'loading'|'unavailable';
  finalized?:boolean;
  cutoffPassed?:true; // A browser/previous-read safety latch, never a payment status.
  requestID?:string;
  statusUnavailable?:true; // A trusted HTTP refusal, not a lost connection or payment fact.
  pending?:boolean;
  sent?:boolean;
  utxo?:UTXOProgress;
};

export function checkoutID(location:Pick<Location,'protocol'|'origin'|'href'|'pathname'>) {
  const match=/^\/pay\/checkout\/([a-zA-Z0-9]{18})$/.exec(location.pathname);
  return match && location.protocol==='https:' &&
    location.href===location.origin+'/pay/checkout/'+match[1]?match[1]:null;
}

function noStore(header:string|null) {
  const tokens=header?.toLowerCase().split(',').map(s=>s.replace(/^[\t ]+|[\t ]+$/g,''));
  return !!tokens && tokens.includes('no-store') &&
    (tokens.length===1 || (tokens.length===2 && tokens.includes('private')));
}

// Same history entry only. The validated Terms include the exact trade ID,
// network, receiver, amounts, memo and cutoff. Never persist the input, and
// never treat a matching digest as proof of payment or permission to pay.
async function historyDigest(kind:'expired'|'terminal',saved:string) {
  const bytes=new TextEncoder().encode('huetix-checkout-'+kind+'-v1\x00'+saved);
  const digest=await globalThis.crypto.subtle.digest('SHA-256',bytes);
  return Array.from(new Uint8Array(digest),n=>n.toString(16).padStart(2,'0')).join('');
}

// One in-flight status-only POST per exact checkout. A retry cannot create an order.
// No body, request URL, monetary data or credentials go into browser storage or logs.
export function startBuyer(browser:Window,publish:(v:View)=>void) {
  const {document,location}=browser;
  const id=checkoutID(location), origin=location.origin;
  let stopped=false, final=false, conflict=false, expired=false, serverExpired=false;
  let terms:Terms|undefined, current:View={state:'loading'};
  let expiryScope:string|undefined, terminalScope:string|undefined, previouslyClosed=false;
  let poll:number|undefined, cutoff:number|undefined;
  let pending:AbortController|undefined;
  let withdrawal=0, gesture=0;
  let offline=browser.navigator?.onLine===false;
  const disconnected=()=>offline || browser.navigator?.onLine===false;
  const late=lateChecks(browser,()=>{void refresh()});
  function here() {return !stopped && id!==null && browser.location.origin===origin && checkoutID(browser.location)===id}
  function prior(key:string) {
    try{return here() && browser.history.state?.[key]===id}
    catch{return false}
  }
  let seen=prior(seenKey), held=false, sent=false;

  // USDT/TON only. A tab-local choice to hide instructions, not a payment
  // event. Resolve its exact route digest before the first payable render.
  function alreadySent(scope:string) {
    try { return browser.history.state?.[sentKey]===scope; }
    catch { return true; }
  }
  function remember(key:string,value:boolean) {
    try {
      if (!here() || value===prior(key)) return;
      const state={...browser.history.state};
      if (value) state[key]=id;
      else delete state[key];
      browser.history.replaceState(state,'');
    } catch { /* Keep the in-memory no-repeat guard. History is never evidence of payment. */ }
  }
  function expire() {
    if (expired) return;
    expired=true;
    try {
      if (expiryScope && here())
        browser.history.replaceState({...browser.history.state,[expiredKey]:expiryScope},'');
    } catch { /* A blocked history write cannot reopen this document. */ }
  }
  function show(v:View) {
    if (stopped) return;
    if (v.state!=='waiting' || v.sent || expired || v.cutoffPassed) withdrawal++;
    current=expired && v.terms && !v.cutoffPassed?{...v,cutoffPassed:true}:v;
    publish(current);
  }
  function cancel() {
    late.stop();
    browser.clearTimeout(poll);
    browser.clearTimeout(cutoff);
    pending?.abort();
    pending=undefined;
  }
  function invalid() {
    cancel();
    final=true;
    show({state:'unavailable'});
  }
  function schedule() {
    browser.clearTimeout(poll);
    if (final || stopped || !terms || document.hidden || disconnected()) return late.stop();
    // Keep the ordinary poll anchored to the first expiry, not the completion
    // of each additional read. A busy reader skips a slot instead of queuing.
    if (expired && current.state!=='confirming' && (terms.network==='ton' || terms.network==='tron'))
      return late.start(terms);
    late.stop();
    if (!pending) poll=browser.setTimeout(refresh,expired && current.state!=='confirming'?30000:5000);
  }
  function tick() {
    if (final || stopped || !terms) return;
    if (!here()) return invalid();
    browser.clearTimeout(cutoff);
    // Bitcoin and Litecoin close on a checked block, not their time estimate.
    if (terms.lastEligibleHeight!==undefined) return;
    const remaining=terms.deadline-Date.now();
    if (remaining>0 && !expired) {
      cutoff=browser.setTimeout(tick,Math.min(remaining,2147483647));
    } else if (!expired) {
      expire();
      // Withdrawal is local. A Waiting/Unknown response keeps its original
      // status until a same-invoice wire observation supplies another one.
      show({...current,terms});
      schedule();
    }
  }
  function fail(requestID?:string,statusUnavailable?:true) {
    if (!terms) show({state:'unavailable',requestID});
    else show({state:'lost',terms,requestID,statusUnavailable});
  }
  function accept(info:Observation) {
    if (terms && !sameTerms(terms,info.terms)) {
      // A changed receiver, network, profile, deadline or amount never reopens
      // the pay controls for this document, even if a later read reverts it.
      conflict=true;
      fail();
      return;
    }
    if (!terms) {
      held=info.terms.method==='usdc.erc20' && prior(heldKey);
      if (info.terms.sentScope) sent=alreadySent(info.terms.sentScope);
    }
    terms??=info.terms;
    if (info.state==='paid' || info.state==='cancelled') {
      final=true;
      try {
        if (terminalScope && !previouslyClosed && here())
          browser.history.replaceState({...browser.history.state,[terminalKey]:terminalScope},'');
      } catch { /* The current document is final even when history cannot be updated. */ }
      late.stop();
      browser.clearTimeout(cutoff);
      show({terms,state:info.state,...(info.utxo?{utxo:info.utxo}:{})});
      return;
    }
    if (conflict) return fail();
    serverExpired ||= info.serverExpired;
    if (serverExpired || !beforeWallDeadline(terms,Date.now())) expire();
    // A prior terminal reply can only suppress payment, not prove a status.
    // Keep reading until this exact invoice returns an authoritative terminal reply.
    if (previouslyClosed) {
      show({terms,state:'unknown'});
      tick();
      return;
    }
    if (info.utxo) {
      const {utxo}=info;
      const paused=utxo.issue==='source_unavailable' && utxo.confirmations===0 && !seen;
      // A health-only pause can recover on a fresh healthy read. A transfer
      // or reconciliation incident withdraws payment controls for this trade.
      if (utxo.confirmations>0 || (utxo.issue && utxo.issue!=='source_unavailable')) {
        seen=true;
        remember(seenKey,true);
      }
      const state=info.state==='confirming'?'confirming':expired?'expired':
        paused?'held':seen?'unknown':info.state;
      show({terms,state,utxo});
      return;
    }
    if (info.hold!==undefined && terms.method==='usdc.erc20') {
      held=info.hold;
      remember(heldKey,held);
    }
    // The USDC watch flag only accompanies Waiting. For status 3 the
    // server checks the current watch before emitting a fresh hint.
    // Keep the stored pause intact for any later Waiting without a flag.
    if (info.state==='confirming' && (!held || info.serverExpired)) {
      late.stop();
      seen=true;
      remember(seenKey,true);
      show({terms,state:'confirming',finalized:info.finalized});
    } else if (serverExpired) show({terms,state:'expired'});
    else {
      if (info.state==='unknown') {
        seen=true;
        remember(seenKey,true);
      }
      const state=held && terms.method==='usdc.erc20'?'held':seen?'unknown':'waiting';
      show(terms.sentScope && state==='waiting'?{terms,state,sent}:{terms,state});
    }
    tick();
  }
  async function refresh() {
    if (stopped || final || pending || document.hidden || disconnected()) return;
    if (!id || !here()) return invalid();
    browser.clearTimeout(poll);
    const controller=new AbortController();
    pending=controller;
    const timeout=browser.setTimeout(()=>controller.abort(),12000);
    const intended=origin+path;
    try {
      late.requested();
      const response=await browser.fetch(intended,{
        method:'POST',mode:'same-origin',credentials:'same-origin',
        redirect:'error',cache:'no-store',referrerPolicy:'no-referrer',
        headers:{'Content-Type':'application/json'},
        body:JSON.stringify({trade_id:id}),signal:controller.signal,
      });
      if (pending!==controller) return;
      if (!here()) return invalid();
      if (controller.signal.aborted || response.type!=='basic' || response.redirected!==false ||
          response.url!==intended) return fail();
      if (!noStore(response.headers.get('Cache-Control')) ||
          response.headers.get('Content-Type')?.split(';',1)[0].trim().toLowerCase()!=='application/json') return fail();
      if (response.status===503) {
        // Do not decode an untrusted refusal body as invoice facts.
        const ref=response.headers.get('X-Request-ID');
        return fail(ref && ref.length===32 && /^[0-9a-f]{32}$/.test(ref) && !/^0+$/.test(ref)?ref:undefined,true);
      }
      if (response.status!==200) return fail();
      const reply:unknown=await response.json();
      if (pending!==controller) return;
      if (!here()) return invalid();
      const observation=!controller.signal.aborted && await readBuyerInfo(reply,id);
      // Both the TRON checksum and local TON scope are asynchronous.
      if (pending!==controller) return;
      if (!here()) return invalid();
      if (controller.signal.aborted || !observation) return fail();
      if (!terms) {
        // Expiry belongs to the original terms. A terminal read closes the
        // entire trade even if a stale response later changes the receiver.
        const ended=observation.state==='paid' || observation.state==='cancelled';
        const [scope,guard]=await Promise.all([
          ended?undefined:historyDigest('expired',JSON.stringify(observation.terms,Object.keys(observation.terms).sort())),
          historyDigest('terminal',id).catch(()=>undefined),
        ]);
        if (pending!==controller) return;
        if (!here()) return invalid();
        if (controller.signal.aborted || (!ended && !guard)) return fail();
        expiryScope=scope;
        terminalScope=guard;
        try {
          const state=browser.history.state;
          expired ||= !!scope && state?.[expiredKey]===scope;
          previouslyClosed=!!guard && state?.[terminalKey]===guard;
        } catch { /* There is no readable history for this entry. */ }
      }
      if (disconnected()) return fail();
      accept(observation);
    } catch {
      if (pending===controller) here()?fail():invalid();
    } finally {
      browser.clearTimeout(timeout);
      if (pending===controller) {
        pending=undefined;
        schedule();
      }
    }
  }
  function suspend() {
    cancel();
    if (!final && terms) show({terms,state:'lost'});
  }
  function disconnectedEvent() {
    offline=true;
    cancel();
    if (!final && here()) fail();
  }
  function connectedEvent() {
    offline=false;
    resume();
  }
  function resume() {
    if (!here()) return invalid();
    if (document.hidden) return suspend();
    tick();
    void refresh();
  }
  function returned(event:PageTransitionEvent) {
    if (event.persisted) resume();
  }
  function changed() {
    if (!here()) invalid();
  }
  function active(expected:Terms) {
    if (!here() || document.hidden || disconnected() || terms!==expected || current.state!=='waiting' || seen || expired ||
        conflict || final) return false;
    tick();
    return !expired;
  }
  function canCopy(expected:Terms) {
    return !sent && active(expected);
  }
  function beginCopy(expected:Terms) {
    if (!canCopy(expected)) return undefined;
    const version=withdrawal, attempt=++gesture;
    // Native clipboard writes already dispatched cannot be cancelled. Only
    // completion feedback is allowed through this current-invoice lease.
    return ()=>version===withdrawal && attempt===gesture && here() && !document.hidden &&
      !disconnected() && terms===expected && current.state==='waiting' && !seen && !sent &&
      !expired && !conflict && !final && beforeWallDeadline(expected,Date.now());
  }
  function setSent(expected:Terms,value:boolean) {
    if (!expected.sentScope || expected.method!=='usdt.ton' || value===sent || !active(expected)) return;
    sent=value;
    try {
      const state={...browser.history.state};
      if (sent) state[sentKey]=expected.sentScope;
      else if (state[sentKey]===expected.sentScope) delete state[sentKey];
      browser.history.replaceState(state,'');
    } catch { /* The in-page choice applies even without history access. */ }
    show({...current,sent});
  }
  function retry() {
    if (final || stopped || pending || !here() || disconnected()) return;
    show({...current,pending:true});
    void refresh();
  }
  function close() {
    stopped=true;
    cancel();
    document.removeEventListener('visibilitychange',resume);
    browser.removeEventListener('pagehide',suspend);
    browser.removeEventListener('offline',disconnectedEvent);
    browser.removeEventListener('online',connectedEvent);
    browser.removeEventListener('pageshow',returned);
    browser.removeEventListener('popstate',changed);
    browser.removeEventListener('hashchange',changed);
  }
  document.addEventListener('visibilitychange',resume);
  browser.addEventListener('pagehide',suspend);
  browser.addEventListener('offline',disconnectedEvent);
  browser.addEventListener('online',connectedEvent);
  browser.addEventListener('pageshow',returned);
  browser.addEventListener('popstate',changed);
  browser.addEventListener('hashchange',changed);
  if (!id) invalid();
  else if (disconnected()) fail();
  else void refresh();
  return {close,retry,canCopy,beginCopy,setSent};
}
