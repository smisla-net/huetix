import { createHash, createHmac, timingSafeEqual } from 'node:crypto';
import { request } from 'node:https';
import { isIP } from 'node:net';
import { TextDecoder } from 'node:util';

const ORDER_PATH = '/api/merchant/v1/order';
const CONNECTION_PATH = '/api/merchant/v1/connection';
const CONNECTION_PROOF = Buffer.from('{"same_project":true}', 'utf8');
const PROJECT = /^prj_[a-f0-9]{32}$/;
const BODY_LIMIT = 64 * 1024;
const BASE_METHOD = 'usdt.bep20';
const TON_CONTRACT = 'ton-memo-v1';
const TON_USDT_MASTER = 'EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs';
const TON_MEMO = /^[1-9][0-9]{7}$/;
const TON_FRIENDLY = /^[A-Za-z0-9_-]{48}$/;
const TON_MAX_RAW = '1329227995784915872903807060280344575';
const TON_AMOUNT_POLICY = 'ton-invoice-exact-v1';
const TON_MATCHING_POLICY = 'ton-invoice-memo-v1';
const ORIGIN = /^https:\/\/([A-Za-z0-9.-]+)(?::([0-9]{1,5}))?\/?$/;
const DNS_LABEL = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/;
const TRADE = /^[A-Za-z0-9]{18}$/;
const TOKEN = /^hxp1_[A-Za-z0-9_-]{43}$/;
const REQUEST_ID = /^[0-9a-f]{32}$/;
const USD = /^(?:0|[1-9][0-9]{0,28})(?:\.[0-9]{1,2})?$/;
const DECIMAL = /^(?:0|[1-9][0-9]*)(?:\.[0-9]+)?$/;
const RAW = /^(?:0|[1-9][0-9]*)$/;
const CONTROL = /[\p{Cc}\p{Cs}]/u;
const EDGE_SPACE = /^\p{White_Space}|\p{White_Space}$/u;
const TEXT = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true });
const CODES = {
  400: ['invalid_request', 'memo_contract_required'],
  401: ['credential_authentication_failed'],
  404: ['order_not_found'],
  409: ['intent_conflict', 'amount_capacity_exhausted'],
  503: ['payment_not_ready', 'order_create_unavailable', 'order_read_unavailable'],
};

export class HuetixError extends Error {
  constructor(code, httpStatus = null, { outcomeUnknown = false, requestId = null } = {}) {
    super(httpStatus === null ? code : code + ' (HTTP ' + httpStatus + ')');
    this.name = new.target.name;
    this.code = code;
    this.httpStatus = httpStatus;
    this.outcomeUnknown = outcomeUnknown;
    this.requestId = full(REQUEST_ID, requestId) ? requestId : null;
    Object.freeze(this);
  }
}
export class HuetixAPIError extends HuetixError {}
export class HuetixProtocolError extends HuetixError {}
export class HuetixTransportError extends HuetixError {}

function full(pattern, text) {
  return typeof text === 'string' && pattern.exec(text)?.[0] === text;
}

function parseOrigin(value) {
  const m = typeof value === 'string' ? ORIGIN.exec(value) : null;
  if (!m || m[0] !== value) throw new TypeError('checkoutOrigin must be a configured HTTPS origin');
  const hostname = m[1].toLowerCase();
  const port = m[2] === undefined ? 443 : Number(m[2]);
  if (hostname.length > 253 || !hostname.includes('.') ||
      !hostname.split('.').every((label) => full(DNS_LABEL, label)) || port < 1 || port > 65535) {
    throw new TypeError('invalid checkout origin');
  }
  // Do not let WHATWG URL serialization erase an explicitly configured :443.
  const authority = hostname + (m[2] === undefined ? '' : ':' + m[2]);
  return Object.freeze({ base: 'https://' + authority, authority, hostname, port });
}

function validToken(value) {
  return full(TOKEN, value) && Buffer.from(value.slice(5), 'base64url').toString('base64url') === value.slice(5);
}

function requireReference(value) {
  if (typeof value !== 'string' || value === '' || EDGE_SPACE.test(value) ||
      CONTROL.test(value) || Buffer.byteLength(value, 'utf8') > 128) {
    throw new TypeError('invalid externalOrderId');
  }
}

function positiveMoney(regex, value) {
  return full(regex, value) && /[1-9]/.test(value);
}

function decimalKey(value) {
  const [whole, fraction = ''] = value.split('.');
  return whole + '.' + fraction.replace(/0+$/, '');
}

function isNonemptyText(value) {
  return typeof value === 'string' && value.length > 0 && !CONTROL.test(value);
}

function field(data, key, optional = false) {
  const value = data[key];
  if (optional && value == null) return null;
  if (!isNonemptyText(value)) throw new Error('invalid field');
  return value;
}

// Keep JSON numeric tokens distinct from strings and from rounded JS numbers.
// This permits additive unknown fields without accepting 2.0, 2e0, or an
// unsafe integer as a known status, epoch, or chain ID. Duplicate keys fail.
class WireNumber {
  constructor(raw) { this.raw = raw; }
}

function object(value) {
  return typeof value === 'object' && value !== null && Object.getPrototypeOf(value) === null;
}

function integer(value) {
  if (!(value instanceof WireNumber) || !full(RAW, value.raw)) return null;
  const n = Number(value.raw);
  return Number.isSafeInteger(n) && n > 0 ? n : null;
}

function intField(data, key, optional = false) {
  if (optional && data[key] == null) return null;
  const n = integer(data[key]);
  if (n === null) throw new Error('invalid integer');
  return n;
}

