// Server-side wiring for a single project. Inputs come from your own trusted
// configuration and persisted shop orders, never from the buyer's query string.
import type { IncomingMessage, ServerResponse } from 'node:http';
import type { DatabaseSync } from 'node:sqlite';
import { prepareShop, checkout, hasCredit, receivePayment, type StoreConfig, type ShopOrder } from './shop.mjs';

export function merchant(db: DatabaseSync, config: StoreConfig, webhook: URL,
  signingKeys: ReadonlyMap<string, Uint8Array>) {
  if (webhook.protocol !== 'https:' || webhook.search || webhook.hash || webhook.username ||
      webhook.password || !Array.isArray(config.confirmedRules) ||
      config.confirmedRules.some(r => !Number.isSafeInteger(r.from) || !Number.isSafeInteger(r.to) || r.from >= r.to)) throw new Error('invalid merchant configuration');
  const { projectId } = config;
  const endpoint = { projectId, signingKeys, callbackURL: webhook.href };
  const host = webhook.host, path = webhook.pathname;
  const client = { ...config, ...endpoint, confirmedRules: config.confirmedRules.map(rule => ({ ...rule })) };
  prepareShop(db);
  return {
    checkout: (order: ShopOrder) => checkout(db, client, order),
    credited: (shopOrder: string) => hasCredit(db, projectId, shopOrder),
    // Mount on the designated HTTPS listener, before any body parsers.
    async notify(req: IncomingMessage, res: ServerResponse) {
      if (req.method !== 'POST' || req.headersDistinct.host?.length !== 1 ||
          req.headers.host !== host || req.url !== path) {
        res.writeHead(404).end();
        return;
      }
      try {
        await receivePayment(db, req, endpoint);
      } catch {
        if (!res.destroyed) res.writeHead(503).end();
        return;
      }
      res.writeHead(200).end();
    },
  };
}
