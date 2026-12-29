// Runs the SDK against the real service. Set MARQUIRE_BIN to a built `marquire` binary.
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { spawn, type ChildProcess } from "node:child_process";
import { mkdtempSync, readdirSync, readFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Marquire, MarquireError, verifyWebhookSignature } from "../src/index.js";
import { createHmac } from "node:crypto";

const bin = process.env.MARQUIRE_BIN;
// With a real mq-db the data path works, and the import test runs. Without one the service uses a fake.
const mqdb = process.env.MARQUIRE_MQDB_BIN;
let proc: ChildProcess;
let dir: string;
let base = "";

before(async () => {
  if (!bin) throw new Error("set MARQUIRE_BIN to the marquire binary");
  dir = mkdtempSync(join(tmpdir(), "marquire-sdk-"));
  const args = ["serve", "--data", join(dir, "data")];
  args.push(...(mqdb ? ["--mqdb-bin", mqdb] : ["--provisioner", `fake:${join(dir, "plane")}`]));
  proc = spawn(bin, args, { stdio: ["ignore", "pipe", "ignore"] });
  base = await new Promise<string>((resolve, reject) => {
    let buf = "";
    proc.stdout!.on("data", (d: Buffer) => {
      buf += d.toString();
      const m = buf.match(/"addr":"([^"]+)"/);
      if (m) resolve(`http://${m[1]}`);
    });
    proc.on("exit", (c) => reject(new Error(`server exited ${c}`)));
  });
});

after(() => { proc?.kill(); });

test("signup, create, find, tokens, delete", async () => {
  const c = new Marquire({ baseUrl: base, pollIntervalMs: 20 });
  const res = await c.signup("sdk@example.com", "a long enough pass");
  assert.equal(res.user.email, "sdk@example.com");

  const mailDir = join(dir, "data", "mailbox");
  const text = readFileSync(join(mailDir, readdirSync(mailDir)[0]), "utf8");
  const tok = text.match(/^\s+([a-z2-7]{26})$/m)?.[1];
  assert.ok(tok, "verification token in mail");
  await c.verifyEmail(tok);

  assert.equal((await c.me()).user.email, "sdk@example.com");

  const db = await c.createDatabase("notes");
  assert.equal(db.state, "active");
  assert.equal((await c.findDatabase("notes")).id, db.id);
  assert.equal((await c.findDatabase(db.id)).name, "notes");

  const t = await c.createToken({ name: "ro", scopes: ["db:read"], databaseIds: [db.id], expiresInDays: 3 });
  assert.ok(t.secret.startsWith("mqr_"));
  const again = await c.rotateToken(t.token.id);
  assert.notEqual(again.secret, t.secret);
  assert.deepEqual(again.token.database_ids, [db.id]);
  const orgId = res.org.id;
  assert.ok((await c.listOrgTokens(orgId)).some((o) => o.token.id === again.token.id && o.email === "sdk@example.com"));
  await c.revokeOrgToken(orgId, again.token.id);
  assert.ok(!(await c.listTokens()).some((o) => o.id === again.token.id));

  await c.setBackupPolicy(db.id, { enabled: true, interval_seconds: 86400, retain: 2 });
  assert.equal((await c.getBackupPolicy(db.id)).retain, 2);
  assert.deepEqual(await c.listReviews(), []);
  assert.ok((await c.listOperations({ databaseId: db.id })).length > 0);
  assert.equal((await c.renameOrg(orgId, "renamed")).name, "renamed");
  assert.deepEqual((await c.getIpAllowlist(orgId)).cidrs, []);
  assert.deepEqual((await c.listDatabaseAccess(db.id)).map((a) => [a.role, a.access, a.own]), [["owner", "write", false]]);
  await c.setMemberAccess(orgId, "read");
  assert.equal((await c.setCheck(db.id, "no-tags", "manual")).state, "never_run");
  assert.deepEqual((await c.listChecks(db.id)).map((x) => [x.id, x.every]), [["no-tags", "manual"]]);
  await c.deleteCheck(db.id, "no-tags");
  assert.deepEqual(await c.runChecks(db.id), []);
  // The body is understood; making a trust takes a service with a public address, which this one lacks.
  await assert.rejects(c.createCiTrust({ repository: "you/docs", scopes: ["db:read"], database_ids: [db.id] }),
    (e: unknown) => e instanceof MarquireError && e.status === 409);
  assert.deepEqual(await c.listCiTrusts(), []);

  await c.deleteDatabase(db.id);
  assert.deepEqual(await c.listDatabases(), []);
});

