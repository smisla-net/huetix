import assert from "node:assert/strict";
import test from "node:test";
import { reconcileServerCSV, analyticsCSVName, checkoutAnalyticsMethodView, checkoutAnalyticsRows, checkoutAnalyticsRowsCSV, checkoutAnalyticsSnapshotCSV, readCheckoutAnalytics, readCheckoutAnalyticsCSV } from "../src/gateway/checkout-analytics-report.ts";

test("checkout report and CSV require the selected project's bound success before reading any bytes", async () => {
  const projectA = "prj_" + "a".repeat(32);
  const projectB = "prj_" + "b".repeat(32);
  const range = { from: "2024-08-01", to: "2024-08-02" };
  const signal = new AbortController().signal;
  const from = range.from + "T00:00:00Z", to = range.to + "T00:00:00Z", asOf = "2024-09-01T00:00:00Z";
  const basis = "invoice_created_at_utc", coverage = "simple_m0_locally_recorded_verified_booked_facts";
  const counts = { eligible_invoices: 1, booked_invoices: 0, callback_ack_recorded_invoices: 0,
    callback_ack_not_recorded_invoices: 0 };
  const json = JSON.stringify({ code: 200, data: { from, to, as_of: asOf, cohort_basis: basis, coverage,
    ...counts, checkout_ready: { state: "not_instrumented", count: null },
    breakdown: { kind: "day_method_v1", rows: [{ utc_day: range.from, method: "usdt.bep20", ...counts }] } } });
  const csvHeader = "row_kind,from_utc,to_utc,as_of_utc,cohort_basis,coverage,utc_day,method,eligible_invoices,booked_invoices,callback_ack_recorded_invoices,callback_ack_not_recorded_invoices,checkout_ready_state,checkout_ready_invoice_count,original_currency_state,original_currency";
  const shared = [from, to, asOf, basis, coverage].join(",");
  const csv = [csvHeader, "total," + shared + ",,,1,0,0,0,not_instrumented,,not_in_cohort_view,",
    "day_method," + shared + "," + range.from + ",usdt.bep20,1,0,0,0,not_measured_for_breakdown,,not_in_cohort_view,", ""].join("\r\n");
  const make = (media: string, body: string, scope?: string) => {
    const headers = new Headers({
      "content-type": media, "cache-control": "no-store", vary: "Accept",
      ...(media === "text/csv" ? { "content-disposition": 'attachment; filename="' + analyticsCSVName + '"' } : {})
    });
    if (scope !== undefined) headers.set("x-huetix-report-project", scope);
    const reply = new Response(body, { headers });
    // Node's synthetic response type is "default"; the browser supplies "basic".
    Object.defineProperty(reply, "type", { value: "basic" });
    return reply;
  };
  assert.equal((await readCheckoutAnalytics(make("application/json", json, projectA), range, projectA, signal)).count.issued, 1);
  assert.equal(await readCheckoutAnalyticsCSV(make("text/csv", csv, projectB), range, projectB, signal), csv);
  const report = make("application/json", json, projectA);
  report.headers.set("Cache-Control", "private, no-store");
  assert.equal((await readCheckoutAnalytics(report, range, projectA, signal)).count.issued, 1);
  const invalid = make("text/csv", csv, projectB);
  invalid.headers.set("Cache-Control", "no-store, private");
  invalid.headers.delete("Vary");
  await assert.rejects(readCheckoutAnalyticsCSV(invalid, range, projectB, signal), /checkout_analytics_unavailable/);
  for (const scope of [projectA, undefined, projectB + ", " + projectB, projectB + "-alias"]) {
    const wrongJSON = make("application/json", json, scope), wrongCSV = make("text/csv", csv, scope);
    for (const response of [wrongJSON, wrongCSV]) {
      response.headers.set("Cache-Control", "private, no-store");
      assert.ok(response.body);
      Object.defineProperty(response.body, "getReader", { value: () => assert.fail("read unbound response body") });
    }
    await assert.rejects(readCheckoutAnalytics(wrongJSON, range, projectB, signal), /checkout_analytics_unavailable/);
    await assert.rejects(readCheckoutAnalyticsCSV(wrongCSV, range, projectB, signal), /checkout_analytics_unavailable/);
  }
});