function strictPacket(buffer) {
  try {
    const text = TEXT.decode(buffer);
    const ws = /[ \t\r\n]*/y;
    const lex = /"(?:[^"\\\x00-\x1f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"|[[\]{}:,]|true|false|null|-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?/y;
    let cursor = 0;
    let cached;
    function take() {
      if (cached !== undefined) {
        const v = cached;
        cached = undefined;
        return v;
      }
      ws.lastIndex = cursor;
      ws.exec(text);
      cursor = ws.lastIndex;
      if (cursor === text.length) return null;
      lex.lastIndex = cursor;
      const match = lex.exec(text);
      if (!match) throw new Error('bad JSON');
      cursor = lex.lastIndex;
      return match[0];
    }
    function peek() { cached = take(); return cached; }
    function want(token) {
      if (take() !== token) throw new Error('bad JSON');
    }
    function read(depth) {
      if (depth > 24) throw new Error('bad JSON');
      const token = take();
      if (token === '{') {
        const result = Object.create(null);
        if (peek() === '}') { take(); return result; }
        do {
          const key = take();
          if (key?.[0] !== '"') throw new Error('bad JSON');
          const decoded = JSON.parse(key);
          if (Object.hasOwn(result, decoded)) throw new Error('bad JSON');
          want(':');
          result[decoded] = read(depth + 1);
        } while (peek() === ',' && take());
        want('}');
        return result;
      }
      if (token === '[') {
        const result = [];
        if (peek() === ']') { take(); return result; }
        do { result.push(read(depth + 1)); } while (peek() === ',' && take());
        want(']');
        return result;
      }
      if (token === 'true') return true;
      if (token === 'false') return false;
      if (token === 'null') return null;
      if (token?.[0] === '"') return JSON.parse(token);
      if (token && /^[-0-9]/.test(token)) return new WireNumber(token);
      throw new Error('bad JSON');
    }
    const value = read(0);
    return take() === null && object(value) ? value : null;
  } catch {
    return null;
  }
}

// Stock checkout stores a nonbounceable mainnet basechain address. The
// friendly QR target and raw account must encode the same 256-bit owner.
function canonicalTONRecipient(friendly, raw) {
  if (!full(TON_FRIENDLY, friendly)) return false;
  const bytes = Buffer.from(friendly, 'base64url');
  if (bytes.length !== 36 || bytes[0] !== 0x51 || bytes[1] !== 0 ||
      bytes.toString('base64url') !== friendly) return false;
  let crc = 0;
  for (const byte of bytes.subarray(0, 34)) {
    crc ^= byte << 8;
    for (let bit = 0; bit < 8; bit++) crc = ((crc << 1) ^ ((crc & 0x8000) ? 0x1021 : 0)) & 0xffff;
  }
  return crc === bytes.readUInt16BE(34) && raw === '0:' + bytes.subarray(2, 34).toString('hex');
}

// The known TON v1 wire must represent one complete payable intent. Unknown
// future rails keep the generic optional-field handling below.
function validateTON(data, order, requestedContract) {
  if (order.tradeType !== 'ton.gram' && order.tradeType !== 'usdt.ton') return true;
  const usdt = order.tradeType === 'usdt.ton';
  const crypto = usdt ? 'USDT' : 'GRAM';
  const decimals = usdt ? 6 : 9;
  const raw = order.amountRaw;
  if ((order.created !== null && requestedContract !== TON_CONTRACT) ||
      order.paymentContract !== TON_CONTRACT || order.network !== 'ton-mainnet' ||
      !(data.network_global_id instanceof WireNumber) || data.network_global_id.raw !== '-239' ||
      data.amount_policy !== TON_AMOUNT_POLICY || data.matching_policy !== TON_MATCHING_POLICY ||
      data.chain_id !== null || data.token_contract !== (usdt ? TON_USDT_MASTER : null) ||
      order.decimals !== decimals || order.crypto !== crypto || order.rateUnit !== 'USD/' + crypto ||
      order.memoRequired !== true || !full(TON_MEMO, order.memo) || !canonicalTONRecipient(order.address, data.address_raw) ||
      !positiveMoney(RAW, raw) || raw.length > TON_MAX_RAW.length ||
      (raw.length === TON_MAX_RAW.length && raw > TON_MAX_RAW)) {
    return false;
  }
  const [whole, fraction = ''] = order.amount.split('.');
  if (fraction.length > decimals || (whole + fraction.padEnd(decimals, '0')).replace(/^0+/, '') !== raw) {
    return false;
  }
  const jetton = usdt ? 'jetton=' + TON_USDT_MASTER + '&' : '';
  return order.paymentUri === 'ton://transfer/' + order.address + '?' + jetton +
    'amount=' + raw + '&text=' + order.memo;
}

const UTXO_PROFILES = new Map([
  ['bitcoin:main', { method: 'bitcoin.btc', contract: 'bitcoin-v1', asset: 'BTC', hrp: 'bc', window: 6, maxAtoms: 2100000000000000n }],
  ['litecoin:main', { method: 'litecoin.ltc', contract: 'litecoin-v1', asset: 'LTC', hrp: 'ltc', window: 24, maxAtoms: 8400000000000000n }],
  ['bitcoin:regtest', { method: 'bitcoin.btc', contract: 'bitcoin-v1', asset: 'BTC', hrp: 'bcrt', window: 6, maxAtoms: 2100000000000000n }],
  ['litecoin:regtest', { method: 'litecoin.ltc', contract: 'litecoin-v1', asset: 'LTC', hrp: 'rltc', window: 24, maxAtoms: 8400000000000000n }],
]);
const BECH32 = 'qpzry9x8gf2tvdw0s3jn54khce6mua7l';
const BECH32_GENERATORS = [0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3];

function utxoRecipientScript(hrp, address) {
  if (typeof address !== 'string' || address.length !== hrp.length + 40 || !address.startsWith(hrp + '1q')) return null;
  const symbols = [...address.slice(hrp.length + 1)].map((ch) => BECH32.indexOf(ch));
  if (symbols.includes(-1)) return null;
  const prefix = [...hrp].map((ch) => ch.charCodeAt(0));
  const values = [...prefix.map((ch) => ch >> 5), 0, ...prefix.map((ch) => ch & 31), ...symbols];
  let check = 1;
  for (const value of values) {
    const top = check >>> 25;
    check = ((check & 0x1ffffff) << 5) ^ value;
    for (const [index, generator] of BECH32_GENERATORS.entries()) {
      if (top & (1 << index)) check ^= generator;
    }
  }
  if (check !== 1) return null;
  let program = 0n;
  for (const symbol of symbols.slice(1, 33)) program = program * 32n + BigInt(symbol);
  return '0014' + program.toString(16).padStart(40, '0');
}

