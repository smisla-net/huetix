import assert from "node:assert/strict";
import test from "node:test";
import { assets, compareCountry, CountryUnavailable, countryPath, lastWeek, ranked, readCountry, verifiedCountryCSV,
  type Asset, type Selection } from "../src/gateway/country-report.ts";

const project = "prj_" + "a".repeat(32);
const week = "2024-08-05", q: Selection = { week, asset: "USDT" };
const signal = new AbortController().signal;
const cell = (country: string, ready: number, booked: number) => ({
  country, checkout_ready_invoices: ready, booked_invoices: booked
});
const data = {
  week, asset: "USDT", country_filter: null, state: "available", cohort_basis: "invoice_created_at_utc",
  snapshot_at: "2024-08-19T04:05:06.123456Z", evidence_cutoff: "2024-08-19T00:00:00Z",
  cells: [cell("DE", 80, 20), cell("GB", 30, 18), cell("unknown", 40, 10)],
  settings: { ip_country_capture: "unknown", raw_ip_persistence: "not_supported",
    first_party_pseudonym: "off", browser_fingerprint: "not_supported", writable: false }
};
function reply(changes: object = {}, id = project) {
  const response = new Response(JSON.stringify({ code: 200, data: { ...data, ...changes } }), {
    headers: { "Content-Type": "application/json", "Cache-Control": "no-store", "X-Huetix-Report-Project": id }
  });
  Object.defineProperty(response, "type", { value: "basic" });
  return response;
}

test("one fixed week in UTC, one asset and one optional published country", () => {
  assert.equal(lastWeek(Date.parse("2026-12-13T23:59:59Z")), "2026-11-23");
  assert.equal(lastWeek(Date.parse("2026-12-14T00:00:00Z")), "2026-11-30");
  assert.equal(countryPath(q), "/checkout-analytics/country?week=2024-08-05&asset=USDT");
  assert.ok(countryPath({ ...q, country: "unknown" }).endsWith("&country=unknown"));
  for (const invalid of [{week:"2024-08-06"}, {week:"2024-02-31"}, {week:"2090-01-02"},
    {country:"DE&asset=ETH"}, {country:"de"}, {asset:"ALL" as Asset}]) {
    assert.throws(() => countryPath({ ...q, ...invalid }));
  }
});

test("count and within-row share give different leaders in both directions", async () => {
  const result = await readCountry(reply(), q, project, signal);
  assert.equal(ranked([result], false)[0].country, "DE");
  assert.equal(ranked([result], true)[0].country, "GB");
  assert.equal(result.cells[2].country, "unknown");
  const calls: Asset[] = [];
  let active = false;
  const reports = await compareCountry({
    current: () => true,
    async read(query, abort) {
      assert.equal(active, false);
      active = true;
      calls.push(query.asset);
      assert.equal(query.country, "DE");
      const slice = query.asset === "USDT" ? { cells: [data.cells[0]] } :
        query.asset === "USDC" ? { cells: [cell("DE", 30, 18)] } :
        { state: query.asset === "ETH" ? "not_published" : "unknown", cells: null, snapshot_at: null, evidence_cutoff: null };
      const result = await readCountry(reply({ ...slice, country_filter: "DE", asset: query.asset }), query, project, abort);
      active = false;
      return result;
    }
  }, week, "USDT", "DE", signal);
  assert.deepEqual(calls, assets);
  assert.deepEqual(ranked(reports, false).map(r => r.asset), ["USDT", "USDC"]);
  assert.deepEqual(ranked(reports, true).map(r => r.asset), ["USDC", "USDT"]);
  assert.equal(reports.at(-1)?.state, "not_published");
});