/** The token in the newest mail to `to` whose subject contains `subject`. */
function mailToken(to: string, subject: string): string {
  const mailDir = join(dir, "data", "mailbox");
  let found = "";
  for (const f of readdirSync(mailDir).sort()) {
    const text = readFileSync(join(mailDir, f), "utf8");
    if (text.includes(`To: ${to}\n`) && text.split("\n")[1].includes(subject)) found = text.match(/^\s+([a-z2-7]{26})$/m)?.[1] ?? found;
  }
  assert.ok(found, `no ${subject} mail for ${to}`);
  return found;
}

test("password reset and change", async () => {
  const c = new Marquire({ baseUrl: base });
  await c.signup("reset@example.com", "a long enough pass");
  const anon = new Marquire({ baseUrl: base });
  await anon.requestPasswordReset("nobody@example.com"); // looks the same as a known address
  await anon.requestPasswordReset("reset@example.com");
  await anon.confirmPasswordReset(mailToken("reset@example.com", "Reset"), "a brand new passphrase");
  await assert.rejects(c.me(), (e: unknown) => e instanceof MarquireError && e.status === 401);
  await anon.login("reset@example.com", "a brand new passphrase");
  await assert.rejects(anon.changePassword("wrong password!!", "yet another passphrase"), (e: unknown) => e instanceof MarquireError && e.status === 403);
  await anon.changePassword("a brand new passphrase", "yet another passphrase");
  await anon.me(); // the calling token survives a change
});

test("invitations", async () => {
  const owner = new Marquire({ baseUrl: base });
  await owner.signup("boss@example.com", "a long enough pass");
  await owner.verifyEmail(mailToken("boss@example.com", "Confirm"));
  const org = (await owner.me()).org;

  const inv = await owner.invite(org.id, "guest@example.com", "member");
  assert.equal(inv.role, "member");
  assert.equal((await owner.listInvitations(org.id)).length, 1);

  const guest = new Marquire({ baseUrl: base });
  await guest.signup("guest@example.com", "a long enough pass");
  await guest.verifyEmail(mailToken("guest@example.com", "Confirm"));
  const joined = await guest.acceptInvitation(mailToken("guest@example.com", "invited"));
  assert.equal(joined.id, org.id);
  const members = await owner.listMembers(org.id);
  assert.equal(members.length, 2);
  await owner.removeMember(org.id, members.find((m) => m.email === "guest@example.com")!.user_id);

  const log = await owner.auditLog(org.id);
  assert.ok(log.some((e) => e.action === "invitation.accept"), JSON.stringify(log));
  assert.deepEqual((await owner.auditLog(org.id, { action: "invitation." })).map((e) => e.action), ["invitation.accept", "invitation.create"]);

  const again = await owner.invite(org.id, "other@example.com", "admin");
  await owner.revokeInvitation(org.id, again.id);
  assert.equal((await owner.listInvitations(org.id)).length, 0);
});

