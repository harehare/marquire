// Records docs/assets/demo.gif, the console tour in the README.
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

async function signUp(base, data) {
  const post = async (p, body, token) => {
    const res = await fetch(base + "/v1" + p, { method: "POST", body: JSON.stringify(body),
      headers: { "content-type": "application/json", ...(token ? { authorization: "Bearer " + token } : {}) } });
    if (!res.ok) throw new Error(`${p}: ${res.status} ${await res.text()}`);
    return res.text();
  };
  const account = { email: "demo@example.com", password: "a long enough demo pass" };
  const token = JSON.parse(await post("/signup", account)).token.secret;
  const mail = String(execFileSync(bin, ["mailbox", "--data", data]));
  await post("/verify-email", { token: mail.match(/\b[a-z0-9]{26}\b/)[0] }, token);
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

  await wait(1500);
  const name = page.getByRole("textbox", { name: "database name" });
  await click(name);
  await name.pressSequentially("notes", { delay: 90 });
  await click(page.getByRole("button", { name: "Create database" }));
  await page.locator(".tile .badge.active, .tile [class*=serving-]").first().waitFor({ timeout: 20000 });
  await wait(1200);
  await click(page.locator(".tile-name"));
  await wait(1500);
  await click(page.getByRole("button", { name: "Add sample documents" }));
  await page.getByText("Added 3 sample documents.").waitFor({ timeout: 20000 });
  await wait(1000);
  await scroll(620);
  await wait(1800);
  await scroll(-620);

  // A query, saved for next time.
  await click(page.getByRole("button", { name: "Headings" }));
  await wait(600);
  await click(page.getByRole("button", { name: "Run", exact: true }));
  await page.locator(".card.result table").waitFor();
  await wait(1800);
  await click(page.getByRole("button", { name: "Save…" }));
  await page.getByLabel("Name", { exact: true }).pressSequentially("All headings", { delay: 60 });
  await wait(900);
  await click(page.getByRole("button", { name: "Save", exact: true }));
  await page.locator(".saved-head").waitFor();
  await wait(1300);

  // A document, and the one it links to.
  await click(page.getByRole("tab", { name: "Documents" }));
  await click(page.getByRole("button", { name: "guides/getting-started.md", exact: true }));
  await wait(1600);
  await click(page.getByRole("button", { name: "the reference" }));
  await wait(2200);

  // A search, opened at the match.
  await click(page.getByRole("tab", { name: "Search" }));
  const words = page.locator("#panel-search input[type=search]").first();
  await click(words);
  await words.pressSequentially("quota", { delay: 90 });
  await page.keyboard.press("Enter");
  const hit = page.locator("#panel-search .hits .link").first();
  await hit.waitFor();
  await wait(900);
  await click(hit);
  await wait(2600);
}

async function main() {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "marquire-demo-"));
  const data = path.join(tmp, "data");
  const { proc, addr } = serve(data);
  let browser;
  try {
    const base = "http://" + (await addr);
    const account = await signUp(base, data);
    browser = await chromium.launch(); // not channel "chrome": its window frame leaves a grey strip in the video
    // Sign in off camera, so the recording starts on the console.
    const login = await browser.newPage();
    await login.goto(base + "/login");
    await login.fill("input[type=email]", account.email);
    await login.fill("input[type=password]", account.password);
    await login.keyboard.press("Enter");
    await login.getByRole("heading", { name: "Databases" }).waitFor();
    const token = await login.evaluate(() => sessionStorage.getItem("marquire.token"));
    await login.close();

    const context = await browser.newContext({ viewport: size, colorScheme: "dark", recordVideo: { dir: tmp, size } });
    await context.addInitScript((t) => sessionStorage.setItem("marquire.token", t), token);
    await context.addInitScript(drawPointer);
    const page = await context.newPage();
    const started = Date.now();
    await page.goto(base + "/databases");
    await page.getByRole("heading", { name: "Databases" }).waitFor();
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
