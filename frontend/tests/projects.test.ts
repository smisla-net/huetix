import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { OwnerCookieSession, type OwnerView } from "../src/owner-cookie/session.ts";
import { OwnerFailure, ownerTransport, type OwnerSessionTransport } from "../src/owner-cookie/transport.ts";
import { ProjectAPIError, projectSetupLease } from "../src/owner-cookie/project-api.ts";
import { demoLocalReceipt } from "../src/project-config.ts";

const origin = "https://owner.example.invalid";
const project = "prj_" + "a".repeat(32);
const other = "prj_" + "b".repeat(32);
const csrf = "a1".repeat(32);
const address = "0x" + "ab".repeat(20);
const credential = "key_" + "a".repeat(32);
const syntheticSecret = "hxp1_" + "A".repeat(43);
const base = "/api/admin/projects";

function response(path: string, status: number, value?: unknown) {
  const result = value === undefined ? new Response(null, { status }) : Response.json(value, { status });
  Object.defineProperties(result, { type: { value: "basic" }, url: { value: origin + path } });
  return result;
}
function envelope(code: number, data: unknown) { return { code, data }; }

function mock(handler: (path: string, req: RequestInit) => Promise<Response> | Response,
              confirm: (signal: AbortSignal) => Promise<boolean> = async () => true) {
  const calls: { path: string; req: RequestInit }[] = [];
  let current = true;
  const lease = projectSetupLease({ origin, csrf, projectID: project, current: () => current, confirm },
    async (path, req) => {
      assert.equal(typeof path, "string");
      assert.ok(req);
      calls.push({ path: String(path), req });
      return handler(String(path), req);
    });
  return { calls, lease, switchProject: () => { current = false; } };
}
const signal = () => new AbortController().signal;
const fails = (kind: ProjectAPIError["kind"]) => (error: unknown) =>
  error instanceof ProjectAPIError && error.kind === kind;

test("only the portal path confirms a new local callback while a saved callback keeps its original URL", async () => {
  const legacy = "https://pay.example.invalid/api/coss/demo-local/" + project;
  const current = "https://pay.example.invalid/api/portal/demo-local/" + project;
  assert.equal(demoLocalReceipt(legacy, project), true);
  assert.equal(demoLocalReceipt(current, project), true);
  assert.equal(demoLocalReceipt(current, other), false);
  assert.equal(demoLocalReceipt(legacy + "?extra", project), false);

  const previous = mock(path => response(path, 200, envelope(200, {destination: legacy, version: 1})));
  assert.equal((await previous.lease.callback(signal()))?.destination, legacy);

  function configureLocalCallback(destination: string) {
    let configured = false;
    return mock((path, req) => {
      assert.equal(path, `${base}/${project}/callback`);
      if (req.method === "POST") {
        assert.deepEqual(JSON.parse(String(req.body)), {destination: "", signing_key: "", local_confirmation: true});
        configured = true;
      }
      return response(path, 200, envelope(200, configured ? {destination, version: 1} : {destination: "", version: 0}));
    }).lease.saveCallback("", "", signal(), false, null);
  }
  await assert.rejects(configureLocalCallback(legacy), fails("uncertain"));
  assert.equal((await configureLocalCallback(current)).destination, current);
});

