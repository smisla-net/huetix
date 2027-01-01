import assert from "node:assert/strict";
import test from "node:test";
import { createTelegramSettings } from "../src/gateway/telegram-settings.ts";

test("operator verification capability is scoped to a live, successful settings read", async () => {
  const signal = new AbortController().signal;
  const settings = { revision: 2, bot_mode: "global", bot_configured: false, destinations: [] };
  const make = (status: number, capability?: string, type = "basic") => {
    const r = new Response(status === 404 ? null : JSON.stringify({ code: status, data: settings }), {
      status, headers: { "Content-Type": "application/json",
        ...(capability === undefined ? {} : { "X-Huetix-Telegram-Verification": capability }) },
    });
    Object.defineProperty(r, "type", { value: type });
    return r;
  };
  let live = true;
  let calls = 0;
  let next = () => make(200, "available");
  const client = createTelegramSettings({
    current: () => live,
    confirm: async () => live,
    async request(body) { assert.equal(body, undefined); calls++; return next(); },
    async verification() { assert.fail("reading the capability must not contact Telegram"); },
  });
  assert.deepEqual(await client.readForOperator(signal), { settings, readiness: "ready", verificationAvailable: true });
  for (const fixture of [() => make(200), () => make(200, "available, available")]) {
    next = fixture;
    assert.deepEqual(await client.readForOperator(signal), { settings, readiness: "ready", verificationAvailable: false });
  }
  for (const header of ["available", "available, available", "off"]) {
    next = () => {
      const r = make(200);
      r.headers.set("X-Huetix-Telegram-Support", header);
      return r;
    };
    assert.deepEqual(await client.readForOperator(signal), {
      settings, readiness: "ready", verificationAvailable: false,
      ...(header === "available" ? { supportAvailable: true } : {}),
    });
  }
  next = () => make(200, "available", "cors");
  await assert.rejects(client.readForOperator(signal), { kind: "unavailable" });
  next = () => make(404, "available");
  assert.deepEqual(await client.readForOperator(signal), { settings: null, readiness: "unavailable", verificationAvailable: false });
  for (const [cache, readiness] of [["private, no-store", "disabled"], ["private", "unavailable"], ["public, no-store", "unavailable"]]) {
    next = () => {
      const r = make(404);
      r.headers.set("X-Huetix-Telegram-Settings-State", "disabled");
      r.headers.set("Cache-Control", cache);
      return r;
    };
    assert.deepEqual(await client.readForOperator(signal), { settings: null, readiness, verificationAvailable: false });
  }
  next = () => { live = false; return make(200, "available"); };
  await assert.rejects(client.readForOperator(signal), { kind: "stale" });
  assert.equal(calls, 12);
});
