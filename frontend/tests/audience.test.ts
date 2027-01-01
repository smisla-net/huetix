import test from "node:test";
import assert from "node:assert/strict";
import { closedWeeks, readAudience } from "../src/gateway/audience.ts";
const id = "prj_" + "a".repeat(32);
const week = closedWeeks()[0];
const data = { week, mode: "both", state: "available", countries: { DE: 11, GB: 15 }, devices: { mobile: 26 } };
function read(changes: object, project = id, cache = "no-store") {
  const r = new Response(JSON.stringify({ code: 200, data: { ...data, ...changes } }), {
    headers: { "Content-Type": "application/json", "Cache-Control": cache, "X-Huetix-Report-Project": project }
  });
  Object.defineProperty(r, "type", { value: "basic" });
  return readAudience(r, id, week, new AbortController().signal);
}
test("four closed UTC weeks and separately sorted counts", async () => {
  assert.deepEqual(closedWeeks(Date.parse("2026-01-05T00:00:00Z")), ["2025-12-29","2025-12-22","2025-12-15","2025-12-08"]);
  await assert.rejects(read({}, id, "public, no-store"));
  assert.deepEqual((await read({}, id, "private, no-store")).countries, [["GB",15],["DE",11]]);
  assert.deepEqual((await read({})).countries, [["GB",15],["DE",11]]);
  assert.deepEqual((await read({ mode: "device", countries: {} })).devices, [["mobile",26]]);
  assert.equal((await read({ mode: "off", state: "off", countries: null, devices: null })).state, "off");
  assert.equal((await read({ state: "unpublished", countries: null, devices: null })).state, "unpublished");
});
test("reject joined, identifiable, small, mismatched or unbound views", async () => {
  await assert.rejects(read({}, "prj_" + "b".repeat(32)));
  for (const invalid of [{ week: closedWeeks()[1] }, { mode: "off" }, { state: "unpublished" }, { mode: "country" },
    { countries: { DE: 9, US: 17 } }, { countries: { "192.0.2.1": 26 } }, { devices: { fingerprint: 26 } },
    { devices: { tablet: 25 } }, { devices: { mobile: 10.5, desktop: 15.5 } }, { ip: null }, { merged: {} }]) {
    await assert.rejects(read(invalid));
  }
});