test("setup uses only exact project URLs, cookie+CSRF and expected write/readback wire", async () => {
  let currentAddress = "";
  let revoked = false;
  const destination = "https://merchant.example.com/paid";
  const { lease, calls } = mock((path, req) => {
    const body = req.body ? JSON.parse(String(req.body)) : undefined;
    if (path === base && req.method === "POST") {
      assert.deepEqual(body, { name: "Store B" });
      return response(path, 201, envelope(201, { project_id: other, name: "Store B", state: "active" }));
    }
    if (path === base + "/" + project + "/address" && req.method === "GET") {
      assert.equal(body, undefined);
      return response(path, 200, envelope(200, { address: currentAddress }));
    }
    if (path === base + "/" + project + "/address" && req.method === "PUT") {
      assert.deepEqual(body, { address });
      currentAddress = address;
      return response(path, 200, envelope(200, { address }));
    }
    if (path === base + "/" + project + "/callback" && req.method === "GET") {
      return response(path, 200, envelope(200, { destination, version: 1 }));
    }
    if (path === base + "/" + project + "/callback" && req.method === "POST") {
      assert.deepEqual(body, { destination, signing_key: "fixture-signing-key-123" });
      return response(path, 200, envelope(200, { destination, version: 1 }));
    }
    if (path === base + "/" + project + "/credentials" && req.method === "POST") {
      assert.deepEqual(body, { label: "Only this shop" });
      return response(path, 201, envelope(201, { id: credential, label: "Only this shop", secret: syntheticSecret }));
    }
    if (path === base + "/" + project + "/credentials" && req.method === "GET") {
      return response(path, 200, envelope(200, { items: [
        { id: credential, label: "Only this shop", state: revoked ? "revoked" : "active", scopes: ["orders:create", "orders:read"] }
      ] }));
    }
    assert.equal(path, base + "/" + project + "/credentials/" + credential);
    assert.equal(req.method, "DELETE");
    assert.equal(body, undefined);
    revoked = true;
    return response(path, 200, envelope(200, { id: credential, state: "revoked" }));
  });
  assert.deepEqual(await lease.create(" Store B ", signal()), { id: other, name: "Store B", state: "active" });
  assert.equal(await lease.address(signal()), null);
  assert.equal(await lease.setAddress("0x" + "AB".repeat(20), signal()), address);
  assert.deepEqual(await lease.saveCallback(destination, "fixture-signing-key-123", signal()), { destination, version: 1 });
  assert.deepEqual(await lease.issue("Only this shop", signal()), { id: credential, label: "Only this shop", secret: syntheticSecret });
  await lease.revoke(credential, signal());
  assert.deepEqual(calls.map(({ req }) => req.method), ["POST", "GET", "PUT", "GET", "POST", "GET", "POST", "DELETE", "GET"]);
  for (const { req } of calls) {
    assert.equal(req.mode, "same-origin");
    assert.equal(req.credentials, "same-origin");
    assert.equal(req.cache, "no-store");
    assert.equal(req.redirect, "error");
    const headers = new Headers(req.headers);
    assert.equal(headers.get("X-Huetix-CSRF"), csrf);
    assert.equal(headers.has("Authorization"), false);
  }
});

test("invalid input and stale selections never dispatch", async () => {
  const { lease, calls, switchProject } = mock(() => assert.fail("unexpected request"));
  await assert.rejects(lease.setAddress("0x" + "0".repeat(40), signal()), fails("invalid"));
  await assert.rejects(lease.saveCallback("http://merchant.example.invalid/", "fixture-key", signal()), fails("invalid"));
  await assert.rejects(lease.revoke("../other", signal()), fails("invalid"));
  switchProject();
  await assert.rejects(lease.create("Other", signal()), fails("denied"));
  assert.equal(calls.length, 0);
});

test("a key never escapes a late selection change or a different cookie on its post-issuance check", async () => {
  const path = base + "/" + project + "/credentials";
  let reply!: (result: Response) => void;
  const old = mock(() => new Promise(resolve => { reply = resolve; }));
  const pending = old.lease.issue("Old intent", signal());
  old.switchProject();
  reply(response(path, 201, envelope(201, { id: credential, label: "Old intent", secret: syntheticSecret })));
  await assert.rejects(pending, fails("uncertain"));
  assert.equal(old.calls.length, 1);
  const newCookie = mock(() => response(path, 201,
    envelope(201, { id: credential, label: "New intent", secret: syntheticSecret })), async () => false);
  await assert.rejects(newCookie.lease.issue("New intent", signal()), fails("uncertain"));
  assert.equal(newCookie.calls.length, 1);
});

test("a malformed receipt or stale readback cannot report a saved address or retry a write", async () => {
  const path = base + "/" + project + "/address";
  const { lease, calls } = mock((_path, req) => response(path, 200,
    envelope(200, { address: req.method === "PUT" ? address : "" })));
  await assert.rejects(lease.setAddress(address, signal()), fails("uncertain"));
  assert.deepEqual(calls.map(value => value.req.method), ["PUT", "GET"]);
  const wrongOrigin = mock(() => response("/api/admin/projects/" + other + "/address", 200, envelope(200, { address })));
  await assert.rejects(wrongOrigin.lease.setAddress(address, signal()), fails("uncertain"));
  assert.equal(wrongOrigin.calls.length, 1);
});