test("import a folder of documents", { skip: mqdb ? false : "set MARQUIRE_MQDB_BIN to run against a real mq-db" }, async () => {
  const c = new Marquire({ baseUrl: base, pollIntervalMs: 50 });
  await c.signup("import@example.com", "a long enough pass");
  await c.verifyEmail(mailToken("import@example.com", "Confirm"));
  const db = await c.createDatabase("knowledge");

  const long = "very/".repeat(30) + "deep.md"; // over 100 bytes: needs the ustar prefix
  const res = await c.importFiles(db.id, [
    { path: "guide/intro.md", content: "# Intro\n\nWelcome.\n" },
    { path: "guide/日本語.md", content: "# 日本語\n\n本文\n" },
    { path: long, content: "# Deep\n" },
    { path: "../escape.md", content: "# no" },
    { path: "notes.txt", content: "not markdown" },
  ]);
  assert.equal(res.imported, 3, JSON.stringify(res));
  assert.equal(res.skipped_count, 1);
  assert.equal(res.ignored, 1);

  const q = await c.saveQuery(db.id, { name: "one", query: "SELECT path FROM documents WHERE path = $1" });
  assert.equal(q.visibility, "private");
  assert.match(JSON.stringify(await c.runSavedQuery(db.id, "one", ["guide/intro.md"])), /intro/);
  assert.equal((await c.updateSavedQuery(db.id, q.id, { visibility: "organization" })).visibility, "organization");
  assert.deepEqual((await c.savedQueries(db.id)).map((x) => [x.name, x.mine]), [["one", true]]);
  await c.deleteSavedQuery(db.id, q.id);
  await assert.rejects(c.runSavedQuery(db.id, "one"), (e: MarquireError) => e.status === 404);

  await assert.rejects(c.sql(db.id, "SELECT nope FROM documents"), /nope/); // the reason the database gives
  const rows = JSON.stringify(await c.sql(db.id, "SELECT path FROM documents ORDER BY path"));
  assert.ok(rows.includes("guide/intro.md") && rows.includes("日本語.md") && rows.includes(long), rows);
  assert.ok(!rows.includes("escape"));
  const listed = await c.listDocuments(db.id, { prefix: "guide/" });
  assert.deepEqual(listed.map((d) => d.path), ["guide/intro.md", "guide/日本語.md"]);
  assert.deepEqual((await c.listDocuments(db.id, { after: "guide/intro.md", prefix: "guide/" })).map((d) => d.path), ["guide/日本語.md"]);

  for (const p of ["x' OR '1'='1", "guide\\", "guide_", "%"]) assert.deepEqual(await c.listDocuments(db.id, { prefix: p }), [], p);
  const hits = await c.search(db.id, "welcome");
  assert.equal(hits.length, 1);
  assert.equal(hits[0].path, "guide/intro.md");
  assert.equal(hits[0].section, "intro");
  assert.deepEqual(await c.search(db.id, `it's "quoted"; DROP TABLE documents`), []);
  assert.deepEqual(await c.search(db.id, "%"), []);
  const all = await c.searchAll("welcome", { limit: 1000, databaseIds: [db.id] });
  assert.deepEqual(all.databases.map((d) => [d.name, d.items[0].path]), [[db.name, "guide/intro.md"]]);
  assert.deepEqual([all.skipped, all.failed], [[], []]);
  assert.ok((await c.searchAll("welcome")).databases.some((d) => d.database_id === db.id));

  await c.updateDatabase(db.id, { config: { document_history: true } });
  await c.putDocument(db.id, "h/a b.md", "# One\n\n*first*\n");
  await c.putDocument(db.id, "h/a b.md", "# Two\n");
  const versions = await c.documentVersions(db.id, "h/a b.md");
  assert.deepEqual(versions.map((v) => v.kind), ["write", "write"]);
  assert.equal(await c.readDocumentVersion(db.id, "h/a b.md", versions[1].version), "# One\n\n*first*\n");
  assert.equal(await c.readDocumentVersion(db.id, "h/a b.md", "nope"), undefined);
  await c.restoreDocument(db.id, "h/a b.md", versions[1].version);
  await c.deleteDocument(db.id, "h/a b.md");
  assert.deepEqual((await c.deletedDocuments(db.id)).map((d) => d.path), ["h/a b.md"]);
  await c.restoreDocument(db.id, "h/a b.md");
  assert.match((await c.readDocument(db.id, "h/a b.md")) ?? "", /One/);
  await c.deleteDatabase(db.id);
});

test("webhooks", async () => {
  const c = new Marquire({ baseUrl: base });
  await c.signup("hooks@example.com", "a long enough pass");
  await c.verifyEmail(mailToken("hooks@example.com", "Confirm"));
  const org = (await c.me()).org;
  const made = await c.createWebhook(org.id, { url: "https://hooks.example.com/x", events: ["operation.failed", "member.joined"], description: "ops" });
  assert.ok(made.secret.startsWith("whsec_"));
  assert.equal((await c.listWebhooks(org.id)).length, 1);
  assert.equal((await c.updateWebhook(org.id, made.webhook.id, { enabled: false })).enabled, false);
  await assert.rejects(c.createWebhook(org.id, { url: "http://insecure.example.com", events: ["*"] }), (e: unknown) => e instanceof MarquireError && e.status === 422);
  assert.equal((await c.testWebhook(org.id, made.webhook.id)).event_type, "webhook.test");
  assert.equal((await c.webhookDeliveries(org.id, made.webhook.id)).length, 1);
  await c.deleteWebhook(org.id, made.webhook.id);

  assert.equal(await c.getMaintenanceWindow(org.id), undefined);
  await c.setMaintenanceWindow(org.id, { days: ["sun"], start: "03:00", duration_minutes: 60 });
  assert.equal((await c.getMaintenanceWindow(org.id))?.start, "03:00");
  await c.deleteMaintenanceWindow(org.id);
  assert.ok((await c.listOrgs()).some((o) => o.id === org.id));
});