function utxoProgress(data, order) {
  const height = (key) => {
    const raw = data[key];
    if (!(raw instanceof WireNumber) || !full(RAW, raw.raw) || raw.raw.length > 10 || Number(raw.raw) > 0x7fffffff)
      throw new Error('invalid UTXO progress');
    return Number(raw.raw);
  };
  const lastEligibleHeight = height('last_eligible_height');
  const checkedHeight = height('checked_height');
  const requiredConfirmations = height('required_confirmations');
  const confirmations = height('confirmations');
  const issue = data.issue;
  if (lastEligibleHeight < 1 || requiredConfirmations < 2 || requiredConfirmations > 144 ||
      confirmations > checkedHeight || !['', 'source_unavailable', 'ambiguous', 'reorg', 'late', 'orphaned'].includes(issue))
    throw new Error('invalid UTXO progress');
  if (order.status === 2) {
    if (data.payment_state !== 'paid' || data.received_amount !== order.amount || !full(/^[a-f0-9]{64}$/, data.tx_hash) ||
        (!['source_unavailable', 'reorg'].includes(issue) && (issue !== '' || confirmations < requiredConfirmations)))
      throw new Error('invalid UTXO payment state');
  } else if (![1, 3].includes(order.status) || data.received_amount !== null || Object.hasOwn(data, 'tx_hash') ||
             data.payment_state !== (order.status === 1 ? 'waiting' : 'expired') ||
             (order.status === 3 && checkedHeight < lastEligibleHeight)) {
    throw new Error('invalid UTXO payment state');
  }
  return { lastEligibleHeight, checkedHeight, requiredConfirmations, confirmations, issue };
}

function validateUTXO(data, order, requestedContract) {
  const profile = UTXO_PROFILES.get(order.network);
  if (!['bitcoin.btc', 'litecoin.ltc'].includes(order.tradeType)) {
    if (profile || ['bitcoin-v1', 'litecoin-v1'].includes(order.paymentContract))
      throw new Error('unexpected UTXO tags');
    return null;
  }
  if (!profile || order.tradeType !== profile.method || order.crypto !== profile.asset ||
      order.paymentContract !== profile.contract || (order.created !== null && requestedContract !== profile.contract) ||
      order.decimals !== 8 || order.memoRequired !== false || order.paymentUri !== null ||
      order.rateUnit !== 'USD/' + profile.asset || data.token !== order.address || data.actual_amount !== order.amount ||
      data.actual_amount_raw !== order.amountRaw || data.reselect !== false ||
      data.chain_id !== null || data.token_contract !== null || data.memo !== null)
    throw new Error('invalid UTXO projection');
  const script = utxoRecipientScript(profile.hrp, order.address);
  const raw = order.amountRaw;
  const [whole, fraction = ''] = order.amount.split('.');
  if (script === null || data.address_raw !== script || paidV1Decimal(order.money, 2) !== order.money ||
      paidV1Decimal(order.rate, 8) !== order.rate || paidV1Decimal(order.amount, 8) !== order.amount ||
      raw === null || raw.length > 16 || BigInt(raw) < 294n || BigInt(raw) > profile.maxAtoms ||
      (whole + fraction.padEnd(8, '0')).replace(/^0+/, '') !== raw)
    throw new Error('invalid UTXO amount or recipient');
  return utxoProgress(data, order);
}

function decodeOrder(data, target, reference, created, method, price, requestedContract, finish = (order) => order) {
  if (!object(data)) throw new Error('invalid order');
  const tradeId = field(data, 'trade_id');
  const rail = field(data, 'trade_type');
  const paymentUrl = field(data, 'payment_url');
  const money = field(data, 'money');
  const amount = field(data, 'amount');
  const rate = field(data, 'rate');
  const status = intField(data, 'status');
  if (field(data, 'external_order_id') !== reference || !full(TRADE, tradeId) ||
      paymentUrl !== target.base + '/pay/checkout/' + tradeId ||
      field(data, 'fiat') !== 'USD' || field(data, 'mode') !== 'fixed' ||
      !positiveMoney(USD, money) || !positiveMoney(DECIMAL, amount) || !positiveMoney(DECIMAL, rate) ||
      ![1, 2, 3, 4].includes(status) || (method !== null && rail !== method) ||
      (price !== null && decimalKey(money) !== decimalKey(price))) {
    throw new Error('invalid order');
  }
  const amountRaw = field(data, 'amount_raw', true);
  const memo = field(data, 'memo', true);
  const memoRequired = data.memo_required ?? null;
  if ((amountRaw !== null && !full(RAW, amountRaw)) ||
      (memoRequired !== null && typeof memoRequired !== 'boolean') ||
      (memoRequired === true && memo === null)) {
    throw new Error('invalid payment details');
  }
  const order = {
    externalOrderId: reference, tradeId, tradeType: rail, money, amount, rate,
    rateUnit: field(data, 'rate_unit'), fiat: 'USD', crypto: field(data, 'crypto'),
    address: field(data, 'address'), expiredAt: intField(data, 'expired_at'), status, paymentUrl, created,
    chainId: intField(data, 'chain_id', true), tokenContract: field(data, 'token_contract', true),
    network: field(data, 'network', true), decimals: intField(data, 'decimals', true), amountRaw,
    paymentContract: field(data, 'payment_contract', true), memoRequired, memo,
    paymentUri: field(data, 'payment_uri', true),
  };
  if (!validateTON(data, order, requestedContract)) throw new Error('invalid TON payment details');
  const progress = validateUTXO(data, order, requestedContract);
  return finish(Object.freeze(order), progress);
}

function headerValues(response, name) {
  const fields = response.rawHeaders;
  const values = [];
  for (let i = 0; i < fields.length; i += 2) {
    if (fields[i].toLowerCase() === name) values.push(fields[i + 1]);
  }
  return values;
}

function onlyHeader(response, name) {
  const values = headerValues(response, name);
  return values.length === 1 ? values[0] : null;
}

