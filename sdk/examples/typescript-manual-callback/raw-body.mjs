/** Read the unchanged HTTP entity bytes before any JSON/body middleware. */
import { IncomingMessage } from 'node:http';

const MAX_BODY_BYTES = 16 * 1024;
const READ_TIMEOUT_MS = 3000;
const rejected = () => new Error('unusable raw webhook body');

/**
 * For the exact MANUAL v3 endpoint selected by its caller. This only
 * obtains the bytes; it does not select a key/project, verify, credit or ACK.
 */
export async function readManualPaidV3Body(req, timeoutMs = READ_TIMEOUT_MS) {
  if (!(req instanceof IncomingMessage) || req.method !== 'POST' || req.destroyed ||
      req.readableEnded || req.readableDidRead || req.readableFlowing !== null ||
      req.readableEncoding !== null || !Number.isInteger(timeoutMs) ||
      timeoutMs < 1 || timeoutMs > READ_TIMEOUT_MS) throw rejected();

  const headers = req.headersDistinct;
  const content = headers['content-type'] ?? [];
  const lengths = headers['content-length'] ?? [];
  const transfer = headers['transfer-encoding'] ?? [];
  if (content.length !== 1 || !/^application\/json(?:;[ \t]*charset=utf-8)?$/i.test(content[0]) ||
      headers['content-encoding'] !== undefined) throw rejected();

  let expected;
  if (lengths.length === 1 && transfer.length === 0 && /^[1-9][0-9]{0,4}$/.test(lengths[0])) {
    expected = Number(lengths[0]);
    if (expected > MAX_BODY_BYTES) throw rejected();
  } else if (lengths.length !== 0 || transfer.length !== 1 || transfer[0].toLowerCase() !== 'chunked') {
    throw rejected();
  }

  let deadline = false;
  const timer = setTimeout(() => { deadline = true; req.destroy(); }, timeoutMs);
  try {
    const chunks = [];
    let bytes = 0;
    for await (const chunk of req) {
      if (!Buffer.isBuffer(chunk)) throw rejected(); // Never coerce strings or objects to new bytes.
      bytes += chunk.length;
      if (bytes > (expected ?? MAX_BODY_BYTES)) throw rejected();
      chunks.push(Buffer.from(chunk));
    }
    if (deadline || !req.complete || req.readableAborted || bytes === 0 ||
        (expected !== undefined && bytes !== expected)) throw rejected();
    return Buffer.concat(chunks, bytes);
  } catch {
    // No body, headers, local identifiers or raw parser error in the handoff.
    throw rejected();
  } finally {
    clearTimeout(timer);
  }
}