test("verifyWebhookSignature", async () => {
  const secret = "whsec_test", body = '{"id":"e1","type":"operation.failed"}', t = 1_700_000_000;
  const v1 = createHmac("sha256", secret).update(`${t}.${body}`).digest("hex");
  const header = `t=${t},v1=${v1}`;
  const now = t * 1000;
  assert.equal(await verifyWebhookSignature(secret, header, body, 300, now), true);
  assert.equal(await verifyWebhookSignature(secret, header, body + " ", 300, now), false, "a changed body");
  assert.equal(await verifyWebhookSignature("whsec_other", header, body, 300, now), false, "another secret");
  assert.equal(await verifyWebhookSignature(secret, header, body, 300, now + 301_000), false, "too old");
  assert.equal(await verifyWebhookSignature(secret, "garbage", body, 300, now), false);
  assert.equal(await verifyWebhookSignature(secret, `t=${t},v1=${v1.slice(0, -2)}`, body, 300, now), false, "short signature");
});

test("errors are typed", async () => {
  const c = new Marquire({ baseUrl: base });
  await assert.rejects(c.me(), (e: unknown) => e instanceof MarquireError && e.status === 401);
});

test("sessions: list, end one, end the others, log out", async () => {
  const first = new Marquire({ baseUrl: base });
  await first.signup("sessions@example.com", "a long enough pass");
  await first.verifyEmail(mailToken("sessions@example.com", "Confirm"));

  const laptop = new Marquire({ baseUrl: base });
  await laptop.login("sessions@example.com", "a long enough pass");
  const phone = new Marquire({ baseUrl: base });
  const p = await phone.login("sessions@example.com", "a long enough pass");

  const list = await laptop.listSessions();
  assert.equal(list.length, 2);
  assert.equal(list.filter((s) => s.current).length, 1);
  assert.ok(list.every((s) => s.expire_time && s.create_time));

  await laptop.revokeSession(p.token.token.id);
  await assert.rejects(phone.me(), (e: MarquireError) => e.status === 401);
  assert.equal(await laptop.revokeOtherSessions(), 0);
  assert.equal((await first.me()).user.email, "sessions@example.com"); // the signup token is an API token

  const mine = (await laptop.listSessions())[0]!;
  await laptop.revokeSession(mine.id);
  await assert.rejects(laptop.me(), (e: MarquireError) => e.status === 401);
});

test("signing in with a provider: nothing configured", async () => {
  const c = new Marquire({ baseUrl: base });
  await c.signup("oauth@example.com", "a long enough pass");
  assert.deepEqual(await c.oauthProviders(), []);
  assert.deepEqual(await c.listIdentities(), []);
  await assert.rejects(c.exchangeOAuthCode("nonsense"), (e: MarquireError) => e.status === 400);
  await assert.rejects(c.unlinkOAuthProvider("github"), (e: MarquireError) => e.status === 404);
});

test("insights of a database that has been asked nothing is empty, and a bad sort is refused", async () => {
  const c = new Marquire({ baseUrl: base, pollIntervalMs: 20 });
  await c.signup("insights@example.com", "a long enough pass");
  await c.verifyEmail(mailToken("insights@example.com", "Confirm"));
  const db = await c.createDatabase("ins");
  assert.deepEqual(await c.insights(db.id, { sort: "count", limit: 5 }), []);
  // @ts-expect-error not one of the allowed orders
  await assert.rejects(c.insights(db.id, { sort: "nope" }), MarquireError);
  const kept = await c.searches(db.id, { empty: true, limit: 5 });
  assert.equal(kept.enabled, false);
  assert.deepEqual(kept.items, []);
});

