import { hasOwnerNoStore } from "../owner-no-store.ts";
import { ethereumAddressHex, ethereumCallbackContract, ethereumProjectState, type EthereumReadiness } from "./ethereum-project.ts";
import { parseBitcoinReceiver, validBitcoinAddress, type BitcoinNetwork, type BitcoinReceiver } from "./bitcoin-receiver.ts";
import { tronCallbackContract, tronProjectState, tronRecipientHex, type TRONReadiness } from "./tron-project.ts";
import { decodeReview, parseReviewLookup, reviewSuffix, type ReviewRail, type ReviewResult } from "./owner-payment-review.ts";
import { decodeOriginalCurrencyOrder, decodeOriginalCurrencyPage, originalCurrencyMaxWire, originalCurrencyQuery,
  originalCurrencyTrade, type OriginalCurrencyOrder, type OriginalCurrencyPage } from "./original-currency-history.ts";
import { manualFiatRows, manualFiatSelection, type ManualFiatCatalogue, type ManualFiatRow } from "./manual-fiat-policy.ts";
import { fiatDraftResult, type FiatDraftInput, type FiatDraftResult } from "./manual-fiat-rule-draft.ts";
import { utxoNetwork, utxoScript } from "../gateway/utxo-method.ts";
import {checkoutAnalyticsSuffix,readCheckoutAnalytics,type AnalyticsRange,type Analytics} from "../gateway/checkout-analytics-report.ts";

/** Setup uses the original cookie session. No bearer or persisted secret. */
export type GatewayProject = Readonly<{ id: string; name: string; state: "active" | "archived" }>;
export const tonCallbackContract = "epusdt-ton-memo-v1";
export type ProjectCallback = Readonly<{ destination: string; version: number; tonContract?: typeof tonCallbackContract }>;
export type TONOwner = Readonly<{ address: string; raw: string }>;
const tonSourceStates = ["verifying", "ready", "unsupported_wallet", "provider_unavailable", "source_gap", "held"] as const;
const tonSourceModes = ["not_configured", "configuration_refused", "primary_only"] as const;
type TONIssuance = Readonly<{
  sourceState: typeof tonSourceStates[number];
  receivingReady: boolean;
  issuanceEnabled: boolean;
  callbackCompatible: boolean;
}>;
export type TONReadiness = TONIssuance & Readonly<{
  owner: TONOwner | null;
  sourceMode?: typeof tonSourceModes[number];
}>;
export function canIssueTON(state: TONReadiness | undefined): boolean {
  return !!state?.owner && canIssueTONAsset(state);
}
export function canIssueTONAsset(state: TONIssuance | undefined): boolean {
  return state?.sourceState === "ready" && state.receivingReady && state.issuanceEnabled && state.callbackCompatible;
}
export type ProjectCredential = Readonly<{ id: string; label: string; secret: string }>;
export type BSCObservation = Readonly<{ address: string | null; prerequisites: boolean | null }>;
export type BSCSettings = Readonly<{
  projectID: string; revision: number; configured: boolean;
  usdtEnabled: boolean; bnbEnabled: boolean; bnbAvailable: boolean; bnbReady: boolean;
}>;
export type BSCSettingsChange =
  | Readonly<{ revision: number; rpc_url: string }>
  | Readonly<{ revision: number; usdt_enabled: boolean }>
  | Readonly<{ revision: number; bnb_enabled: boolean }>;
export const sourceNetworks = ["bsc", "ton", "tron", "ethereum"] as const;
export type SourceNetwork = typeof sourceNetworks[number];
const sourceStates = ["missing", "pending", "ready", "unavailable"] as const;
export type NetworkSourceState = typeof sourceStates[number];
export type NetworkSource = Readonly<{ revision: number; configured: boolean; state: NetworkSourceState }>;
export type NetworkSources = Readonly<Record<SourceNetwork, NetworkSource>>;
export type CoreNetwork = "bitcoin" | "litecoin";
export type CoreEndpoint = Readonly<{url: string; username?: string; password?: string}>;
export type CoreSourceChange = Readonly<{
  revision: number; primary?: CoreEndpoint; reserve?: CoreEndpoint; use_public?: boolean;
  backup_enabled: boolean; issuance_enabled: boolean;
}>;
export type CoreSource = Readonly<{
  revision: number; primary_configured: boolean; reserve_configured: boolean; backup_enabled: boolean;
  issuance_enabled: boolean; state: NetworkSourceState; active: "" | "public" | "primary" | "reserve";
  height: number | null; tip: number | null; checked_at: string | null;
  webhooks: "unknown" | "working" | "unavailable";
}>;
export type NetworkSourceLease = Readonly<{
  current(): boolean;
  networkSources(signal: AbortSignal): Promise<NetworkSources>;
  coreSource(network: CoreNetwork, signal: AbortSignal): Promise<CoreSource>;
  saveCoreSource(network: CoreNetwork, change: CoreSourceChange, signal: AbortSignal): Promise<void>;
  checkCoreSource(network: CoreNetwork, revision: number, target: "primary" | "reserve",
                  endpoint: CoreEndpoint | undefined, signal: AbortSignal): Promise<number>;
  saveNetworkSource(network: SourceNetwork, revision: number, value: string, signal: AbortSignal): Promise<void>;
  checkNetworkSource(network: SourceNetwork, signal: AbortSignal): Promise<NetworkSourceState>;
}>;
export type USDCSetup = Readonly<{
  address: string; enabled: boolean; enrolled: boolean; held: boolean; issuance_enabled: boolean; receiving_ready: boolean;
}>;
const automaticNetwork = { bitcoin: "bitcoin:main", litecoin: "litecoin:main" } as const;
export type AutomaticRail = keyof typeof automaticNetwork;
export type AutomaticReceivingSettings = Readonly<{
  address: string; callbackVersion: number; enabled: boolean; minimum: string; maximum: string;
  confirmations: number; revision: number;
}>;
export type AutomaticReceiver = AutomaticReceivingSettings & Readonly<{
  projectID: string; network: (typeof automaticNetwork)[AutomaticRail];
  rateUSD: string; observedAt: string; watching: boolean; ready: boolean;
}>;
export type ProjectCredentialInfo = Readonly<{
  id: string; label: string; state: "active" | "revoked"; scopes: readonly ("orders:create" | "orders:read")[];
}>;
export type ProjectSetupLease = Partial<NetworkSourceLease> & Readonly<{
  current: () => boolean;
  checkoutAnalytics?(range: AnalyticsRange, signal: AbortSignal): Promise<Analytics>;
  manualFiatPolicy?(forProjectID: string, code: string, catalogue: ManualFiatCatalogue,
                    signal: AbortSignal): Promise<ManualFiatRow>;
  previewManualFiatDraft?(forProjectID: string, code: string, catalogue: ManualFiatCatalogue,
                          input: FiatDraftInput, signal: AbortSignal): Promise<FiatDraftResult>;
  create(name: string, signal: AbortSignal): Promise<GatewayProject>;
  selectCreated?(item: GatewayProject): void;
  address(signal: AbortSignal): Promise<string | null>;
  setAddress(address: string, signal: AbortSignal): Promise<string>;
  bscObservation?(signal: AbortSignal): Promise<BSCObservation>;
  bscSettings?(signal: AbortSignal): Promise<BSCSettings | null>;
  setBSCSettings?(input: BSCSettingsChange, signal: AbortSignal): Promise<BSCSettings>;
  bscUSDC?(signal: AbortSignal): Promise<USDCSetup>;
  setBSCUSDC?(enabled: boolean, signal: AbortSignal, revision?: number): Promise<USDCSetup>;
  bitcoinReceiver?(signal: AbortSignal): Promise<BitcoinReceiver | undefined>;
  setBitcoinReceiver?(address: string, network: BitcoinNetwork, signal: AbortSignal): Promise<BitcoinReceiver>;
  automaticReceiver?(rail: AutomaticRail, signal: AbortSignal): Promise<AutomaticReceiver | null>;
  setAutomaticReceiver?(rail: AutomaticRail, input: AutomaticReceivingSettings, signal: AbortSignal): Promise<AutomaticReceiver>;
  ethereumReadiness?(signal: AbortSignal): Promise<EthereumReadiness>;
  setEthereumAddress?(address: string, callbackAllowed: boolean, signal: AbortSignal): Promise<EthereumReadiness>;
  tronReadiness?(signal: AbortSignal): Promise<TRONReadiness>;
  setTRONAddress?(address: string,callbackAllowed: boolean,signal: AbortSignal): Promise<TRONReadiness>;
  tonAddress?(signal: AbortSignal): Promise<TONOwner | null>;
  tonReadiness?(signal: AbortSignal): Promise<TONReadiness>;
  tonUSDTReadiness?(signal: AbortSignal): Promise<TONIssuance>;
  setTONAddress?(address: string, signal: AbortSignal): Promise<TONOwner>;
  callback(signal: AbortSignal): Promise<ProjectCallback | null>;
  saveCallback(destination: string, signingKey: string, signal: AbortSignal, enableTON?: boolean,
              expected?: ProjectCallback | null): Promise<ProjectCallback>;
  readPaymentReview?(projectID: string, rail: ReviewRail, input: string, signal: AbortSignal): Promise<ReviewResult>;
  originalCurrencyPage?(projectID: string, after: string | undefined, signal: AbortSignal): Promise<OriginalCurrencyPage>;
  originalCurrencyOrder?(projectID: string, tradeID: string, signal: AbortSignal): Promise<OriginalCurrencyOrder>;
  credentials(signal: AbortSignal): Promise<readonly ProjectCredentialInfo[]>;
  issue(label: string, signal: AbortSignal): Promise<ProjectCredential>;
  revoke(id: string, signal: AbortSignal): Promise<readonly ProjectCredentialInfo[]>;
}>;

