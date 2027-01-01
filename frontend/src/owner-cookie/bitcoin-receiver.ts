import { publicP2WPKHScript } from "./public-utxo-address.ts";

const bitcoinNetworks = { "bitcoin:main": "bc", "bitcoin:regtest": "bcrt" } as const;
export type BitcoinNetwork = keyof typeof bitcoinNetworks;

export type BitcoinReceiver = Readonly<{
  projectID: string;
  network: BitcoinNetwork;
  address: string;
  watching: boolean;
  ready: boolean;
  confirmations: number;
  rateUSD: string;
}>;

export function bitcoinAddressPrefix(network: BitcoinNetwork): string {
  return bitcoinNetworks[network] + "1q";
}

export function validBitcoinAddress(value: unknown, network: BitcoinNetwork): value is string {
  return bitcoinScript(value, network) !== undefined;
}

export function bitcoinScript(value: unknown, network: BitcoinNetwork): string | undefined {
  return publicP2WPKHScript(value, bitcoinNetworks[network]);
}

export const bitcoinOrderMethod = "bitcoin.btc";
export const bitcoinOrderContract = "bitcoin-v1";

export function parseBitcoinReceiver(value: unknown, projectID: string): BitcoinReceiver | undefined {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return;
  const { project_id, network, address, watching, ready, confirmations, rate_usd } = value as Record<string, unknown>;
  if (Object.keys(value).length !== 7 || project_id !== projectID ||
      (network !== "bitcoin:main" && network !== "bitcoin:regtest") ||
      (address !== "" && !validBitcoinAddress(address, network)) ||
      typeof watching !== "boolean" || typeof ready !== "boolean" ||
      typeof confirmations !== "number" || !Number.isSafeInteger(confirmations) || confirmations < 0 ||
      typeof rate_usd !== "string" || rate_usd.length > 64 ||
      (rate_usd !== "" && (/^(?:0|[1-9][0-9]*)(?:\.[0-9]+)?$/u.exec(rate_usd)?.[0] !== rate_usd || !/[1-9]/u.test(rate_usd))) ||
      (!address && watching) || (ready && (!watching || !confirmations || !rate_usd))) return;
  return Object.freeze({ projectID, network, address, watching, ready, confirmations, rateUSD: rate_usd });
}
