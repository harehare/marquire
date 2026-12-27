// Records docs/assets/demo.gif, the console tour in the README and on the landing page.
//
//   make build && node scripts/demo/record.cjs
//
// Needs ffmpeg, mq-db (on PATH, or MARQUIRE_MQDB_BIN) and playwright with its own browser
// (`npm i --no-save playwright && npx playwright install chromium` here, or point NODE_PATH at one). It starts its own service with a
// throwaway data directory and account, and removes them afterwards.
const { chromium } = require("playwright");
const { spawn, execFileSync } = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");

const root = path.join(__dirname, "../..");
const bin = path.join(root, "bin/marquire");
const out = path.join(root, "docs/assets/demo.gif");
const size = { width: 1280, height: 800 };

function serve(data) {
  const proc = spawn(bin, ["serve", "--data", data, "--addr", "127.0.0.1:0"], { stdio: ["ignore", "pipe", "ignore"] });
  const addr = new Promise((resolve, reject) => {
    proc.stdout.once("data", (b) => resolve(JSON.parse(String(b).split("\n")[0]).addr));
    proc.once("exit", (code) => reject(new Error("marquire exited with " + code)));
  });
  return { proc, addr };
}

// What the tour asks about: one runbook has no Rollback section.
const DOCS = {
  "runbooks/deploy.md": "---\ntags: [runbook]\n---\n\n# Deploy\n\nShip the service with one command.\n\n## Checks\n\n- health is green\n\n## Rollback\n\n```sh\n./deploy.sh --rollback\n```\n",
  "runbooks/database.md": "---\ntags: [runbook]\n---\n\n# Database failover\n\nPromote the replica.\n\n## Rollback\n\nPoint the service back at the old primary.\n",
  "runbooks/cache.md": "---\ntags: [runbook]\n---\n\n# Cache flush\n\nRun this after a schema change, once you have [deployed](deploy.md).\n\n## Steps\n\n```sh\n./cache.sh flush\n```\n",
  "guides/onboarding.md": "---\ntags: [guide]\n---\n\n# Onboarding\n\n## First day\n\nRead the runbooks.\n",
};
const QUERY = [
  "SELECT path FROM documents",
  "WHERE path LIKE 'runbooks/%' AND id NOT IN (",
  "  SELECT document_id FROM blocks",
  "  WHERE block_type = 'heading' AND content = 'Rollback')",
];

// Signs up and fills a database, so that the recording starts at the first question.
async function prepare(base, data) {
  let token;
  const call = async (method, p, body) => {
    const res = await fetch(base + "/v1" + p, { method, body: body && JSON.stringify(body),
      headers: { "content-type": "application/json", "idempotency-key": "demo-" + method + p.replace(/\W/g, "-"),
        ...(token ? { authorization: "Bearer " + token } : {}) } });
    if (!res.ok) throw new Error(`${p}: ${res.status} ${await res.text()}`);
    const text = await res.text();
    return text && JSON.parse(text);
  };
  const until = async (what, check) => {
    for (let i = 0; i < 600; i++) {
      const got = await check();
      if (got) return got;
      await new Promise((r) => setTimeout(r, 500));
    }
    throw new Error("gave up waiting for " + what);
  };
  const account = { email: "demo@example.com", password: "a long enough demo pass" };
  token = (await call("POST", "/signup", { ...account, org_name: "acme" })).token.secret;
  const mail = String(execFileSync(bin, ["mailbox", "--data", data]));
  await call("POST", "/verify-email", { token: mail.match(/\b[a-z0-9]{26}\b/)[0] });
  await call("POST", "/databases", { name: "handbook" });
  const active = async () => (await call("GET", "/databases")).items.find((d) => d.state === "active");
  const { id } = await until("the database", active);
  for (const [p, content] of Object.entries(DOCS)) await call("PUT", `/databases/${id}/documents`, { path: p, content });
  // The size is measured now and then; a dash in its place looks broken.
  await until("the size", async () => (await call("GET", "/usage?database_id=" + id)).databases?.[0]?.size_bytes);
  return account;
}