// A single HTTPS request on a one-use Agent. No global proxy, no redirect,
// caller-supplied transport/payload URLs or credentials, and no retry loop.
function exchange(target, token, timeoutMs, method, path, body, expectedProject) {
  const post = method === 'POST';
  return new Promise((resolve, reject) => {
    const headers = {
      Host: target.authority, Authorization: 'Bearer ' + token,
      Accept: 'application/json', 'Accept-Encoding': 'identity',
    };
    if (expectedProject !== undefined) headers['X-Huetix-Expected-Project'] = expectedProject;
    if (body !== null) {
      headers['Content-Type'] = 'application/json';
      headers['Content-Length'] = body.length;
    }
    let req;
    let timer;
    let done = false;
    let requestId = null;

    function finish(error, value) {
      if (done) return;
      done = true;
      clearTimeout(timer);
      if (error) reject(error);
      else resolve(value);
    }
    function fail() {
      finish(new HuetixTransportError('transport_failed', null, { requestId, outcomeUnknown: post }));
    }

    try {
      timer = setTimeout(() => { fail(); req?.destroy(); }, timeoutMs);
      req = request({
        hostname: target.hostname, port: target.port, servername: isIP(target.hostname) ? '' : target.hostname,
        method, path, headers, agent: false, rejectUnauthorized: true, minVersion: 'TLSv1.2',
        maxHeaderSize: 16 * 1024,
      }, (response) => {
        if (done) { response.destroy(); return; }
        const status = response.statusCode;
        const rawId = onlyHeader(response, 'x-request-id');
        requestId = full(REQUEST_ID, rawId) ? rawId : null;
        const contentType = onlyHeader(response, 'content-type')?.split(';', 1)[0].trim().toLowerCase();
        const encodings = headerValues(response, 'content-encoding');
        const identity = encodings.length === 0 || (encodings.length === 1 && encodings[0].toLowerCase() === 'identity');
        const connection = expectedProject !== undefined && status === 200;
        const limit = connection ? CONNECTION_PROOF.length : BODY_LIMIT;
        const chunks = [];
        let size = 0;
        function oversize() {
          finish(new HuetixProtocolError('response_too_large', status, { requestId, outcomeUnknown: post }));
          response.destroy();
          req.destroy();
        }
        response.on('aborted', fail);
        response.on('error', fail);
        response.on('close', () => { if (!response.complete) fail(); });
        response.on('data', (chunk) => {
          size += chunk.length;
          if (size > limit) { oversize(); return; }
          chunks.push(chunk);
        });
        response.on('end', () => {
          if (!response.complete) { fail(); return; }
          const bytes = Buffer.concat(chunks, size);
          if (expectedProject !== undefined) {
            const lengths = headerValues(response, 'content-length');
            const transfers = headerValues(response, 'transfer-encoding');
            const confirmed = connection && contentType === 'application/json' && identity &&
              onlyHeader(response, 'cache-control') === 'no-store' &&
              (lengths.length === 0 || (lengths.length === 1 && lengths[0] === String(CONNECTION_PROOF.length))) &&
              (transfers.length === 0 || (lengths.length === 0 && transfers.length === 1 && transfers[0].toLowerCase() === 'chunked')) &&
              bytes.equals(CONNECTION_PROOF);
            finish(null, { status, confirmed, requestId });
            return;
          }
          const raw = contentType === 'application/json' && identity ? strictPacket(bytes) : null;
          finish(null, { status, raw, requestId });
        });
        const announced = onlyHeader(response, 'content-length');
        if (announced !== null && Number(announced) > limit) oversize();
      });
      req.on('error', fail);
      req.end(body ?? undefined);
    } catch {
      fail();
      req?.destroy();
    }
  });
}

function clientConfig(checkoutOrigin, token, options) {
  const target = parseOrigin(checkoutOrigin);
  if (!validToken(token)) throw new TypeError('invalid project bearer format');
  if (options === null || typeof options !== 'object' || Array.isArray(options) ||
      Object.keys(options).some((key) => key !== 'timeoutMs')) {
    throw new TypeError('invalid SDK options');
  }
  const timeoutMs = options.timeoutMs === undefined ? 30_000 : options.timeoutMs;
  if (!Number.isSafeInteger(timeoutMs) || timeoutMs < 1 || timeoutMs > 120_000) {
    throw new TypeError('timeoutMs must be an integer from 1 to 120000 ms');
  }
  return { target, token, timeoutMs };
}

async function receiveOrder(config, verb, path, body, decode, invalidCode) {
  const post = verb === 'POST';
  const { status, raw, requestId } = await exchange(config.target, config.token, config.timeoutMs, verb, path, body);
  const envelope = raw !== null && integer(raw.code) === status ? raw : null;
  if (status !== 200 && !(post && status === 201)) {
    const code = envelope && object(envelope.error) && envelope.error.code;
    const recognized = typeof code === 'string' && (CODES[status] ?? []).includes(code);
    if (status >= 400 && status <= 599) {
      throw new HuetixAPIError(recognized ? code : 'unexpected_http_error', status, {
        // An unexpected error may be from downstream ingress after a write.
        requestId, outcomeUnknown: post && (!recognized || (status >= 500 && code !== 'payment_not_ready')),
      });
    }
    throw new HuetixProtocolError('unexpected_http_status', status, { requestId, outcomeUnknown: post });
  }
  try {
    return decode(envelope?.data, post ? status === 201 : null);
  } catch {
    throw new HuetixProtocolError(invalidCode, status, { requestId, outcomeUnknown: post });
  }
}

async function confirmProject(config, expectedProjectId) {
  if (!full(PROJECT, expectedProjectId)) throw new TypeError('expected project ID must be canonical');
  const { target, token, timeoutMs } = config;
  const { status, confirmed, requestId } = await exchange(target, token, timeoutMs, 'GET', CONNECTION_PATH, null, expectedProjectId);
  if (status === 404) throw new HuetixAPIError('project_not_confirmed', status, { requestId });
  if (status >= 400 && status <= 599)
    throw new HuetixAPIError('connection_check_unavailable', status, { requestId });
  if (status !== 200) throw new HuetixProtocolError('unexpected_http_status', status, { requestId });
  if (!confirmed) throw new HuetixProtocolError('invalid_connection_response', status, { requestId });
}

export class HuetixClient {
  #config;

  constructor(checkoutOrigin, token, options = {}) {
    this.#config = clientConfig(checkoutOrigin, token, options);
  }