type Failure = "invalid" | "denied" | "conflict" | "unavailable" | "uncertain";
export class ProjectAPIError extends Error {
  readonly kind: Failure;
  constructor(kind: Failure) { super(kind); this.kind = kind; }
}
const projectRoot = "/api/admin/projects";
const networkSourceRoot = "/api/admin/network-sources";
const projectPattern = /^prj_[0-9a-f]{32}$/;
const addressPattern = /^0x[0-9a-f]{40}$/;
const hasBadText = /[\p{Cc}\p{Cf}\p{Cs}\p{Zl}\p{Zp}]/u;
export function validBSCRPCURL(value: string): boolean {
  if (!value.startsWith("https://") || value.length > 2048 || /[\s\\#]/u.test(value) || hasBadText.test(value)) return false;
  try {
    const parsed = new URL(value);
    const host = parsed.hostname;
    const labels = host.split(".");
    const tld = labels[labels.length - 1];
    return parsed.username === "" && parsed.password === "" && parsed.port === "" &&
      labels.length >= 2 && host.length <= 253 && labels.every(label => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label)) &&
      !!tld && /^[a-z]/.test(tld) && !["localhost","local","localdomain","internal","lan","test","invalid","example","onion"].includes(tld) &&
      host !== "home.arpa" && !host.endsWith(".home.arpa");
  } catch {
    return false;
  }
}

export function validNetworkSource(network: SourceNetwork, value: string): boolean {
  switch (network) {
    case "bsc":
    case "ethereum": return validBSCRPCURL(value);
    case "tron":
    case "ton": return /^[\x21-\x7e]{16,256}$/.test(value);
    default: return false;
  }
}

function networkSourceState(value: unknown): value is NetworkSourceState {
  return sourceStates.some(state => state === value);
}

function decodeNetworkSource(value: unknown): NetworkSource {
  if (!fields(value, ["revision", "configured", "state"]) || !boundedInteger(value.revision, 0) ||
      typeof value.configured !== "boolean" || !networkSourceState(value.state)) {
    throw new ProjectAPIError("unavailable");
  }
  return Object.freeze({ revision: value.revision, configured: value.configured, state: value.state });
}

function fields(value: unknown, expected: readonly string[]): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value) &&
    Object.keys(value).length === expected.length && expected.every(key => Object.hasOwn(value, key));
}

function boundedInteger(value: unknown, minimum: number, maximum = Number.MAX_SAFE_INTEGER): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= minimum && value <= maximum;
}

export function validAutomaticLimits(rail: AutomaticRail, minimum: unknown, maximum: unknown): boolean {
  const atoms = /^[1-9][0-9]{0,15}$/u;
  if (typeof minimum !== "string" || typeof maximum !== "string" ||
      atoms.exec(minimum)?.[0] !== minimum || atoms.exec(maximum)?.[0] !== maximum) return false;
  const low = BigInt(minimum), high = BigInt(maximum);
  return low >= 294n && low <= high && high <= utxoNetwork(automaticNetwork[rail]).maxAtoms;
}

const automaticFields = [
  "project_id", "network", "address", "callback_version", "enabled", "minimum", "maximum", "confirmations",
  "rate_usd", "observed_at", "watching", "ready", "revision",
] as const;

