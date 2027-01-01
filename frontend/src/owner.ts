import { hasOwnerNoStore } from "./owner-no-store.ts";
import {defaultInvoiceMethod, invoiceCreateFields, invoiceIntent, isInvoiceMethod, paymentFailure, sameInvoiceTerms,
  savedInvoice, type CreateInvoiceResult, type InvoiceMethod} from "./ordinary-invoice-wire.ts";
import { createOwnerSupportRead } from "./owner-support-read.ts";
import { readGatewayWire } from "./gateway/orders.ts";
import { parsePublicReleases, publicReleasesPath, type PublicReleasesLease } from "./gateway/public-releases.ts";
import { installationUpdateStatusAccept, parseInstallationUpdateStatus, type InstallationUpdateStatusLease } from "./gateway/update-status.ts";
import { checkoutAnalyticsSuffix, readCheckoutAnalytics, readCheckoutAnalyticsCSV, type AnalyticsRange } from "./gateway/checkout-analytics-report.ts";
import { closedWeeks, readAudience } from "./gateway/audience.ts";
import { countryPath, readCountry, type Selection as CountrySelection } from "./gateway/country-report.ts";
import { originalCurrencyReportSuffix, readOriginalCurrencyReport, readOriginalCurrencyCSV } from "./gateway/original-currency-report.ts";
import { nativeReportSuffix, readNativeReport, readNativeReportCSV, type FinancialReportLease } from "./financial-report-wire.ts";
import {explorerReference, type ReferenceKind} from './explorers.ts';
// Rendering adapter for the ordinary owner-cookie surface only. Domain validation,
// generation/expiry, project admission and history decoding stay in the stock client.
import { ownerPaymentCheckoutOrigin } from "./api/modules/project/owner-payment-contract.ts";
import { OwnerCookieSession, type DirectoryView, type OwnerView } from "./owner-cookie/session.ts";
import { OwnerFailure, ownerTransport, profile, type OwnerSession, type OwnerSessionTransport } from "./owner-cookie/transport.ts";
import { canReadBSCWebhookEvidence, createOwnerOrders, orderUTXO, validOrderCursor, type OrderRequest, type OrderDetail } from "./gateway/orders.ts";
import { sameUTXOInvoice, type UTXOInvoiceTerms } from "./gateway/bitcoin-wire.ts";
import { isUTXOMethod } from "./gateway/utxo-method.ts";
import {createTelegramSettings} from "./gateway/telegram-settings.ts";
import { isTelegramDeliveryEvent, readTelegramOrderDelivery, type TelegramDeliveryEvent } from "./gateway/telegram-delivery.ts";
import { decodeReviewList, reviewListSuffix, type ReviewListRail, type ReviewRail } from "./owner-cookie/owner-payment-review.ts";
import { ProjectAPIError, type NetworkSourceLease } from "./owner-cookie/project-api.ts";
import { originalCheckout, shareableOriginalOrder, type OriginalCurrencyOrder } from "./owner-cookie/original-currency-history.ts";

export type CheckoutLinkAccess = Readonly<{ current(): boolean; read(signal: AbortSignal): Promise<string | undefined> }>;
export type OrderLinkAccess = CheckoutLinkAccess & Readonly<{ watchDeadline(signal: AbortSignal, withdraw: () => void): void }>;

// Use a link only at an intentional action, never from a cached href. The
// original stock client's opaque order receipt remains the only authority.
export async function withCurrentCheckoutHref(
  access: CheckoutLinkAccess,
  signal: AbortSignal, selected: () => boolean, apply: (href: string) => void | Promise<void>
): Promise<boolean> {
  const current = () => !signal.aborted && selected() && access.current();
  if (!current()) return false;
  const href = await access.read(signal);
  if (!href || !current()) return false;
  await apply(href);
  return true;
}

// WebKit requires the actual write to begin in the activation turn, but
// clipboard data is not authorized until the fresh stock check completes.
export async function copyCurrentCheckoutHref(
  access: CheckoutLinkAccess, signal: AbortSignal, selected: () => boolean,
  clipboard: Pick<Clipboard, "write" | "writeText"> | undefined, Item: typeof ClipboardItem | undefined
): Promise<boolean> {
  const current = () => !signal.aborted && selected() && access.current();
  if (!current() || !clipboard) return false;
  if (!Item || typeof clipboard.write !== "function") {
    if (typeof clipboard.writeText !== "function") return false;
    return withCurrentCheckoutHref(access, signal, selected, href => clipboard.writeText(href));
  }

  let withdrawn = false, unavailable = false, supplied = false;
  const payload = Promise.resolve().then(async () => {
    let text: Blob | undefined;
    const ok = await withCurrentCheckoutHref(access, signal, () => !withdrawn && selected(),
      href => { text = new Blob([href], { type: "text/plain" }); });
    if (!ok || !text || withdrawn || !current()) {
      unavailable = true;
      throw new Error("Checkout link unavailable");
    }
    supplied = true;
    return text;
  });
  // The browser may deny write without consuming the representation.
  void payload.catch(() => undefined);
  try {
    await clipboard.write([new Item({ "text/plain": payload })]);
    return supplied && current();
  } catch (error) {
    if (unavailable || !current()) return false;
    // Never issue a writeText retry after a denied or failed deferred write.
    throw error;
  } finally {
    withdrawn = true;
  }
}

export type OwnerSessionView =
  | Readonly<{ kind: "checking" | "unavailable" }>
  | Readonly<{ kind: "anonymous"; problem?: "invalid" | "expired" }>
  | Readonly<{ kind: "authenticated"; directory: DirectoryView; canSetupProjects: true; canCreatePayment?: true }>;

type Surface = Readonly<{ href: string; marker?: string }>;
type Options = Readonly<{
  // The owner-only HTML uses its own HTTPS origin. Never derive it from
  // a query parameter, browser storage, buyer link, or request payload.
  ownerOrigin: string;
  fetcher?: typeof fetch;
  clock?: () => number;
  readSurface?: () => Surface | undefined;
}>;
export const financialReportHash = "#/projects/report";
export const overviewHash = "#/overview";
export const orderReviewHash = "#/orders/review";
export const projectCasesHash = "#/projects/cases";
export const createInvoiceHash="#/orders/create";
export const projectHomeHash="#/projects";
const ownerHashes = new Set(["", "#/inbox", overviewHash, orderReviewHash, projectCasesHash, "#/orders", "#/settings", financialReportHash,createInvoiceHash,projectHomeHash]);
export function orderFromHash(hash:string){
  const match=/^#\/orders\/(prj_[a-f0-9]{32})\/([a-zA-Z0-9]{18})$/.exec(hash);
  return match?{projectID:match[1],tradeID:match[2]}:undefined;
}
export function invoiceOnlyCheckout(){
  return typeof document!=='undefined'&&!!document.querySelector('meta[name="huetix-checkout"][content="invoice-only"]');
}
const markerSelector = 'meta[name="huetix-owner-profile"]';

function browserSurface(): Surface | undefined {
  if (typeof window === "undefined" || typeof document === "undefined") return;
  const markers = document.querySelectorAll(markerSelector);
  return { href: window.location.href, marker: markers.length === 1 ? markers[0].getAttribute("content") ?? undefined : undefined };
}

function ownerSurface(read: () => Surface | undefined, origin: string | undefined): boolean {
  if (!origin) return false;
  try {
    const surface = read();
    if (surface?.marker !== profile) return false;
    const url = new URL(surface.href);
    return url.href === surface.href && url.origin === origin && !url.username && !url.password &&
      url.pathname === "/login" && !url.search && (ownerHashes.has(url.hash) || !!orderFromHash(url.hash)) &&
      surface.href === origin + "/login" + url.hash;
  } catch { return false; }
}

