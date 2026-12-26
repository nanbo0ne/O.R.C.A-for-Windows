// Run from desktop/frontend with Playwright on NODE_PATH or ORCA_PLAYWRIGHT_MODULE.
// Render the real React shell in memory, without Vite, Wails, a server or a persistent profile.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { build } = require("esbuild");
const { chromium } = require(process.env.ORCA_PLAYWRIGHT_MODULE || "playwright");

function fixture(mock, emit) {
  const state = {
    supported: true, pageReady: true, busy: false, activeTabId: "synthetic",
    tabs: [{ id: "synthetic", url: "about:blank", title: "Test", zoom: 1 }],
    downloads: [], uploads: [], error: "",
  };
  const f = window.compactTest = {
    views: [], cancelled: 0, sent: 0,
    async active() { return (await mock.ListTabs()).find(tab => tab.active).id; },
    async start() {
      f.owner = await f.active();
      emit({ tabId: f.owner, kind: "turn_started", turnId: "test" });
      emit({ tabId: f.owner, kind: "text", turnId: "test", text: "合成的历史消息。".repeat(200) });
    },
    finish() {
      emit({ tabId: f.owner, kind: "turn_done", turnId: "test" });
      f.owner = undefined;
    },
  };
  mock.TurnStatusForTab = async id => ({ running: id === f.owner, turnId: "test" });
  mock.RequestCancelTab = mock.RequestCancelTurnForTab = async () => { f.cancelled++; return { accepted: true }; };
  mock.SubmitToTab = mock.SubmitDisplayToTab = async () => { f.sent++; };
  mock.BrowserAvailable = async () => true;
  mock.GetBrowserState = mock.BrowserCommand = async () => structuredClone(state);
  mock.SetBrowserViewport = async (_, view) => { f.views.push(view.visible); };
  mock.StudioJobsForTab = async () => [];
}

async function bundle() {
  const { outputFiles } = await build({
    absWorkingDir: path.resolve(__dirname, ".."), entryPoints: ["src/main.tsx"],
    bundle: true, write: false, jsx: "automatic", outfile: "compact.js",
    define: { "import.meta.env.DEV": "true", "process.env.NODE_ENV": '"production"' },
    plugins: [{ name: "compact-fixture", setup(b) {
      b.onLoad({ filter: /[\\/]lib[\\/]bridge\.ts$/ }, ({ path }) => ({
        loader: "ts", contents: fs.readFileSync(path, "utf8") + "\n(" + fixture.toString() + ")(getMock(), emit);",
      }));
      b.onLoad({ filter: /\.(png|jpg|webp|svg|ttf|woff2?)$/i }, () => ({ loader: "dataurl", contents: "" }));
    } }],
  });
  return { js: outputFiles.find(file => file.path.endsWith(".js")).text,
    css: outputFiles.find(file => file.path.endsWith(".css")).text };
}

const input = ".composer-card textarea";
const preference = "orca.sidebar.collapsed";

