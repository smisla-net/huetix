import type {Terms} from './invoice.ts';

type Run={
  quote:Terms;
  start:number;
  base?:number;
  extra?:number;
};
const period=30000;

// One budget per validated trade; never reset it on refresh, tab resume,
// or a later confirming -> expired transition. This scheduler knows no URL,
// credentials or order mutator. All reads use the original serial reader.
export function lateChecks(browser:Window,read:()=>void) {
  let live:Run|undefined;
  let tonUsed=0, tronSlot=0, lastTronRead=-Infinity;

  function stop() {
    const old=live;
    live=undefined; // Also invalidate any callbacks the browser has already queued.
    if (old?.base!==undefined) browser.clearInterval(old.base);
    if (old?.extra!==undefined) browser.clearTimeout(old.extra);
  }

  function ton(run:Run) {
    const age=Date.now()-run.quote.deadline;
    if (live!==run || tonUsed>=5 || age<0 || age+5000>=period) return;
    const timer=browser.setTimeout(()=>{
      if (live!==run || run.extra!==timer) return;
      run.extra=undefined;
      const elapsed=Date.now()-run.quote.deadline;
      if (elapsed<0 || elapsed>=period) return;
      tonUsed++;
      read();
      ton(run);
    },5000);
    run.extra=timer;
  }

  function tron(run:Run) {
    const deadline=run.quote.deadline, now=Date.now();
    if (live!==run || run.extra!==undefined || now<deadline) return;
    // Four absolute instants, not four retries after opening the page. Leave
    // a full second on either side of the regular poll, also after suspension.
    while (tronSlot<4) {
      const due=deadline+15000+period*tronSlot++;
      const phase=(due-run.start)%period;
      if (due<=now || phase<1000 || phase>period-1000) continue;
      const timer=browser.setTimeout(()=>{
        if (live!==run || run.extra!==timer) return;
        run.extra=undefined;
        const fired=Date.now(), late=fired-due, phase=(fired-run.start)%period;
        if (late>=0 && late<1000 && phase>=1000 && phase<=period-1000 && fired-lastTronRead>=1000) read();
        tron(run);
      },due-now);
      run.extra=timer;
      return;
    }
  }

  function start(quote:Terms) {
    if (live?.quote===quote) return;
    stop();
    if (quote.network!=='ton' && quote.network!=='tron') return;
    const run:Run={quote,start:Date.now()};
    live=run;
    run.base=browser.setInterval(()=>{
      if (live!==run) return;
      read();
      // The server may already report Expired while this clock is behind.
      if (quote.network==='tron') tron(run);
    },period);
    if (quote.network==='ton') ton(run);
    else tron(run);
  }
  function requested() {
    if (live?.quote.network==='tron') lastTronRead=Date.now();
  }
  return {start,stop,requested};
}
