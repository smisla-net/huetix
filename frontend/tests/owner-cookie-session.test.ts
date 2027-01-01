import test from "node:test";
import assert from "node:assert/strict";
import { admittedOwnerRoute, OwnerFailure, ownerTransport, type OwnerSession, type OwnerSessionTransport } from "../src/owner-cookie/transport.ts";
import { OwnerCookieSession, type OwnerView } from "../src/owner-cookie/session.ts";

const now = Date.parse("2026-12-01T10:00:00Z");
const expiry = "2026-12-01T10:15:00Z";
const tokenA = "a1".repeat(32);
const tokenB = "b2".repeat(32);
const activeA = { csrf: tokenA, expiresAt: Date.parse(expiry) };
const activeB = { csrf: tokenB, expiresAt: Date.parse(expiry) };
const success = (csrf_token: string) => ({ code: 200, data: { state: "authenticated", csrf_token, expires_at: expiry } });
const expired = { code: 403, error: { code: "auth.session_expired" } };
const denied = { code: 403, error: { code: "auth.invalid_credentials" } };
const signedOut = { code: 200, data: { state: "anonymous" } };
const body = (value: unknown, status = 200) => Response.json(value, { status });

function mocked(replies: Response[]) {
  const calls: [RequestInfo | URL, RequestInit | undefined][] = [];
  const f: typeof fetch = async (url, init) => {
    calls.push([url, init]);
    const response = replies.shift();
    assert.ok(response);
    return response;
  };
  return { calls, transport: ownerTransport(f, () => now) };
}

test("only the exact secure owner login path and Projects deep link are admitted", () => {
  const url = { protocol: "https:", pathname: "/login", search: "", hash: "" };
  assert.equal(admittedOwnerRoute(url), true);
  assert.equal(admittedOwnerRoute({ ...url, hash: "#/projects" }), true);
  for (const bad of [
    { protocol: "http:" }, { pathname: "/" }, { pathname: "/login/" }, { pathname: "/projects" },
    { hash: "#/login" }, { hash: "#/projects?return=/" }, { hash: "#/%70rojects" },
    { search: "?redirect=https://example.invalid" }
  ]) assert.equal(admittedOwnerRoute({ ...url, ...bad }), false);
});

test("cookie transport only sends exact d7e6 auth contract and an intent-bound CSRF on logout", async () => {
  const { calls, transport } = mocked([body(expired, 403), body(success(tokenA)), body(signedOut)]);
  const signal = new AbortController().signal;
  assert.equal(await transport.info(signal), null);
  const session = await transport.login("fixture-owner", "not-a-real-password", signal);
  assert.deepEqual(session, activeA);
  await transport.logout(session, signal);
  assert.deepEqual(calls.map(c => c[0]), ["/api/auth/info", "/api/auth/login", "/api/auth/logout"]);
  assert.deepEqual(calls.map(c => c[1]?.method), ["GET", "POST", "POST"]);
  for (const [, p] of calls) {
    assert.equal(p?.mode, "same-origin");
    assert.equal(p?.credentials, "same-origin");
    assert.equal(p?.redirect, "error");
    assert.equal(p?.cache, "no-store");
    assert.equal(new Headers(p?.headers).has("Authorization"), false);
  }
  assert.deepEqual(JSON.parse(String(calls[1][1]?.body)), { username: "fixture-owner", password: "not-a-real-password" });
  assert.equal(calls[0][1]?.body, undefined);
  assert.equal(calls[2][1]?.body, undefined);
  assert.equal(new Headers(calls[0][1]?.headers).has("X-Huetix-CSRF"), false);
  assert.equal(new Headers(calls[1][1]?.headers).has("X-Huetix-CSRF"), false);
  assert.equal(new Headers(calls[2][1]?.headers).get("X-Huetix-CSRF"), tokenA);
});