test("the legacy auth decoder never activates setup from an unknown or invented capability", async () => {
  const now = 0;
  const forged = { state: "authenticated", csrf_token: csrf, expires_at: "2026-12-03T12:00:00Z",
    project_setup_capability: { owner_origin: origin } };
  const legacy = ownerTransport(async p => response(String(p), 200, envelope(200, forged)), () => now, origin);
  await assert.rejects(legacy.info(signal()), (error: unknown) =>
    error instanceof OwnerFailure && error.kind === "unavailable");
});

test("an explicitly admitted setup-only mock does not enable finance; verified create selects its exact project", async () => {
  const auth = Object.freeze({ csrf, expiresAt: 4000, projectSetupCapability: { ownerOrigin: origin } });
  const old = { id: project, name: "Store A", state: "active" as const };
  const fresh = { id: other, name: "Store B", state: "active" as const };
  let created = false;
  const mockOwner: OwnerSessionTransport = {
    async info() { return auth; }, async login() { throw new Error(); },
    async logout() {}, async projects() { return created ? [old, fresh] : [old]; }
  };
  let view: OwnerView;
  const session = new OwnerCookieSession(mockOwner, next => { view = next; }, () => true, () => 0);
  await session.probe();
  try {
    assert.equal(view!.kind, "authenticated");
    assert.equal("canSetupProjects" in view!, true);
    assert.equal("canCreatePayment" in view!, false);
    assert.equal("csrf" in view!, false);
    const setup = session.projectSetupLease(async path => {
      assert.equal(path, base);
      created = true;
      return response(base, 201, envelope(201, { project_id: other, name: fresh.name, state: fresh.state }));
    });
    assert.ok(setup);
    const confirmed = await setup.create(fresh.name, signal());
    assert.equal(setup.current(), true);
    setup.selectCreated?.({ ...confirmed }); // copying the receipt doesn't grant a selection
    assert.equal(setup.current(), true);
    setup.selectCreated?.(confirmed);
    assert.equal(setup.current(), false);
    assert.equal(view!.kind, "authenticated");
    if (view!.kind !== "authenticated" || view!.directory.kind !== "ready") assert.fail("missing exact directory");
    assert.equal(view!.directory.selected, other);
    assert.equal(session.paymentLease(), undefined);
    const active = session.projectSetupLease();
    assert.ok(active?.current());
    await session.logout();
    assert.equal(active.current(), false);
    assert.equal(session.projectSetupLease(), undefined);
  } finally { session.pause(); }
});

test("runtime discriminator plus matching GET auth/info gates setup; legacy and mismatched auth do not", async () => {
  const runtime = { runtime_mode: "gateway", build_sha: "1".repeat(40),
    source: { state: "unconfigured", ready: false, cursor: null, finalized: null, lag: null }, payment_ready: false };
  const auth = { state: "authenticated", csrf_token: csrf, expires_at: "2026-12-03T12:00:00Z" };
  const cases = [
    { profile: runtime, confirmed: auth, accepted: true },
    { profile: { ...runtime, runtime_mode: "ordinary-pg-fixed-bsc-pilot-v1" }, confirmed: auth, accepted: false },
    { profile: { runtime_mode: "gateway" }, confirmed: auth, accepted: false },
    { profile: runtime, confirmed: { ...auth, csrf_token: "b2".repeat(32) }, accepted: false }
  ];
  for (const c of cases) {
    const calls: string[] = [];
    const transport = ownerTransport(async p => {
      const path = String(p);
      calls.push(path);
      if (path === "/runtime") return response(path, 200, c.profile);
      if (path === "/api/auth/info") return response(path, 200, envelope(200, c.confirmed));
      assert.equal(path, "/api/auth/login");
      return response(path, 200, envelope(200, auth));
    }, () => Date.parse("2026-12-03T11:58:00Z"), origin, true);
    const session = await transport.login("synthetic", "synthetic", signal());
    assert.equal(Boolean(session.projectSetupCapability), c.accepted);
    assert.equal(session.csrf, csrf, "capability checks do not replace the original proof");
    assert.equal(calls[0], "/api/auth/login");
    assert.equal(calls[1], "/runtime");
    if (c.accepted) assert.equal(calls[2], "/api/auth/info");
  }
});

