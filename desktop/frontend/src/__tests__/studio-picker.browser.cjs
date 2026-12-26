// Run from desktop/frontend with Playwright or ORCA_PLAYWRIGHT_MODULE.
// No app server, Wails bindings, persistent browser profile or external requests.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { build } = require("esbuild");
const { chromium } = require(process.env.ORCA_PLAYWRIGHT_MODULE || "playwright");

const fixture = `
  import { createRoot } from "react-dom/client";
  import { LocaleProvider } from "./src/lib/i18n";
  import { ModelSwitcher } from "./src/components/ModelSwitcher";
  import { EffortSwitcher } from "./src/components/EffortSwitcher";

  const root = createRoot(document.querySelector("#root"));
  const focusHistory = [];
  document.addEventListener("focusin", e => focusHistory.push(e.target.tagName + "." + e.target.className));
  const item = (provider, model, current = false) => ({
    provider, model, ref: provider + "/" + model, current, displayName: "Shared",
  });
  const f = window.fixture = {
    focusHistory, tab: "a", label: "Shared", reads: [], pending: [], events: [], picks: [], refreshes: [],
    rows: [item("external", "outside"), item("鲸栈", "account"), item("relay.example", "inside", true)],
    effort: { supported: true, default: "high", source: "catalog", current: "auto",
      levels: ["auto", "none", "low", "high", "low", "max"] },
    read(id) {
      f.reads.push(id);
      if (f.defer) return new Promise(resolve => f.pending.push(resolve));
      if (f.fail) return Promise.reject(new Error("synthetic"));
      return Promise.resolve(f.rows);
    },
    render() {
      root.render(<LocaleProvider>
        <button id="outside">Outside</button>
        <div className="controls">
          <ModelSwitcher tabId={f.tab} label={f.label} showTooltip={f.modern}
            onPick={(ref, label) => {
              f.picks.push([f.tab, ref, label]);
              if (f.hold) return new Promise((_, reject) => { f.reject = reject; });
            }} />
          <EffortSwitcher key={f.tab} disabled={false} effort={f.effort} showDefault
            running={f.running} saving={f.saving}
            onRefresh={() => {
              f.refreshes.push("effort");
              if (f.failRefresh) return Promise.reject(new Error("synthetic"));
            }}
            onPick={level => {
              f.picks.push([f.tab, level]);
              if (f.holdEffort) return new Promise(resolve => { f.resolveEffort = resolve; });
              f.effort = {...f.effort, current: level};
              f.render();
            }}/>
        </div>
        <button id="after">After</button>
      </LocaleProvider>);
    }
  };
  for (const name of ["orca:manage-models", "orca:connect-gateway", "orca:open-settings"]) {
    window.addEventListener(name, event => f.events.push([name, event.detail]));
  }
  f.render();
`;

async function bundle() {
  const { outputFiles } = await build({
    stdin: { contents: fixture, resolveDir: process.cwd(), loader: "tsx" },
    jsx: "automatic", bundle: true, write: false, outfile: "picker.js",
    plugins: [{ name: "isolated-bridge", setup(b) {
      b.onResolve({ filter: /\/bridge$/ }, () => ({ path: "bridge", namespace: "fake" }));
      b.onLoad({ filter: /.*/, namespace: "fake" }, () => ({ contents: `
        export const app = {
          Models: () => window.fixture.read("global"),
          ModelsForTab: id => window.fixture.read(id),
          WhaleStackRefreshModels: async () => window.fixture.refreshes.push("models"),
        };
      ` }));
    } }],
  });
  return {
    script: outputFiles.find(f => f.path.endsWith(".js")).text,
    styles: [outputFiles.find(f => f.path.endsWith(".css"))?.text || "",
      fs.readFileSync("src/styles.css", "utf8"), fs.readFileSync("src/workspace.css", "utf8"),
      ".controls {display:flex;position:fixed;bottom:12px;right:10px;gap:8px} #after {float:right}"].join("\n"),
  };
}

const model = ".modelsw:not(.effortsw) .modelsw__trigger";
const effort = ".effortsw__trigger";
const panel = ".modelsw__menu--portal[data-state='open'][data-ready='true']";
const options = panel + " [role=option]";