function closed() { return new OwnerFailure("unavailable"); }

export function demoOwnerPage() {
  return typeof document!=="undefined"&&!!document.querySelector('meta[name="huetix-demo"][content="owner"]');
}

export function ordinaryOwnerPage() {
  return window.isSecureContext && window.location.protocol === "https:" &&
    !window.location.port && ownerSurface(browserSurface, ownerPaymentCheckoutOrigin(window.location.origin));
}

export function createOwner(options: Options) {
  const configured = ownerPaymentCheckoutOrigin(options.ownerOrigin);
  const origin = configured && !new URL(configured).port ? configured : undefined;
  const readSurface = options.readSurface ?? browserSurface;
  const fetcher: typeof fetch = options.fetcher ?? ((...args) => fetch(...args));
  const clock = options.clock ?? Date.now;
  let disposed = false;
  let accessRevoked = false;
  let factorPending = false;
  let factorInFlight = false;
  // Once a captured lease observes a disallowed surface, it can never revive
  // when navigating back. Only an explicit restore can start a new session.
  const admitted = () => {
    if (disposed || accessRevoked) return false;
    if (ownerSurface(readSurface, origin)) return true;
    accessRevoked = true;
    return false;
  };
  const ownerFetch: typeof fetch = async (input, init) => {
    if (!admitted() || typeof input !== "string" || !input.startsWith("/") || input.startsWith("//") ||
        init?.mode !== "same-origin" || init.credentials !== "same-origin" || init.redirect !== "error" ||
        init.signal?.aborted) throw closed();
    const response = await fetcher(input, init);
    if (!admitted() || init.signal?.aborted || response.type !== "basic" ||
        response.redirected || response.url !== origin + input) throw closed();
    if (input === "/api/auth/login" && init.method === "POST" &&
        response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase() === "application/json") {
      if (response.status === 429 && !factorInFlight) limited = true;
      if (!factorInFlight && response.status === 403 && response.headers.get("X-Huetix-Auth") === "factor-required") {
        factorPending = true;
        // Retain the anonymous shell while the password-only attempt ends.
        throw new OwnerFailure("invalid");
      }
    }
    return response;
  };
  const raw = ownerTransport(ownerFetch, clock, origin, true);
  let view: OwnerSessionView = { kind: "checking" };
  const getSnapshot = () => view;
  let limited = false;
  const listeners = new Set<() => void>();
  // Assigned only by the original verified session's directory request. A
  // later /info used for confirmation never replaces the captured authority.
  let proof: OwnerSession | undefined;
  let directory: Extract<DirectoryView, { kind: "ready" }> | undefined;

  function snapshot(auth: OwnerSession | null): OwnerSession | null {
    if (!admitted() || (auth !== null && auth.projectSetupCapability?.ownerOrigin !== origin)) throw closed();
    return auth;
  }

  const transport: OwnerSessionTransport = {
    async info(signal) {
      if (!admitted() || signal.aborted) throw closed();
      return snapshot(await raw.info(signal));
    },
    async login(username, password, signal) {
      if (!admitted() || signal.aborted) throw closed();
      return snapshot(await raw.login(username, password, signal))!;
    },
    logout(auth, signal) {
      if (!admitted() || signal.aborted || auth.projectSetupCapability?.ownerOrigin !== origin) throw closed();
      return raw.logout(auth, signal);
    },
    projects(auth, signal) {
      if (!admitted() || signal.aborted || auth.projectSetupCapability?.ownerOrigin !== origin) throw closed();
      proof = auth;
      return raw.projects(auth, signal);
    }
  };

  const core = new OwnerCookieSession(transport, (next: OwnerView) => {
    directory = undefined;
    if (next.kind === "authenticated" && next.canSetupProjects) {
      if (next.directory.kind === "ready") directory = next.directory;
      const shown = directory
        ? Object.freeze({ ...directory, items: Object.freeze(directory.items.map(item => Object.freeze({ ...item }))) })
        : Object.freeze({ ...next.directory });
      view = Object.freeze({ kind: "authenticated", directory: shown, canSetupProjects: true,
        ...(next.canCreatePayment ? { canCreatePayment: true } as const : {}) });
    } else {
      proof = undefined;
      view = next.kind === "anonymous" ? Object.freeze({ ...next }) :
        Object.freeze({ kind: next.kind === "checking" && !disposed ? "checking" : "unavailable" });
    }
    listeners.forEach(listener => listener());
  }, admitted, clock);

  function refreshBoundary(): boolean {
    if (admitted()) return true;
    core.pause(true);
    return false;
  }

  // Only the active Projects screen may use this session's setup operations.
  // Never hand the component an arbitrary request function or the CSRF token.
  function projectSettings(projectID: string | null) {
    const original = proof, selected = directory;
    const current = () => admitted() && !!original && original === proof && selected === directory &&
      selected?.selected === projectID && readSurface()?.href === origin + "/login" + projectHomeHash;
    if (!current() || (projectID && !selected?.items.some(p => p.id === projectID && p.state === "active"))) return;
    const setup = core.projectSetupLease(async (path, init) => {
      if (!current()) throw closed();
      const response = await ownerFetch(path, init);
      if (!current()) throw closed();
      return response;
    });
    if (!setup?.networkSources || !setup.saveNetworkSource || !setup.checkNetworkSource) return;
    return Object.freeze({
      projectID, current: () => current() && setup.current(),
      create: setup.create, selectCreated: setup.selectCreated,
      address: setup.address, setAddress: setup.setAddress, bscObservation: setup.bscObservation,
      bscSettings: setup.bscSettings, setBSCSettings: setup.setBSCSettings,
      checkoutAnalytics: setup.checkoutAnalytics,
      async confirmAnalyticsExport(signal: AbortSignal) {
        if (!projectID || !current() || !setup.current() || signal.aborted) return false;
        const access = projectReadAccess(projectID, projectHomeHash);
        if (!access || !await access.confirmExport(signal)) return false;
        return current() && setup.current() && access.current() && !signal.aborted;
      },
      networkSources: setup.networkSources, saveNetworkSource: setup.saveNetworkSource, checkNetworkSource: setup.checkNetworkSource,
      bscUSDC: setup.bscUSDC, setBSCUSDC: setup.setBSCUSDC,
      automaticReceiver: setup.automaticReceiver, setAutomaticReceiver: setup.setAutomaticReceiver,
      tonReadiness: setup.tonReadiness, tonUSDTReadiness: setup.tonUSDTReadiness, setTONAddress: setup.setTONAddress,
      tronReadiness: setup.tronReadiness, setTRONAddress: setup.setTRONAddress,
      ethereumReadiness: setup.ethereumReadiness, setEthereumAddress: setup.setEthereumAddress,
      callback: setup.callback, saveCallback: setup.saveCallback, credentials: setup.credentials,
      issue: setup.issue, revoke: setup.revoke,
    });
  }

  function networkSettings(): NetworkSourceLease | undefined {
    const original = proof;
    const settingsPage = () => readSurface()?.href === origin + "/login#/settings";
    if (!refreshBoundary() || !original || !settingsPage()) return;
    let withdrawn = false;
    const activePage = () => {
      if (!admitted() || proof !== original || !settingsPage()) withdrawn = true;
      return !withdrawn;
    };
    const setup = core.projectSetupLease(async (path, init) => {
      if (!activePage()) throw closed();
      const response = await ownerFetch(path, init);
      if (!activePage()) throw closed();
      return response;
    });
    if (!setup) return;
    const { networkSources, saveNetworkSource, checkNetworkSource, coreSource, saveCoreSource, checkCoreSource } = setup;
    if (!networkSources || !saveNetworkSource || !checkNetworkSource || !coreSource || !saveCoreSource || !checkCoreSource) return;
    const current = () => activePage() && setup.current();
    const requireCurrent = () => { if (!current()) throw new ProjectAPIError("denied"); };
    const sources: NetworkSourceLease = {
      current,
      async coreSource(network, signal) {
        requireCurrent();
        return coreSource(network, signal);
      },
      async saveCoreSource(network, change, signal) {
        requireCurrent();
        return saveCoreSource(network, change, signal);
      },
      async checkCoreSource(network, revision, target, endpoint, signal) {
        requireCurrent();
        return checkCoreSource(network, revision, target, endpoint, signal);
      },
      async networkSources(signal) {
        requireCurrent();
        return networkSources(signal);
      },
      async saveNetworkSource(network, revision, value, signal) {
        requireCurrent();
        return saveNetworkSource(network, revision, value, signal);
      },
      async checkNetworkSource(network, signal) {
        requireCurrent();
        return checkNetworkSource(network, signal);
      },
    };
    return Object.freeze(sources);
  }

  // History is read-only: the lease accepts no caller-provided URL, project, asset or verb.
  // Every request is tied to the original generation and its exact project selection.
  function orders(reviewCurrent?: () => boolean) {
    if (!refreshBoundary()) return;
    const scope = core.paymentLease(), original = proof, selection = directory, projectID = selection?.selected;
    const checkoutOrigin = original?.paymentCapability?.checkoutOrigin;
    if (!scope || !original || !selection || !projectID || !checkoutOrigin || checkoutOrigin === origin ||
        original.paymentCapability?.ownerOrigin !== origin || !scope.current()) return;
    const active = selection.items.some(item => item.id === projectID && item.state === "active");
    const current = () => proof === original && directory === selection && scope.current() && (reviewCurrent?.() ?? true);
    const confirm = async (signal: AbortSignal): Promise<boolean> => {
      if (!current() || signal.aborted) return false;
      try { return await scope.confirm(signal) && current() && !signal.aborted; }
      catch { return false; }
    };
    if (!active) return;
    type Read = OrderRequest | { kind: "telegram"; tradeID: string; event: TelegramDeliveryEvent };
    const lease = {
      projectID, checkoutOrigin, current, confirm,
      async request(op: Read, signal: AbortSignal): Promise<Response> {
        if (!current() || signal.aborted) throw closed();
        const root = "/api/admin/projects/" + projectID;
        let path = root + "/orders";
        if (op.kind === "list" && op.limit === 6) {
          const query = new URLSearchParams({limit: String(op.limit)});
          if (op.cursor !== undefined) {
            if (!validOrderCursor(projectID, op.cursor)) throw closed();
            query.set("cursor", op.cursor);
          }
          path += "?" + query;
        } else if (op.kind === "detail" && op.tradeID.length === 18 && /^[A-Za-z0-9]+$/.test(op.tradeID)) {
          path += "/" + op.tradeID;
        } else if (op.kind === "diagnostics" && op.tradeID.length === 18 && /^[A-Za-z0-9]+$/.test(op.tradeID)) {
          path += "/" + op.tradeID + "/diagnostics";
        } else if (op.kind === "evidence" && reviewCurrent) {
          path = root + "/order-evidence?" + new URLSearchParams({ external_order_id: op.externalOrderID });
        } else if (op.kind === "telegram" && op.tradeID.length === 18 && /^[A-Za-z0-9]+$/.test(op.tradeID) &&
                   isTelegramDeliveryEvent(op.event)) {
          path = root + "/telegram-delivery/" + op.tradeID + "/" + op.event;
        } else throw closed();
        const controller = new AbortController();
        const stop = () => controller.abort();
        signal.addEventListener("abort", stop, { once: true });
        const deadline = setTimeout(stop, 24_000);
        const live = () => !controller.signal.aborted && !signal.aborted && current();
        try {
          if (!await confirm(controller.signal) || !live()) throw closed();
          const response = await ownerFetch(path, {
            method: "GET", headers: { Accept: "application/json", "X-Huetix-CSRF": original.csrf },
            signal: controller.signal, mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store"
          });
          const media = response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase();
          // Like the stock project scope, allow an unmounted optional reader's
          // 404 through to readTelegramOrderDelivery, which discards its body.
          const absent = op.kind === "telegram" && response.status === 404;
          if (!live() || (!absent && media !== "application/json") || !await confirm(controller.signal) || !live()) {
            void response.body?.cancel().catch(() => undefined);
            throw closed();
          }
          return response;
        } finally {
          clearTimeout(deadline);
          signal.removeEventListener("abort", stop);
        }
      }
    };
    const client = createOwnerOrders(lease);
    return {
      client,
      delivery(tradeID: string, event: TelegramDeliveryEvent, signal: AbortSignal) {
        return readTelegramOrderDelivery({
          current, confirm,
          request: (selected, abort) => lease.request({ kind: "telegram", tradeID, event: selected }, abort)
        }, event, signal);
      }
    };
  }


  const sameAuthority = (original: OwnerSession, observed: OwnerSession | null) =>
    observed?.csrf === original.csrf && observed.expiresAt === original.expiresAt &&
    observed.projectSetupCapability?.ownerOrigin === original.projectSetupCapability?.ownerOrigin &&
    observed.paymentCapability?.ownerOrigin === original.paymentCapability?.ownerOrigin &&
    observed.paymentCapability?.checkoutOrigin === original.paymentCapability?.checkoutOrigin;

  // Reporting endpoints share one admission slot. A single tab must not
  // compete with itself for current, comparison and activity snapshots.
  let reportTail: Promise<void> | undefined;
  function serialReport<T>(start: () => Promise<T>): Promise<T> {
    const result = reportTail ? reportTail.then(start) : start();
    const tail = result.then(() => {}, () => {});
    reportTail = tail;
    void tail.then(() => { if (reportTail === tail) reportTail = undefined; });
    return result;
  }

  async function scopedOwnerRead<T>(
    path: string, accept: string, original: OwnerSession, current: () => boolean,
    confirm: (signal: AbortSignal) => Promise<boolean>, caller: AbortSignal,
    decode: (response: Response, signal: AbortSignal) => Promise<T>, method: "GET" | "POST" = "GET"
  ): Promise<T> {
    if (!current() || caller.aborted) throw closed();
    const controller = new AbortController();
    const stop = () => controller.abort();
    caller.addEventListener("abort", stop, { once: true });
    const timeout = setTimeout(stop, 12_000), signal = controller.signal;
    const live = () => !caller.aborted && !signal.aborted && current();
    try {
      if (!await confirm(signal) || !live()) throw closed();
      const response = await ownerFetch(path, {
        method, headers: { Accept: accept, "X-Huetix-CSRF": original.csrf },
        mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store", signal,
      });
      if (!live()) { void response.body?.cancel().catch(() => undefined); throw closed(); }
      const value = await decode(response, signal);
      if (!live() || !await confirm(signal) || !live()) throw closed();
      return value;
    } finally {
      clearTimeout(timeout);
      caller.removeEventListener("abort", stop);
    }
  }

  function installationUpdateStatusLease(): InstallationUpdateStatusLease | undefined {
    const original = proof;
    if (!refreshBoundary() || !original) return;
    const current = () => admitted() && proof === original && view.kind === "authenticated" && clock() < original.expiresAt;
    if (!current()) return;
    const confirm = async (signal: AbortSignal) =>
      current() && !signal.aborted && sameAuthority(original, await transport.info(signal)) && current() && !signal.aborted;
    return Object.freeze({ current, async read(signal: AbortSignal) {
      return scopedOwnerRead("/api/admin/update-status", installationUpdateStatusAccept, original, current, confirm, signal, async (response, body) => {
        if (response.status !== 200 || !hasOwnerNoStore(response.headers.get("cache-control")) ||
            !response.headers.get("vary")?.split(",").some(v => v.trim().toLowerCase() === "accept")) throw closed();
        const wire = await readGatewayWire(response, body, 12_288);
        if (!wire || typeof wire !== "object" || Array.isArray(wire) ||
            Object.keys(wire).length !== 2 || !Object.hasOwn(wire, "code") ||
            !Object.hasOwn(wire, "data") || (wire as {code:unknown}).code !== 200) throw closed();
        const data = parseInstallationUpdateStatus((wire as {data:unknown}).data, clock());
        if (!data) throw closed();
        return data;
      });
    } });
  }


  function publicReleasesLease(): PublicReleasesLease | undefined {
    const original = proof;
    const current = () => admitted() && proof === original && view.kind === "authenticated" &&
      !!original && clock() < original.expiresAt && readSurface()?.href === origin + "/login#/settings";
    if (!refreshBoundary() || !original || !current()) return;
    const confirm = async (signal: AbortSignal) =>
      current() && !signal.aborted && sameAuthority(original, await transport.info(signal)) && current() && !signal.aborted;
    return Object.freeze({ current, read(refresh: boolean, signal: AbortSignal) {
      return scopedOwnerRead(publicReleasesPath + (refresh ? "/refresh" : ""), "application/json",
        original, current, confirm, signal, async (response, body) => {
          if (response.status !== 200 || !hasOwnerNoStore(response.headers.get("cache-control"))) throw closed();
          const data = parsePublicReleases(await readGatewayWire(response, body, 8192));
          if (!data) throw closed();
          return data;
        }, refresh ? "POST" : "GET");
    } });
  }


  // Keep dispatched references for this in-memory owner boundary. Leaving the
  // route does not turn a possibly committed POST into permission to retry.
  const invoiceAttempts=new Set<string>();
  const invoiceLinkReceipts=new WeakSet<OrderDetail>();
  const issuedBNBLinks=new WeakMap<OrderDetail,(signal:AbortSignal)=>Promise<string|undefined>>();
  let invoiceWriteInFlight=false;
  function ordinaryInvoice(projectID:string) {
    if (!refreshBoundary()) return;
    const surface=()=>readSurface()?.href===origin+"/login"+createInvoiceHash;
    const original=proof, selection=directory, payment=core.paymentLease(), read=orders();
    const checkoutOrigin=original?.paymentCapability?.checkoutOrigin;
    if(!original||!selection||!payment||!read||!checkoutOrigin||!surface()||
       selection.selected!==projectID||!selection.items.some(item=>item.id===projectID&&item.state==="active")) return;
    let withdrawn=false;
    const current=()=>{
      if(!surface()||!admitted()||proof!==original||directory!==selection||!payment.current())withdrawn=true;
      return !withdrawn;
    };
    const can=async(signal:AbortSignal)=>current()&&!signal.aborted&&await payment.confirm(signal)&&current()&&!signal.aborted;
    // Keep the write and reconciliation transport on the create screen. The
    // history lease admits neither POST nor arbitrary caller-selected paths.
    const invoices=createOwnerOrders({
      projectID,checkoutOrigin,current,confirm:can,
      async request(op,signal) {
        if(!current()||signal.aborted||(op.kind!=="create"&&op.kind!=="evidence"))throw closed();
        const creating=op.kind==="create";
        const query=op.kind==="evidence"?new URLSearchParams({external_order_id:op.externalOrderID}):undefined;
        let body: string | undefined;
        if(op.kind==="create"){
          const {externalOrderID,amount}=op.intent;
          const method:unknown=op.intent.method;
          if(method!==undefined&&(!isInvoiceMethod(method)||method===defaultInvoiceMethod))throw closed();
          body=JSON.stringify({external_order_id:externalOrderID,amount,...invoiceCreateFields(method)});
        }
        const path="/api/admin/projects/"+projectID+(creating?"/payments":"/order-evidence?"+query);
        const controller=new AbortController();
        const stop=()=>controller.abort();
        signal.addEventListener("abort",stop,{once:true});
        const deadline=setTimeout(stop,20_000);
        try {
          const response=await ownerFetch(path,{
            method:creating?"POST":"GET", mode:"same-origin", credentials:"same-origin", redirect:"error", cache:"no-store",
            headers:{Accept:"application/json","X-Huetix-CSRF":original.csrf,...(creating?{"Content-Type":"application/json"}:{})},
            body,signal:controller.signal
          });
          if(!current()||signal.aborted||controller.signal.aborted){
            void response.body?.cancel().catch(()=>undefined);
            throw closed();
          }
          return response;
        }finally{
          clearTimeout(deadline);
          signal.removeEventListener("abort",stop);
        }
      }
    });
    const saved=async(reference:string,amount:string,tradeID:string,method:InvoiceMethod,signal:AbortSignal,
      href?:string,utxo?:UTXOInvoiceTerms):Promise<CreateInvoiceResult>=>{
      const detail=await read.client.detail(tradeID,signal);
      if(!detail||!current()||signal.aborted||!savedInvoice(detail,projectID,checkoutOrigin,reference,amount,tradeID,method,href))return {kind:"unconfirmed"};
      if(isUTXOMethod(method)){
        const terms=orderUTXO(detail);
        if(!utxo||!terms||!sameUTXOInvoice(utxo,terms))return {kind:"unconfirmed"};
      }
      orderReceipts.set(detail,read);
      invoiceLinkReceipts.add(detail);
      return {kind:"saved",detail};
    };
    return Object.freeze({
      current,
      checkoutOrigin,
      async issue(reference:string,amount:string,signal:AbortSignal,method:InvoiceMethod=defaultInvoiceMethod):Promise<CreateInvoiceResult>{
        const intent=invoiceIntent(reference,amount);
        if(!intent||!isInvoiceMethod(method))return {kind:"invalid"};
        const key=projectID+"\u0000"+reference;
        if(!current()||signal.aborted||invoiceWriteInFlight||invoiceAttempts.has(key))return {kind:"unconfirmed"};
        invoiceWriteInFlight=true;
        try{
          if(!await can(signal))return {kind:"unconfirmed"};
          invoiceAttempts.add(key);
          const reply=await invoices.create({externalOrderID:reference,amount:intent.amount,
            method:method===defaultInvoiceMethod?undefined:method},signal);
          const result=await saved(reference,intent.amount,reply.tradeID,method,signal,reply.checkoutURL,orderUTXO(reply));
          // Stock BNB detail receipts remain read-only. An admitted create
          // reply carries the distinct capability to share its checkout URL.
          if(result.kind==="saved"&&result.detail.bnb)
            issuedBNBLinks.set(result.detail,abort=>invoices.checkoutHref(reply,abort));
          return result;
        }catch(error){
          const result=paymentFailure(error);
          if(result.kind==="invalid"||result.kind==="not-ready"||result.kind==="capacity")invoiceAttempts.delete(key);
          return current()&&!signal.aborted?result:{kind:"unconfirmed"};
        }finally{invoiceWriteInFlight=false;}
      },
      async reconcile(reference:string,amount:string,signal:AbortSignal,method:InvoiceMethod=defaultInvoiceMethod):Promise<CreateInvoiceResult>{
        const intent=invoiceIntent(reference,amount);
        if(!intent||!isInvoiceMethod(method))return {kind:"invalid"};
        try{
          if(!await can(signal))return {kind:"unconfirmed"};
          const row=await invoices.evidence(reference,signal);
          // Not found is not proof that the previous POST did not commit.
          if(!row||!current()||signal.aborted||row.projectID!==projectID||row.externalOrderID!==reference||
             row.method!==(method===defaultInvoiceMethod?undefined:method))return {kind:"unconfirmed"};
          return await saved(reference,intent.amount,row.tradeID,method,signal,undefined,orderUTXO(row));
        }catch{return {kind:"unconfirmed"};}
      }
    });
  }

  function projectReadAccess(projectID: string, page: typeof financialReportHash | typeof overviewHash | typeof orderReviewHash | typeof projectCasesHash | typeof projectHomeHash | "#/orders") {
    if (!refreshBoundary()) return;
    const activePage = () => {
      try {
        const surface = readSurface();
        return surface?.marker === profile && (surface.href === origin + "/login" + page ||
          (page === overviewHash && surface.href === origin + "/login"));
      } catch { return false; }
    };
    const scope = core.paymentLease(), original = proof, selection = directory;
    if (!activePage() || !scope || !original || !selection || selection.selected !== projectID ||
        !/^prj_[0-9a-f]{32}$/.test(projectID) ||
        !selection.items.some(item => item.id === projectID && item.state === "active")) return;
    let withdrawn = false;
    const current = () => {
      if (withdrawn || !admitted() || !activePage() || proof !== original || directory !== selection || !scope.current()) {
        withdrawn = true;
        return false;
      }
      return true;
    };
    const confirm = async (signal: AbortSignal) => {
      if (!current() || signal.aborted) return false;
      try { return await scope.confirm(signal) && current() && !signal.aborted; }
      catch { return false; }
    };
    const path = "/api/admin/projects/" + projectID;
    const confirmExport = async (signal: AbortSignal) => {
      if (!await confirm(signal) || !current() || signal.aborted) return false;
      const items = await raw.projects(original, signal);
      return items.some(item => item.id === projectID && item.state === "active") && await confirm(signal);
    };
    return { original, path, current, confirm, confirmExport };
  }

  function projectReportAccess(projectID: string, page: typeof financialReportHash | typeof overviewHash) {
    const access = projectReadAccess(projectID, page);
    if (!access) return;
    const {original, path, current, confirm} = access;
    return {...access,native: (range: AnalyticsRange, signal: AbortSignal) =>
      serialReport(() => scopedOwnerRead(path + nativeReportSuffix(range), "application/json", original, current, confirm, signal,
        (reply, body) => readNativeReport(reply, range, body)))};
  }

  function overviewReportLease(projectID: string) {
    const access = projectReportAccess(projectID, overviewHash);
    if (access) return Object.freeze({ projectID, current: access.current, native: access.native });
  }

  function checkoutAnalyticsReportLease(projectID: string, page: "overview" | "project" | "report") {
    const access = projectReadAccess(projectID, ({overview: overviewHash, project: projectHomeHash, report: financialReportHash} as const)[page]);
    if (!access) return;
    const { original, path, current, confirm, confirmExport } = access;
    return Object.freeze({
      current,
      confirm: confirmExport,
      analytics(range: AnalyticsRange, signal: AbortSignal) {
        return serialReport(() => scopedOwnerRead(path + checkoutAnalyticsSuffix(range), "application/json", original, current, confirm, signal,
          (reply, body) => readCheckoutAnalytics(reply, range, projectID, body)));
      },
      csv(range: AnalyticsRange, signal: AbortSignal) {
        return serialReport(() => scopedOwnerRead(path + checkoutAnalyticsSuffix(range), "text/csv", original, current, confirmExport, signal,
          (reply, body) => readCheckoutAnalyticsCSV(reply, range, projectID, body)));
      },
      audience(week: string, signal: AbortSignal) {
        if (!closedWeeks().includes(week)) throw closed();
        return scopedOwnerRead(path + "/checkout-analytics/audience?" + new URLSearchParams({ week }), "application/json", original, current, confirm, signal,
          (reply, body) => readAudience(reply, projectID, week, body));
      },
      read(query: CountrySelection, signal: AbortSignal) {
        return scopedOwnerRead(path + countryPath(query), "application/json", original, current, confirm, signal,
          (reply, body) => readCountry(reply, query, projectID, body));
      },
    });
  }

  function projectOverviewActivityRead(projectID: string) {
    const access = projectReadAccess(projectID, projectHomeHash);
    if (!access) return;
    const { original, path, current, confirm } = access;
    return Object.freeze({current, original(range: AnalyticsRange, signal: AbortSignal) {
      return serialReport(() => scopedOwnerRead(path + originalCurrencyReportSuffix(range), "application/json", original, current, confirm, signal,
        (reply, body) => readOriginalCurrencyReport(reply, range, body, projectID)));
    }});
  }

  function originalCurrencyOrdersLease(projectID: string, fromProject = false) {
    const access = projectReadAccess(projectID, fromProject ? projectHomeHash : "#/orders");
    if (!access) return;
    const setup = core.projectSetupLease(async (path, init) => {
      if (!access.current()) throw closed();
      return ownerFetch(path, init);
    });
    if (!setup?.originalCurrencyPage || !setup.originalCurrencyOrder) return;
    const { originalCurrencyPage, originalCurrencyOrder } = setup;
    const current = () => access.current() && setup.current();
    const checkout = access.original.paymentCapability?.checkoutOrigin;
    const details = new WeakSet<OriginalCurrencyOrder>();
    const checkouts = new Map<string, NonNullable<ReturnType<typeof originalCheckout>>>();
    return Object.freeze({
      current,
      page: (cursor: string | undefined, signal: AbortSignal) => originalCurrencyPage(projectID, cursor, signal),
      async detail(tradeID: string, signal: AbortSignal) {
        const item = await originalCurrencyOrder(projectID, tradeID, signal);
        if (signal.aborted || !current()) throw closed();
        details.add(item);
        return item;
      },
      checkoutForDetail(item: OriginalCurrencyOrder): OrderLinkAccess | undefined {
        if (!details.has(item) || !current() || !checkout || checkout === origin || !shareableOriginalOrder(item)) return;
        const time = linkTime(item, item.payment === "waiting" ? Date.parse(item.expiresAt) : undefined);
        const live = () => current() && time.active();
        const path = access.path + "/payments/v2?" + new URLSearchParams({ external_order_id: item.externalID });
        return Object.freeze({
          current: live, watchDeadline: time.watchDeadline,
          async read(signal: AbortSignal) {
            if (signal.aborted || !live()) return;
            try {
              const fresh = await originalCurrencyOrder(projectID, item.tradeID, signal);
              if (!live() || signal.aborted || !shareableOriginalOrder(fresh) ||
                  fresh.payment !== item.payment || fresh.externalID !== item.externalID ||
                  fresh.fiat !== item.fiat || fresh.money !== item.money || fresh.payable !== item.payable ||
                  fresh.createdAt !== item.createdAt || fresh.expiresAt !== item.expiresAt) return;
              const next = await scopedOwnerRead(path, "application/json", access.original, live, access.confirm, signal,
                async (response, body) => {
                  if (response.status !== 200 || !hasOwnerNoStore(response.headers.get("cache-control"))) throw closed();
                  return originalCheckout(await readGatewayWire(response, body, 8_192), fresh, checkout);
                });
              const saved = checkouts.get(item.tradeID);
              if (!next || !live() || signal.aborted || saved && (saved.href !== next.href ||
                  saved.recipient !== next.recipient || saved.rate !== next.rate || saved.schema !== next.schema)) return;
              checkouts.set(item.tradeID, next);
              return next.href;
            } catch { return; }
          },
        });
      },
    });
  }

  function financialReportLease(projectID: string): FinancialReportLease | undefined {
    const access = projectReportAccess(projectID, financialReportHash);
    if (!access) return;
    const { original, path, current, confirm, confirmExport, native } = access;
    return Object.freeze({
      projectID, current, confirmExport,
      original(range: AnalyticsRange, signal: AbortSignal) {
        return serialReport(() => scopedOwnerRead(path + originalCurrencyReportSuffix(range), "application/json", original, current, confirm, signal,
          (reply, body) => readOriginalCurrencyReport(reply, range, body, projectID)));
      },
      originalCSV(range: AnalyticsRange, signal: AbortSignal) {
        return serialReport(() => scopedOwnerRead(path + originalCurrencyReportSuffix(range), "text/csv", original, current, confirmExport, signal,
          (reply, body) => readOriginalCurrencyCSV(reply, range, body)));
      },
      native,
      nativeCSV(range: AnalyticsRange, signal: AbortSignal) {
        return serialReport(() => scopedOwnerRead(path + nativeReportSuffix(range), "text/csv", original, current, confirmExport, signal,
          (reply, body) => readNativeReportCSV(reply, range, body)));
      },
    });
  }

  function transferReviewLease(projectID: string) {
    const access = projectReadAccess(projectID, orderReviewHash);
    if (!access) return;
    const {current} = access;
    const setup = core.projectSetupLease(async (path, init) => {
      if (!current()) throw closed();
      return ownerFetch(path, init);
    });
    const orderRead = orders(current);
    if (!setup?.readPaymentReview || !orderRead) return;
    return Object.freeze({
      current,
      async transfer(rail: ReviewRail, input: string, signal: AbortSignal) {
        if (!current() || signal.aborted) throw closed();
        return setup.readPaymentReview!(projectID, rail, input, signal);
      },
      order(reference: string, signal: AbortSignal) {
        return orderRead.client.evidence(reference, signal);
      },
    });
  }

  function paymentCasesLease(projectID: string, fromOrders = false) {
    const access = projectReadAccess(projectID, fromOrders ? orderReviewHash : projectCasesHash);
    if (!access) return;
    const {original, path, current, confirm} = access;
    return Object.freeze({current, read(rail: ReviewListRail, signal: AbortSignal) {
      if (rail !== "ton" && rail !== "bsc_linked") throw closed();
      return scopedOwnerRead(path + reviewListSuffix(rail), "application/json", original, current, confirm, signal, async (response, body) => {
        if (!hasOwnerNoStore(response.headers.get("cache-control")) ||
            response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase() !== "application/json") throw closed();
        const wire = await readGatewayWire(response, body, 65_536);
        if (response.status === 403 && wire && typeof wire === "object" && "error" in wire) throw new ProjectAPIError("denied");
        if (response.status !== 200 || !wire || typeof wire !== "object" || Array.isArray(wire) ||
            Object.keys(wire).length !== 2 || !("code" in wire) || wire.code !== 200 || !("data" in wire)) throw closed();
        const result = decodeReviewList(wire.data, rail);
        if (!result) throw closed();
        return result;
      });
    }});
  }

  // Only the exact validated detail can select a trade. Keep its original
  // project generation even when the same project is selected again.
  const orderReceipts = new WeakMap<OrderDetail, NonNullable<ReturnType<typeof orders>>>();
  const bnbHistoryLinks = new WeakMap<OrderDetail, {
    surface: string; read(signal: AbortSignal): Promise<string | undefined>;
  }>();

  const withdrawnLinks = new WeakSet<OrderDetail | OriginalCurrencyOrder>();
  function linkTime(detail: OrderDetail | OriginalCurrencyOrder, deadline?: number) {
    const remaining = () => {
      if (deadline === undefined) return Infinity;
      const left = deadline - clock();
      if (!(left > 0)) withdrawnLinks.add(detail);
      return withdrawnLinks.has(detail) ? 0 : left;
    };
    return {
      active: () => remaining() > 0,
      watchDeadline(signal: AbortSignal, withdraw: () => void) {
        if (deadline === undefined || signal.aborted) return;
        let timer: ReturnType<typeof setTimeout>;
        const check = () => {
          if (signal.aborted) return;
          const left = remaining();
          if (!left) { withdraw(); return; }
          timer = setTimeout(check, Math.min(left, 2_147_483_647));
        };
        signal.addEventListener("abort", () => clearTimeout(timer), { once: true });
        check();
      },
    };
  }
  let supportSelection: object | undefined;

  return Object.freeze({
    getSnapshot,
    projectTelegram(projectID:string){
      const access=projectReadAccess(projectID,projectHomeHash);
      if(!access)return;
      const {current,confirm,original,path}=access;
      async function send(body:string|undefined,signal:AbortSignal,action?:"test"|"confirm"){
        if(!await confirm(signal)||!current()||signal.aborted)throw closed();
        const writing=body!==undefined;
        const response=await ownerFetch(path+"/telegram"+(action?"/"+action:""),{
          method:action?"POST":writing?"PUT":"GET",mode:"same-origin",credentials:"same-origin",
          redirect:"error",cache:"no-store",signal,body,
          headers:{Accept:"application/json","X-Huetix-CSRF":original.csrf,...(writing?{"Content-Type":"application/json"}:{})},
        });
        if(!current()||signal.aborted){
          void response.body?.cancel().catch(()=>undefined);
          throw closed();
        }
        return response;
      }
      return createTelegramSettings({current,confirm,request:(body,signal)=>send(body,signal),
        verification:(action,body,signal)=>send(body,signal,action)});
    },
    async telegramBot(signal:AbortSignal,request?:{mode:'off'|'polling'|'webhook';token:string;revision:string;approval?:string}):Promise<unknown>{
      const auth=proof,dir=directory;
      const live=()=>admitted()&&proof===auth&&directory===dir&&readSurface()?.href===origin+"/login#/settings"&&!signal.aborted;
      if(!auth||!live())throw closed();
      const method=request?(request.approval?"PUT":"POST"):"GET";
      const path="/api/admin/telegram-bot"+(method==="POST"?"/preview":"");
      const res=await ownerFetch(path,{
        signal,method,credentials:"same-origin",redirect:"error",mode:"same-origin",cache:"no-store",
        headers:{"X-Huetix-CSRF":auth.csrf,Accept:"application/json",...(request?{"Content-Type":"application/json"}:{})},
        body:request&&JSON.stringify(request)
      });
      // The stock gateway leaves this optional route unmounted. Only its
      // default Gin 404 on a current GET represents an absent receiver.
      if(method==="GET"&&res.status===404&&res.headers.get("content-type")==="text/plain"){
        const absent=await res.text()==="404 page not found";
        if(!live()||!absent)throw closed();
        return null;
      }
      const wire=await res.json();
      if(!live())throw closed();
      if([400,409].includes(res.status)&&["foreign_webhook","bot_conflict","invalid_bot"].includes(wire?.error?.code)){
        throw new Error(wire.error.code);
      }
      if(res.status!==200||wire?.code!==200||wire.data==null)throw closed();
      return wire.data;
    },
    async workspace(path:string,signal:AbortSignal,body?:object):Promise<unknown>{
      const auth=proof,dir=directory,href=readSurface()?.href;
      const project=/^projects\/(prj_[a-f0-9]{32})\/(profile|about|recipient-history|order-facts|order-review|quote-fact|invoice-price|links|telegram|command-access|rates|rate-rules|sdk-check|sdk-create|sdk-read|sdk-manual\/[A-Z]{3}|domain|balances|support|inbox|reply|wallets|audience|audience-policy|transfer|case-journal|notifications\/[A-Za-z0-9]{18})$/.exec(path);
      const page=href?.slice((origin+"/login").length);
      const linked=orderFromHash(page??"");
      const detailPage=page==="#/orders"||!!linked&&project?.[1]===linked.projectID;
      const permitted=project?.[2]==="audience-policy" ?
        page==="#/settings" && dir?.items.some(item=>item.id===project[1]&&item.state==="active") :
        project ? dir?.selected===project[1] && (
        project[2]==="recipient-history" ? page===projectHomeHash && body!==undefined :
        project[2]==="sdk-create" ? page===projectHomeHash && body!==undefined :
        project[2]==="invoice-price" ? page===createInvoiceHash && body!==undefined :
        (project[2]==="order-facts"||project[2]==="order-review") ? detailPage&&body!==undefined&&(!linked||(body as {trade?:unknown}).trade===linked.tradeID) :
        project[2]==="reply"&&detailPage ? body!==undefined :
        project[2]==="quote-fact" ? detailPage && body!==undefined && (!linked||(body as {trade?:unknown}).trade===linked.tradeID) :
        project[2]==="transfer" ? page===orderReviewHash && body!==undefined :
        project[2]==="case-journal" ? (page===projectCasesHash||page===orderReviewHash)&&body!==undefined :
        project[2]==="audience" ? (page===financialReportHash||page===projectHomeHash) && body!==undefined :
        project[2].startsWith("notifications/") ? detailPage && (!linked||project[2]==="notifications/"+linked.tradeID) && body===undefined :
        page===projectHomeHash || (project[2]==="links" && (page===createInvoiceHash||((page===overviewHash||page==="")&&body===undefined))) ||
        ((project[2]==="rates"||project[2]==="rate-rules") && detailPage && body===undefined)) :
        (path==="overview-activity"||path==="inbox")&&body===undefined&&(page===overviewHash||page==="") ? true :
        path==="project-index" ? (page===projectHomeHash||page===financialReportHash)&&body!==undefined :
        (path==="unselected-links"||path==="unselected-links/confirm") ? page==="#/orders"&&body!==undefined&&
          (typeof document==="undefined"||!document.querySelector('meta[name="huetix-demo"][content="guest"]')) :
        path==="order-index" ? body!==undefined && ((page==="#/orders"||page===overviewHash||page==="") ||
          (page===projectHomeHash && typeof (body as {project?:unknown}).project==="string" &&
           dir?.selected===(body as {project:string}).project && dir?.items.some(item=>item.id===dir.selected&&item.state==="active"))) :
        path==="balances" ? (page===overviewHash||page==="") :
        path==="rates"&&body===undefined&&(page==="#/orders"||page===overviewHash||page===""||page===projectHomeHash||page===financialReportHash) ? true :
        (path==="clock"||path==="inbox-count")&&body===undefined ? ordinaryOwnerPage() :
        path==="invoice-price" ? page===createInvoiceHash && body!==undefined :
        path==="standalone" ? page===createInvoiceHash :
        path==="demo" ? page==="#/settings"&&demoOwnerPage() :
        path==="overview" ? (page===overviewHash||page===""||
          page===financialReportHash&&!!dir?.selected&&(body as {project?:unknown})?.project===dir.selected&&
          dir.items.some(item=>item.id===dir.selected&&item.state==="active")) :
        /^(inbox|reply)$/.test(path) ? page==="#/inbox" :
        /^(factor(?:\/(?:setup|enable|disable|reissue))?|setup-owner|sessions|clock|rate-rules|archive-preview|diagnostics|alerts(?:\/test)?|rates|reserve|issuance|import|backup|maintenance|staff|audience-policy)$/.test(path)&&page==="#/settings";
      const live=()=>admitted()&&proof===auth&&directory===dir&&href===readSurface()?.href&&!signal.aborted;
      if(!auth||!permitted||!live())throw closed();
      const report=path==="overview"||path==="overview-activity";
      const encoded=body&&JSON.stringify(body);
      const request=async()=>{
        if(!live())throw closed();
        const res=await ownerFetch("/api/admin/workspace/"+path,{
          signal:report?AbortSignal.any([signal,AbortSignal.timeout(12_000)]):signal,
          method:body===undefined?"GET":"POST",credentials:"same-origin",redirect:"error",mode:"same-origin",cache:"no-store",
          headers:{"X-Huetix-CSRF":auth.csrf,Accept:"application/json",...(body?{"Content-Type":"application/json"}:{})},
          body:encoded
        });
        return {res,wire:await res.json()};
      };
      const {res,wire}=await (report?serialReport(request):request());
      if(!live())throw closed();
      if(project?.[2]==='about'&&[400,409].includes(res.status)&&
       ['project.domain_invalid','project.settings_changed','project.domain_used'].includes(wire?.error?.code)){
        throw new Error(wire.error.code);
      }
      if(res.status!==200||wire?.code!==200)throw closed();
      return wire.data;
    },
    projectSettings,
    networkSettings,
    subscribe(listener: () => void) { listeners.add(listener); return () => { listeners.delete(listener); }; },
    limited: () => limited,
    installationUpdateStatusLease,
    publicReleasesLease,
    financialReportLease,
    overviewReportLease,
    checkoutAnalyticsReportLease,
    projectOverviewActivityRead,
    originalCurrencyOrdersLease,
    transferReviewLease,
    paymentCasesLease,
    ordinaryInvoice,
    async list(projectID: string, cursor: string | undefined, signal: AbortSignal) {
      if (!directory || directory.selected !== projectID) throw closed();
      const selected = directory, client = orders()?.client;
      if (!client || signal.aborted) throw closed();
      const value = await client.list({ limit: 6, cursor }, signal);
      if (!admitted() || directory !== selected || signal.aborted) throw closed();
      return value;
    },
    async detail(projectID: string, tradeID: string, signal: AbortSignal) {
      if (!directory || directory.selected !== projectID) throw closed();
      const selected = directory, scope = orders(), surface = readSurface()?.href;
      if (!scope || signal.aborted) throw closed();
      const value = await scope.client.detail(tradeID, signal);
      if (!admitted() || directory !== selected || signal.aborted || !value) throw closed();
      orderReceipts.set(value, scope);
      if (surface && readSurface()?.href === surface &&
          (surface === origin + "/login#/orders" || surface === origin + "/login#/orders/" + projectID + "/" + tradeID)) {
        const read = scope.client.bnbHistoryCheckout(value);
        if (read) bnbHistoryLinks.set(value, {surface, read});
      }
      return value;
    },
    // Only an explicit owner inbox action requests this read-only projection.
    // Do not expose the project setup lease, reply API or a user-supplied URL.
    async supportConversations(projectID: string, signal: AbortSignal) {
      const selection = directory;
      if (!selection || selection.selected !== projectID || !refreshBoundary() || signal.aborted) throw closed();
      const lease = core.projectSetupLease(ownerFetch);
      const status = lease?.checkoutSupportStatus, inbox = lease?.checkoutSupportInbox;
      if (!lease || !inbox || !status || inbox.projectID !== projectID || status.projectID !== projectID) throw closed();
      const request = {};
      supportSelection = request;
      const live = () => request === supportSelection && !signal.aborted && selection === directory && lease.current();
      const state = await status.read(signal);
      if (!live()) throw closed();
      if (state.kind !== "loaded") return Object.freeze({ kind: state.kind });
      if (state.web !== "enabled") return Object.freeze({ kind: state.web });
      const conversations = createOwnerSupportRead(projectID, inbox, live, clock, state.lifecycleV3 === true);
      if (!conversations) throw closed();
      return Object.freeze({ kind: "enabled" as const, conversations });
    },
    async telegramForDetail(detail: OrderDetail, event: TelegramDeliveryEvent, signal: AbortSignal) {
      const scope = orderReceipts.get(detail);
      if (!scope || detail.projectID !== directory?.selected || !scope.client.current() || signal.aborted) throw closed();
      const counts = await scope.delivery(detail.tradeID, event, signal);
      if (!scope.client.current() || signal.aborted) throw closed();
      return counts;
    },
    paidBSCReferenceForDetail(projectID: string, tradeID: string, detail: OrderDetail) {
      const client = orderReceipts.get(detail)?.client;
      const current = () => !!client && client.current() && admitted() &&
        directory?.selected === projectID && detail.projectID === projectID && detail.tradeID === tradeID;
      // The paid USDT/BSC order detail carries its own linked effect hash.
      // No callback signal, pending transfer or other rail proves this credit.
      if (!current() || detail.payment !== "paid" || detail.bnb || detail.usdc ||
          detail.ethereum || detail.ton || detail.tron || orderUTXO(detail)) return;
      const txHash = detail.txHash, address = detail.address;
      if (typeof txHash !== "string" || !/^0x[0-9a-f]{64}$/.test(txHash) || /^0x0{64}$/.test(txHash) ||
          !/^0x[0-9a-f]{40}$/.test(address) || /^0x0{40}$/.test(address)) return;
      return Object.freeze({
        txHash, address, amount: detail.amount, current,
        openExplorer(kind: ReferenceKind, open: (url: string, target: string, features: string) => unknown) {
          if (!current() || (kind !== "address" && kind !== "transaction")) return false;
          const destination = explorerReference("bsc", kind, kind === "transaction" ? txHash : address);
          if (!destination || !current()) return false;
          open(destination.href, "_blank", "noopener,noreferrer");
          return true;
        },
      });
    },
    // BNB issuance also requires the original create receipt. Other methods
    // already re-read the saved order in checkoutHrefFromDetail.
    checkoutForInvoiceDetail(detail: OrderDetail) {
      if(!invoiceLinkReceipts.has(detail)||detail.payment!=="waiting"||!detail.checkoutURL)return;
      const base=this.checkoutForDetail(detail),client=orderReceipts.get(detail)?.client;
      if(!base||!client||!base.current())return;
      if(!detail.bnb)return base;
      return Object.freeze({
        current:base.current,
        watchDeadline:base.watchDeadline,
        async read(signal:AbortSignal) {
          const live=()=>!signal.aborted&&base.current();
          if(!live())return;
          try {
            const latest=await client.detail(detail.tradeID,signal);
            if(!latest||!live()||latest.payment!=="waiting"||latest.projectID!==detail.projectID||
               latest.tradeID!==detail.tradeID||latest.externalOrderID!==detail.externalOrderID||
               latest.money!==detail.money||latest.amount!==detail.amount||latest.address!==detail.address||
               latest.createdAt!==detail.createdAt||latest.expiresAt!==detail.expiresAt||
               latest.checkoutURL!==detail.checkoutURL||!sameInvoiceTerms(detail,latest))return;
            const proof=issuedBNBLinks.get(detail);
            const href=await proof?.(signal);
            return live()&&href===detail.checkoutURL?href:undefined;
          }catch{return;}
        }
      });
    },
    async webhookRetryForDetail(detail: OrderDetail, signal: AbortSignal): Promise<string | undefined> {
      const client = orderReceipts.get(detail)?.client;
      if (!client || detail.payment !== "paid" || detail.delivery !== "retry" || signal.aborted ||
          !admitted() || detail.projectID !== directory?.selected || !client.current()) return;
      try {
        const evidence = detail.ethereum ? await client.ethereumWebhookEvidence(detail, signal) :
          canReadBSCWebhookEvidence(detail) ? await client.bscWebhookEvidence(detail, signal) : undefined;
        if (!signal.aborted && client.current() && admitted() && evidence?.state === "retry")
          return evidence.scheduledRetryAt;
      } catch { /* Optional diagnostics can be unavailable while history is readable. */ }
    },
    checkoutForDetail(detail: OrderDetail) {
      const client = orderReceipts.get(detail)?.client;
      const receipt = detail.payment === "paid", bnbHistoryLink = bnbHistoryLinks.get(detail);
      if (!client || detail.projectID !== directory?.selected || !client.current() || !admitted() ||
          (receipt ? !client.hasPaidReceipt(detail) : detail.bnb && !bnbHistoryLink && !issuedBNBLinks.has(detail))) return;
      // The stock reader already validated the saved UTC RFC3339Nano stamp.
      // Close actions at the first clock tick at or beyond it. A local clock
      // can withdraw an action, never assert Expired, Paid or network finality.
      const stamp = detail.expiresAt;
      // BTC and LTC always defer to the existing fresh detail read at use.
      const deadline = detail.payment === "waiting" && detail.checkoutURL !== null && !orderUTXO(detail)
        ? Date.parse(stamp.slice(0, 19) + "Z") + Math.ceil(Number(stamp.slice(20, -1).padEnd(9, "0")) / 1_000_000)
        : undefined;
      const time = linkTime(detail, deadline);
      const current = () => client.current() && admitted() && detail.projectID === directory?.selected &&
        (!bnbHistoryLink || readSurface()?.href === bnbHistoryLink.surface) && time.active();
      return Object.freeze({
        current, watchDeadline: time.watchDeadline,
        async read(signal: AbortSignal) {
          if (!current() || signal.aborted) return;
          try {
            const href = receipt ? await client.receiptHrefFromDetail(detail, signal) :
              bnbHistoryLink ? await bnbHistoryLink.read(signal) : await client.checkoutHrefFromDetail(detail, signal);
            return current() && !signal.aborted ? href : undefined;
          } catch { return undefined; }
        }
      });
    },
    restore() {
      if (disposed || factorInFlight) return Promise.resolve();
      if (accessRevoked) core.pause(true);
      accessRevoked = false;
      return refreshBoundary() ? core.probe() : Promise.resolve();
    },
    login(username: string, password: string) {
      if (factorInFlight) return Promise.resolve();
      limited = false;
      factorPending = false;
      return refreshBoundary() ? core.login(username, password) : Promise.resolve();
    },
    factorRequired: () => factorPending,
    cancelFactor() { if (!factorInFlight) factorPending = false; },
    async finishFactor(code: string, signal: AbortSignal) {
      if (!factorPending || factorInFlight || view.kind !== "anonymous" || !refreshBoundary() || signal.aborted) return "expired";
      factorInFlight = true;
      const unconfirmed = () => {
        factorPending = false;
        // The code may already be consumed and the cookie set. Require a new read.
        core.pause(true);
        return "unavailable" as const;
      };
      const bounded = new AbortController();
      const stop = () => bounded.abort();
      signal.addEventListener("abort", stop, { once: true });
      const timeout = setTimeout(stop, 10_000);
      try {
        const response = await ownerFetch("/api/auth/login", {
          method: "POST", signal: bounded.signal, credentials: "same-origin", mode: "same-origin",
          redirect: "error", cache: "no-store", headers: { Accept: "application/json", "Content-Type": "application/json" },
          body: JSON.stringify({ factor_code: code })
        });
        if (response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase() !== "application/json") return unconfirmed();
        if (response.status === 403 && response.headers.get("X-Huetix-Auth") === "factor-expired") {
          factorPending = false;
          return "expired";
        }
        if (response.status === 403) return "invalid";
        if (response.status === 429) return "limited";
        if (response.status !== 200) return unconfirmed();
        factorPending = false;
        await core.probe();
        const confirmed = getSnapshot();
        if (confirmed.kind === "authenticated") return "complete";
        if (confirmed.kind === "anonymous") return "expired";
        return "unavailable";
      } catch {
        return unconfirmed();
      } finally {
        clearTimeout(timeout);
        signal.removeEventListener("abort", stop);
        factorInFlight = false;
      }
    },
    logout() { return refreshBoundary() ? core.logout() : Promise.resolve(); },
    selectProject(id: string) { if (refreshBoundary()) core.selectProject(id); },
    retryProjects() { if (refreshBoundary()) core.retryProjects(); },
    dispose() { disposed = true; core.pause(true); },
    pause() { accessRevoked = true; core.pause(true); },
  });
}
export type Owner = ReturnType<typeof createOwner> & {readonly guest?:{readonly liveProjects:ReadonlySet<string>;readonly access:import("./demo-transport.ts").GuestAccess;readonly project:Readonly<{id:string;name:string}>}};
