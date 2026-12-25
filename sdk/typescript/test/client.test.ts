import assert from "node:assert/strict";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import { test, type TestContext } from "node:test";
import { OneMem, OneMemError } from "../src/index.ts";

interface Seen {
  method: string;
  url: string;
  headers: IncomingMessage["headers"];
  body: any;
}

type Reply = { status?: number; headers?: Record<string, string>; body?: unknown; raw?: string };

/** A hub that answers from a script; the last reply repeats. */
async function stub(t: TestContext, ...replies: Reply[]): Promise<{ url: string; seen: Seen[] }> {
  const seen: Seen[] = [];
  const server = createServer(async (req: IncomingMessage, res: ServerResponse) => {
    let text = "";
    for await (const chunk of req) text += chunk;
    const reply = replies[Math.min(seen.length, replies.length - 1)] ?? {};
    seen.push({ method: req.method ?? "", url: req.url ?? "", headers: req.headers, body: text ? JSON.parse(text) : undefined });
    res.writeHead(reply.status ?? 200, { "Content-Type": "application/json", ...reply.headers });
    res.end(reply.raw ?? JSON.stringify(reply.body ?? {}));
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => {
    server.closeAllConnections();
    server.close();
  });
  return { url: `http://127.0.0.1:${(server.address() as AddressInfo).port}`, seen };
}

const failure = (status: number, code: string, headers: Record<string, string> = {}): Reply => ({
  status,
  headers,
  body: { error: { code, message: "no", request_id: "req-1", details: { limit: 1 } } },
});

test("a recall sends the token and the query", async (t) => {
  const { url, seen } = await stub(t, { body: { items: [], trace_id: "t" } });
  const out = await new OneMem({ baseUrl: url + "/", token: "om_test" }).recall("deploy day");
  assert.equal(out.trace_id, "t");
  assert.equal(seen[0]?.method + " " + seen[0]?.url, "POST /v1/recall");
  assert.equal(seen[0]?.headers.authorization, "Bearer om_test");
  assert.equal(seen[0]?.headers["x-onemem-user"], undefined);
  assert.deepEqual(seen[0]?.body, { query: "deploy day" });
});

test("forUser names the user and leaves the first client alone", async (t) => {
  const { url, seen } = await stub(t, { body: { items: [] } });
  const service = new OneMem({ baseUrl: url, token: "om_test" });
  await service.forUser("tenant:42").recall("q");
  await service.recall("q");
  assert.equal(seen[0]?.headers["x-onemem-user"], "tenant:42");
  assert.equal(seen[1]?.headers["x-onemem-user"], undefined);
  for (const bad of ["", "has space", "x".repeat(201), "tên", "a\r\nb"]) {
    assert.throws(() => service.forUser(bad), TypeError);
  }
});

test("groups go with the user they were given for", async (t) => {
  const { url, seen } = await stub(t, { body: { items: [] } });
  const service = new OneMem({ baseUrl: url, token: "om_test" });
  const alice = service.forUser("alice", { groups: ["/1/ORG1", "/1/ORG1/TEAM"] });
  await alice.recall("q");
  await alice.profile();
  await alice.forUser("bob").recall("q");
  await service.recall("q");
  const sent = seen.map((request) => request.headers["x-onemem-groups"]);
  assert.deepEqual(sent, ["/1/ORG1 /1/ORG1/TEAM", "/1/ORG1 /1/ORG1/TEAM", undefined, undefined]);
  assert.throws(() => service.forUser("alice", { groups: ["ok", "has space"] }), TypeError);
});

test("a retried retain repeats the same message ids", async (t) => {
  const { url, seen } = await stub(t, failure(503, "unavailable"), { body: { accepted: [], duplicates: [] } });
  await new OneMem({ baseUrl: url }).retain({ session_id: "thread-1", content: "I prefer short answers" });
  assert.equal(seen.length, 2);
  const [message] = seen[0]?.body.messages;
  assert.deepEqual({ role: message.role, content: message.content }, { role: "user", content: "I prefer short answers" });
  assert.ok(message.id);
  assert.deepEqual(seen[1]?.body, seen[0]?.body);
  assert.equal(seen[0]?.body.content, undefined);
});

test("retain keeps the caller's ids and refuses content with messages", async (t) => {
  const { url, seen } = await stub(t, { body: {} });
  const memory = new OneMem({ baseUrl: url });
  await memory.retain({ messages: [{ id: "m-1", role: "assistant", content: "ok" }, { id: "", role: "user", content: "thanks" }] });
  assert.equal(seen[0]?.body.messages[0].id, "m-1");
  assert.ok(seen[0]?.body.messages[1].id, "an empty id is no id");
  assert.throws(() => memory.retain({}), TypeError);
  assert.throws(() => memory.retain({ content: "a", messages: [] }), TypeError);
});

test("forget previews by default and keeps one idempotency key across retries", async (t) => {
  const { url, seen } = await stub(t, failure(502, "bad_gateway"), { body: { receipt_id: "r" } });
  const memory = new OneMem({ baseUrl: url });
  await memory.forget({ selector: { query: "old address" } });
  assert.equal(seen[0]?.body.dry_run, true);
  assert.ok(seen[0]?.headers["idempotency-key"]);
  assert.equal(seen[1]?.headers["idempotency-key"], seen[0]?.headers["idempotency-key"]);
  await memory.forget({ selector: { fact_ids: ["f"] }, dry_run: false });
  assert.equal(seen[2]?.body.dry_run, false);
  assert.notEqual(seen[2]?.headers["idempotency-key"], seen[0]?.headers["idempotency-key"]);
});

test("every selector of forget previews unless dry_run is false", async (t) => {
  const { url, seen } = await stub(t, { body: {} });
  const memory = new OneMem({ baseUrl: url });
  const selectors = [{ event_ids: ["e"] }, { fact_ids: ["f"] }, { session_id: "s" }, { query: "q" }, { before: "2026-01-01T00:00:00Z" }];
  for (const selector of selectors) await memory.forget({ selector });
  assert.deepEqual(seen.map((s) => s.body.dry_run), selectors.map(() => true));
});

test("a compaction that runs in the background can be followed", async (t) => {
  const job = { job_id: "cmp_a/b", session_id: "s", status: "done", generation: 2 };
  const { url, seen } = await stub(t, { status: 202, body: { job_id: "cmp_a/b", status: "running" } }, { body: job });
  const memory = new OneMem({ baseUrl: url });
  const started = await memory.compact({ session_id: "s" });
  assert.deepEqual([started.job_id, started.status, started.summary], ["cmp_a/b", "running", undefined]);
  assert.deepEqual(await memory.compactionJob(started.job_id ?? ""), job);
  assert.equal(seen[1]?.method + " " + seen[1]?.url, "GET /v1/compact/jobs/cmp_a%2Fb");
});

test("a refusal carries the hub's code and is not retried", async (t) => {
  const { url, seen } = await stub(t, failure(403, "insufficient_scope"));
  await assert.rejects(new OneMem({ baseUrl: url }).recall("q"), (error: unknown) => {
    assert.ok(error instanceof OneMemError);
    assert.deepEqual(
      [error.status, error.code, error.requestId, error.retryable, error.details],
      [403, "insufficient_scope", "req-1", false, { limit: 1 }],
    );
    return true;
  });
  assert.equal(seen.length, 1);
});

test("a rate limit is waited out only when the wait is short", async (t) => {
  const long = await stub(t, failure(429, "rate_limited", { "Retry-After": "60" }));
  await assert.rejects(new OneMem({ baseUrl: long.url }).recall("q"), { code: "rate_limited", retryAfterMs: 60_000 });
  assert.equal(long.seen.length, 1);
  const short = await stub(t, failure(429, "rate_limited", { "Retry-After": "1" }), { body: { items: [] } });
  await new OneMem({ baseUrl: short.url }).recall("q");
  assert.equal(short.seen.length, 2);
});

test("answers that are not the hub's are errors", async (t) => {
  const html = await stub(t, { raw: "<html>" });
  await assert.rejects(new OneMem({ baseUrl: html.url }).recall("q"), { code: "decode_failed" });
  const proxy = await stub(t, { status: 404, raw: "nginx" });
  await assert.rejects(new OneMem({ baseUrl: proxy.url }).recall("q"), { code: "http_error", status: 404 });
  const big = await stub(t, { raw: JSON.stringify({ x: "a".repeat(17 * 1024 * 1024) }) });
  await assert.rejects(new OneMem({ baseUrl: big.url }).recall("q"), { code: "response_too_large" });
});

test("a redirect is not followed, so the token stays with the hub", async (t) => {
  const other = await stub(t, { body: { items: [] } });
  const { url } = await stub(t, { status: 307, headers: { Location: other.url + "/v1/recall" } });
  await assert.rejects(new OneMem({ baseUrl: url, token: "om_test", maxAttempts: 1 }).recall("q"), OneMemError);
  assert.equal(other.seen.length, 0);
});

test("a missing profile is undefined, another 404 is an error", async (t) => {
  const { url } = await stub(t, failure(404, "profile_not_found"));
  assert.equal(await new OneMem({ baseUrl: url }).profile(), undefined);
  const wrong = await stub(t, { status: 404, raw: "nginx" });
  await assert.rejects(new OneMem({ baseUrl: wrong.url }).profile(), { status: 404 });
});

test("query parameters are encoded and empty ones left out", async (t) => {
  const { url, seen } = await stub(t, { body: { habits: [], events: [] } });
  const memory = new OneMem({ baseUrl: url });
  await memory.habits({ kind: "tool", min_count: 2 });
  await memory.events("a/b", { after_seq: 0 });
  assert.equal(seen[0]?.url, "/v1/habits?kind=tool&min_count=2");
  assert.equal(seen[1]?.url, "/v1/sessions/a%2Fb/events?after_seq=0");
});

test("explore posts the names and returns the facts", async (t) => {
  const { url, seen } = await stub(t, { body: { facts: [{ id: "f1", step: 1 }], request_id: "r" } });
  const facts = await new OneMem({ baseUrl: url }).explore({ about: "Atlas", depth: 3 });
  assert.equal(facts[0]?.id, "f1");
  assert.equal(seen[0]?.url, "/v1/explore");
});

test("a timeout and a dead hub are hub_unreachable; a cancel is the caller's own reason", async (t) => {
  const server = createServer(() => {}); // Never answers.
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const url = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
  t.after(() => server.closeAllConnections());
  const memory = new OneMem({ baseUrl: url, timeoutMs: 50, maxAttempts: 1 });
  await assert.rejects(memory.recall("q"), { code: "hub_unreachable", status: 0 });
  const reason = new Error("user left");
  const cancel = new AbortController();
  setTimeout(() => cancel.abort(reason), 20);
  await assert.rejects(memory.recall("q", { signal: cancel.signal, timeoutMs: 5_000 }), reason);
  server.closeAllConnections();
  await new Promise((resolve) => server.close(resolve));
  await assert.rejects(memory.recall("q"), { code: "hub_unreachable" });
});