test("bad wire, extra legacy bearer, mismatched session/error and empty success fail closed", async () => {
  const signal = new AbortController().signal;
  const wrong = [
    body({ code: 200, data: null }),
    body({ code: 200, data: { ...success(tokenA).data, token: "legacy" } }),
    body({ code: 200, data: { ...success(tokenA).data, expires_at: "2026-12-01T10:15:00+00:00" } }),
    body({ code: 200, data: { ...success(tokenA).data, expires_at: "2027-02-30T10:15:00Z" } }),
    body(success("g0".repeat(32))), body(success(tokenA), 201), body(denied, 403),
    new Response("<script></script>", { status: 200, headers: { "Content-Type": "text/html" } })
  ];
  for (const response of wrong) {
    await assert.rejects(mocked([response]).transport.info(signal), { kind: "unavailable" });
  }
  await assert.rejects(mocked([body(denied, 403)]).transport.login("fixture", "bad", signal), { kind: "invalid" });
  const malformedMutation = mocked([body({ code: 200, data: { state: "anonymous", csrf_token: tokenB } })]);
  await assert.rejects(malformedMutation.transport.logout(activeA, signal), { kind: "unavailable" });
  const invalidIntent = mocked([]);
  await assert.rejects(invalidIntent.transport.logout({ ...activeA, expiresAt: now }, signal), { kind: "expired" });
  assert.equal(invalidIntent.calls.length, 0);
});

test("late A logout cannot claim success or borrow B's token and old pending result stays fenced", async () => {
  const observed: OwnerView[] = [];
  const data: (OwnerSession | null)[] = [activeA, activeB];
  let admit = true;
  let finishA = () => {};
  let originalSignal: AbortSignal | undefined;
  const written: OwnerSession[] = [];
  const port: OwnerSessionTransport = {
    async info() { return data.shift() ?? null; },
    async login() { throw new OwnerFailure("unavailable"); },
    async projects() { return []; },
    async logout(owner, signal) {
      written.push(owner);
      if (owner === activeA) {
        originalSignal = signal;
        await new Promise<void>(resolve => { finishA = resolve; });
      }
    }
  };
  const machine = new OwnerCookieSession(port, view => observed.push(view), () => admit, () => now);
  try {
    await machine.probe();
    const a = machine.logout();
    assert.deepEqual(written, [activeA]);
    await machine.probe(); // ordinary event must not refresh a pending mutation
    assert.deepEqual(written, [activeA]);
    admit = false;
    machine.pause(true);
    assert.equal(originalSignal?.aborted, true);
    admit = true;
    await machine.probe();
    finishA();
    await a;
    assert.equal(observed.at(-1)?.kind, "authenticated");
    assert.ok(observed.every(x => !Object.hasOwn(x, "csrf")));
    await machine.logout();
    assert.deepEqual(written, [activeA, activeB]);
    assert.deepEqual(observed.at(-1), { kind: "anonymous" });
  } finally { machine.pause(true); }
});

test("unknown logout leaves no authenticated surface, no automatic mutation and no claim of success", async () => {
  const seen: OwnerView[] = [];
  let writeCount = 0;
  const t: OwnerSessionTransport = {
    async info() { return activeA; },
    async login() { throw new Error("not used"); },
    async projects() { return []; },
    async logout() { writeCount++; throw new OwnerFailure("unavailable"); }
  };
  const m = new OwnerCookieSession(t, x => seen.push(x), () => true, () => now);
  try {
    await m.probe();
    await m.logout();
    await m.logout();
    assert.equal(writeCount, 1);
    assert.deepEqual(seen.at(-1), { kind: "blocked" });
  } finally { m.pause(true); }
});

const idA = "prj_" + "1".repeat(32);
const idB = "prj_" + "2".repeat(32);
const row = (project_id: string, name: string) => ({ project_id, name, state: "active" });
const list = (items: unknown[]) => ({ code: 200, data: { items } });

test("owner project read is exactly bodyless GET with intent proof and stock typed 0–2 projections", async () => {
  const { calls, transport } = mocked([body(list([row(idA, " Shop A "), row(idB, "Магазин B")])), body(list([])), body(list([row(idB, "B")]))]);
  const signal = new AbortController().signal;
  assert.deepEqual(await transport.projects(activeA, signal), [{ id: idA, name: " Shop A " }, { id: idB, name: "Магазин B" }]);
  assert.deepEqual(await transport.projects(activeB, signal), []);
  assert.deepEqual(await transport.projects(activeB, signal), [{ id: idB, name: "B" }]);
  for (const [url, init] of calls) {
    assert.equal(url, "/api/admin/projects");
    assert.equal(init?.method, "GET");
    assert.equal(init?.credentials, "same-origin");
    assert.equal(init?.redirect, "error");
    assert.equal(init?.body, undefined);
    assert.equal(new Headers(init?.headers).has("Authorization"), false);
  }
  assert.deepEqual(calls.map(([_, init]) => new Headers(init?.headers).get("X-Huetix-CSRF")), [tokenA, tokenB, tokenB]);
});

