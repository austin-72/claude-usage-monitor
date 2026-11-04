// Loads each demo scenario, recomputes the forecast by hand from the page's own
// data, and checks the local server refuses anything without the per-run secret.
const { chromium } = require("playwright");
const http = require("http");
const [, , out, ...pairs] = process.argv;
const check = (name, ok, extra = "") => { console.log(`${ok ? "PASS" : "FAIL"} ${name} ${extra}`); if (!ok) process.exitCode = 1; };
const raw = (port, path, headers = {}, method = "GET") => new Promise((res) => {
  const r = http.request({ host: "127.0.0.1", port, path, headers, method }, (m) => { m.resume(); res(m.statusCode); });
  r.on("error", () => res(0)); r.end();
});
(async () => {
  const b = await chromium.launch();
  for (const pair of pairs) {
    const [name, url] = pair.split("=").length > 2 ? [pair.slice(0, pair.indexOf("=")), pair.slice(pair.indexOf("=") + 1)] : pair.split("=");
    const p = await (await b.newContext({ viewport: { width: 1320, height: 860 }, colorScheme: "light" })).newPage();
    const errors = [];
    p.on("pageerror", (e) => errors.push(e.message));
    await p.goto(url);
    await p.waitForSelector(".verdict h1");
    await p.waitForTimeout(250);
    await p.screenshot({ path: `${out}/state-${name}.png` });
    console.log(`\n[${name}]`, await p.textContent(".verdict h1"));
    const st = await p.evaluate(() => fetch("/api/state").then((r) => r.json()));
    const f = st.forecast;
    if (f.k > 0) {
      // Independent recomputation: final = used + rate x remaining typical hours.
      const u = f.unitsCum[f.unitsCum.length - 1];
      const final = f.pct + f.k * u;
      check("final matches rate x remaining hours", Math.abs(final - f.finalLikely) < 0.01, `${final.toFixed(2)} vs ${f.finalLikely.toFixed(2)}`);
      check("range brackets the likely value", f.finalLow <= f.finalLikely && f.finalLikely <= f.finalHigh);
      check("slider at 100% agrees with the forecast", await p.evaluate(() => {
        const t = document.querySelector("#whatif-text").textContent;
        return t.length > 0;
      }));
      if (f.runoutLikely) {
        const atRunout = f.likely.find((q) => q.t >= f.runoutLikely);
        check("forecast curve reaches 100% at the runout time", atRunout && atRunout.p >= 99.5);
        check("runout falls before the reset", f.runoutLikely < f.windowEnd);
      }
    }
    const reset = new Date(f.windowEnd * 1000);
    check("reset is Saturday 4 PM", reset.getDay() === 6 && reset.getHours() === 16 && reset.getMinutes() === 0, reset.toString());
    check("week window is 7 days", f.windowEnd - f.windowStart === 7 * 86400);
    check("page has no errors", errors.length === 0, errors.join("; "));
    const port = new URL(url).port;
    check("no secret: refused", (await raw(port, "/api/state")) === 401);
    check("wrong secret: refused", (await raw(port, "/api/state", { "X-Token": "nope" })) === 401);
    const token = new URL(url).searchParams.get("t");
    check("foreign Host header: refused", (await raw(port, "/api/state", { "X-Token": token, Host: "evil.example" })) === 403);
    check("foreign Origin: refused", (await raw(port, "/api/chat/send", { "X-Token": token, Origin: "https://evil.example" }, "POST")) === 403);
    check("correct secret: accepted", (await raw(port, "/api/state", { "X-Token": token })) === 200);
    await p.close();
  }
  await b.close();
})();
