import { publicP2WPKHScript } from "../owner-cookie/public-utxo-address.ts";
import {
  bitcoinOrderMethod, bitcoinOrderContract, type BitcoinReceiver, type BitcoinNetwork
} from "../owner-cookie/bitcoin-receiver.ts";

export const litecoinOrderMethod = "litecoin.ltc";
export const litecoinOrderContract = "litecoin-v1";
export type LitecoinNetwork = "litecoin:main" | "litecoin:regtest";
export type UTXONetwork = BitcoinNetwork | LitecoinNetwork;
export type UTXOMethod = typeof bitcoinOrderMethod | typeof litecoinOrderMethod;

const networks = {
  "bitcoin:main": { method: bitcoinOrderMethod, contract: bitcoinOrderContract, asset: "BTC", hrp: "bc", maxAtoms: 2_100_000_000_000_000n },
  "bitcoin:regtest": { method: bitcoinOrderMethod, contract: bitcoinOrderContract, asset: "BTC", hrp: "bcrt", maxAtoms: 2_100_000_000_000_000n },
  "litecoin:main": { method: litecoinOrderMethod, contract: litecoinOrderContract, asset: "LTC", hrp: "ltc", maxAtoms: 8_400_000_000_000_000n },
  "litecoin:regtest": { method: litecoinOrderMethod, contract: litecoinOrderContract, asset: "LTC", hrp: "rltc", maxAtoms: 8_400_000_000_000_000n }
} as const;

export function isUTXONetwork(value: unknown): value is UTXONetwork {
  return typeof value === "string" && Object.hasOwn(networks, value);
}

export function isUTXOMethod(value: unknown): value is UTXOMethod {
  return value === bitcoinOrderMethod || value === litecoinOrderMethod;
}

export function utxoNetwork(network: UTXONetwork) {
  return networks[network];
}

export function utxoAddressPrefix(network: UTXONetwork): string {
  return networks[network].hrp + "1q";
}

export function utxoScript(value: unknown, network: UTXONetwork): string | undefined {
  return publicP2WPKHScript(value, networks[network].hrp);
}

export type LitecoinReceiver = Omit<BitcoinReceiver, "network"> & Readonly<{ network: LitecoinNetwork }>;
export type UTXOReceiver = BitcoinReceiver | LitecoinReceiver;
export type ReceiverLease<T extends UTXOReceiver> = Readonly<{
  current(): boolean;
  read(signal: AbortSignal): Promise<T | undefined>;
  save(address: string, network: T["network"], signal: AbortSignal): Promise<T>;
}>;

export function parseLitecoinReceiver(value: unknown, projectID: string): LitecoinReceiver | undefined {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return;
  const { project_id, network, address, watching, ready, confirmations, rate_usd } = value as Record<string, unknown>;
  if (Object.keys(value).length !== 7 || project_id !== projectID ||
      (network !== "litecoin:main" && network !== "litecoin:regtest") || typeof address !== "string" ||
      (address !== "" && !utxoScript(address, network)) ||
      typeof watching !== "boolean" || typeof ready !== "boolean" ||
      typeof confirmations !== "number" || !Number.isSafeInteger(confirmations) || confirmations < 0 || confirmations > 144 ||
      typeof rate_usd !== "string" || rate_usd.length > 64 ||
      (rate_usd !== "" && (/^(?:0|[1-9][0-9]*)(?:\.[0-9]{1,8})?$/u.exec(rate_usd)?.[0] !== rate_usd || !/[1-9]/u.test(rate_usd))) ||
      (!address && watching) || (ready && (!watching || confirmations < 2 || !rate_usd))) return;
  return Object.freeze({ projectID, network, address, watching, ready, confirmations, rateUSD: rate_usd });
}
