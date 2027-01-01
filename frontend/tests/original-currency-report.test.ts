import assert from "node:assert/strict";
import test from "node:test";
import { issuedRows, issuedStatusCSV, originalCurrencyCSVName, originalCurrencyReportSuffix, readOriginalCurrencyCSV, readOriginalCurrencyReport } from "../src/gateway/original-currency-report.ts";

test("period report keeps exact original amounts by currency, and a failure is not an empty period", async () => {
  const range = { from: "2026-12-07", to: "2026-12-08" };
  const signal = new AbortController().signal;
  const route = new URL(originalCurrencyReportSuffix(range), "https://owner.example.org");
  assert.equal(route.pathname, "/report/original-currency");
  assert.deepEqual([...route.searchParams], [
    ["from", "2026-12-07T00:00:00Z"], ["to", "2026-12-08T00:00:00Z"], ["view", "original_currency_v3"]
  ]);
  assert.throws(() => originalCurrencyReportSuffix({ from: range.to, to: range.from }), /unavailable/);

  const makeMoney = (count: number, minor: string, amount: string) => ({ count, minor, amount });
  const makeRow = (currency: string, scale: number, invoiced: ReturnType<typeof makeMoney>,
    booked: ReturnType<typeof makeMoney>, waiting: number) => ({
    currency, scale, invoiced_original: invoiced, booked_original: booked,
    issued_order_statuses: { waiting, expired: 0, cancelled: 0, booked_verified: 0, paid_without_verified_effect: 0 }
  });
  const jpy = makeRow("JPY", 0, makeMoney(0, "0", "0"), makeMoney(1, "131", "131"), 0);
  const kwd = makeRow("KWD", 3, makeMoney(1, "1", "0.001"), makeMoney(0, "0", "0.000"), 1);
  const uah = makeRow("UAH", 2, makeMoney(1, "900719925474099312", "9007199254740993.12"), makeMoney(0, "0", "0.00"), 1);
  const makeReport = (currency_totals: unknown[]) => ({
    code: 200, data: { view: "original_currency_v3", from: "2026-12-07T00:00:00Z", to: "2026-12-08T00:00:00Z",
      as_of: "2026-12-12T13:24:50.123456Z", coverage: "saved_usd_and_manual_original_currency",
      invoice_time_basis: "created_at", booking_time_basis: "verified_block_inclusion",
      status_time_basis: "current_at_snapshot", currency_totals }
  });
  const makeReply = (body: unknown, status = 200, cache = "no-store") => {
    const r = new Response(JSON.stringify(body), { status, headers: {
      "content-type": "application/json; charset=utf-8", "cache-control": cache, vary: "Accept"
    } });
    // Node's synthetic Response type is "default"; the owner browser transport is "basic".
    Object.defineProperty(r, "type", { value: "basic" });
    return r;
  };

  const project = "prj_" + "a".repeat(32);
  const valid = await readOriginalCurrencyReport(makeReply(makeReport([jpy, kwd, uah])), range, signal, project);
  assert.deepEqual(valid.kind === "ready" && valid.report.rows.map(row => [row.currency, row.invoiced.amount, row.booked.amount]),
    [["JPY", "0", "131"], ["KWD", "0.001", "0.000"], ["UAH", "9007199254740993.12", "0.00"]]);
  assert.equal(valid.kind, "ready");
  assert.deepEqual(issuedRows(valid.report, false).map(row => row.currency), ["KWD", "UAH"]);
  assert.throws(() => issuedStatusCSV(valid.report, project, true));
  const review = makeRow("USD", 2, makeMoney(6, "700", "7.00"), makeMoney(0, "0", "0.00"), 1);
  review.issued_order_statuses = { waiting: 1, expired: 1, cancelled: 1, booked_verified: 1, paid_without_verified_effect: 2 };
  const loaded = await readOriginalCurrencyReport(makeReply(makeReport([jpy, kwd, review])), range, signal, project);
  assert.equal(loaded.kind, "ready");
  const report = loaded.report;
  assert.deepEqual(issuedRows(report, true).map(row => row.currency), ["USD"]);
  assert.ok(Object.isFrozen(report.rows[2].statuses));
  assert.throws(() => issuedStatusCSV(report, "prj_" + "b".repeat(32), true));
  assert.throws(() => issuedStatusCSV({ ...report }, project, true));
  assert.equal(issuedStatusCSV(report, project, false).body.split("\r\n").length, 4);
  assert.equal(issuedStatusCSV(report, project, true).body,
    "view,from_utc,to_utc,as_of_utc,invoice_time_basis,status_time_basis,selection,currency,invoiced_count,waiting,expired,cancelled,booked_verified,paid_without_verified_effect\r\n" +
    "issued_status_v1,2026-12-07T00:00:00Z,2026-12-08T00:00:00Z,2026-12-12T13:24:50.123456Z,created_at,current_at_snapshot,currencies_with_unverified_paid,USD,6,1,1,1,1,2\r\n");
  const proxy = makeReply(makeReport([]), 200, "private, no-store");
  const missingVary = makeReply(makeReport([]), 200, "private, no-store");
  missingVary.headers.delete("Vary");
  const empty = await readOriginalCurrencyReport(proxy, range, signal, project);
  assert.deepEqual(empty.kind === "ready" && empty.report.rows, []);
  const tooMany = { code: 422, error: { code: "report.original_currency_window_too_large" } };
  assert.deepEqual(await readOriginalCurrencyReport(makeReply(tooMany, 422), range, signal, project), { kind: "window-too-large" });
  for (const reply of [
    makeReply({ code: 404, error: { code: "project_not_found" } }, 404),
    missingVary, makeReply(makeReport([]), 200, "private, no-store, public"), makeReply(makeReport([]), 200, "public"), makeReply(makeReport([kwd, jpy])),
    makeReply(makeReport([{ ...kwd, scale: 2 }])), makeReply(makeReport([{ ...uah, invoiced_original: makeMoney(1, "900719925474099312", "9007199254740994.00") }])),
    makeReply(makeReport([{ ...jpy, booked_original: makeMoney(0, "131", "131") }])),
    makeReply(makeReport([{ ...kwd, issued_order_statuses: { ...kwd.issued_order_statuses, waiting: 2 } }])),
    makeReply({ ...makeReport([]), data: { ...makeReport([]).data, to: "2026-12-09T00:00:00Z" } }),
    makeReply({ code: 422, error: { code: "report.fake" } }, 422)
  ]) await assert.rejects(readOriginalCurrencyReport(reply, range, signal, project), /original_currency_report_unavailable/);
});