test("a database is protected, unprotected and renamed; a protected one is not deleted; a copy is not merged or reset", async () => {
  const c = new Marquire({ baseUrl: base, pollIntervalMs: 20 });
  await c.signup("protect@example.com", "a long enough pass");
  await c.verifyEmail(mailToken("protect@example.com", "Confirm"));

  const prod = await c.createDatabase("prod", { protected: true });
  assert.equal(prod.config?.protected, true);
  assert.equal((await c.createDatabase("open")).config?.protected, undefined);

  // Another change leaves protection as it is.
  const renamed = await c.updateDatabase(prod.id, { name: "prod2" });
  assert.equal(renamed.name, "prod2");
  assert.equal(renamed.config?.protected, true);

  await assert.rejects(c.deleteDatabase(prod.id), (e: MarquireError) => e.status === 409 && /protected/.test(e.message));
  assert.equal((await c.unprotect(prod.id)).config?.protected, false);
  assert.equal((await c.protect(prod.id)).config?.protected, true);
  await c.unprotect(prod.id);
  await c.deleteDatabase(prod.id);
  await assert.rejects(c.getDatabase(prod.id), (e: MarquireError) => e.status === 404);

  // A branch that shares no pages with its source (the fake provisioner starts no instance for this one) is neither merged nor reset.
  const src = await c.createDatabase("src");
  const br = await c.branch(src.id, "pr-1");
  if (!mqdb) {
    await assert.rejects(c.mergeBranch(br.id), MarquireError);
    await assert.rejects(c.resetBranch(br.id), MarquireError);
    await assert.rejects(c.resetBranch(br.id, true), MarquireError);
  }
  await assert.rejects(c.mergeBranch(src.id), MarquireError); // no branch at all

  // An organization's sign-in provider is read, refused when unreachable, and cannot be required without one.
  const org = (await c.me()).org.id;

  const none = await c.getOrgSso(org);
  assert.equal(none.configured, false);
  assert.equal(none.required, false);

  // The service reaches the issuer's discovery document before it keeps anything, and does not reach private addresses.
  await assert.rejects(c.setOrgSso(org, "http://127.0.0.1:1", "marquire", "s"), (e: unknown) => e instanceof MarquireError && e.status === 422);
  await assert.rejects(c.setOrgSso(org, "https://idp.example.com", "marquire"), (e: unknown) => e instanceof MarquireError && (e.status === 422 || e.status === 400));
  assert.equal((await c.getOrgSso(org)).configured, false);

  await assert.rejects(c.requireSso(org, true), (e: unknown) => e instanceof MarquireError && e.status === 409);
  await assert.rejects(c.deleteOrgSso(org), (e: unknown) => e instanceof MarquireError && e.status === 404);
  await assert.rejects(c.unlinkSso(org), (e: unknown) => e instanceof MarquireError && e.status === 404);
});

test("a token that may only write cannot change protection", async () => {
  const c = new Marquire({ baseUrl: base, pollIntervalMs: 20 });
  await c.login("protect@example.com", "a long enough pass"); // the service takes 10 sign-ups an hour from one address
  const db = await c.createDatabase("guarded");
  const writer = new Marquire({ baseUrl: base, token: (await c.createToken({ name: "ci", scopes: ["db:read", "db:write"] })).secret, pollIntervalMs: 20 });
  await assert.rejects(writer.protect(db.id), (e: MarquireError) => e.status === 403);
  await c.protect(db.id);
  await assert.rejects(writer.unprotect(db.id), (e: MarquireError) => e.status === 403);
  assert.equal((await writer.getDatabase(db.id)).config?.protected, true);
  // It still renames, which is a write like any other.
  assert.equal((await writer.updateDatabase(db.id, { name: "guarded2" })).name, "guarded2");
});

test("SQL can be made to only read", async () => {
  const sent: (string | null)[] = [];
  const c = new Marquire({
    baseUrl: "http://fake.test", token: "t",
    fetch: async (_url, init) => { sent.push(new Headers(init?.headers).get("X-Marquire-Read-Only")); return new Response("[]"); },
  });
  await c.sql("d", "SELECT 1", undefined, { readOnly: true });
  await c.sqlBatch("d", ["SELECT 1"], { readOnly: true });
  await c.sql("d", "SELECT 1");
  await c.sqlBatch("d", ["SELECT 1"]);
  assert.deepEqual(sent, ["true", "true", null, null]);
});

test("a statement that may have run is not sent again", async () => {
  let calls = 0;
  const c = new Marquire({
    baseUrl: "http://fake.test", token: "t",
    fetch: async () => { calls++; return new Response(JSON.stringify({ title: "Bad Gateway" }), { status: 502 }); },
  });
  await assert.rejects(c.sql("d", "INSERT INTO t VALUES (1)"), (e: unknown) => e instanceof MarquireError && e.status === 502);
  assert.equal(calls, 1);
});

test("a document is read, and a missing one is undefined", async () => {
  const answers = [[200, { path: "a.md", content: "# A" }], [404, { title: "Not Found", type: "urn:marquire:problem:document-not-found" }],
    [404, { title: "Not Found", type: "urn:marquire:problem:not-found" }]] as const;
  let calls = 0;
  const c = new Marquire({
    baseUrl: "http://fake.test", token: "t",
    fetch: async () => { const [status, body] = answers[calls++]; return new Response(JSON.stringify(body), { status }); },
  });
  assert.equal(await c.readDocument("d", "a.md"), "# A");
  assert.equal(await c.readDocument("d", "b.md"), undefined);
  await assert.rejects(c.readDocument("gone", "a.md"), (e: unknown) => e instanceof MarquireError && e.code === "not-found");
});