function automaticReceiver(value: unknown, projectID: string, rail: AutomaticRail): AutomaticReceiver | undefined {
  if (!fields(value, automaticFields) || value.project_id !== projectID) return;
  const network = automaticNetwork[rail];
  const { address, callback_version, enabled, minimum, maximum, confirmations, rate_usd,
    observed_at, watching, ready, revision } = value;
  if (value.network !== network || typeof address !== "string" || (address !== "" && !utxoScript(address, network)) ||
      !boundedInteger(callback_version, 0) || !boundedInteger(revision, 0) || !boundedInteger(confirmations, 2, 144) ||
      typeof minimum !== "string" || typeof maximum !== "string" || !validAutomaticLimits(rail, minimum, maximum) ||
      typeof enabled !== "boolean" || typeof watching !== "boolean" || typeof ready !== "boolean" ||
      typeof rate_usd !== "string" || typeof observed_at !== "string" || (!address && watching) ||
      (enabled && (!address || callback_version === 0 || revision === 0)) ||
      (ready && (!enabled || !watching || !rate_usd))) return;
  if (rate_usd === "") {
    if (observed_at !== "") return;
  } else {
    const rate = /^(?:0|[1-9][0-9]{0,8})(?:\.[0-9]{1,8})?$/u.exec(rate_usd);
    const maximumRate = /^1000000000(?:\.0{1,8})?$/u.exec(rate_usd);
    const timestamp = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z$/u;
    if ((rate?.[0] !== rate_usd && maximumRate?.[0] !== rate_usd) || !/[1-9]/u.test(rate_usd) ||
        timestamp.exec(observed_at)?.[0] !== observed_at || !Number.isFinite(Date.parse(observed_at))) return;
  }
  return Object.freeze({ projectID, network, address, callbackVersion: callback_version, enabled, minimum, maximum,
    confirmations, rateUSD: rate_usd, observedAt: observed_at, watching, ready, revision });
}

function sameAutomaticSettings(left: AutomaticReceivingSettings, right: AutomaticReceivingSettings): boolean {
  return left.address === right.address && left.callbackVersion === right.callbackVersion && left.enabled === right.enabled &&
    left.minimum === right.minimum && left.maximum === right.maximum && left.confirmations === right.confirmations;
}
function exactText(value: unknown, max: number): value is string {
  return typeof value === "string" && value.length > 0 && value.trim() === value &&
    [...value].length <= max && !hasBadText.test(value);
}

export function parseGatewayProject(value: unknown): GatewayProject {
  if (!fields(value, ["project_id", "name", "state"]) ||
      typeof value.project_id !== "string" || !projectPattern.test(value.project_id) ||
      !exactText(value.name, 128) || (value.state !== "active" && value.state !== "archived")) {
    throw new ProjectAPIError("unavailable");
  }
  return Object.freeze({ id: value.project_id, name: value.name, state: value.state });
}

export function normalizeReceivingAddress(input: string): string {
  const address = input.trim().toLowerCase();
  if (!addressPattern.test(address) || /^0x0{40}$/.test(address)) throw new ProjectAPIError("invalid");
  return address;
}

export function canonicalTONOwner(input: string): string {
  const raw = input.length === 66 ? /^0:([a-fA-F0-9]{64})$/.exec(input)?.[1] : undefined;
  if (raw && /[1-9a-fA-F]/.test(raw)) return "0:" + raw.toLowerCase();
  if (input.length !== 48 || !/^(?:[A-Za-z0-9_-]{48}|[A-Za-z0-9+/]{48})$/.test(input)) throw new ProjectAPIError("invalid");
  // Friendly base64 is case-sensitive. Testnet and non-basechain tags are refused.
  const bytes = atob(input.replace(/-/g, "+").replace(/_/g, "/"));
  if (bytes.length !== 36 || ![0x11, 0x51].includes(bytes.charCodeAt(0)) || bytes.charCodeAt(1) !== 0) {
    throw new ProjectAPIError("invalid");
  }
  let crc = 0;
  for (const byte of bytes.slice(0, 34)) {
    crc ^= byte.charCodeAt(0) << 8;
    for (let bit = 0; bit < 8; bit++) crc = ((crc << 1) ^ (crc & 0x8000 ? 0x1021 : 0)) & 0xffff;
  }
  const account = Array.from(bytes.slice(2, 34), byte => byte.charCodeAt(0).toString(16).padStart(2, "0")).join("");
  if (crc !== ((bytes.charCodeAt(34) << 8) | bytes.charCodeAt(35)) || !/[1-9a-f]/.test(account)) {
    throw new ProjectAPIError("invalid");
  }
  return "0:" + account;
}

// PUT is a three-field receipt. GET is a separately typed snapshot with
// the method's current readiness; a bare address cannot enable issuance.
function decodeTONOwner(value: unknown): TONOwner | null {
  if (!fields(value, ["address", "address_raw", "network"]) || value.network !== "ton-mainnet") {
    throw new ProjectAPIError("unavailable");
  }
  if (value.address === "" && value.address_raw === "") return null;
  if (typeof value.address !== "string" || !/^UQ[A-Za-z0-9_-]{46}$/.test(value.address) ||
      canonicalTONOwner(value.address) !== value.address_raw) throw new ProjectAPIError("unavailable");
  return Object.freeze({ address: value.address, raw: value.address_raw as string });
}

const tonReadinessFields = ["network", "receiving_ready", "source_state", "issuance_enabled", "callback_ton_compatible"];

function isTONReadinessWire(value: unknown, keys: readonly string[]): value is Record<string, unknown> {
  // Stock owner GET adds diagnostics as a pair. Accept the previous shape too,
  // but never infer whether issuance is safe from the startup topology.
  return fields(value, keys) || (fields(value, [...keys, "ton_source_mode", "reserve_status"]) &&
    tonSourceModes.some(mode => mode === value.ton_source_mode) && value.reserve_status === "not_configured");
}

function decodeTONIssuance(value: Record<string, unknown>): TONIssuance {
  const sourceState = tonSourceStates.find(state => state === value.source_state);
  if (value.network !== "ton-mainnet" || !sourceState || typeof value.receiving_ready !== "boolean" ||
      typeof value.issuance_enabled !== "boolean" || typeof value.callback_ton_compatible !== "boolean" ||
      (value.receiving_ready && sourceState !== "ready")) throw new ProjectAPIError("unavailable");
  return Object.freeze({ sourceState, receivingReady: value.receiving_ready,
    issuanceEnabled: value.issuance_enabled, callbackCompatible: value.callback_ton_compatible });
}

function decodeTONReadiness(value: unknown): TONReadiness {
  if (!isTONReadinessWire(value, ["address", "address_raw", ...tonReadinessFields])) throw new ProjectAPIError("unavailable");
  const issuance = decodeTONIssuance(value);
  const owner = decodeTONOwner({ address: value.address, address_raw: value.address_raw, network: value.network });
  if (issuance.receivingReady && !owner) throw new ProjectAPIError("unavailable");
  // The optional topology is already validated as a pair. Old replies did
  // not contain it and must not acquire an inferred source or reserve state.
  const sourceMode = tonSourceModes.find(mode => mode === value.ton_source_mode);
  return Object.freeze({ ...issuance, owner, ...(sourceMode ? { sourceMode } : {}) });
}

function submittedText(input: string, max: number): string {
  const out = input.trim();
  if (!exactText(out, max)) throw new ProjectAPIError("invalid");
  return out;
}

