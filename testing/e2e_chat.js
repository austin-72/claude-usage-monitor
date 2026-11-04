// Drives the real interface against the real Claude Code program, which talks to
// the local mock API. No account and no usage are involved.
const { chromium } = require("playwright");
const fs = require("fs");
const [, , url, log, workdir, out] = process.argv;
const posts = () => fs.readFileSync(log, "utf8").split("\n").filter((l) => l.startsWith("POST /v1/messages")).length;
const check = (name, ok, extra = "") => { console.log(`${ok ? "PASS" : "FAIL"} ${name} ${extra}`); if (!ok) process.exitCode = 1; };
(async () => {
  const b = await chromium.launch();
  const p = await (await b.newContext({ viewport: { width: 1320, height: 860 }, colorScheme: "dark" })).newPage();
  const errors = [];
  p.on("pageerror", (e) => errors.push(e.message));
  await p.goto(url);
  await p.waitForSelector(".verdict h1");
  // let the startup usage check finish
  await p.waitForFunction(() => !document.querySelector("#alert").hidden, null, { timeout: 40000 });
  console.log("alert:", await p.textContent("#alert"));
  check("usage check made no model calls", posts() === 0, `posts=${posts()}`);
  await p.click("#refresh");
  await p.waitForTimeout(6000);
  check("a second check made no model calls", posts() === 0, `posts=${posts()}`);

  await p.click("#chat-options summary");
  await p.fill("#opt-cwd", workdir);
  await p.dispatchEvent("#opt-cwd", "change");
  await p.fill("#chat-input", "Plain question first");
  await p.press("#chat-input", "Enter");
  await p.waitForSelector(".msg.assistant strong", { timeout: 40000 });
  check("reply streams and renders markdown", (await p.textContent(".msg.assistant")).includes("Mock reply"));
  await p.waitForSelector(".turn-note", { timeout: 15000 });
  check("first message reached the model once", posts() === 1, `posts=${posts()}`);
  check("conversation appears in the list", (await p.textContent("#chat-list")).includes("Plain question first"));

  await p.fill("#chat-input", "now please use a tool");
  await p.press("#chat-input", "Enter");
  await p.waitForSelector(".perm", { timeout: 40000 });
  await p.waitForTimeout(150);
  await p.screenshot({ path: `${out}/chat-permission.png` });
  check("permission prompt shows the command", (await p.textContent(".perm")).includes("touch mock-tool-ran.txt"));
  check("tool has not run before approval", !fs.existsSync(`${workdir}/mock-tool-ran.txt`));
  await p.click(".perm button:has-text('Deny')");
  await p.waitForFunction(() => document.querySelector("#chat-send").disabled === false, null, { timeout: 40000 });
  check("denying blocks the tool", !fs.existsSync(`${workdir}/mock-tool-ran.txt`));

  // Fresh conversation, so the mock asks for the tool again, this time allowed.
  await p.click("#chat-new");
  await p.waitForFunction(() => !document.querySelector(".msg"));
  await p.fill("#chat-input", "second chat, please use a tool");
  await p.press("#chat-input", "Enter");
  await p.waitForSelector(".perm", { timeout: 40000 });
  await p.click(".perm button:has-text('Allow'):not(:has-text('Always'))");
  await p.waitForFunction(() => document.querySelector("#chat-send").disabled === false, null, { timeout: 40000 });
  check("allowing runs the tool", fs.existsSync(`${workdir}/mock-tool-ran.txt`));
  await p.waitForTimeout(200);
  await p.screenshot({ path: `${out}/chat-done.png` });
  check("tool appears in the log", (await p.textContent(".msg.tool")).includes("Bash"));

  // Local slash command: answered with no model call.
  const before = posts();
  await p.fill("#chat-input", "/cost");
  await p.press("#chat-input", "Enter");
  await p.waitForFunction(() => document.querySelector("#chat-send").disabled === false && [...document.querySelectorAll(".msg.assistant")].some((m) => /Total cost/i.test(m.textContent)), null, { timeout: 30000 });
  check("slash command answers without a model call", posts() === before, `posts ${before}->${posts()}`);

  // Stored conversation survives a reload and can be continued.
  const chatId = await p.$eval("#chat-list", (e) => e.value);
  await p.reload();
  await p.waitForSelector(".verdict h1");
  await p.selectOption("#chat-list", chatId);
  await p.waitForSelector(".msg.tool");
  check("history reloads", (await p.textContent("#chat-log")).includes("second chat"));
  await p.fill("#chat-input", "and continue");
  await p.press("#chat-input", "Enter");
  await p.waitForFunction(() => /continue/.test(document.querySelector("#chat-log").textContent) && document.querySelector("#chat-send").disabled === false, null, { timeout: 40000 });
  const last = await p.$$eval(".msg.assistant", (e) => e[e.length - 1].textContent);
  check("resumed conversation replies", last.includes("Mock reply"), last);
  check("no page errors", errors.length === 0, errors.join("; "));
  await b.close();
})().catch((e) => { console.error("FAIL", e); process.exit(1); });
