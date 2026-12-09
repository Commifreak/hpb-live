// Regenerates the README screenshots from a running hpb-live instance.
//
//   HPB_LIVE_URL=http://127.0.0.1:8090 HPB_LIVE_USER=admin HPB_LIVE_PASSWORD=... \
//     node docs/screenshots/capture.js
//
// Needs Playwright with Chromium. Use a test setup only: the screenshots end up in a public
// repository, so they must not show real client addresses or conversations.
const path = require("path");
const { chromium } = require("playwright");

const url = process.env.HPB_LIVE_URL || "http://127.0.0.1:8090";
const user = process.env.HPB_LIVE_USER || "admin";
const password = process.env.HPB_LIVE_PASSWORD || "";
const out = (name) => path.join(__dirname, name);

async function open(browser, colorScheme) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, colorScheme });
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("console", (m) => m.type() === "error" && errors.push(m.text()));
  await page.goto(url + "/");
  if (await page.$("#password")) {
    await page.fill("#username", user);
    await page.fill("#password", password);
    await page.click("button[type=submit]");
  }
  await page.waitForSelector(".tile");
  await page.click('#range-filters button:has-text("15m")');
  await page.click("#turn-run");
  await page.waitForFunction(() => document.getElementById("turn-run").textContent === "Test now", null, { timeout: 30000 });
  await page.waitForTimeout(2500);
  return { page, errors };
}

// Screenshot of one or more consecutive dashboard sections, each identified by an element in it.
async function sections(page, file, ...selectors) {
  const boxes = [];
  for (const sel of selectors) {
    const box = await page.$eval(sel, (h) => {
      const r = h.closest("section").getBoundingClientRect();
      return { x: r.left + scrollX, y: r.top + scrollY, w: r.width, h: r.height };
    });
    boxes.push(box);
  }
  const pad = 16;
  const x = Math.min(...boxes.map((b) => b.x)) - pad;
  const y = Math.min(...boxes.map((b) => b.y)) - pad;
  const r = Math.max(...boxes.map((b) => b.x + b.w)) + pad;
  const b = Math.max(...boxes.map((b) => b.y + b.h)) + pad;
  await page.screenshot({ path: out(file), fullPage: true, clip: { x, y, width: r - x, height: b - y } });
}

(async () => {
  const browser = await chromium.launch();
  for (const scheme of ["light", "dark"]) {
    const { page, errors } = await open(browser, scheme);
    await page.screenshot({ path: out(`dashboard-${scheme}.png`) });
    if (scheme === "light") {
      const expander = await page.$("#streams .expander");
      if (expander) {
        await expander.click();
        await page.waitForTimeout(500);
      }
      await page.evaluate(() => { document.querySelector(".topbar").style.position = "static"; });
      await sections(page, "streams.png", "#h-streams");
      await sections(page, "turn.png", "#h-turn");
      await sections(page, "processes.png", "#h-system", "#details");
    }
    if (errors.length) console.error(scheme, "page errors:", errors);
    await page.close();
  }
  await browser.close();
})();
