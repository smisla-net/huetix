import assert from "node:assert/strict";
import { test } from "node:test";
import { parseBitcoinReceiver } from "../src/owner-cookie/bitcoin-receiver.ts";
import { projectSetupLease } from "../src/owner-cookie/project-api.ts";

const projectID = "prj_" + "a".repeat(32);
const other = "prj_" + "b".repeat(32);
const origin = "https://owner.huetix.test";
const path = "/api/admin/projects/" + projectID + "/bitcoin-address";
const csrf = "ab".repeat(32);
const main = "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4";
const regtest = "bcrt1qw508d6qejxtdg4y5r3zarvary0c5xw7kygt080";
const signal = () => new AbortController().signal;
const empty = {
  project_id: projectID, network: "bitcoin:main", address: "", watching: false,
  ready: false, confirmations: 3, rate_usd: "98432.10",
};
const ready = { ...empty, address: main, watching: true, ready: true };

function response(body: string | object, status = 200, url = origin + path): Response {
  const contentType = typeof body === "string" ? "text/plain" : "application/json";
  const result = new Response(typeof body === "string" ? body : JSON.stringify(body), {
    status, headers: { "Content-Type": contentType, "Cache-Control": "no-store" },
  });
  Object.defineProperties(result, { type: { value: "basic" }, url: { value: url } });
  return result;
}

test("Bitcoin settings accepts only exact project, network, address and readiness data", () => {
  assert.equal(parseBitcoinReceiver(ready, projectID)?.rateUSD, "98432.10");
  assert.equal(parseBitcoinReceiver({ ...ready, rate_usd: "100000" }, projectID)?.rateUSD, "100000");
  assert.equal(parseBitcoinReceiver({ ...ready, network: "bitcoin:regtest", address: regtest }, projectID)?.address, regtest);
  assert.equal(parseBitcoinReceiver(empty, projectID)?.address, "");
  for (const value of [
    { ...ready, project_id: other },
    { ...ready, address: regtest },
    { ...ready, network: "bitcoin:regtest" },
    { ...ready, address: main.toUpperCase() },
    { ...ready, address: main.slice(0, -1) + "0" },
    { ...ready, address: "" },
    { ...ready, watching: false },
    { ...ready, confirmations: 0 },
    { ...ready, confirmations: "3" },
    { ...ready, rate_usd: "0.00" },
    { ...ready, rate_usd: "98000\n" },
    { ...ready, rate_usd: 98000 },
  ]) {
    assert.equal(parseBitcoinReceiver(value, projectID), undefined);
  }
});

test("Bitcoin settings recovers a lost save response with one authoritative read and no repeat PUT", async () => {
  let live = true, saved = false;
  const methods: string[] = [];
  const lease = projectSetupLease({
    projectID, origin, csrf, current: () => live, confirm: async () => live,
  }, async (request, init) => {
    assert.equal(request, path);
    assert.equal(init?.mode, "same-origin");
    assert.equal(init?.credentials, "same-origin");
    assert.equal(init?.cache, "no-store");
    assert.equal(new Headers(init?.headers).get("x-huetix-csrf"), csrf);
    methods.push(init!.method!);
    if (init?.method === "PUT") {
      assert.deepEqual(JSON.parse(String(init.body)), { address: main });
      saved = true;
      throw new Error("response lost after commit");
    }
    return response({ code: 200, data: saved ? ready : empty });
  });

  await assert.rejects(lease.setBitcoinReceiver!("wallet secret placeholder", "bitcoin:main", signal()), { kind: "invalid" });
  await assert.rejects(lease.setBitcoinReceiver!(regtest, "bitcoin:regtest", signal()), { kind: "denied" });
  assert.deepEqual(methods.splice(0), ["GET"]);
  assert.equal((await lease.setBitcoinReceiver!(main, "bitcoin:main", signal())).address, main);
  assert.deepEqual(methods.splice(0), ["GET", "PUT", "GET"]);
  assert.equal((await lease.setBitcoinReceiver!(main, "bitcoin:main", signal())).ready, true);
  assert.deepEqual(methods.splice(0), ["GET"], "an existing immutable address is returned without PUT");
  live = false;
  await assert.rejects(lease.setBitcoinReceiver!(main, "bitcoin:main", signal()), { kind: "denied" });
  assert.deepEqual(methods, []);
});

test("an absent route falls back locally while project denial and unavailable storage stay distinct", async () => {
  let wire = () => response("404 page not found", 404);
  const lease = projectSetupLease({ projectID, origin, csrf, current: () => true, confirm: async () => true }, async () => wire());
  assert.equal(await lease.bitcoinReceiver!(signal()), undefined);
  wire = () => response({ code: 404, error: { code: "project_not_found" } }, 404);
  await assert.rejects(lease.bitcoinReceiver!(signal()), { kind: "denied" });
  wire = () => response({ code: 503, error: { code: "owner_unavailable" } }, 503);
  await assert.rejects(lease.bitcoinReceiver!(signal()), { kind: "unavailable" });
  wire = () => response({ code: 200, data: ready }, 200, origin + path.replace(projectID, other));
  await assert.rejects(lease.bitcoinReceiver!(signal()), { kind: "unavailable" });
});

test("readback never publishes an address after project selection changes", async () => {
  let live = true;
  const methods: string[] = [];
  const lease = projectSetupLease({ projectID, origin, csrf, current: () => live, confirm: async () => live }, async (_, init) => {
    methods.push(init!.method!);
    if (init?.method === "PUT") {
      live = false;
      return response({ code: 200, data: { project_id: projectID, saved: true } });
    }
    return response({ code: 200, data: empty });
  });
  await assert.rejects(lease.setBitcoinReceiver!(main, "bitcoin:main", signal()), { kind: "uncertain" });
  assert.deepEqual(methods, ["GET", "PUT"]);
});