test("browser export keeps the fresh V3 server bytes and rejects mismatched evidence", async () => {
  const range = { from: "2026-12-07", to: "2026-12-08" }, signal = new AbortController().signal;
  const header = "view,from_utc,to_utc,as_of_utc,coverage,currency,scale,invoice_time_basis,booking_time_basis,status_time_basis,invoiced_count,invoiced_minor,invoiced_amount,booked_count,booked_minor,booked_amount,waiting,expired,cancelled,booked_verified,paid_without_verified_effect";
  const prefix = "original_currency_v3,2026-12-07T00:00:00Z,2026-12-08T00:00:00Z,2026-12-12T13:24:50.123456Z,saved_usd_and_manual_original_currency,";
  const axes = ",created_at,verified_block_inclusion,current_at_snapshot,";
  const body = header + "\r\n" +
    prefix + "JPY,0" + axes + "0,0,0,1,131,131,0,0,0,0,0\r\n" +
    prefix + "UAH,2" + axes + "1,900719925474099312,9007199254740993.12,0,0,0.00,1,0,0,0,0\r\n";
  const reply = (csv: string, name = originalCurrencyCSVName) => {
    const x = new Response(csv, { headers: {
      "content-type": "text/csv; charset=utf-8", "cache-control": "no-store", vary: "Accept",
      "content-disposition": 'attachment; filename="' + name + '"'
    } });
    Object.defineProperty(x, "type", { value: "basic" });
    return x;
  };
  assert.deepEqual(await readOriginalCurrencyCSV(reply(body), range, signal), { kind: "ready", csv: body });
  const proxyCSV = reply(body);
  proxyCSV.headers.set("Cache-Control", "no-store, private");
  assert.deepEqual(await readOriginalCurrencyCSV(proxyCSV, range, signal), { kind: "ready", csv: body });
  const missingVaryCSV = reply(body);
  missingVaryCSV.headers.set("Cache-Control", "private, no-store");
  missingVaryCSV.headers.delete("Vary");
  const empty = header + "\r\n";
  assert.deepEqual(await readOriginalCurrencyCSV(reply(empty), range, signal), { kind: "ready", csv: empty });
  for (const response of [
    missingVaryCSV, reply(body, "huetix-project-checkout-analytics-v1.csv"), reply(body.slice(0, -2)),
    reply(body.replace(",9007199254740993.12,", ",9007199254740994.00,")),
    reply(body.replace("2026-12-08T00:00:00Z", "2026-12-09T00:00:00Z")),
    reply(body.replace(",0.00,1,0,0,0,0", ",0.00,0,0,0,0,0"))
  ]) await assert.rejects(readOriginalCurrencyCSV(response, range, signal), /original_currency_report_unavailable/);
});

test("a fresh V3 CSV over the report cap asks for a shorter range and produces no attachment", async () => {
  const range = { from: "2026-12-07", to: "2026-12-08" }, signal = new AbortController().signal;
  const failure = (code: string, cache = "no-store", vary = "Accept") => {
    const x = new Response(JSON.stringify({ code: 422, error: { code } }), { status: 422, headers: {
      "content-type": "application/json; charset=utf-8", "cache-control": cache, vary
    } });
    Object.defineProperty(x, "type", { value: "basic" });
    return x;
  };
  const code = "report.original_currency_window_too_large";
  assert.deepEqual(await readOriginalCurrencyCSV(failure(code), range, signal), { kind: "window-too-large" });
  for (const response of [failure("report.fake"), failure(code, "public"), failure(code, "no-store", "Origin")])
    await assert.rejects(readOriginalCurrencyCSV(response, range, signal), /original_currency_report_unavailable/);
});