  // Uses the currently configured read bearer, but does not prove that
  // issuance is enabled or that any particular callback binding is known.
  confirmProject(expectedProjectId) {
    return confirmProject(this.#config, expectedProjectId);
  }

  async createOrder(input) {
    if (input === null || typeof input !== 'object' || Array.isArray(input) ||
        Object.keys(input).some((key) => !['externalOrderId', 'money', 'tradeType', 'paymentContract'].includes(key))) {
      throw new TypeError('invalid createOrder input');
    }
    const { externalOrderId, money, tradeType = BASE_METHOD, paymentContract } = input;
    requireReference(externalOrderId);
    if (!positiveMoney(USD, money)) throw new TypeError('money must be a positive USD decimal string');
    if (!isNonemptyText(tradeType) || (paymentContract !== undefined && !isNonemptyText(paymentContract))) {
      throw new TypeError('invalid payment method or contract');
    }
    const payload = { external_order_id: externalOrderId, money, trade_type: tradeType, fiat: 'USD' };
    if (paymentContract !== undefined) payload.payment_contract = paymentContract;
    const body = Buffer.from(JSON.stringify(payload), 'utf8');
    if (body.length > 2048) throw new TypeError('order request exceeds the Merchant API limit');
    const expected = tradeType === 'ethereum.erc20' ? 'ethereum.eth' : tradeType;
    return this.#send('POST', ORDER_PATH, externalOrderId, body, expected, money, paymentContract ?? null);
  }

  async createUTXOOrder(input) {
    if (input === null || typeof input !== 'object' || Array.isArray(input) ||
        Object.keys(input).some((key) => !['externalOrderId', 'money', 'projectId', 'network', 'address', 'callbackVersion'].includes(key)))
      throw new TypeError('invalid UTXO input');
    const { externalOrderId, money, projectId, network, address, callbackVersion } = input;
    const profile = UTXO_PROFILES.get(network);
    requireReference(externalOrderId);
    if (!profile || !['bitcoin:main', 'litecoin:main'].includes(network) ||
        !positiveMoney(USD, money) || !full(PROJECT, projectId) || utxoRecipientScript(profile.hrp, address) === null ||
        !full(/^[1-9][0-9]{0,18}$/, callbackVersion) || BigInt(callbackVersion) > 9223372036854775807n)
      throw new TypeError('invalid UTXO order or receiver');
    const fields = {
      external_order_id: externalOrderId, money, fiat: 'USD', trade_type: profile.method, payment_contract: profile.contract,
      expected_project_id: projectId, expected_network: network, expected_address: address,
      expected_callback_version: callbackVersion,
    };
    const body = Buffer.from(JSON.stringify(fields), 'utf8');
    const config = this.#config;
    return receiveOrder(config, 'POST', ORDER_PATH, body, (data, created) =>
      decodeOrder(data, config.target, externalOrderId, created, profile.method, money, profile.contract, (saved, progress) => {
        const ack = data.verified_receiver;
        if (!object(ack) || Object.keys(ack).length !== 2 || ack.project_id !== projectId ||
            ack.callback_version !== callbackVersion || saved.address !== address || saved.network !== network ||
            progress === null || (created && (saved.status !== 1 || progress.confirmations !== 0 ||
              progress.lastEligibleHeight - progress.checkedHeight !== profile.window))) {
          throw new Error('unconfirmed UTXO receiver');
        }
        return Object.freeze({
          saved, projectId, callbackVersion, ...progress,
          freshCheckout() {
            return created && saved.status === 1 && progress.issue === '' && progress.confirmations === 0 &&
              progress.checkedHeight > 0 && progress.checkedHeight < progress.lastEligibleHeight ? saved.paymentUrl : null;
          },
        });
      }), 'invalid_order_response');
  }

  async getOrder(externalOrderId) {
    requireReference(externalOrderId);
    const query = new URLSearchParams({ external_order_id: externalOrderId });
    return this.#send('GET', ORDER_PATH + '?' + query.toString(), externalOrderId, null, null, null, null);
  }

  async #send(verb, path, reference, body, method, price, requestedContract) {
    return receiveOrder(this.#config, verb, path, body, (data, created) =>
      decodeOrder(data, this.#config.target, reference, created, method, price, requestedContract),
    'invalid_order_response');
  }
}

const MANUAL_PATH = '/api/merchant/v2/order';
const MANUAL_SCHEMA = 'huetix-bsc-usdt-checkout-v3';
const MANUAL_TOKEN = '0x55d398326f99059ff775485246999027b3197955';
const UINT256 = '115792089237316195423570985008687907853269984665640564039457584007913129639935';
const MANUAL_RECIPIENT = /^0x[0-9a-f]{40}$/;
const MANUAL_TIME = /^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$/;
const MANUAL_SCALES = new Map([
  ...'JPY CLP VND KRW'.split(' ').map((x) => [x, 0]),
  ...'KWD BHD OMR'.split(' ').map((x) => [x, 3]),
  ...'USD EUR CHF GBP CNY RUB UAH BYN KZT PLN CZK NOK SEK DKK AUD CAD NZD SGD HKD INR TRY AED SAR'
    .split(' ').map((x) => [x, 2]),
]);
export const MANUAL_PAID_V3_PROFILE = 'huetix-paid-v3';

function manualMoney(currency, decimal) {
  const scale = MANUAL_SCALES.get(currency);
  if (scale === undefined || typeof decimal !== 'string' || decimal.length > 33 ||
      !positiveMoney(DECIMAL, decimal)) return null;
  const [whole, fraction = ''] = decimal.split('.');
  if (whole.length > 29 || fraction.length > scale) return null;
  const frac = fraction.padEnd(scale, '0');
  return {
    currency, decimal: scale === 0 ? whole : whole + '.' + frac,
    minorUnits: (whole + frac).replace(/^0+/, ''), scale,
  };
}

function manualAsset(decimal, raw) {
  if (typeof decimal !== 'string' || decimal.length > 80 || !positiveMoney(DECIMAL, decimal) ||
      typeof raw !== 'string' || raw.length > UINT256.length || !positiveMoney(RAW, raw) ||
      (raw.length === UINT256.length && raw > UINT256)) return null;
  const [whole, frac] = decimal.split('.');
  if (frac?.length !== 2 || (whole + frac).replace(/^0+/, '') + '0'.repeat(16) !== raw) return null;
  return { asset: 'USDT', decimal, raw, decimals: 18 };
}

function manualRecipient(value) {
  return full(MANUAL_RECIPIENT, value) && value !== MANUAL_TOKEN &&
    value !== '0x0000000000000000000000000000000000000000';
}

function manualInt(value, expected) {
  return value instanceof WireNumber && value.raw === String(expected);
}

function manualTime(value) {
  if (!full(MANUAL_TIME, value) || value.startsWith('0000-')) return NaN;
  const ms = Date.parse(value);
  return Number.isFinite(ms) && new Date(ms).toISOString() === value.slice(0, -1) + '.000Z' ? ms : NaN;
}

function sameMoney(a, b) {
  return a.currency === b.currency && a.decimal === b.decimal && a.minorUnits === b.minorUnits && a.scale === b.scale;
}

const LEGACY_RUB_SCHEMA = 'huetix-fixed-checkout-v2';
export const LEGACY_RUB_PAID_V2_PROFILE = 'huetix-paid-v2';

function decodeManual(data, origin, externalOrderId, created, requested, legacyRub) {
  const schema = legacyRub ? LEGACY_RUB_SCHEMA : MANUAL_SCHEMA;
  const profile = legacyRub ? LEGACY_RUB_PAID_V2_PROFILE : MANUAL_PAID_V3_PROFILE;
  if (!object(data)) throw new Error('invalid MANUAL order');
  const original = manualMoney(data.fiat, data.money);
  const amount = manualAsset(data.actual_amount, data.actual_amount_raw);
  if (original === null || amount === null || original.decimal !== data.money || original.minorUnits !== data.minor ||
      (requested !== null && !sameMoney(original, requested)) ||
      data.schema !== schema || (legacyRub && original.currency !== 'RUB') || data.external_order_id !== externalOrderId ||
      data.trade_type !== BASE_METHOD || !manualInt(data.chain_id, 56) ||
      data.token_contract !== MANUAL_TOKEN || data.asset !== 'USDT' || !manualInt(data.asset_decimals, 18) ||
      !manualInt(data.scale, original.scale) || !full(TRADE, data.trade_id) ||
      data.payment_url !== origin + '/pay/checkout/' + data.trade_id || !manualRecipient(data.recipient) ||
      typeof data.rate !== 'string' || data.rate.length > 66 || !positiveMoney(DECIMAL, data.rate) ||
      data.rate_unit !== original.currency + '/USDT' || data.callback_profile !== profile ||
      !['waiting', 'paid', 'expired', 'cancelled'].includes(data.status) ||
      (created === true && data.status !== 'waiting') ||
      manualTime(data.expired_at_utc) - manualTime(data.created_at_utc) !== 20 * 60_000) {
    throw new Error('invalid MANUAL order');
  }
  return Object.freeze({
    externalOrderId, tradeId: data.trade_id, tradeType: BASE_METHOD, chainId: 56,
    tokenContract: MANUAL_TOKEN, recipient: data.recipient,
    original: Object.freeze(original), amount: Object.freeze(amount),
    rate: data.rate, rateUnit: data.rate_unit, status: data.status,
    paymentUrl: data.payment_url, createdAtUtc: data.created_at_utc, expiredAtUtc: data.expired_at_utc,
    callbackProfile: profile, created,
  });
}

// Explicit v2 only. Credentials never leave the configured checkout origin.
export class ManualFiatClient {
  #config;
  constructor(checkoutOrigin, token, options = {}) {
    this.#config = clientConfig(checkoutOrigin, token, options);
  }
  confirmProject(expectedProjectId) {
    return confirmProject(this.#config, expectedProjectId);
  }
  createOrder(input) {
    return this.#createOrder(input, false);
  }
  createLegacyRubOrder(externalOrderId, money) {
    return this.#createOrder({ externalOrderId, money, fiat: 'RUB' }, true);
  }
  async #createOrder(input, legacyRub) {
    if (input === null || typeof input !== 'object' || Array.isArray(input) ||
        Object.keys(input).some((key) => !['externalOrderId', 'fiat', 'money'].includes(key))) {
      throw new TypeError('invalid MANUAL createOrder input');
    }
    const { externalOrderId, fiat, money } = input;
    requireReference(externalOrderId);
    const requested = manualMoney(fiat, money);
    if (requested === null) throw new TypeError('invalid exact MANUAL currency or amount');
    const body = Buffer.from(JSON.stringify({ external_order_id: externalOrderId, trade_type: BASE_METHOD, fiat, money }), 'utf8');
    if (body.length > 2048) throw new TypeError('order request exceeds the Merchant API limit');
    return this.#send('POST', MANUAL_PATH, externalOrderId, body, requested, legacyRub);
  }
  getOrder(externalOrderId) {
    return this.#getOrder(externalOrderId, false);
  }
  getLegacyRubOrder(externalOrderId) {
    return this.#getOrder(externalOrderId, true);
  }
  async #getOrder(externalOrderId, legacyRub) {
    requireReference(externalOrderId);
    const query = new URLSearchParams({ external_order_id: externalOrderId });
    return this.#send('GET', MANUAL_PATH + '?' + query.toString(), externalOrderId, null, null, legacyRub);
  }
  #send(verb, path, reference, body, requested, legacyRub) {
    return receiveOrder(this.#config, verb, path, body, (data, created) =>
      decodeManual(data, this.#config.target.base, reference, created, requested, legacyRub),
    'invalid_manual_fiat_order');
  }
}

