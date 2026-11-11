// Takes the README screenshots from --demo servers. Everything shown is invented.
const { chromium } = require("playwright");
const [, , overUrl, safeUrl, out] = process.argv;

(async () => {
  const b = await chromium.launch();
  const open = async (url, scheme, w = 1320, h = 860) => {
    const ctx = await b.newContext({ viewport: { width: w, height: h }, colorScheme: scheme, deviceScaleFactor: 2 });
    const p = await ctx.newPage();
    await p.goto(url);
    await p.waitForSelector(".verdict h1");
    await p.evaluate(() => document.fonts.ready);
    await p.waitForTimeout(400);
    return p;
  };

  let p = await open(overUrl, "dark");
  await p.screenshot({ path: `${out}/forecast-dark.png` });

  await p.click("[data-tab=stats]");
  await p.waitForTimeout(250);
  await p.screenshot({ path: `${out}/statistics.png` });

  await p.click("[data-tab=forecast]");
  await p.waitForTimeout(200);
  await p.selectOption("#chat-list", "demochat00000001");
  await p.waitForSelector(".msg.tool");
  await p.evaluate(() => {
    onChatEvent({
      chat: "demochat00000001", ev: "permission",
      permission: {
        requestId: "demo", tool: "Edit", description: "Add a retry around the upload call", canAlways: true,
        input: { file_path: "C:\\Users\\demo\\source\\harbor-api\\upload.go" },
      },
    });
    document.querySelector("#chat-log").scrollTop = 1e6;
  });
  await p.waitForTimeout(150);
  await p.screenshot({ path: `${out}/chat.png` });

  p = await open(safeUrl, "light");
  await p.evaluate(() => document.querySelector(".main").scrollTo(0, 9999));
  await p.waitForTimeout(150);
  await p.screenshot({ path: `${out}/forecast-light.png` });

  p = await open(overUrl, "dark", 760, 620);
  await p.click("#compact-btn");
  await p.setViewportSize({ width: 380, height: 190 });
  await p.waitForTimeout(200);
  await p.screenshot({ path: `${out}/small-meter.png` });

  await b.close();
})().catch((e) => { console.error(e); process.exit(1); });
