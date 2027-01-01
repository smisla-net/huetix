import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {readBuyerInfo} from '../frontend/src/checkout/additional-rails.ts';
import {paymentPayload} from '../frontend/src/checkout/invoice.ts';

const [method, status] = process.argv.slice(2);
const response = JSON.parse(readFileSync(0, 'utf8'));
const {data} = response;
const invoice = await readBuyerInfo(response, data.trade_id);
assert.equal(invoice.state, status);
assert.equal(invoice.terms.method, method);
const recipient = '0x' + '1'.repeat(40);
const contract = '0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d';
assert.equal(invoice.terms.address, recipient);
const native = method === 'bsc.bnb';
const raw = native ? '16670000000000' : '12500000000000000000';
assert.equal(data.actual_amount_raw, raw);
assert.equal(data.token_contract, native ? null : contract);
assert.equal(invoice.terms.amount, native ? '0.00001667' : '12.50');

const uri = native
    ? 'ethereum:' + recipient + '@56?value=' + raw
    : 'ethereum:' + contract + '@56/transfer?address=' + recipient + '&uint256=' + raw;
const deadline = invoice.terms.deadline;
assert.equal(paymentPayload(invoice, deadline - 1), status === 'waiting' ? uri : null);
assert.equal(paymentPayload(invoice, deadline), null);

for (const change of [{actual_amount_raw: (BigInt(raw) + 1n).toString()}, {token_contract: native ? contract : null}]) {
    assert.equal(await readBuyerInfo({...response, data: {...data, ...change}}, data.trade_id), null);
}