function invalidManualPaidV3() { return new HuetixProtocolError('invalid_manual_paid_v3'); }

/**
 * Verify a frozen v3 HMAC delivery against a locally selected project/key
 * and an immutable saved v2 order. This neither credits nor ACKs an invoice.
 * Do not infer project, signing key, or trusted terms from the callback.
 */
export function verifyManualPaidV3(body, binding) {
  const saved = binding?.saved;
  if (!(body instanceof Uint8Array) || body.length === 0 || body.length > 16 * 1024 ||
      !full(/^prj_[0-9a-f]{32}$/, binding?.projectId) ||
      !full(/^[1-9][0-9]{0,18}$/, binding?.keyVersion) ||
      BigInt(binding.keyVersion) > 9223372036854775807n ||
      !(binding.signingKey instanceof Uint8Array) || binding.signingKey.length === 0 ||
      !saved || saved.callbackProfile !== MANUAL_PAID_V3_PROFILE || saved.tradeType !== BASE_METHOD ||
      saved.chainId !== 56 || saved.tokenContract !== MANUAL_TOKEN || !manualRecipient(saved.recipient) ||
      !full(TRADE, saved.tradeId)) throw invalidManualPaidV3();
  try { requireReference(saved.externalOrderId); } catch { throw invalidManualPaidV3(); }
  const original = manualMoney(saved.original?.currency, saved.original?.decimal);
  const amount = manualAsset(saved.amount?.decimal, saved.amount?.raw);
  if (original === null || !sameMoney(original, saved.original) || amount === null ||
      amount.asset !== saved.amount.asset || amount.decimals !== saved.amount.decimals) throw invalidManualPaidV3();

  const witness = Buffer.from(body);
  const e = strictPacket(witness);
  if (e === null || Object.keys(e).length !== 3 || e.profile !== MANUAL_PAID_V3_PROFILE ||
      !full(/^[A-Za-z0-9_-]+$/, e.payload) || !full(/^[0-9a-f]{64}$/, e.signature)) throw invalidManualPaidV3();
  const payload = Buffer.from(e.payload, 'base64url');
  if (payload.toString('base64url') !== e.payload) throw invalidManualPaidV3();
  const mac = createHmac('sha256', Buffer.from(binding.signingKey))
    .update(MANUAL_PAID_V3_PROFILE + '\n').update(payload).digest();
  if (!timingSafeEqual(mac, Buffer.from(e.signature, 'hex'))) throw invalidManualPaidV3();

  const d = strictPacket(payload);
  const fields = {
    project_id: binding.projectId, key_version: binding.keyVersion,
    trade_id: saved.tradeId, external_order_id: saved.externalOrderId,
    fiat: original.currency, original_amount: original.decimal, original_minor: original.minorUnits,
    trade_type: BASE_METHOD, token_contract: MANUAL_TOKEN, asset: amount.asset, recipient: saved.recipient,
    actual_amount: amount.decimal, actual_amount_raw: amount.raw,
  };
  if (d === null || Object.keys(d).length !== Object.keys(fields).length + 6 ||
      !Object.entries(fields).every(([k, v]) => d[k] === v) ||
      !manualInt(d.original_scale, original.scale) || !manualInt(d.chain_id, 56) ||
      !manualInt(d.asset_decimals, 18) ||
      !full(/^0x[0-9a-f]{64}$/, d.tx_hash) || d.tx_hash === '0x' + '0'.repeat(64) ||
      !(d.receipt_log_ordinal instanceof WireNumber) ||
      !full(/^(?:0|[1-9][0-9]{0,9})$/, d.receipt_log_ordinal.raw)) throw invalidManualPaidV3();
  const ordinal = Number(d.receipt_log_ordinal.raw); // uint32; never a monetary value.
  if (ordinal > 0xffffffff) throw invalidManualPaidV3();
  const chain = Buffer.alloc(8);
  chain.writeBigUInt64BE(56n);
  const log = Buffer.alloc(4);
  log.writeUInt32BE(ordinal);
  const eventId = createHash('sha256').update('huetix.project-paid.bsc.v1\x00').update(chain)
    .update(Buffer.from(d.tx_hash.slice(2), 'hex')).update(log).digest('hex');
  if (d.event_id !== eventId) throw invalidManualPaidV3();
  return Object.freeze({
    projectId: binding.projectId, tradeId: saved.tradeId, externalOrderId: saved.externalOrderId,
    eventId, txHash: d.tx_hash, receiptLogOrdinal: ordinal, original: Object.freeze(original),
    wireSha256: createHash('sha256').update(witness).digest('hex'),
  });
}