test("TON project setup confirms canonical address and callback profile through scoped reads", async () => {
  const wire = JSON.parse(readFileSync(new URL("../../tests/ton-pilot/wire/native-gram-v1.json", import.meta.url), "utf8"));
  const { address: friendly, address_raw, network } = wire.merchant_get_response.data;
  const saved = { address: friendly, address_raw, network };
  const destination = "https://merchant.example.com/ton";
  let profile = "";
  const { lease, calls } = mock((path, req) => {
    const body = req.body ? JSON.parse(String(req.body)) : undefined;
    if (path.endsWith("/ton-address")) {
      if (req.method === "PUT") {
        assert.deepEqual(body, { address: address_raw });
        return response(path, 200, envelope(200, saved));
      }
      return response(path, 200, envelope(200, { ...saved, receiving_ready: false,
        source_state: "verifying", issuance_enabled: true, callback_ton_compatible: false }));
    }
    assert.ok(path.endsWith("/callback"));
    if (req.method === "POST") {
      assert.deepEqual(body, { destination, signing_key: "native-fixture-key", ton_contract: "epusdt-ton-memo-v1" });
      profile = body.ton_contract;
    }
    return response(path, 200, envelope(200, { destination, version: 1, ton_contract: profile }));
  });
  await assert.rejects(lease.setTONAddress!(friendly.slice(0, 47) + "X", signal()), fails("invalid"));
  assert.equal(calls.length, 0);
  assert.deepEqual(await lease.setTONAddress!(friendly, signal()), { address: friendly, raw: address_raw });
  assert.deepEqual(await lease.saveCallback(destination, "native-fixture-key", signal(), true),
    { destination, version: 1, tonContract: "epusdt-ton-memo-v1" });
  assert.deepEqual(calls.map(({ req }) => req.method), ["PUT", "GET", "POST", "GET"]);
  const noProfile = mock(path => response(path, 200, envelope(200, { destination, version: 1 })));
  await assert.rejects(noProfile.lease.saveCallback(destination, "native-fixture-key", signal(), true), fails("uncertain"));
});

test("the same scoped TON address read retains the bounded native source snapshot", async () => {
  const wire = JSON.parse(readFileSync(new URL("../../tests/ton-pilot/wire/native-gram-v1.json", import.meta.url), "utf8"));
  const { address, address_raw, network } = wire.merchant_get_response.data;
  const old = { address, address_raw, network, receiving_ready: false,
    source_state: "provider_unavailable", issuance_enabled: true, callback_ton_compatible: false };
  for (const [diagnostics, expected] of [
    [{ ton_source_mode: "primary_only", reserve_status: "not_configured" }, "primary_only"],
    [{ ton_source_mode: "configuration_refused", reserve_status: "not_configured" }, "configuration_refused"],
    [{}, undefined],
  ] as const) {
    const { lease, calls } = mock((path, req) => {
      assert.ok(path.endsWith("/ton-address"));
      assert.equal(req.method, "GET");
      return response(path, 200, envelope(200, { ...old, ...diagnostics }));
    });
    const snapshot = await lease.tonReadiness!(signal());
    assert.equal(calls.length, 1);
    assert.equal(snapshot.sourceMode, expected);
    assert.equal(snapshot.sourceState, "provider_unavailable");
    assert.equal(snapshot.receivingReady, false);
  }
  const refused = mock(path => response(path, 200, envelope(200,
    { ...old, ton_source_mode: "primary_only", reserve_status: "https://private.invalid/secret" })));
  await assert.rejects(refused.lease.tonReadiness!(signal()), fails("unavailable"));
  assert.equal(refused.calls.length, 1);
});