async function interaction(page) {
  const popup = page.locator(panel);
  const key = k => page.keyboard.press(k);
  await page.locator(model).press("Enter");
  await popup.waitFor();
  const selected = popup.locator('button[aria-selected=true]');
  assert.equal(await selected.getAttribute("title"), "relay.example/inside");
  assert.deepEqual(await popup.locator(".modelsw__provider").allTextContents(), ["external","鲸栈","relay.example"]);
  await popup.evaluate(async menu => {
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    await Promise.allSettled(menu.getAnimations().map(a => a.finished));
  });
  const bounds = await popup.boundingBox();
  const {width, height} = page.viewportSize();
  assert.ok(bounds.x >= -1 && bounds.y >= -1 && bounds.x + bounds.width <= width + 1 &&
    bounds.y + bounds.height <= height + 1, JSON.stringify(bounds));
  await selected.focus();
  await key("Home");
  await key("ArrowDown");
  assert.equal(await page.evaluate(()=>document.activeElement.title), "鲸栈/account");
  await key("Enter");
  await popup.waitFor({state:"hidden"});
  assert.deepEqual(await page.evaluate(()=>fixture.picks),[["a","鲸栈/account","Shared"]]);
  await page.locator(effort).click();
  await popup.waitFor();
  assert.equal(await page.locator(options).count(), 5);
  await popup.locator(".modelsw__model").filter({hasText:/^low$/}).click();
  assert.deepEqual(await page.evaluate(()=>fixture.picks.at(-1)),["a","low"]);
  await page.evaluate(()=>{ fixture.running = true; fixture.render(); });
  await page.waitForFunction(s=>document.querySelector(s).disabled,effort);
  await page.evaluate(()=>{ fixture.running = false; fixture.render(); });
}

async function races(page) {
  await page.evaluate(()=>{ fixture.defer = true; });
  await page.locator(model).click();
  await page.waitForFunction(()=>fixture.pending.length > 0);
  await page.evaluate(()=>{ fixture.defer=false; fixture.tab="b"; fixture.rows=[{ref:"second/new",provider:"second",model:"new"}]; fixture.render(); });
  await page.waitForFunction(()=>fixture.reads.includes("b"));
  await page.evaluate(()=>fixture.pending.splice(0).forEach(done=>done([{ref:"stale/old",provider:"stale",model:"old"}])));
  await page.locator(model).click();
  await page.locator(panel).waitFor();
  assert.deepEqual(await page.locator(options).evaluateAll(rows=>rows.map(row=>row.title)),["second/new"]);
  await page.locator(options).click();
  assert.deepEqual(await page.evaluate(()=>fixture.picks.at(-1).slice(0,2)),["b","second/new"]);
}

async function test() {
  const { script, styles } = await bundle();
  const browser = await chromium.launch({
    headless: true, channel: process.platform === "win32" ? "msedge" : undefined,
    args: ["--disable-gpu", "--disable-background-networking", "--disable-sync", "--no-first-run",
      "--host-resolver-rules=MAP * ~NOTFOUND"],
  });
  try {
    for (const [style, locale, width, height, scale] of [
      ["classic", "zh-CN", 340, 360, 2], ["modern", "en", 410, 350, 1.25],
      ["modern", "zh-CN", 1080, 720, 1], ["classic", "en", 320, 420, 1.5],
    ]) {
      const context = await browser.newContext({ viewport: { width, height }, locale,
        deviceScaleFactor: scale, offline: true, reducedMotion: scale === 2 ? "reduce" : "no-preference" });
      const page = await context.newPage();
      page.setDefaultTimeout(3500);
      const issues = [];
      page.on("pageerror", e => issues.push(e.message));
      page.on("console", m => { if (m.type() === "error") issues.push(m.text()); });
      await page.route("**/*", route => { issues.push("network request"); return route.abort(); });
      await page.setContent('<!doctype html><html data-theme-style="graphite" data-theme="' +
        (style === "classic" ? "dark" : "light") + '" data-text-size="' + (scale === 1 ? "normal" : "xlarge") +
        '" data-ui-style="' + style + '"><body><div id="root"></div></body></html>');
      await page.addStyleTag({ content: styles });
      await page.addScriptTag({ content: script });
      await page.evaluate(modern => { fixture.modern = modern; fixture.render(); }, style === "modern");
      try {
        await interaction(page, locale === "zh-CN");
        await races(page);
        assert.deepEqual(issues, []);
        console.log("PASS", style, locale, width, height, scale);
      } catch (err) {
        console.error(style, locale, issues, await page.evaluate(() => ({
          focus: document.activeElement.className, id: document.activeElement.id,
          menu: document.querySelector(".modelsw__menu--portal")?.dataset, calls: fixture.reads,
          focusHistory: fixture.focusHistory.slice(-8), pageFocus: document.hasFocus(),
          input: document.querySelector(".modelsw__menu--portal input")?.getBoundingClientRect().toJSON(),
          inert: !!document.querySelector(".modelsw__menu--portal [inert]"),
        })));
        throw err;
      } finally {
        await context.close();
      }
    }
  } finally {
    await browser.close();
  }
}

test().catch(error => { console.error(error); process.exitCode = 1; });