// Headless Chrome draws no pointer, so the page draws one that follows the mouse.
function drawPointer() {
  addEventListener("DOMContentLoaded", () => {
    const dot = document.createElement("div");
    Object.assign(dot.style, { position: "fixed", width: "18px", height: "18px", margin: "-9px", borderRadius: "50%",
      background: "rgba(255,255,255,.55)", border: "2px solid #F97316", pointerEvents: "none", zIndex: 2147483647, left: "-40px" });
    document.documentElement.append(dot);
    addEventListener("mousemove", (e) => { dot.style.left = e.clientX + "px"; dot.style.top = e.clientY + "px"; }, true);
  });
}

async function tour(page) {
  const wait = (ms) => page.waitForTimeout(ms);
  const click = async (target) => {
    await target.scrollIntoViewIfNeeded();
    const b = await target.boundingBox();
    await page.mouse.move(b.x + b.width / 2, b.y + b.height / 2, { steps: 18 });
    await wait(250);
    await target.click();
  };
  const scroll = async (dy) => { for (let i = 0; i < 20; i++) { await page.mouse.wheel(0, dy / 20); await wait(30); } };

  // A question, asked in SQL.
  await wait(1200);
  const editor = page.getByRole("textbox", { name: "Query" });
  await click(editor);

  for (const [i, line] of QUERY.entries()) {
    if (i) await page.keyboard.press("Enter");
    await editor.pressSequentially(line, { delay: 25 });
    await page.keyboard.press("Escape"); // or the next Enter takes a suggestion
  }
  await wait(600);
  await click(page.getByRole("button", { name: "Run", exact: true }));
  await page.locator(".card.result table").waitFor();
  await scroll(260);
  await wait(2200);

  // The runbook it found, and the one it links to.
  await click(page.getByRole("tab", { name: "Documents" }));
  await click(page.getByRole("button", { name: "runbooks/cache.md", exact: true }));
  await wait(1800);
  await click(page.getByRole("button", { name: "deployed" }));
  await wait(2000);

  // A search, opened at the match.
  await click(page.getByRole("tab", { name: "Search" }));
  const words = page.locator("#panel-search input[type=search]").first();
  await click(words);
  await words.pressSequentially("rollback", { delay: 90 });
  await page.keyboard.press("Enter");
  const hit = page.locator("#panel-search .hits .link").first();
  await hit.waitFor();
  await wait(900);
  await click(hit);
  await wait(2400);
}

async function main() {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "marquire-demo-"));
  const data = path.join(tmp, "data");
  const { proc, addr } = serve(data);
  let browser;
  try {
    const base = "http://" + (await addr);
    const account = await prepare(base, data);
    browser = await chromium.launch(); // not channel "chrome": its window frame leaves a grey strip in the video
    // Sign in off camera, so the recording starts on the console.
    const login = await browser.newPage();
    await login.goto(base + "/login");
    await login.fill("input[type=email]", account.email);
    await login.fill("input[type=password]", account.password);
    await login.keyboard.press("Enter");
    await login.getByRole("heading", { name: "Databases" }).waitFor();
    await login.getByRole("link", { name: "handbook" }).first().click();
    await login.getByRole("tab", { name: "Query" }).waitFor();
    const start = new URL(login.url()).pathname + "#query";
    const session = await login.evaluate(() => sessionStorage.getItem("marquire.session"));
    const storageState = await login.context().storageState(); // the session's cookie
    await login.close();

    const context = await browser.newContext({ storageState, viewport: size, colorScheme: "dark", recordVideo: { dir: tmp, size } });
    await context.addInitScript((id) => sessionStorage.setItem("marquire.session", id), session);
    await context.addInitScript(drawPointer);
    const page = await context.newPage();
    const started = Date.now();
    await page.goto(base + start);
    await page.getByRole("textbox", { name: "Query" }).waitFor();
    const lead = (Date.now() - started) / 1000; // the blank page before the console appears
    await tour(page);
    const video = page.video();
    await context.close();

    execFileSync("ffmpeg", ["-y", "-loglevel", "error", "-ss", String(lead), "-i", await video.path(), "-vf",
      "fps=10,scale=960:-1:flags=lanczos,split[a][b];[a]palettegen=max_colors=128:stats_mode=diff[p];[b][p]paletteuse=dither=none:diff_mode=rectangle", out]);
    console.log(`wrote ${path.relative(root, out)} (${(fs.statSync(out).size / 1e6).toFixed(1)} MB)`);
  } finally {
    await browser?.close();
    const stopped = new Promise((r) => proc.once("exit", r));
    proc.kill("SIGTERM");
    await stopped;
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}

main().catch((e) => { console.error(e); process.exit(1); });