const PAID_V1_TX = /^0x[0-9a-f]{64}$/;
const PAID_V1_RECIPIENT = /^0x[0-9A-Fa-f]{40}$/;
const PAID_V1_SIGNATURE = /^[0-9a-f]{32}$/;
const PAID_V1_MAX_GENERATION = '9223372036854775807';

function paidV1Decimal(value, scale) {
  if (typeof value !== 'string' || value.length > 80 || !positiveMoney(DECIMAL, value)) return null;
  const [whole, fraction = ''] = value.split('.');
  if (fraction.length > scale) return null;
  const canonicalFraction = fraction.replace(/0+$/, '');
  return canonicalFraction ? whole + '.' + canonicalFraction : whole;
}

function parsePaidV1(body) {
  if (!(body instanceof Uint8Array) || body.byteLength === 0 || body.byteLength > 4096) return null;
  const raw = Buffer.from(body); // Copy once, before parsing or yielding to merchant code.
  const p = strictPacket(raw);
  if (p === null || Object.keys(p).length !== 8 || !full(TRADE, p.trade_id) ||
      !full(PAID_V1_RECIPIENT, p.token) || p.token === '0x' + '0'.repeat(40) ||
      !full(PAID_V1_TX, p.block_transaction_id) || p.block_transaction_id === '0x' + '0'.repeat(64) ||
      !full(PAID_V1_SIGNATURE, p.signature) || !manualInt(p.status, 2) ||
      !(p.amount instanceof WireNumber)) return null;
  try { requireReference(p.order_id); } catch { return null; }
  const usd = paidV1Decimal(p.amount.raw, 2);
  const usdt = paidV1Decimal(p.actual_amount, 18);
  if (usd === null || usd !== p.amount.raw || usdt === null || usdt !== p.actual_amount) return null;
  return { p, usd, usdt, wireSha256: createHash('sha256').update(raw).digest('hex') };
}

function paidV1Credit(delivery, projectId, binding) {
  if (binding?.projectId !== projectId) return null;
  const { keyVersion, signingKey, saved } = binding;
  if (!full(/^[1-9][0-9]{0,18}$/, keyVersion) ||
      (keyVersion.length === PAID_V1_MAX_GENERATION.length && keyVersion > PAID_V1_MAX_GENERATION) ||
      !(signingKey instanceof Uint8Array) || signingKey.byteLength === 0 || signingKey.byteLength > 4096 ||
      saved === null || typeof saved !== 'object') return null;
  const key = Buffer.from(signingKey);
  let text;
  try { text = TEXT.decode(key); } catch { return null; }
  if (/^[\p{White_Space}\u001c-\u001f]*$/u.test(text)) return null;
  const { p, usd, usdt, wireSha256 } = delivery;
  const original = saved.money;
  const actual = saved.amount;
  if (saved.tradeId !== p.trade_id || saved.externalOrderId !== p.order_id || saved.address !== p.token ||
      paidV1Decimal(original, 2) !== usd || paidV1Decimal(actual, 18) !== usdt ||
      saved.fiat !== 'USD' || saved.crypto !== 'USDT' || saved.tradeType !== BASE_METHOD ||
      saved.chainId !== 56 || typeof saved.tokenContract !== 'string' ||
      saved.tokenContract.toLowerCase() !== MANUAL_TOKEN ||
      (saved.decimals !== null && saved.decimals !== undefined && saved.decimals !== 18) ||
      saved.paymentContract != null || saved.memo != null ||
      (saved.memoRequired != null && saved.memoRequired !== false)) return null;
  const [whole, fraction = ''] = usdt.split('.');
  const raw = (whole + fraction.padEnd(18, '0')).replace(/^0+/, '');
  if (raw.length > UINT256.length || (raw.length === UINT256.length && raw > UINT256) ||
      (saved.amountRaw != null && saved.amountRaw !== raw)) return null;

  // Legacy EPUSDT v1 signs these exact canonical fields, not the JSON bytes
  // or a project/key generation. Only trusted local custody can bind those.
  const mac = createHash('md5')
    .update('actual_amount=' + usdt + '&amount=' + usd + '&block_transaction_id=' +
      p.block_transaction_id + '&order_id=' + p.order_id + '&status=2&token=' +
      p.token + '&trade_id=' + p.trade_id).update(key).digest();
  if (!timingSafeEqual(mac, Buffer.from(p.signature, 'hex'))) return null;
  return Object.freeze({
    projectId, tradeId: p.trade_id, externalOrderId: p.order_id, txHash: p.block_transaction_id,
    wireSha256, keyVersion, recipient: p.token, usd: original, usdt: actual,
  });
}