test("refuse a foreign response before reading, and refuse incoherent or suppressed rows", async () => {
  const foreign = reply({}, "prj_" + "b".repeat(32));
  Object.defineProperty(foreign.body, "getReader", { value: () => assert.fail("foreign bytes") });
  await assert.rejects(readCountry(foreign, q, project, signal), CountryUnavailable);
  for (const changes of [{ week:"2024-08-12" }, { asset:"ETH" }, { country_filter:"GB" },
    { cells: [cell("DE", 30, 9)] }, { cells: [cell("DE", 20, 11)] },
    { cells: [cell("GB", 30, 10), cell("GB", 30, 10)] }, { cells: [cell("ZZ", 55.9, 17)] },
    { state:"not_published" }, { state:"unknown" }, { state:"off" }, { cells:null },
    { settings:{...data.settings, writable:true} }, { snapshot_at:"2024-08-18T23:59:59Z" },
    { evidence_cutoff:"2024-08-18T00:00:00Z" }, { unexpected:1 }]) {
    await assert.rejects(readCountry(reply(changes), q, project, signal), CountryUnavailable);
  }
  await assert.rejects(readCountry(reply({country_filter:"DE"}), {...q, country:"DE"}, project, signal));
  const privateReply = reply({cells:[]});
  privateReply.headers.set("Cache-Control", "private, no-store");
  assert.deepEqual((await readCountry(privateReply, q, project, signal)).cells, []);
});

test("one disabled project stops comparison, stale or failed sequence has no result", async () => {
  const off = await readCountry(reply({ state:"off", cells:null, snapshot_at:null, evidence_cutoff:null,
    settings:{...data.settings, ip_country_capture:"off"} }), q, project, signal);
  assert.deepEqual(await compareCountry({current:()=>true, read:async()=>off}, week,"USDT","DE",signal), [off]);
  const controller = new AbortController();
  await assert.rejects(compareCountry({current:()=>true, read:async()=>{ controller.abort(); return off; }},
    week,"USDT","DE",controller.signal));
  let calls = 0;
  await assert.rejects(compareCountry({ current: () => true, async read() {
    if (++calls === 2) throw new CountryUnavailable();
    return readCountry(reply(), q, project, signal);
  } }, week, "USDT", "DE", signal));
  assert.equal(calls, 2);
  const now = Date.now();
  await assert.rejects(readCountry(new Response("", {status:503,headers:{"Retry-After":"2"}}), q, project, signal),
    e => e instanceof CountryUnavailable && e.retryAt >= now + 2000);
  await assert.rejects(readCountry(new Response("", {status:404}), q, project, signal),
    e => e instanceof CountryUnavailable && e.absent);
});

test("export repeats the authorized read and keeps only published cells in visible order", async () => {
  const shown = [await readCountry(reply(), q, project, signal)];
  const lease = { current: () => true, confirm: async () => true, read: () => readCountry(reply(), q, project, signal) };
  const file = await verifiedCountryCSV(lease, q, shown, true, signal);
  await assert.rejects(verifiedCountryCSV({ ...lease, confirm: async () => false }, q, shown, true, signal));
  assert.equal(file.csv.split("\r\n")[1], [week, "USDT", "GB", 30, 18, data.snapshot_at, data.evidence_cutoff].join(","));
  assert.equal(file.csv.split("\r\n").length, 5);
  assert.doesNotMatch(file.csv, /prj_|fingerprint|pseudonym|raw_ip|trade_id/i);
  for (const res of [reply({}, "prj_" + "f".repeat(32)), reply({ cells: [] }), reply({ cells: [cell("GB", 35, 20)] }),
    reply({ settings: { ...data.settings, browser_fingerprint: "on" } }),
    reply({ settings: { ...data.settings, raw_ip_persistence: "on" } }), reply({ cells: [{...data.cells[0], ip: "removed"}] }),
    reply({ settings: { ...data.settings, first_party_pseudonym: "on" } }), new Response(null, {status: 403})]) {
    const read = () => readCountry(res, q, res.headers.get("x-huetix-report-project") ?? project, signal);
    await assert.rejects(verifiedCountryCSV({ ...lease, read }, q, shown, true, signal));
  }
  await assert.rejects(verifiedCountryCSV(lease, q, [{ ...shown[0] }], true, signal));
  await assert.rejects(verifiedCountryCSV(lease, q, shown, false, AbortSignal.abort()));
});
