import assert from "node:assert/strict";
import test from "node:test";
import { checkoutSupportInbox, validReply } from "../src/owner-cookie/checkout-support-inbox.ts";

const origin = "https://owner.example.test", projectID = "prj_" + "a".repeat(32);
const base = "/api/admin/projects/" + projectID + "/checkout-support/";
const signal = () => new AbortController().signal;
const scope = { origin, projectID, csrf: "f".repeat(64), current: () => true, confirm: async () => true };
const ticket = { trade_id: "0".repeat(18), ticket_id: "B".repeat(21) + "Q",
  opened_at: "2026-12-01T10:00:00.123456Z", expires_at: "2026-12-08T10:00:00.123456Z" };
function reply(path: string, data: unknown, status = 200) {
  const r = new Response(data === null ? null : JSON.stringify(data) + "\n", { status, headers: {
    "Content-Type": "application/json", "Cache-Control": "no-store",
  } });
  Object.defineProperties(r, { type: { value: "basic" }, url: { value: origin + path } });
  return r;
}
const header = (init: RequestInit | undefined, key: string) => new Headers(init?.headers).get("X-Huetix-Checkout-Support-" + key);
const failure = (message: string) => (error: unknown) => error instanceof Error && error.message === message;

test("empty success, refusal and a temporary store problem are distinct", async () => {
  const list = (data: unknown, status: number) => checkoutSupportInbox(scope, async path =>
    reply(String(path), data, status)).list(signal());
  assert.deepEqual(await list({ items: [] }, 200), { items: [] });
  await assert.rejects(list(null, 404), failure("refused"));
  await assert.rejects(list(null, 503), failure("unavailable"));
  for (const data of [{}, { items: [ticket, ticket] }, { items: [ticket], before: "bogus" },
    { items: [{ ...ticket, trade_id: "bad" }] }, { items: [{ ...ticket, expires_at: ticket.opened_at }] }]) {
    await assert.rejects(list(data, 200), failure("unavailable"));
  }
});

test("private, no-store admits inbox, transcript and reply but never ambiguous cache policy", async () => {
  const flow = (cache: string) => checkoutSupportInbox(scope, async path => {
    let res: Response;
    if (path === base + "inbox") res = reply(path, { items: [ticket] });
    else if (path === base + ticket.trade_id + "/transcript") res = reply(path, { messages: [] });
    else {
      assert.equal(path, base + ticket.trade_id + "/reply");
      res = reply(String(path), null, 204);
    }
    res.headers.set("Cache-Control", cache);
    return res;
  });
  const client = flow("private, no-store");
  const item = (await client.list(signal())).items[0];
  assert.deepEqual(await client.read(item, signal()), []);
  await client.prepare(item, "Test")(signal());
  for (const bad of ["private", "no-store, private, public", "no-store,no-store"]) {
    await assert.rejects(flow(bad).list(signal()), failure("refused"));
  }
});

test("only a server-issued cursor on the same lease continues the ordered inbox", async () => {
  const items = Array.from({ length: 24 }, (_, i) => ({ ...ticket, trade_id: String(24 - i).padStart(18, "0"),
    ticket_id: String(24 - i).padStart(21, "B") + "Q" }));
  const before = [Date.parse(ticket.expires_at) * 1000 + 456, items[23].trade_id, items[23].ticket_id].join(".");
  let calls = 0;
  const client = checkoutSupportInbox(scope, async (path, init) => {
    assert.equal(path, base + "inbox");
    assert.equal(header(init, "Before"), calls ? before : null);
    return reply(String(path), ++calls === 1 ? { items, before } : { items: [ticket] });
  });
  const first = await client.list(signal());
  await assert.rejects(client.list(signal(), { ...first }), failure("refused"));
  assert.equal((await client.list(signal(), first)).items.length, 1);
  assert.equal(calls, 2);
});

test("all 64 messages are read in order, no silent truncation or gaps", async () => {
  const offsets: number[] = [];
  const client = checkoutSupportInbox(scope, async (path, init) => {
    if (path === base + "inbox") return reply(path, { items: [ticket] });
    assert.equal(path, base + ticket.trade_id + "/transcript");
    const offset = Number(header(init, "After"));
    offsets.push(offset);
    const messages = Array.from({ length: Math.min(24, 64 - offset) }, (_, i) => ({
      seq: offset + i + 1, author: "buyer", text: "Вопрос", at: ticket.opened_at,
    }));
    return reply(String(path), { messages });
  });
  const item = (await client.list(signal())).items[0];
  assert.equal((await client.read(item, signal())).length, 64);
  assert.deepEqual(offsets, [0, 24, 48]);
  const gap = checkoutSupportInbox(scope, async path => reply(String(path), path === base + "inbox" ?
    { items: [ticket] } : { messages: [{ seq: 2, author: "support", text: "hi", at: ticket.opened_at }] }));
  await assert.rejects(gap.read((await gap.list(signal())).items[0], signal()), failure("unavailable"));
});