function callbackURL(input: string): string {
  const value = submittedText(input, 2048);
  // The server also independently validates DNS/IP/egress on delivery.
  const host = /^https:\/\/([a-z0-9.-]+)(?:\/|$)/.exec(value)?.[1] ?? "";
  const labels = host.split(".");
  if (host.length <= 253 && labels.length > 1 && /[a-z]/.test(labels.at(-1) ?? "") &&
      labels.every(label => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label)) &&
      !["localhost", "local", "internal", "invalid", "test"].includes(labels.at(-1) ?? "") &&
      !/[#?\\]/.test(value)) return value;
  throw new ProjectAPIError("invalid");
}

async function readWire(response: Response, limit = 65_536): Promise<unknown> {
  const reader = response.body?.getReader();
  if (!reader) throw new ProjectAPIError("unavailable");
  const decoder = new TextDecoder("utf-8", { fatal: true });
  let wire = "", size = 0;
  try {
    for (;;) {
      const part = await reader.read();
      if (part.done) break;
      size += part.value.byteLength;
      if (size > limit) throw new ProjectAPIError("unavailable");
      wire += decoder.decode(part.value, { stream: true });
    }
    wire += decoder.decode();
    const value: unknown = JSON.parse(wire);
    const canonical = JSON.stringify(value).replace(/[<>&\u2028\u2029]/g,
      ch => "\\u" + ch.charCodeAt(0).toString(16).padStart(4, "0"));
    if (wire !== canonical && wire !== canonical + "\n") throw new ProjectAPIError("unavailable");
    return value;
  } finally {
    await reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
}

type Scope = {
  origin: string;
  csrf: string;
  projectID: string | null;
  current(): boolean;
  confirm(signal: AbortSignal): Promise<boolean>;
};

export function projectSetupLease(scope: Scope, fetcher: typeof fetch = fetch): ProjectSetupLease {
  const current = () => scope.current();
  function projectPath(suffix: "/bitcoin-address" | "/bitcoin-automatic" | "/litecoin-automatic" | "/ethereum-address" | "/tron-address" | "/address" | "/bsc-usdt-observation" | "/bsc-settings" | "/usdc" | "/ton-address" | "/ton-usdt" | "/callback" | "/credentials" | "/original-currency-orders" | "/manual-fiat-policy" | "") {
    if (!scope.projectID || !projectPattern.test(scope.projectID)) throw new ProjectAPIError("denied");
    return projectRoot + "/" + scope.projectID + suffix;
  }
  async function request(path: string, method: "GET" | "POST" | "PUT" | "DELETE", signal: AbortSignal,
                         expected: number, data?: object, requireNoStore = false, maxBytes?: number,
                         allowMissing = false): Promise<unknown> {
    if (!current() || signal.aborted || !/^[a-f0-9]{64}$/.test(scope.csrf)) throw new ProjectAPIError("denied");
    const mutation = method !== "GET";
    const uncertain = () => new ProjectAPIError(mutation ? "uncertain" : "unavailable");
    const controller = new AbortController();
    const abort = () => controller.abort();
    signal.addEventListener("abort", abort, { once: true });
    const clock = setTimeout(abort, 12_000);
    try {
      const response = await fetcher(path, {
        method, credentials: "same-origin", mode: "same-origin", redirect: "error", cache: "no-store",
        headers: { Accept: "application/json", "X-Huetix-CSRF": scope.csrf,
          ...(data === undefined ? {} : { "Content-Type": "application/json" }) },
        signal: controller.signal, ...(data === undefined ? {} : { body: JSON.stringify(data) })
      });
      if (!current() || controller.signal.aborted || response.redirected || response.type !== "basic" ||
          response.url !== scope.origin + path) throw uncertain();
      const contentType = response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase();
      // A Gin router with this optional route absent returns its default
      // plain-text 404. A JSON project denial still follows authorization.
      if (!mutation && allowMissing && response.status === 404 && contentType === "text/plain") {
        await response.body?.cancel();
        return undefined;
      }
      if (contentType !== "application/json" ||
          (requireNoStore && !hasOwnerNoStore(response.headers.get("cache-control")))) throw uncertain();
      const body = await readWire(response, maxBytes);
      if (!current() || controller.signal.aborted) throw uncertain();
      if (fields(body, ["code", "error"]) && body.code === response.status && fields(body.error, ["code"]) &&
          typeof body.error.code === "string") {
        const code = body.error.code;
        if (response.status === 400 && code === "invalid_request") throw new ProjectAPIError("invalid");
        if ((response.status === 403 && code === "auth.session_expired") ||
            (response.status === 404 && code === "project_not_found")) throw new ProjectAPIError("denied");
        if (response.status === 409 &&
            (code === "address_already_assigned" || code === "bsc_settings_conflict" || code === "source_conflict"))
          throw new ProjectAPIError("conflict");
        throw uncertain();
      }
      if (response.status !== expected || !fields(body, ["code", "data"]) || body.code !== expected) throw uncertain();
      return body.data;
    } catch (reason) {
      if (reason instanceof ProjectAPIError && reason.kind !== "unavailable") throw reason;
      throw uncertain();
    } finally {
      clearTimeout(clock);
      signal.removeEventListener("abort", abort);
    }
  }
  async function requestNetworkSource(path: string, method: "GET" | "PUT" | "POST", signal: AbortSignal, data?: object) {
    if (!current() || signal.aborted || !await scope.confirm(signal).catch(() => false) || !current() || signal.aborted)
      throw new ProjectAPIError("denied");
    return request(path, method, signal, 200, data, true, 8192);
  }
  function networkSourcePath(network: SourceNetwork) {
    if (!sourceNetworks.includes(network)) throw new ProjectAPIError("invalid");
    return networkSourceRoot + "/" + network;
  }
  function coreSourcePath(network: CoreNetwork) {
    if (network !== "bitcoin" && network !== "litecoin") throw new ProjectAPIError("invalid");
    return networkSourceRoot + "/" + network + "/core";
  }
  async function readManualFiatPolicy(forProjectID: string, code: string, catalogue: ManualFiatCatalogue,
                                      signal: AbortSignal): Promise<ManualFiatRow> {
    const codes = manualFiatSelection(catalogue, [code]);
    if (!codes) throw new ProjectAPIError("invalid");
    const projectID = scope.projectID;
    if (!projectID || forProjectID !== projectID || !current() || signal.aborted ||
        !await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("denied");
    const data = await request(projectPath("/manual-fiat-policy") + "/" + code,
      "GET", signal, 200, undefined, true, 8192);
    const row = manualFiatRows(data, projectID, codes, catalogue)?.[0];
    if (!row || !await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("unavailable");
    return row;
  }
  async function readOriginalCurrency(path: string, forProject: string, signal: AbortSignal): Promise<unknown> {
    if (scope.projectID !== forProject || !current() || signal.aborted ||
        !await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("denied");
    return request(path, "GET", signal, 200, undefined, true, originalCurrencyMaxWire);
  }
  async function readAddress(signal: AbortSignal): Promise<string | null> {
    const body = await request(projectPath("/address"), "GET", signal, 200);
    if (fields(body, ["address"])) {
      if (body.address === "") return null;
      if (typeof body.address === "string" && addressPattern.test(body.address) && !/^0x0{40}$/.test(body.address)) return body.address;
    }
    throw new ProjectAPIError("unavailable");
  }
  async function readEthereumReadiness(signal: AbortSignal): Promise<EthereumReadiness> {
    const wire = await request(projectPath("/ethereum-address"), "GET", signal, 200);
    const state = ethereumProjectState(wire, scope.projectID!);
    if (!state || !await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("unavailable");
    return state;
  }
  async function readBSCUSDC(signal: AbortSignal): Promise<USDCSetup> {
    const wire = await request(projectPath("/usdc"), "GET", signal, 200, undefined, true);
    const keys = ["address","enabled","enrolled","held","issuance_enabled","receiving_ready"];
    if ((!fields(wire, keys) && !fields(wire, [...keys,"recovery"])) || typeof wire.address !== "string" ||
        (wire.address !== "" && !addressPattern.test(wire.address)) ||
        keys.slice(1).some(k => typeof wire[k] !== "boolean")) throw new ProjectAPIError("unavailable");
    return {address: wire.address, enabled: wire.enabled === true, enrolled: wire.enrolled === true, held: wire.held === true,
      issuance_enabled: wire.issuance_enabled === true, receiving_ready: wire.receiving_ready === true};
  }
  async function readBSCSettings(signal: AbortSignal): Promise<BSCSettings | null> {
    const wire = await request(projectPath("/bsc-settings"), "GET", signal, 200, undefined, true, 1024, true);
    if (wire === undefined) return null;
    if (!fields(wire, ["project_id", "revision", "configured", "usdt_enabled", "bnb_enabled", "bnb_available", "bnb_ready"]) ||
        typeof wire.project_id !== "string" || wire.project_id !== scope.projectID ||
        !boundedInteger(wire.revision, 0) || typeof wire.configured !== "boolean" ||
        typeof wire.usdt_enabled !== "boolean" || typeof wire.bnb_enabled !== "boolean" ||
        typeof wire.bnb_available !== "boolean" || typeof wire.bnb_ready !== "boolean") {
      throw new ProjectAPIError("unavailable");
    }
    return Object.freeze({ projectID: wire.project_id, revision: wire.revision, configured: wire.configured,
      usdtEnabled: wire.usdt_enabled, bnbEnabled: wire.bnb_enabled, bnbAvailable: wire.bnb_available, bnbReady: wire.bnb_ready });
  }
  async function readBitcoinReceiver(signal: AbortSignal): Promise<BitcoinReceiver | undefined> {
    const wire = await request(projectPath("/bitcoin-address"), "GET", signal, 200, undefined, true, 8192, true);
    if (!await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("denied");
    if (wire === undefined) return undefined;
    const state = parseBitcoinReceiver(wire, scope.projectID!);
    if (!state) throw new ProjectAPIError("unavailable");
    return state;
  }
  function automaticPath(rail: AutomaticRail) {
    return projectPath(rail === "bitcoin" ? "/bitcoin-automatic" : "/litecoin-automatic");
  }
  async function readAutomaticReceiver(rail: AutomaticRail, signal: AbortSignal): Promise<AutomaticReceiver | null> {
    if (!Object.hasOwn(automaticNetwork, rail)) throw new ProjectAPIError("invalid");
    const wire = await request(automaticPath(rail), "GET", signal, 200, undefined, true, 8192, true);
    if (wire === undefined) return null;
    const value = automaticReceiver(wire, scope.projectID!, rail);
    if (!value || !await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("unavailable");
    return value;
  }
  async function readTRONReadiness(signal: AbortSignal): Promise<TRONReadiness> {
    const data=await request(projectPath("/tron-address"), "GET", signal, 200);
    const value=await tronProjectState(data,scope.projectID!);
    if (!value || !await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("unavailable");
    return value;
  }
  async function readTONReadiness(signal: AbortSignal): Promise<TONReadiness> {
    try {
      const value = decodeTONReadiness(await request(projectPath("/ton-address"), "GET", signal, 200));
      if (!await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("unavailable");
      return value;
    } catch { throw new ProjectAPIError("unavailable"); }
  }
  async function readTONUSDTReadiness(signal: AbortSignal): Promise<TONIssuance> {
    try {
      const data = await request(projectPath("/ton-usdt"), "GET", signal, 200);
      if (!isTONReadinessWire(data, ["trade_type", ...tonReadinessFields]) || data.trade_type !== "usdt.ton") {
        throw new ProjectAPIError("unavailable");
      }
      const value = decodeTONIssuance(data);
      if (!await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("unavailable");
      return value;
    } catch { throw new ProjectAPIError("unavailable"); }
  }
  async function readTONAddress(signal: AbortSignal): Promise<TONOwner | null> {
    return (await readTONReadiness(signal)).owner;
  }
  function decodeCallback(wire: unknown): ProjectCallback | null {
    const base = ["destination", "version"];
    if (!(fields(wire, base) || fields(wire, [...base, "ton_contract"])) || typeof wire.destination !== "string" ||
        typeof wire.version !== "number" || !Number.isSafeInteger(wire.version) ||
        (wire.ton_contract != null && wire.ton_contract !== "" && wire.ton_contract !== tonCallbackContract)) {
      throw new ProjectAPIError("unavailable");
    }
    const enabled = wire.ton_contract === tonCallbackContract;
    if (wire.destination === "" && wire.version === 0 && !enabled) return null;
    const local = /^https:\/\/[a-z0-9.-]+\/api\/(?:portal|coss)\/demo-local\/prj_[0-9a-f]{32}$/.test(wire.destination) && wire.destination.endsWith("/"+scope.projectID);
    if (wire.version < 1 || (!local && callbackURL(wire.destination) !== wire.destination)) throw new ProjectAPIError("unavailable");
    return Object.freeze({ destination: wire.destination, version: wire.version,
      ...(enabled ? { tonContract: tonCallbackContract } : {}) });
  }
  async function readCallback(signal: AbortSignal): Promise<ProjectCallback | null> {
    try { return decodeCallback(await request(projectPath("/callback"), "GET", signal, 200)); }
    catch { throw new ProjectAPIError("unavailable"); }
  }
  async function readCredentials(signal: AbortSignal): Promise<readonly ProjectCredentialInfo[]> {
    const wire = await request(projectPath("/credentials"), "GET", signal, 200);
    if (!fields(wire, ["items"]) || !Array.isArray(wire.items) || wire.items.length > 256) {
      throw new ProjectAPIError("unavailable");
    }
    let previous = "";
    return Object.freeze(wire.items.map((item: unknown) => {
      if (!fields(item, ["id", "label", "state", "scopes"]) ||
          typeof item.id !== "string" || !credentialPattern.test(item.id) || item.id <= previous ||
          !exactText(item.label, 64) || (item.state !== "active" && item.state !== "revoked") ||
          !Array.isArray(item.scopes) || item.scopes.length === 0 || item.scopes.length > 2 ||
          item.scopes.some(value => value !== "orders:create" && value !== "orders:read") ||
          new Set(item.scopes).size !== item.scopes.length) throw new ProjectAPIError("unavailable");
      previous = item.id;
      return Object.freeze({ id: item.id, label: item.label, state: item.state,
        scopes: Object.freeze([...item.scopes] as ("orders:create" | "orders:read")[]) });
    }));
  }

  return Object.freeze({
    current,
    async checkoutAnalytics(range: AnalyticsRange, signal: AbortSignal) {
      const id = scope.projectID;
      if (!id || !current() || signal.aborted || !/^[a-f0-9]{64}$/.test(scope.csrf) ||
          !await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("denied");
      const path = projectPath("") + checkoutAnalyticsSuffix(range);
      const reply = await fetcher(path, {
        method: "GET", credentials: "same-origin", mode: "same-origin", redirect: "error", cache: "no-store",
        headers: {Accept:"application/json", "X-Huetix-CSRF":scope.csrf}, signal
      });
      if (reply.url !== scope.origin + path || reply.type !== "basic" || reply.redirected || !current()) {
        void reply.body?.cancel().catch(() => undefined);
        throw new ProjectAPIError("unavailable");
      }
      const snapshot = await readCheckoutAnalytics(reply, range, id, signal);
      if (!current() || signal.aborted || !await scope.confirm(signal) || !current() || signal.aborted)
        throw new ProjectAPIError("denied");
      return snapshot;
    },
    async networkSources(signal: AbortSignal): Promise<NetworkSources> {
      const wire = await requestNetworkSource(networkSourceRoot, "GET", signal);
      if (!fields(wire, sourceNetworks)) throw new ProjectAPIError("unavailable");
      return Object.freeze({
        bsc: decodeNetworkSource(wire.bsc), ethereum: decodeNetworkSource(wire.ethereum),
        tron: decodeNetworkSource(wire.tron), ton: decodeNetworkSource(wire.ton),
      });
    },
    async saveNetworkSource(network: SourceNetwork, revision: number, value: string, signal: AbortSignal) {
      if (!boundedInteger(revision, 0, Number.MAX_SAFE_INTEGER - 1) || !validNetworkSource(network, value))
        throw new ProjectAPIError("invalid");
      const wire = await requestNetworkSource(networkSourcePath(network), "PUT", signal, { revision, value });
      if (!fields(wire, ["network", "saved"]) || wire.network !== network || wire.saved !== true)
        throw new ProjectAPIError("uncertain");
    },
    async checkNetworkSource(network: SourceNetwork, signal: AbortSignal): Promise<NetworkSourceState> {
      const wire = await requestNetworkSource(networkSourcePath(network) + "/check", "POST", signal, {});
      if (!fields(wire, ["network", "state"]) || wire.network !== network || !networkSourceState(wire.state))
        throw new ProjectAPIError("uncertain");
      return wire.state;
    },
    async coreSource(network: CoreNetwork, signal: AbortSignal): Promise<CoreSource> {
      const wire = await requestNetworkSource(coreSourcePath(network), "GET", signal);
      if (!fields(wire, ["revision", "primary_configured", "reserve_configured", "backup_enabled", "issuance_enabled",
        "state", "active", "height", "tip", "checked_at", "webhooks"]) ||
        !boundedInteger(wire.revision, 0, Number.MAX_SAFE_INTEGER) || typeof wire.primary_configured !== "boolean" ||
        typeof wire.reserve_configured !== "boolean" || typeof wire.backup_enabled !== "boolean" ||
        typeof wire.issuance_enabled !== "boolean" || !networkSourceState(wire.state) ||
        !(wire.active === "" || wire.active === "public" || wire.active === "primary" || wire.active === "reserve") ||
        !(wire.height === null || boundedInteger(wire.height, 0, Number.MAX_SAFE_INTEGER)) ||
        !(wire.tip === null || boundedInteger(wire.tip, 0, Number.MAX_SAFE_INTEGER)) ||
        !(wire.checked_at === null || typeof wire.checked_at === "string" && Number.isFinite(Date.parse(wire.checked_at))) ||
        !(wire.webhooks === "unknown" || wire.webhooks === "working" || wire.webhooks === "unavailable"))
        throw new ProjectAPIError("unavailable");
      return Object.freeze(wire as CoreSource);
    },
    async saveCoreSource(network: CoreNetwork, change: CoreSourceChange, signal: AbortSignal) {
      const wire = await requestNetworkSource(coreSourcePath(network), "PUT", signal, change);
      if (!fields(wire, ["saved"]) || wire.saved !== true) throw new ProjectAPIError("uncertain");
    },
    async checkCoreSource(network: CoreNetwork, revision: number, target: "primary" | "reserve",
                          endpoint: CoreEndpoint | undefined, signal: AbortSignal) {
      const wire = await requestNetworkSource(coreSourcePath(network) + "/check", "POST", signal,
        {revision, target, ...(endpoint ? {endpoint} : {})});
      if (!fields(wire, ["verified", "height"]) || wire.verified !== true ||
          !boundedInteger(wire.height, 1, Number.MAX_SAFE_INTEGER)) throw new ProjectAPIError("unavailable");
      return wire.height;
    },
    manualFiatPolicy: readManualFiatPolicy,
    async previewManualFiatDraft(forProjectID: string, code: string, catalogue: ManualFiatCatalogue,
                                input: FiatDraftInput, signal: AbortSignal): Promise<FiatDraftResult> {
      if (!manualFiatSelection(catalogue, [code])) throw new ProjectAPIError("invalid");
      if (!scope.projectID || forProjectID !== scope.projectID || !current() || signal.aborted ||
          !await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("denied");
      const data = await request(projectPath("/manual-fiat-policy") + "/" + code + "/draft-preview",
        "POST", signal, 200, input, true, 8192);
      const result = fiatDraftResult(data, code, catalogue.scales[code], input);
      if (!result || !await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("unavailable");
      return result;
    },
    async create(name: string, signal: AbortSignal) {
      const wanted = submittedText(name, 128);
      const wire = await request(projectRoot, "POST", signal, 201, { name: wanted });
      try {
        const got = parseGatewayProject(wire);
        if (got.name === wanted && got.state === "active") return got;
      } catch { /* A malformed 201 is not proof of rollback. */ }
      throw new ProjectAPIError("uncertain");
    },
    address: readAddress,
    async bscObservation(signal: AbortSignal) {
      const wire = await request(projectPath("/bsc-usdt-observation"), "GET", signal, 200, undefined, true);
      const keys = ["project_id","observed_at","address","issuance_prerequisites","finalized_height","max_lag_blocks","cursor_height","cursor_checked"];
      if ((!fields(wire, keys) && !fields(wire, [...keys,"source_cooldown_until"])) || wire.project_id !== scope.projectID ||
          (wire.address !== null && (typeof wire.address !== "string" || !addressPattern.test(wire.address))) ||
          (wire.issuance_prerequisites !== null && typeof wire.issuance_prerequisites !== "boolean")) throw new ProjectAPIError("unavailable");
      return {address:wire.address, prerequisites:wire.issuance_prerequisites};
    },
    bscUSDC: readBSCUSDC,
    bscSettings: readBSCSettings,
    async setBSCSettings(input: BSCSettingsChange, signal: AbortSignal) {
      if (!boundedInteger(input.revision, 0, Number.MAX_SAFE_INTEGER - 1) || Object.keys(input).length !== 2) {
        throw new ProjectAPIError("invalid");
      }
      let matches: (saved: BSCSettings) => boolean;
      if ("rpc_url" in input && validBSCRPCURL(input.rpc_url)) {
        matches = saved => saved.configured;
      } else if ("usdt_enabled" in input && typeof input.usdt_enabled === "boolean") {
        matches = saved => saved.usdtEnabled === input.usdt_enabled;
      } else if ("bnb_enabled" in input && typeof input.bnb_enabled === "boolean") {
        matches = saved => saved.bnbEnabled === input.bnb_enabled;
      } else throw new ProjectAPIError("invalid");
      if (!await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("denied");
      const ack = await request(projectPath("/bsc-settings"), "PUT", signal, 200, input, true, 1024);
      if (!fields(ack, ["project_id", "saved"]) || ack.project_id !== scope.projectID || ack.saved !== true) {
        throw new ProjectAPIError("uncertain");
      }
      const saved = await readBSCSettings(signal).catch(() => null);
      if (!saved || saved.revision <= input.revision || !matches(saved) || !current() || signal.aborted) {
        throw new ProjectAPIError("uncertain");
      }
      return saved;
    },
    async setBSCUSDC(enabled: boolean, signal: AbortSignal, revision?: number) {
      if (!await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("denied");
      const wire = await request(projectPath("/usdc"), "POST", signal, 200, {
        enabled, callback_contract: enabled ? "epusdt-bsc-usdc-v1" : "",
        ...(revision===undefined?{}:{revision})
      });
      if (!fields(wire, ["enabled","version"]) || wire.enabled !== enabled) throw new ProjectAPIError("uncertain");
      const saved = await readBSCUSDC(signal).catch(() => undefined);
      if (!saved || saved.enabled !== enabled || !current() || signal.aborted) throw new ProjectAPIError("uncertain");
      return saved;
    },
    async setAddress(input: string, signal: AbortSignal) {
      const address = normalizeReceivingAddress(input);
      const wire = await request(projectPath("/address"), "PUT", signal, 200, { address });
      if (!fields(wire, ["address"]) || wire.address !== address) throw new ProjectAPIError("uncertain");
      let observed: string | null;
      try { observed = await readAddress(signal); }
      catch { throw new ProjectAPIError("uncertain"); }
      if (observed !== address) throw new ProjectAPIError("uncertain");
      return address;
    },
    bitcoinReceiver: readBitcoinReceiver,
    automaticReceiver: readAutomaticReceiver,
    async setAutomaticReceiver(rail: AutomaticRail, input: AutomaticReceivingSettings, signal: AbortSignal) {
      if (!Object.hasOwn(automaticNetwork, rail) || !utxoScript(input.address, automaticNetwork[rail]) ||
          !validAutomaticLimits(rail, input.minimum, input.maximum) || !boundedInteger(input.confirmations, 2, 144) ||
          !boundedInteger(input.callbackVersion, input.enabled ? 1 : 0) ||
          typeof input.enabled !== "boolean" || !boundedInteger(input.revision, 0, Number.MAX_SAFE_INTEGER - 1)) {
        throw new ProjectAPIError("invalid");
      }
      if (!await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("denied");
      const wire = await request(automaticPath(rail), "PUT", signal, 200, {
        address: input.address, callback_version: input.callbackVersion, enabled: input.enabled,
        minimum: input.minimum, maximum: input.maximum, confirmations: input.confirmations, revision: input.revision,
      }, true, 8192);
      const acknowledged = automaticReceiver(wire, scope.projectID!, rail);
      if (!acknowledged || !sameAutomaticSettings(input, acknowledged) ||
          acknowledged.revision < Math.max(1, input.revision) || acknowledged.revision > input.revision + 1) {
        throw new ProjectAPIError("uncertain");
      }
      const saved = await readAutomaticReceiver(rail, signal).catch(() => null);
      if (!saved || !sameAutomaticSettings(acknowledged, saved) || saved.revision !== acknowledged.revision ||
          !current() || signal.aborted) throw new ProjectAPIError("uncertain");
      return saved;
    },
    async setBitcoinReceiver(address: string, network: BitcoinNetwork, signal: AbortSignal) {
      if ((network !== "bitcoin:main" && network !== "bitcoin:regtest") ||
          !validBitcoinAddress(address, network)) throw new ProjectAPIError("invalid");
      const before = await readBitcoinReceiver(signal);
      if (!before || before.network !== network) throw new ProjectAPIError("denied");
      if (before.address === address) return before;
      if (before.address) throw new ProjectAPIError("conflict");

      try {
        const ack = await request(projectPath("/bitcoin-address"), "PUT", signal, 200, { address }, true, 8192);
        if (!fields(ack, ["project_id", "saved"]) || ack.project_id !== scope.projectID || ack.saved !== true) {
          throw new ProjectAPIError("uncertain");
        }
      } catch (reason) {
        // Reconcile an ambiguous commit with a fresh read under the same
        // owner scope. Never replay a PUT as transport recovery.
        if (!(reason instanceof ProjectAPIError) || reason.kind !== "uncertain") throw reason;
      }
      if (current() && !signal.aborted) {
        try {
          const observed = await readBitcoinReceiver(signal);
          if (observed?.network === network && observed.address === address) return observed;
        } catch { /* A failed readback leaves the result unknown. */ }
      }
      throw new ProjectAPIError("uncertain");
    },
    ethereumReadiness: readEthereumReadiness,
    async setEthereumAddress(address: string, callbackAllowed: boolean, signal: AbortSignal) {
      const hex = ethereumAddressHex(address);
      if (!hex || typeof callbackAllowed !== "boolean") throw new ProjectAPIError("invalid");
      if (!await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("denied");
      const ack = await request(projectPath("/ethereum-address"), "PUT", signal, 200, {
        address, callback_contract: callbackAllowed ? ethereumCallbackContract : ""
      });
      try {
        if (fields(ack, ["project_id", "saved"]) && ack.project_id === scope.projectID && ack.saved === true) {
          const after = await readEthereumReadiness(signal);
          if (after.addressHex === hex && after.callbackCompatible === callbackAllowed) return after;
        }
      } catch { /* A failed readback is not evidence of rollback. */ }
      throw new ProjectAPIError("uncertain");
    },
    tronReadiness: readTRONReadiness,
    async setTRONAddress(address:string,callbackAllowed:boolean,signal:AbortSignal) {
      const hex=await tronRecipientHex(address);
      if (!hex || typeof callbackAllowed!=="boolean") throw new ProjectAPIError("invalid");
      if (!await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("denied");
      const ack=await request(projectPath("/tron-address"),"PUT",signal,200,{
        address:hex,callback_contract:callbackAllowed ? tronCallbackContract : ""
      });
      try {
        if (fields(ack,["project_id","saved"]) && ack.saved===true && ack.project_id===scope.projectID) {
          const after=await readTRONReadiness(signal);
          if (after.addressHex===hex && after.callbackCompatible===callbackAllowed) return after;
        }
      } catch { /* A failed read-back is not evidence of rollback. */ }
      throw new ProjectAPIError("uncertain");
    },
    tonAddress: readTONAddress,
    tonReadiness: readTONReadiness,
    tonUSDTReadiness: readTONUSDTReadiness,
    async setTONAddress(input: string, signal: AbortSignal) {
      const raw = canonicalTONOwner(input);
      const wire = await request(projectPath("/ton-address"), "PUT", signal, 200, { address: raw });
      try {
        const saved = decodeTONOwner(wire), observed = await readTONAddress(signal);
        if (saved?.raw === raw && observed?.raw === raw && observed.address === saved.address) return observed;
      } catch { /* A malformed success or failed read-back cannot resolve the write. */ }
      throw new ProjectAPIError("uncertain");
    },
    callback: readCallback,
    async saveCallback(input: string, signingKey: string, signal: AbortSignal, enableTON = false,
                       expected?: ProjectCallback | null) {
      const local = input === "" && signingKey === "" && !enableTON && expected === null;
      const destination = local ? "" : callbackURL(input);
      if (!local && !/^[!-~]{16,256}$/.test(signingKey)) throw new ProjectAPIError("invalid");
      if (expected !== undefined) {
        let fresh: ProjectCallback | null;
        try {
          fresh = await readCallback(signal);
          if (!await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("denied");
        } catch { throw new ProjectAPIError("denied"); }
        if (fresh?.version !== expected?.version || fresh?.destination !== expected?.destination ||
            fresh?.tonContract !== expected?.tonContract) throw new ProjectAPIError("conflict");
      }
      const wire = await request(projectPath("/callback"), "POST", signal, 200, { destination, signing_key: signingKey,
        ...(enableTON ? { ton_contract: tonCallbackContract } : {}), ...(local ? { local_confirmation: true } : {}) });
      let saved: ProjectCallback | null, observed: ProjectCallback | null;
      try { saved = decodeCallback(wire); observed = await readCallback(signal); }
      catch { throw new ProjectAPIError("uncertain"); }
      if (!saved || !observed || (local ? !saved.destination.endsWith("/api/portal/demo-local/"+scope.projectID) : saved.destination !== destination) || observed.destination !== saved.destination || observed.version !== saved.version ||
          (enableTON && observed.tonContract !== tonCallbackContract)) throw new ProjectAPIError("uncertain");
      if (expected !== undefined && (!await scope.confirm(signal).catch(() => false) || !current() || signal.aborted)) {
        throw new ProjectAPIError("uncertain");
      }
      if (expected?.tonContract && !enableTON && observed.tonContract) {
        // The backend keeps unchanged destination/key on its original
        // version. Do not report that opting out succeeded in this case.
        if (observed.version === expected.version) throw new ProjectAPIError("invalid");
        throw new ProjectAPIError("uncertain");
      }
      return observed;
    },
    async readPaymentReview(projectID: string, rail: ReviewRail, input: string, signal: AbortSignal) {
      const lookup = parseReviewLookup(rail, input);
      if (!lookup) throw new ProjectAPIError("invalid");
      if (scope.projectID !== projectID || !current() || signal.aborted ||
          !await scope.confirm(signal) || !current() || signal.aborted) throw new ProjectAPIError("denied");
      const wire = await request(projectPath("") + reviewSuffix(lookup), "GET", signal, 200, undefined, true);
      const result = decodeReview(wire, lookup);
      if (!result) throw new ProjectAPIError("unavailable");
      if (!current() || signal.aborted || !await scope.confirm(signal) || !current() || signal.aborted)
        throw new ProjectAPIError("denied");
      return result;
    },
    async originalCurrencyPage(projectID: string, after: string | undefined, signal: AbortSignal) {
      const query = originalCurrencyQuery(projectID, after);
      if (!query) throw new ProjectAPIError("invalid");
      const raw = await readOriginalCurrency(projectPath("/original-currency-orders") + query, projectID, signal);
      const page = decodeOriginalCurrencyPage(raw, projectID, after);
      if (!page) throw new ProjectAPIError("unavailable");
      if (!current() || signal.aborted || !await scope.confirm(signal) || !current() || signal.aborted)
        throw new ProjectAPIError("denied");
      return page;
    },
    async originalCurrencyOrder(projectID: string, tradeID: string, signal: AbortSignal) {
      const id = originalCurrencyTrade(tradeID);
      if (!id) throw new ProjectAPIError("invalid");
      const raw = await readOriginalCurrency(projectPath("/original-currency-orders") + "/" + id, projectID, signal);
      const order = decodeOriginalCurrencyOrder(raw, id);
      if (!order) throw new ProjectAPIError("unavailable");
      if (!current() || signal.aborted || !await scope.confirm(signal) || !current() || signal.aborted)
        throw new ProjectAPIError("denied");
      return order;
    },
    credentials: readCredentials,
    async issue(input: string, signal: AbortSignal) {
      const label = submittedText(input, 64);
      const wire = await request(projectPath("/credentials"), "POST", signal, 201, { label });
      if (!fields(wire, ["id", "label", "secret"]) || wire.label !== label ||
          typeof wire.id !== "string" || !credentialPattern.test(wire.id) ||
          typeof wire.secret !== "string" || !secretPattern.test(wire.secret) ||
          base64url.indexOf(wire.secret.at(-1)!) % 4 !== 0) throw new ProjectAPIError("uncertain");
      const same = await scope.confirm(signal).catch(() => false);
      if (!same || !current() || signal.aborted) throw new ProjectAPIError("uncertain");
      return Object.freeze({ id: wire.id, label, secret: wire.secret });
    },
    async revoke(id: string, signal: AbortSignal) {
      if (!credentialPattern.test(id)) throw new ProjectAPIError("invalid");
      const wire = await request(projectPath("/credentials") + "/" + id, "DELETE", signal, 200);
      if (!fields(wire, ["id", "state"]) || wire.id !== id || wire.state !== "revoked") {
        throw new ProjectAPIError("uncertain");
      }
      let observed: readonly ProjectCredentialInfo[];
      try { observed = await readCredentials(signal); }
      catch { throw new ProjectAPIError("uncertain"); }
      if (!observed.some(item => item.id === id && item.state === "revoked")) throw new ProjectAPIError("uncertain");
      return observed;
    }
  });
}

// Wire identifiers are fixed by the provider; fail closed rather than accept arbitrary path segments.
const base64url = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
const credentialPattern = /^key_[0-9a-f]{32}$/;
const secretPattern = /^hxp1_[A-Za-z0-9_-]{43}$/;
