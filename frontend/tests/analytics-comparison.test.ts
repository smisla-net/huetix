import assert from "node:assert/strict";
import test from "node:test";
import { compareAnalytics, comparisonCSV, precedingRange, readCheckoutAnalytics,
  type AnalyticsRange } from "../src/gateway/checkout-analytics-report.ts";

const A = "prj_" + "a".repeat(32), B = "prj_" + "b".repeat(32);
const range = { from: "2024-03-01", to: "2024-03-08" };
const previous = precedingRange(range)!;
const bsc = "usdt.bep20", eth = "usdt.erc20", trx = "tron.trx";
function counts(issued: number, booked: number, ack: number) {
  return { eligible_invoices: issued, booked_invoices: booked, callback_ack_recorded_invoices: ack,
    callback_ack_not_recorded_invoices: booked - ack };
}
async function report(period: AnalyticsRange, cells: [string, number, number, number][],
                      project = A, asOf = "2024-03-09T01:02:03Z") {
  const rows = cells.map(([method, i, b, a]) => ({ utc_day: period.from, method, ...counts(i, b, a) }));
  const total = (key: 1 | 2 | 3) => cells.reduce((sum, cell) => sum + cell[key], 0);
  const response = new Response(JSON.stringify({ code: 200, data: {
    from: period.from + "T00:00:00Z", to: period.to + "T00:00:00Z", as_of: asOf,
    cohort_basis: "invoice_created_at_utc", coverage: "simple_m0_locally_recorded_verified_booked_facts",
    ...counts(total(1), total(2), total(3)), checkout_ready: { state: "unknown", count: null },
    breakdown: { kind: "day_method_v1", rows },
  } }), { headers: { "content-type": "application/json", "cache-control": "no-store", vary: "Accept",
    "x-huetix-report-project": project } });
  Object.defineProperty(response, "type", { value: "basic" });
  return readCheckoutAnalytics(response, period, project, new AbortController().signal);
}

test("previous UTC dates include leap day and exclude the selected start", () => {
  assert.deepEqual(previous, { from: "2024-02-23", to: "2024-03-01" });
  assert.deepEqual(precedingRange({ from: "2026-01-01", to: "2026-02-01" }), { from: "2025-12-01", to: "2026-01-01" });
  for (const from of ["2024-02-30", "2024-03-08", "2024-02-01"]) assert.equal(precedingRange({ from, to: range.to }), undefined);
  assert.equal(precedingRange({ from: "0001-01-01", to: "0001-01-02" }), undefined);
});

test("rates use pooled counts and distinct denominators, with entrants and disappeared methods", async () => {
  const a = await report(previous, [[trx, 2, 0, 0], [bsc, 10, 6, 5]]);
  const b = await report(range, [[bsc, 12, 8, 6], [eth, 4, 4, 2]]);
  const view = compareAnalytics(a, b, A, "");
  assert.deepEqual(view.summary.booking, { previous: 5000, current: 7500, change: 2500 });
  assert.deepEqual(view.summary.delivery, { previous: 8333, current: 6667, change: -1667 });
  assert.equal(view.summary.current.noAck, 4);
  assert.equal(view.rows.length, 3);
  assert.deepEqual(view.rows.find(r => r.method === trx)!.booking, { previous: 0, current: null, change: null });
  assert.deepEqual(view.rows.find(r => r.method === eth)!.delivery, { previous: null, current: 5000, change: null });
  const csv = comparisonCSV(a, b, A, "").body.split("\r\n");
  assert.equal(csv.length, 6);
  assert.match(csv[1], /,12,6,5,1,50.00,83.33,.*16,12,8,4,75.00,66.67,25.00,-16.67$/);
  assert.ok(csv.slice(1, -1).every(line => line.split(",").length === csv[0].split(",").length));
  const one = comparisonCSV(a, b, A, bsc);
  assert.equal(one.body.split("\r\n").length, 3);
  assert.match(one.body, /method,usdt.bep20,.*66.67,75.00,6.67,-8.33/);
  assert.ok(!one.body.includes(trx) && !one.body.includes(eth));
});

test("empty data have no rates and maximum safe counts round without intermediate float loss", async () => {
  const a = await report(previous, []), b = await report(range, []);
  assert.deepEqual(compareAnalytics(a, b, A, "").rows, []);
  assert.equal(compareAnalytics(a, b, A, "").summary.booking.current, null);
  assert.match(comparisonCSV(a, b, A, "").body, /,0,0,0,0,,,,\r\n$/);
  const large = await report(range, [[bsc, Number.MAX_SAFE_INTEGER, Number.MAX_SAFE_INTEGER - 1, 0]]);
  assert.equal(compareAnalytics(a, large, A, "").summary.booking.current, 10000);
  assert.equal(compareAnalytics(a, large, A, "").summary.delivery.current, 0);
});

test("foreign, unbound, unequal, overlapping and unfinished windows never export", async () => {
  const a = await report(previous, []), b = await report(range, []);
  for (const invalid of [await report(previous, [], B), { ...a }, await report({ from: "2024-02-28", to: range.from }, []), b]) {
    assert.throws(() => comparisonCSV(invalid, b, A, ""));
  }
  assert.throws(() => comparisonCSV(a, b, B, ""));
  const partial = await report(range, [], A, "2024-03-07T23:59:59Z");
  assert.throws(() => comparisonCSV(a, partial, A, ""));
});