const PAID_UTXO_FIELDS = [
  'actual_amount', 'actual_amount_raw', 'amount', 'block_transaction_id', 'crypto', 'decimals', 'event_id',
  'network', 'order_id', 'project_id', 'status', 'token', 'trade_id', 'trade_type', 'tx_hash', 'vout',
];

/** Verify a mainnet Bitcoin/Litecoin payment against an independently saved binding. */
export function verifyPaidUTXO(body, binding) {
  const invalid = () => new HuetixProtocolError('invalid_paid_utxo');
  const saved = binding?.saved;
  if (!(body instanceof Uint8Array) || body.byteLength === 0 || body.byteLength > 4096 ||
      !full(PROJECT, binding?.projectId) || !full(/^[1-9][0-9]{0,18}$/, binding?.keyVersion) ||
      BigInt(binding.keyVersion) > 9223372036854775807n ||
      !(binding.signingKey instanceof Uint8Array) || binding.signingKey.length < 16 || binding.signingKey.length > 4096 ||
      saved === null || typeof saved !== 'object' || Array.isArray(saved))
    throw invalid();
  try {
    if (!TEXT.decode(binding.signingKey).trim()) throw invalid();
  } catch {
    throw invalid();
  }

  const witness = Buffer.from(body);
  const data = strictPacket(witness);
  if (!data || Object.keys(data).length !== PAID_UTXO_FIELDS.length + 1 ||
      !PAID_UTXO_FIELDS.every((key) => Object.hasOwn(data, key)) || !full(PAID_V1_SIGNATURE, data.signature) ||
      !manualInt(data.status, 2) || !manualInt(data.decimals, 8) || !(data.amount instanceof WireNumber))
    throw invalid();
  try { requireReference(data.order_id); } catch { throw invalid(); }
  const profile = UTXO_PROFILES.get(data.network);
  const tx = data.tx_hash;
  const usd = data.amount.raw;
  const total = data.actual_amount;
  const raw = data.actual_amount_raw;
  if (!profile || !['bitcoin:main', 'litecoin:main'].includes(data.network) ||
      data.project_id !== binding.projectId || !full(TRADE, data.trade_id) || !full(/^[a-f0-9]{64}$/, tx) ||
      tx === '0'.repeat(64) || tx !== data.block_transaction_id ||
      !full(/^(?:0|[1-9][0-9]{0,9})$/, data.vout) || Number(data.vout) > 0xffffffff ||
      data.event_id !== data.network + ':' + tx + ':' + data.vout ||
      data.trade_type !== profile.method || data.crypto !== profile.asset ||
      !positiveMoney(USD, usd) || paidV1Decimal(usd, 2) !== usd ||
      typeof total !== 'string' || paidV1Decimal(total, 8) !== total ||
      !full(/^[1-9][0-9]{0,15}$/, raw) || BigInt(raw) > profile.maxAtoms ||
      saved.tradeId !== data.trade_id || saved.externalOrderId !== data.order_id || saved.address !== data.token ||
      utxoRecipientScript(profile.hrp, saved.address) === null ||
      saved.tradeType !== data.trade_type || saved.network !== data.network || saved.crypto !== data.crypto ||
      saved.paymentContract !== profile.contract || saved.rateUnit !== 'USD/' + profile.asset || saved.fiat !== 'USD' ||
      saved.decimals !== 8 || saved.chainId !== null || saved.tokenContract !== null || saved.memo !== null ||
      saved.memoRequired !== false || paidV1Decimal(saved.money, 2) !== usd ||
      paidV1Decimal(saved.amount, 8) !== total || saved.amountRaw !== raw)
    throw invalid();
  const [whole, fraction = ''] = total.split('.');
  if ((whole + fraction.padEnd(8, '0')).replace(/^0+/, '') !== raw) throw invalid();

  const canonical = PAID_UTXO_FIELDS.map((field) => {
    const value = data[field];
    return field + '=' + (value instanceof WireNumber ? value.raw : value);
  }).join('&');
  const mac = createHash('md5').update(canonical).update(binding.signingKey).digest();
  if (!timingSafeEqual(mac, Buffer.from(data.signature, 'hex'))) throw invalid();
  return Object.freeze({
    projectId: binding.projectId, tradeId: saved.tradeId, externalOrderId: saved.externalOrderId,
    txHash: tx, eventId: data.event_id, vout: Number(data.vout), network: data.network,
    usd: saved.money, amount: saved.amount, amountRaw: raw, wireSha256: createHash('sha256').update(witness).digest('hex'),
  });
}

/**
 * Application boundary only: call after exact HTTPS route admission and
 * bounded raw-body collection. It never listens, posts, credits or retries.
 * Return HTTP 200 exclusively for a positively known matching durable effect.
 */
export async function acceptPaidV1(body, store, signal) {
  let projectId, lookupSaved, commitPaid, delivery;
  try {
    ({ projectId, lookupSaved, commitPaid } = store);
    if (!full(PROJECT, projectId) || typeof lookupSaved !== 'function' || typeof commitPaid !== 'function' ||
        signal?.aborted) return 503;
    delivery = parsePaidV1(body);
  } catch { return 503; }
  if (delivery === null) return 400;
  let binding;
  try { binding = await lookupSaved.call(store, projectId, delivery.p.trade_id, signal); }
  catch { return 503; }
  if (signal?.aborted) return 503;
  let credit;
  try { credit = paidV1Credit(delivery, projectId, binding); }
  catch { return 503; }
  if (credit === null) return 404;
  try {
    const receipt = await commitPaid.call(store, credit, signal);
    if (signal?.aborted || receipt?.effectCount !== 1 ||
        (receipt.kind !== 'new' && receipt.kind !== 'exact-replay')) return 503;
    const stored = receipt.credit;
    if (!stored || !Object.keys(credit).every((key) => Object.hasOwn(stored, key) && stored[key] === credit[key])) {
      return 503;
    }
    return 200;
  } catch { return 503; }
}