test("malformed owner directory and stale cookie/proof fail closed with no fallback", async () => {
  const signal = new AbortController().signal;
  const illegal = [
    list([row(idA, "A"), row(idA, "duplicate")]), list([row(idB, "B"), row(idA, "A")]),
    list([row(idA, "A"), row(idB, "B"), row("prj_" + "3".repeat(32), "C")]),
    list([{ ...row(idA, "A"), secret: "not rendered" }]), list([{ id: idA, name: "A", state: "active" }]),
    list([{ ...row(idA, "A"), state: "paused" }]), list([row(idA, "  ")]),
    list([row(idA, "a\u2028b")]), list([row(idA, "a\u2060b")]), list([row(idA, "a\u0000b")]),
    list([row(idA, "\ud800")]), list([row(idA, "😀".repeat(129))]),
    { code: 200, data: { items: [], next_cursor: "not part of v1" } }
  ];
  for (const sample of illegal) {
    const { calls, transport } = mocked([body(sample)]);
    await assert.rejects(transport.projects(activeA, signal), { kind: "unavailable" });
    assert.equal(calls.length, 1);
  }
  const stale = mocked([body(expired, 403)]);
  await assert.rejects(stale.transport.projects(activeA, signal), { kind: "expired" });
  assert.deepEqual(stale.calls.map(x => x[0]), ["/api/admin/projects"]);
  const stopped = mocked([body({ code: 503, error: { code: "project_directory_unavailable" } }, 503)]);
  await assert.rejects(stopped.transport.projects(activeA, signal), { kind: "unavailable" });
  const noProof = mocked([]);
  await assert.rejects(noProof.transport.projects({ ...activeA, csrf: "" }, signal), { kind: "expired" });
  assert.equal(noProof.calls.length, 0);
});

test("late directory from A is fenced after B; selection uses only B's list and never sends a request", async () => {
  const seen: OwnerView[] = [];
  const owners: OwnerSession[] = [];
  let finishA: (items: { id: string; name: string }[]) => void = () => {};
  let aSignal: AbortSignal | undefined;
  let probes = 0;
  const api: OwnerSessionTransport = {
    async info() { return ++probes === 1 ? activeA : activeB; },
    async login() { throw new Error("not allowed"); },
    async logout() { throw new Error("not allowed"); },
    async projects(owner, signal) {
      owners.push(owner);
      if (owner === activeA) {
        aSignal = signal;
        return await new Promise(resolve => { finishA = resolve; });
      }
      return [{ id: idB, name: "B only" }];
    }
  };
  const m = new OwnerCookieSession(api, s => seen.push(s), () => true, () => now);
  try {
    await m.probe();
    m.pause();
    assert.equal(aSignal?.aborted, true);
    await m.probe();
    finishA([{ id: idA, name: "A forbidden after change" }]);
    await new Promise(resolve => setImmediate(resolve));
    m.selectProject(idA);
    let view = seen.at(-1);
    assert.deepEqual(view, { kind: "authenticated", directory: { kind: "ready", selected: null, items: [{ id: idB, name: "B only" }] } });
    m.selectProject(idB);
    view = seen.at(-1);
    assert.ok(view?.kind === "authenticated" && view.directory.kind === "ready" && view.directory.selected === idB);
    assert.equal(JSON.stringify(seen).includes("A forbidden"), false);
    assert.deepEqual(owners, [activeA, activeB]);
  } finally { m.pause(true); }
});

test("stale project cookie proof hides rows and never auto-probes/appends a new session", async () => {
  let info = 0;
  let reads = 0;
  const seen: OwnerView[] = [];
  const p: OwnerSessionTransport = {
    async info() { info++; return activeA; },
    async login() { throw new Error("not used"); },
    async logout() { throw new Error("not used"); },
    async projects() { reads++; throw new OwnerFailure("expired"); }
  };
  const m = new OwnerCookieSession(p, s => seen.push(s), () => true, () => now);
  try {
    await m.probe();
    await new Promise(resolve => setImmediate(resolve));
    m.retryProjects();
    m.selectProject(idA);
    assert.deepEqual(seen.at(-1), { kind: "blocked" });
    assert.equal(info, 1);
    assert.equal(reads, 1);
  } finally { m.pause(true); }
});