async function exercise(page, style) {
  const loc = selector => page.locator(selector).first();
  const press = key => page.keyboard.press(key);
  const settle = () => page.evaluate(async () => {
    const frame = () => new Promise(resolve => requestAnimationFrame(resolve));
    await frame();
    await frame();
    await Promise.allSettled(document.querySelector(".layout").getAnimations().map(animation => animation.finished));
    await frame();
  });
  const resize = async (width, height) => { await page.setViewportSize({ width, height }); await settle(); };
  await loc(input).waitFor();
  await loc(".sidebar .project-tree__topic--active").waitFor();
  await settle();
  assert.equal(await page.evaluate(() => document.documentElement.dataset.uiStyle), style);
  assert.equal(await page.locator(".studio-sidebar-scrim,.studio-nav-item").count(), 0);
  const original = await page.evaluate(() => compactTest.active());
  for (const width of [1121,1120,1000,760,1280]) {
    await resize(width, 640);
    assert.equal(await loc(".layout").evaluate(el => el.classList.contains("layout--sidebar-collapsed")),width <= 1120);
    assert.equal(await page.evaluate(() => compactTest.active()), original);
    assert.equal(await page.evaluate(k=>localStorage.getItem(k), preference),"0");
  }
  await resize(760, 480);
  await page.evaluate(() => compactTest.start());
  const stop = loc(".composer-runstatus__primary--stop");
  await stop.waitFor();
  await loc(input).dispatchEvent("keydown", { key: "Escape", isComposing: true });
  assert.equal(await page.evaluate(() => compactTest.cancelled), 0);
  assert.equal(await stop.getAttribute("aria-busy"), "false");
  await page.evaluate(() => compactTest.finish());
  await loc(".transcript").getByText(/合成的历史消息/).first().waitFor();
  await settle();
  const text = "长篇中文草稿，换行和连续文字。".repeat(280) + "\n末行";
  await loc(input).fill(text);
  await press("Control+End");
  await settle();
  const visibleHistory = m => m.history >= (style === "classic" ? Math.max(160, m.pane * .42) : m.pane / 2 - 1);
  const sizes = () => page.evaluate(() => {
    const area = document.querySelector(".composer-card textarea");
    const h = s => document.querySelector(s).clientHeight;
    // Classic has a separate in-chat title row. Measure the region shared by the transcript and footer.
    const pane = h(".main") + h(".footer");
    return { pane, history:h(".transcript"), box:area.clientHeight,
      lines:Math.round(area.clientHeight / parseFloat(getComputedStyle(area).lineHeight)),
      scroll:area.scrollHeight, overflow:getComputedStyle(area).overflowY,
      tail: area.scrollHeight - area.scrollTop - area.clientHeight,
      caret: [document.activeElement === area, area.selectionStart, area.value.length] };
  });
  for (const height of [480, 540, 600, 820, 480]) {
    await resize(760, height);
    const m = await sizes();
    assert.ok(visibleHistory(m) && m.lines >= 3 && m.lines <= 10, JSON.stringify(m));
    if (height === 480) assert.ok(m.lines <= 4);
    if (height === 820) assert.equal(m.lines, 10);
    assert.ok(m.scroll > m.box && m.overflow === "auto");
    assert.equal(await loc(input).inputValue(), text);
    console.log(style, height, "px:", m.lines, "lines,", m.history, "px history");
    assert.deepEqual(m.caret, [true, text.length, text.length]);
    assert.ok(m.tail <= 2, "draft end went out of view after resize");
  }
  await press("Control+=");
  await settle();
  const enlarged = await sizes();
  assert.ok(visibleHistory(enlarged), JSON.stringify(enlarged));
  await press("Control+0");
  await resize(760, 820);
  await loc(input).evaluate(el => { el.scrollTop = 160; });
  await resize(760, 480);
  assert.equal(await loc(input).evaluate(el => el.scrollTop), 160, "do not repin a manually scrolled draft");
  await loc(input).dispatchEvent("compositionstart");
  await loc(input).dispatchEvent("keydown", { key: "Enter", isComposing: true });
  await loc(input).dispatchEvent("compositionend");

  assert.equal(await loc(input).inputValue(), text);
  await loc(input).fill("短句");
  await settle();
  assert.equal((await sizes()).lines, 1);
  assert.equal(await page.evaluate(() => compactTest.sent), 0);

  await loc("button[data-browser-state]").click();
  const visible = value => page.waitForFunction(v => compactTest.views.at(-1) === v, value);
  await visible(true);
  await page.evaluate(() => window.dispatchEvent(new CustomEvent("orca:open-jobs")));
  await loc("dialog.studio-jobs").waitFor();
  await visible(false);
  await press("Escape");
  await loc("dialog.studio-jobs").waitFor({state:"detached"});
  await visible(true);
}

async function main() {
  const { js, css } = await bundle();
  const browser = await chromium.launch({
    headless: true, channel: process.env.CHROME_CHANNEL || "msedge",
    args: ["--disable-gpu", "--disable-background-networking", "--disable-sync", "--host-resolver-rules=MAP * ~NOTFOUND"],
  });
  try {
    const cases = ["modern", "classic"].flatMap(style =>
      ["reduce", "no-preference"].map(motion => ({ style, motion })));
    for (const { style, motion } of cases) {
      const page = await browser.newPage({ offline: true, serviceWorkers: "block", locale: "zh-CN",
        reducedMotion: motion, viewport: { width: 1280, height: 820 } });
      page.setDefaultTimeout(5000);
      const errors = [], requests = [];
      page.on("pageerror", e => errors.push(e.message));
      const origin = "https://compact.invalid/";
      await page.route("**/*", route => {
        if (route.request().url() === origin && route.request().isNavigationRequest()) {
          return route.fulfill({ contentType: "text/html", body: '<!doctype html><html lang="zh-CN"><meta charset="utf-8"><body><div id="root"></div></body></html>' });
        }
        requests.push(route.request().resourceType());
        return route.abort();
      });
      await page.goto(origin);
      await page.evaluate(([style, key]) => {
        localStorage.setItem("orca-ui-style", style);
        localStorage.setItem(key, "0");
      }, [style, preference]);
      await page.addStyleTag({ content: css });
      await page.addScriptTag({ content: js });
      try {
        await exercise(page, style);
      } finally {
        await page.close();
        assert.deepEqual(errors, []);
        assert.deepEqual(requests, []);
      }
      console.log(style, motion, "compact OK");
    }
  } finally {
    await browser.close();
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