test("reply requires a read ticket and retries the original request only on explicit action", async () => {
  const sent: string[] = [];
  const client = checkoutSupportInbox(scope, async (path, init) => {
    assert.equal(init?.method, "POST");
    assert.equal(init?.mode, "same-origin");
    assert.equal(init?.credentials, "same-origin");
    assert.equal(init?.redirect, "error");
    assert.equal(new Headers(init?.headers).get("X-Huetix-CSRF"), scope.csrf);
    if (path === base + "inbox") return reply(path, { items: [ticket] });
    assert.equal(header(init, "Ticket"), ticket.ticket_id);
    if (path === base + ticket.trade_id + "/transcript") return reply(path, { messages: [] });
    assert.equal(path, base + ticket.trade_id + "/reply");
    sent.push(String(init?.body));
    if (sent.length === 1) throw new Error("lost response");
    return reply(String(path), null, 204);
  });
  const item = (await client.list(signal())).items[0];
  assert.throws(() => client.prepare(item, "ok"), failure("refused"));
  await client.read(item, signal());
  const send = client.prepare(item, "Привет!");
  await assert.rejects(send(signal()), failure("uncertain"));
  assert.equal(sent.length, 1);
  await send(signal());
  assert.equal(sent[0], sent[1]);
  assert.match(JSON.parse(sent[0]).request_key, /^[A-Za-z0-9_-]{21}[AQgw]$/);
  assert.equal(JSON.parse(sent[0]).text, "Привет!");
  await client.prepare(item, "Привет!")(signal());
  assert.notEqual(sent[2], sent[1]);
});

test("project switch, changed owner, forged ticket and unmounted component discard data", async () => {
  let current = true;
  const client = checkoutSupportInbox({ ...scope, current: () => current }, async path => {
    current = false;
    return reply(String(path), { items: [ticket] });
  });
  await assert.rejects(client.list(signal()), failure("refused"));
  const other = checkoutSupportInbox({ ...scope, projectID: "prj_" + "b".repeat(32) }, async () => assert.fail());
  await assert.rejects(other.read(ticket, signal()), failure("refused"));
  const changed = checkoutSupportInbox({ ...scope, confirm: async () => false }, async () => assert.fail());
  await assert.rejects(changed.list(signal()), failure("refused"));
  await assert.rejects(other.list(AbortSignal.abort()), failure("refused"));
});

test("match the server byte budget, newlines and disallowed characters", () => {
  assert.ok(validReply("я".repeat(1000)));
  assert.ok(validReply("line\n2"));
  for (const value of ["я".repeat(1001), "\t", "a\tb", "  \n ", "a\u202eb", "\ud800"]) assert.ok(!validReply(value));
});

test("an intermediary status alone cannot retire a pending reply", async () => {
  const cases = [
    [429, null, "uncertain"], [429, { code: "proxy_busy" }, "uncertain"],
    [400, { code: "other" }, "uncertain"], [409, { code: "other" }, "uncertain"],
    [429, { code: "support_capacity" }, "full"], [400, { code: "invalid_support_message" }, "invalid"],
    [409, { code: "support_message_conflict" }, "conflict"],
  ] as const;
  for (const [status, data, outcome] of cases) {
    const client = checkoutSupportInbox(scope, async path => {
      if (path === base + "inbox") return reply(path, { items: [ticket] });
      if (path === base + ticket.trade_id + "/transcript") return reply(path, { messages: [] });
      return reply(String(path), data, status);
    });
    const item = (await client.list(signal())).items[0];
    await client.read(item, signal());
    await assert.rejects(client.prepare(item, "hello")(signal()), failure(outcome));
  }
});

test("a failed owner check before or after a request conceals the transcript", async () => {
  for (const failAt of [1, 2]) {
    let calls = 0, checks = 0;
    const client = checkoutSupportInbox({ ...scope, confirm: async () => {
      if (++checks === failAt) throw new Error("session check unavailable");
      return true;
    } }, async path => {
      calls++;
      return reply(String(path), { items: [ticket] });
    });
    await assert.rejects(client.list(signal()), failure("refused"));
    assert.equal(calls, failAt - 1);
  }
});