test("one checked UTC cohort gives the same method rows, totals and missing measurement in screen and CSV", async () => {
  const project = "prj_" + "a".repeat(32), other = "prj_" + "b".repeat(32);
  const range = { from: "2026-12-08", to: "2026-12-10" };
  const asOf = "2026-12-11T00:00:00Z", signal = new AbortController().signal;
  const count = (issued: number, booked: number, ack: number) => ({ eligible_invoices: issued,
    booked_invoices: booked, callback_ack_recorded_invoices: ack, callback_ack_not_recorded_invoices: booked - ack });
  const response = (media: "application/json" | "text/csv", body: string) => {
    const headers = new Headers({ "content-type": media, "cache-control": "no-store", vary: "Accept",
      "x-huetix-report-project": project });
    if (media === "text/csv") headers.set("content-disposition", 'attachment; filename="' + analyticsCSVName + '"');
    const result = new Response(body, { headers });
    Object.defineProperty(result, "type", { value: "basic" });
    return result;
  };
  const z = await readCheckoutAnalytics(response("application/json", JSON.stringify({ code: 200, data: {
    from: range.from + "T00:00:00Z", to: range.to + "T00:00:00Z", as_of: asOf,
    cohort_basis: "invoice_created_at_utc", coverage: "simple_m0_locally_recorded_verified_booked_facts",
    ...count(6, 3, 2), checkout_ready: { state: "observed_lower_bound", count: 2 },
    breakdown: { kind: "day_method_v1", rows: [
      { utc_day: range.from, method: "usdt.bep20", ...count(2, 1, 1) },
      { utc_day: "2026-12-09", method: "tron.trx", ...count(3, 2, 1) },
      { utc_day: "2026-12-09", method: "usdt.bep20", ...count(1, 0, 0) },
    ] },
  } })), range, project, signal);
  const visible = checkoutAnalyticsMethodView(z, "usdt.bep20")!;
  assert.deepEqual(visible.count, { issued: 3, booked: 1, ack: 1, noAck: 0 });
  assert.deepEqual(visible.ready, { state: "not_measured_for_breakdown", count: null });
  assert.deepEqual(visible.rows.map(r => [r.day, r.method]), [[range.from, "usdt.bep20"], ["2026-12-09", "usdt.bep20"]]);

  const details = checkoutAnalyticsRows(checkoutAnalyticsMethodView(z, "")!, "", true);
  assert.deepEqual(details.map(row => [row.day, row.method, row.issued, row.noAck]),
    [["2026-12-09", "tron.trx", 3, 1]]);
  assert.equal(checkoutAnalyticsRows(visible, "", true).length, 0);
  assert.equal(checkoutAnalyticsRows(visible, range.from, false).length, 1);
  const extract = checkoutAnalyticsRowsCSV(z, "", project, "2026-12-09", true);
  assert.equal(extract.fileName, "huetix-checkout-rows-2026-12-08-2026-12-10.csv");
  assert.deepEqual(extract.body.split("\r\n"), [
    "as_of_utc,utc_day,method,eligible_invoices,booked_invoices,callback_ack_recorded_invoices,callback_ack_not_recorded_invoices",
    asOf + ",2026-12-09,tron.trx,3,2,1,1", ""
  ]);
  assert.equal(checkoutAnalyticsRowsCSV(z, "tron.trx", project, "", false).body, extract.body);
  assert.throws(() => checkoutAnalyticsRowsCSV(z, "", other, "", false), /checkout_analytics_unavailable/);
  assert.throws(() => checkoutAnalyticsRowsCSV({ ...z }, "", project, "", false), /checkout_analytics_unavailable/);
  assert.throws(() => checkoutAnalyticsRowsCSV(z, "usdt.bep20", project, "", true), /checkout_analytics_unavailable/);
  assert.throws(() => checkoutAnalyticsRowsCSV(z, "", project, "=1+1", false), /checkout_analytics_unavailable/);

  const filtered = checkoutAnalyticsSnapshotCSV(z, "usdt.bep20", project);
  assert.equal(filtered.fileName, "huetix-project-checkout-analytics-method-v1-usdt.bep20-2026-12-08-2026-12-10.csv");
  const [, summary, ...remainder] = filtered.body.split("\r\n");
  const cells = summary.split(",");
  assert.deepEqual(cells.slice(0, 4), ["method_total", range.from + "T00:00:00Z", range.to + "T00:00:00Z", asOf]);
  assert.deepEqual(cells.slice(7, 14), ["usdt.bep20", "3", "1", "1", "0", "not_measured_for_breakdown", ""]);
  const [first, second, tail] = remainder.map(line => line.split(","));
  assert.deepEqual([first.slice(6, 10), second.slice(6, 10), tail], [
    [range.from, "usdt.bep20", "2", "1"], ["2026-12-09", "usdt.bep20", "1", "0"], [""]
  ]);

  const noInvoices = checkoutAnalyticsMethodView(z, "usdc.erc20")!;
  assert.deepEqual(noInvoices.count, { issued: 0, booked: 0, ack: 0, noAck: 0 });
  assert.deepEqual(noInvoices.rows, []);
  assert.equal(noInvoices.ready.count, null);
  const emptyCSV = checkoutAnalyticsSnapshotCSV(z, "usdc.erc20", project).body.split("\r\n");
  assert.equal(emptyCSV.length, 3);
  assert.deepEqual(emptyCSV[1].split(",").slice(7, 14),
    ["usdc.erc20", "0", "0", "0", "0", "not_measured_for_breakdown", ""]);
  assert.throws(() => checkoutAnalyticsSnapshotCSV(z, "usdt.bep20", other), /checkout_analytics_unavailable/);
  assert.throws(() => checkoutAnalyticsSnapshotCSV({ ...z }, "usdt.bep20", project), /checkout_analytics_unavailable/);
  const all = checkoutAnalyticsSnapshotCSV(z, "", project);
  assert.equal(all.fileName, analyticsCSVName);
  const fresh = "2026-12-14T00:00:00.01Z";
  const newCSV = all.body.replaceAll("," + asOf + ",", "," + fresh + ",");
  assert.deepEqual(reconcileServerCSV(z, project, newCSV), { matches: true, at: fresh });
  assert.equal(reconcileServerCSV(z, project, newCSV.replace("day_method,", "changed,")).matches, false);
  assert.throws(() => reconcileServerCSV(z, other, newCSV));
  assert.throws(() => reconcileServerCSV(z, project, "partial"));
  for (const injected of ["ip", "fingerprint", "visitor_id"]) {
    await assert.rejects(readCheckoutAnalyticsCSV(response("text/csv", newCSV.replace("row_kind", injected)), range, project, signal));
    await assert.rejects(readCheckoutAnalyticsCSV(response("text/csv", newCSV.replace("usdt.bep20", injected)), range, project, signal));
  }
  assert.equal(await readCheckoutAnalyticsCSV(response("text/csv", all.body), range, project, signal), all.body);
  assert.deepEqual(checkoutAnalyticsMethodView(z, "")!.ready, { state: "observed_lower_bound", count: 2 });
});
