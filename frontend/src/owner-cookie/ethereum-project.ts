export const ethereumUSDT = "usdt.erc20";
export const ethereumUSDTContract = "0xdac17f958d2ee523a2206206994597c13d831ec7";
export const ethereumUSDC = "usdc.erc20";
export const ethereumUSDCContract = "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48";
export const ethereumNative = "ethereum.eth";
export const ethereumOrderContract = "ethereum-amount-v1";
export const ethereumCallbackContract = "epusdt-ethereum-v1";
export const ethereumMethods = [ethereumUSDT, ethereumUSDC, ethereumNative] as const;
export type EthereumMethod = typeof ethereumMethods[number];

export function isEthereumMethod(value: unknown): value is EthereumMethod {
  return value === ethereumUSDT || value === ethereumUSDC || value === ethereumNative;
}

export const ethereumRail = {
  [ethereumUSDT]: { asset: "USDT", contract: ethereumUSDTContract, quote: "coinbase-exchange-usdt-usd-ticker-v1",
    capability: "usdt", decimals: 6, stepDecimals: 2, policy: "ethereum-token-cent-allocation-v1" },
  [ethereumUSDC]: { asset: "USDC", contract: ethereumUSDCContract, quote: "kraken-spot-usdc-usd-eth-v1",
    capability: "usdc", decimals: 6, stepDecimals: 2, policy: "ethereum-token-cent-allocation-v1" },
  [ethereumNative]: { asset: "ETH", contract: null, quote: "kraken-spot-eth-usd-eth-v1",
    capability: "eth", decimals: 18, stepDecimals: 6, policy: "ethereum-native-micro-allocation-v1" }
} as const;

export function ethereumAssetLabel(method: EthereumMethod): string {
  return ethereumRail[method].asset + " (Ethereum)";
}

// Never lowercase the submitted string. The server validates mixed-case
// EIP-55, controls address exclusions and returns the checksummed display.
export function ethereumAddressHex(value: unknown): string | undefined {
  if (typeof value === "string" && value.length === 42 && /^0x[0-9a-fA-F]{40}$/.test(value) &&
      !/^0x0{40}$/.test(value)) return value.toLowerCase();
}

type EthereumRailReadiness = Readonly<{ receiving_ready: boolean; issuance_enabled: boolean; quote_ready: boolean }>;
export type EthereumReadiness = Readonly<{
  projectID: string; address: string; addressHex: string; callbackCompatible: boolean;
  usdt: EthereumRailReadiness; usdc?: EthereumRailReadiness; eth?: EthereumRailReadiness;
}>;

export function canIssueEthereum(state: EthereumReadiness | undefined, method: EthereumMethod): boolean {
  if (!state?.address || !state.callbackCompatible || !isEthereumMethod(method)) return false;
  const rail = state[ethereumRail[method].capability];
  return !!rail?.receiving_ready && rail.issuance_enabled && rail.quote_ready;
}
export function canIssueEthereumUSDT(state: EthereumReadiness | undefined): boolean {
  return canIssueEthereum(state, ethereumUSDT);
}

function exact(value: unknown, keys: readonly string[]): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value) &&
    Object.keys(value).length === keys.length && keys.every(key => Object.hasOwn(value, key));
}

function decodeReadiness(value: unknown, address: string): EthereumRailReadiness | undefined {
  if (!exact(value, ["receiving_ready", "issuance_enabled", "quote_ready"])) return;
  const { receiving_ready, issuance_enabled, quote_ready } = value;
  if (typeof receiving_ready === "boolean" && typeof issuance_enabled === "boolean" && typeof quote_ready === "boolean" &&
      (address || !receiving_ready)) return Object.freeze({ receiving_ready, issuance_enabled, quote_ready });
}

export function ethereumProjectState(value: unknown, projectID: string): EthereumReadiness | undefined {
  const fields = ["project_id", "address", "address_hex", "callback_compatible", "usdt"];
  // The current GET may also report ERC-20 startup configuration.
  // It is not a readiness signal for any method, including native ETH.
  if (value && typeof value === "object" && Object.hasOwn(value, "ethereum_token_source_mode")) {
    const mode = (value as Record<string, unknown>).ethereum_token_source_mode;
    if (mode !== "not_configured" && mode !== "configuration_refused" && mode !== "primary_only") return;
    fields.push("ethereum_token_source_mode");
  }
  if (!(exact(value, fields) || exact(value, [...fields, "usdc"]) || exact(value, [...fields, "eth"]) ||
        exact(value, [...fields, "usdc", "eth"])) || value.project_id !== projectID || typeof value.address !== "string" || typeof value.address_hex !== "string" ||
      typeof value.callback_compatible !== "boolean" ||
      (value.address ? ethereumAddressHex(value.address) !== value.address_hex : value.address_hex !== "")) return;
  const usdt = decodeReadiness(value.usdt, value.address);
  if (!usdt) return;
  // Older schema revisions omit capabilities. An invalid optional rail
  // never enables payments or disables another independently verified rail.
  const usdc = decodeReadiness(value.usdc, value.address);
  const eth = decodeReadiness(value.eth, value.address);
  return Object.freeze({ projectID, address: value.address, addressHex: value.address_hex,
    callbackCompatible: value.callback_compatible, usdt, ...(usdc ? { usdc } : {}), ...(eth ? { eth } : {}) });
}

export const ethereumSetupCopy = {
  en: {
    address: "Ethereum receiving address",
    callback: "This project's webhook receiver supports signed Ethereum payment notifications.",
    network: "Use a wallet on Ethereum mainnet. Never enter a private key or seed phrase.",
    ready: "New invoices available",
    notReady: "New invoices unavailable",
    nativeCompatibility: "Compatibility note: ordinary ETH invoices do not support receiving addresses that use EIP-7702 delegation. This is not a check of your address. USDT and USDC are checked separately.",
  },
  ru: {
    address: "Адрес для получения в Ethereum",
    callback: "Приёмник вебхуков проекта поддерживает подписанные уведомления об оплате в Ethereum.",
    network: "Укажите адрес своего кошелька в основной сети Ethereum. Не вводите приватный ключ или seed-фразу.",
    ready: "Можно выставлять счета",
    notReady: "Новые счета пока недоступны",
    nativeCompatibility: "Совместимость: обычные счета в ETH не поддерживают адреса с делегированием EIP-7702. Это не результат проверки вашего адреса. Готовность USDT и USDC проверяется отдельно.",
  },
  "zh-CN": {
    address: "以太坊收款地址",
    callback: "本项目的 Webhook 接收端支持已签名的以太坊付款通知。",
    network: "请使用以太坊主网钱包地址。不要输入私钥或助记词。",
    ready: "可创建账单",
    notReady: "暂不可创建账单",
    nativeCompatibility: "兼容性说明：普通 ETH 账单不支持采用 EIP-7702 委托的收款地址。这不是对您的地址的核验结果。USDT 和 USDC 的可用性单独核验。",
  },
} as const;
