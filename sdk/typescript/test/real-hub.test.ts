// The SDK against the real onemem binary in embedded mode. Needs a PostgreSQL
// server in ONEMEM_TEST_PG_DSN, and ONEMEM_BIN or Go.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { createServer, type AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test, type TestContext } from "node:test";
import { fileURLToPath } from "node:url";
import { OneMem } from "../src/index.ts";

const dsn = process.env["ONEMEM_TEST_PG_DSN"];
const repo = fileURLToPath(new URL("../../../", import.meta.url));

async function freePort(): Promise<number> {
  const server = createServer();
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address() as AddressInfo;
  await new Promise((resolve) => server.close(resolve));
  return port;
}

async function startHub(t: TestContext): Promise<string> {
  const dir = mkdtempSync(join(tmpdir(), "onemem-ts-"));
  let stop = async (): Promise<void> => {};
  // The hub must be gone before its directory: Windows keeps open files.
  t.after(async () => {
    await stop();
    rmSync(dir, { recursive: true, force: true, maxRetries: 10 });
  });
  let binary = process.env["ONEMEM_BIN"];
  if (!binary) {
    binary = join(dir, process.platform === "win32" ? "onemem.exe" : "onemem");
    execFileSync("go", ["build", "-o", binary, "./cmd/onemem"], { cwd: repo, env: { ...process.env, CGO_ENABLED: "0" } });
  }
  const inherited = Object.entries(process.env).filter(([name]) => !name.toUpperCase().startsWith("ONEMEM_"));
  const env = {
    ...Object.fromEntries(inherited),
    ONEMEM_AUTH_MODE: "embedded",
    ONEMEM_DB_URL: dsn,
    ONEMEM_DATA_DIR: dir,
    ONEMEM_CACHE_DIR: join(dir, "cache"),
  };
  execFileSync(binary, ["migrate"], { env, stdio: "pipe" });
  const listen = `127.0.0.1:${await freePort()}`;
  const hub = spawn(binary, ["serve", "--listen", listen], { env, stdio: "ignore" });
  const exited = new Promise((resolve) => hub.once("exit", resolve));
  stop = async () => {
    hub.kill();
    await exited;
  };
  for (let i = 0; i < 150; i++) {
    const ready = await fetch(`http://${listen}/readyz`).then((r) => r.ok, () => false);
    if (ready) return `http://${listen}`;
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  throw new Error("onemem serve did not become ready");
}

test("a real hub stores, recalls, judges and forgets", { skip: !dsn && !process.env["CI"] && "ONEMEM_TEST_PG_DSN is not set" }, async (t) => {
  assert.ok(dsn, "ONEMEM_TEST_PG_DSN is not set in CI");
  const memory = new OneMem({ baseUrl: await startHub(t) });
  const word = `codeword${crypto.randomUUID().slice(0, 8)}`;
  const thread = `thread-${word}`;

  const turn = {
    session_id: thread,
    turn_id: "turn-1",
    run_id: "run-1",
    messages: [{ id: "m-1", role: "user" as const, content: `the release name is ${word}` }],
    entities: [{ kind: "tool", id: word }],
  };
  const stored = await memory.retain(turn);
  assert.ok(stored.accepted.length >= 1);
  assert.equal((await memory.retain(turn)).accepted.length, 0, "a repeated turn is a duplicate");

  const note = await memory.remember([
    {
      schema_version: 1,
      event_id: crypto.randomUUID(),
      session_id: stored.session_id,
      kind: "note",
      content: `the ${word} checklist lives in the wiki`,
    },
  ]);
  assert.deepEqual(note.rejected ?? [], []);
  assert.equal(note.accepted.length, 1);

  const found = await memory.recall({ query: `${word} checklist`, kinds: ["fact"], include_context: true, turn_id: thread, run_id: "run-1" });
  const fact = found.items.find((item) => item.content.includes("checklist"));
  assert.ok(fact, "the note is recalled");
  assert.ok(found.trace_id);

  await memory.feedback({ trace_id: found.trace_id, item_ids: [fact.id], verdict: "useful" });
  const { recalls } = await memory.recalls({ limit: 5 });
  assert.ok(recalls.some((r) => r.trace_id === found.trace_id));
  const ofTurn = (await memory.recalls({ turn_id: thread, run_id: "run-1" })).recalls;
  assert.deepEqual(ofTurn.map((r) => [r.trace_id, r.turn_id, r.run_id]), [[found.trace_id, thread, "run-1"]]);

  assert.ok((await memory.habits({ kind: "tool", min_count: 1, limit: 100 })).some((h) => h.id === word));
  assert.ok((await memory.sessions({ host_session_id: thread })).sessions.length >= 1);
  assert.equal((await memory.runs(stored.session_id)).runs[0]?.run_id, "run-1");
  assert.ok((await memory.events(stored.session_id)).events.some((e) => e.content?.includes(word)));
  await memory.profile();

  const selector = { session_id: stored.session_id };
  assert.equal((await memory.forget({ selector })).dry_run, true);
  assert.ok((await memory.recall({ query: word, kinds: ["fact"] })).items.length > 0, "a preview forgets nothing");
  await memory.forget({ selector, dry_run: false });
  assert.equal((await memory.recall({ query: word })).items.filter((i) => i.content.includes(word)).length, 0);
});
