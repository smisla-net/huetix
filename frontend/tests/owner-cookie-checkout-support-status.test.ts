import test from "node:test";
import assert from "node:assert/strict";
import { checkoutSupportStatusReader } from "../src/owner-cookie/checkout-support-status.ts";

const projectA = "prj_" + "a".repeat(32), projectB = "prj_" + "b".repeat(32);
const origin = "https://owner.example.test", csrf = "1".repeat(64);
const path = (id: string) => "/api/admin/projects/" + id + "/checkout-support/status";
const state = (web: string) => JSON.stringify({ checkout_web: web, telegram_relay: "not_connected" }) + "\n";

function wire(project: string, status: number, body: string | null, opts: { cache?: string; url?: string; type?: string } = {}) {
  const res = new Response(body, { status, headers: {
    "Cache-Control": opts.cache ?? "no-store", "Content-Type": "application/json",
  }});
  Object.defineProperties(res, { type: { value: opts.type ?? "basic" }, url: { value: opts.url ?? origin + path(project) } });
  return res;
}

test("ordinary checkout support status keeps OFF, project state and unavailable separate", async () => {
  for (const [id, reply, expect, confirms] of [
    [projectA, () => wire(projectA, 200, state("installation_off")), { kind: "loaded", web: "installation_off", telegram: "not_connected" }, 2],
    [projectA, () => wire(projectA, 200, state("enabled")), { kind: "loaded", web: "enabled", telegram: "not_connected" }, 2],
    [projectB, () => wire(projectB, 200, state("project_off")), { kind: "loaded", web: "project_off", telegram: "not_connected" }, 2],
    [projectA, () => wire(projectA, 404, null), { kind: "refused" }, 2],
    [projectA, () => wire(projectA, 503, null), { kind: "unavailable" }, 1],
    [projectB, () => wire(projectA, 200, state("enabled")), { kind: "unavailable" }, 1],
    [projectA, () => wire(projectA, 404, null, { cache: "private" }), { kind: "unavailable" }, 1],
    [projectA, () => wire(projectA, 200, state("enabled"), { type: "cors" }), { kind: "unavailable" }, 1],
    [projectA, () => wire(projectA, 200, '{"checkout_web":"enabled","checkout_web":"project_off","telegram_relay":"not_connected"}'), { kind: "unavailable" }, 2],
    [projectA, () => wire(projectA, 200, " ".repeat(129)), { kind: "unavailable" }, 1],
  ] as const) {
    let checks = 0, calls = 0;
    const reader = checkoutSupportStatusReader({ origin, csrf, projectID: id, current: () => true,
      confirm: async () => { ++checks; return true; }
    }, async (input, init) => {
      ++calls;
      assert.equal(input, path(id));
      assert.equal(init?.method, "GET");
      assert.equal(init?.mode, "same-origin");
      assert.equal(init?.credentials, "same-origin");
      assert.equal(init?.redirect, "error");
      assert.equal(init?.cache, "no-store");
      assert.equal(new Headers(init?.headers).get("X-Huetix-CSRF"), csrf);
      assert.equal(init?.body, undefined);
      return reply();
    });
    assert.deepEqual(await reader.read(new AbortController().signal), expect);
    assert.deepEqual([calls, checks], [1, confirms]);
  }
});

test("support behind a private gateway still requires exactly one unqualified no-store", async () => {
  const read = (cache: string | null) => checkoutSupportStatusReader({
    origin, csrf, projectID: projectB, current: () => true, confirm: async () => true,
  }, async () => {
    const res = wire(projectB, 200, state("enabled"));
    if (cache === null) res.headers.delete("Cache-Control");
    else res.headers.set("Cache-Control", cache);
    return res;
  }).read(new AbortController().signal);

  for (const cache of ["private, no-store", "NO-STORE\t, \tPrIvAtE", "No-Store"]) {
    assert.deepEqual(await read(cache), { kind: "loaded", web: "enabled", telegram: "not_connected" });
  }
  for (const cache of [null, "", "private", "no-cache", "no-store,", ",no-store", "private,,no-store",
    "no-store, NO-STORE", "private,no-store,private", "public,no-store", "no-store, max-age=0",
    'private="field", no-store', "no-store=true", "private,\u00a0no-store"]) {
    assert.deepEqual(await read(cache), { kind: "unavailable" }, String(cache));
  }
});

test("an owner/project change while reading cannot display the old project's status", async () => {
  let current = true, calls = 0;
  const reader = checkoutSupportStatusReader({ origin, csrf, projectID: projectA,
    current: () => current, confirm: async () => current,
  }, async () => {
    ++calls;
    current = false;
    return wire(projectA, 200, state("enabled"));
  });
  assert.deepEqual(await reader.read(new AbortController().signal), { kind: "unavailable" });
  assert.deepEqual(await reader.read(new AbortController().signal), { kind: "unavailable" });
  assert.equal(calls, 1);
});
