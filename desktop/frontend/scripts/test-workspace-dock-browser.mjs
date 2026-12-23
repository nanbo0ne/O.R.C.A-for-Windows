// node scripts/test-workspace-dock-browser.mjs [playwright module path] [browser channel]
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import { build } from "esbuild";

const { chromium } = createRequire(import.meta.url)(process.argv[2] || "playwright");
const src = fileURLToPath(new URL("../src/", import.meta.url));
const css = readFileSync(new URL("../src/workspace.css", import.meta.url), "utf8");

// Bundle the dock, browser panel and toolbar. No application bootstrap,
// Wails bindings, browser profile data or network server are involved.
const bundle = await build({
  bundle: true, write: false, jsx: "automatic", tsconfigRaw: {},
  plugins: [{
    name: "synthetic-dock",
    setup(builder) {
      builder.onResolve({ filter: /\/(bridge|i18n|SideChatPanel|AccountCapsule|Tooltip|betaBridge|runtime)$/ }, ({ path }) => ({ path, namespace: "mock" }));
      builder.onLoad({ filter: /.*/, namespace: "mock" }, () => ({ loader: "jsx", resolveDir: src, contents: `
        export const useT = () => (key, args) => args?.name || key;
        export const UNKNOWN_ACCOUNT_SUMMARY = {};
        export const Tooltip = ({ children }) => children;
        export const AccountCapsule = () => <div className="account-capsule-wrap"><button className="account-capsule"><span className="account-capsule__label">Synthetic</span></button></div>;
        export const Quit = () => { throw Error("Unexpected native command"); };
        export const WindowMinimise = Quit, WindowToggleMaximise = Quit;
        export const SideChatPanel = () => null;
        export const app = {
          GetBrowserState: async owner => window.read(owner),
          BrowserCommand: (...args) => window.command(...args),
        };
        export const waitForDesktopTab = async () => { window.waiting = true; return window.activation; };
        export const setBrowserViewport = async (owner, v) => { window.views.push([owner, v.visible]); };
        export const onBrowserChanged = () => () => {};
        export const onBrowserStateChanged = fn => { window.changed = fn; return () => {}; };
        export const openExternal = () => { throw Error("Unexpected external navigation"); };
      ` }));
    },
  }],
  stdin: { loader: "tsx", resolveDir: src, contents: `
    import { useState } from "react";
    import { createRoot } from "react-dom/client";
    import { AppChrome } from "./components/AppChrome";
    import { WorkspaceDock } from "./components/WorkspaceDock";
    const states = {};
    window.calls = [];
    window.views = [];
    window.read = owner => structuredClone(states[owner] ??= {
      supported: true, tabs: [], activeTabId: "", busy: false, downloads: [], uploads: []
    });
    window.command = async (owner, { op, tabId }) => {
      window.calls.push(owner + ":" + op);
      const state = states[owner];
      if (op === "new") {
        state.activeTabId = owner + window.calls.length;
        state.tabs.push({ id: state.activeTabId, title: state.activeTabId, url: "about:blank" });
      } else if (op === "select") state.activeTabId = tabId;
      else if (op === "close") {
        if (window.failClose) return { ...window.read(owner), error: "close failed" };
        state.tabs = state.tabs.filter(t => t.id !== tabId);
        if (tabId === state.activeTabId) state.activeTabId = state.tabs.at(-1)?.id || "";
      } else throw Error("Unexpected operation: " + op);
      state.pageReady = !!state.activeTabId;
      await window.hold;
      return window.read(owner);
    };
    function Fixture() {
      const [owner, switchTo] = useState("A");
      const [docks, setDocks] = useState({});
      const [snapshot, report] = useState();
      const update = patch => setDocks(all => ({ ...all, [owner]: { ...all[owner], ...patch } }));
      const { mode = "context", visible = true, tabs } = docks[owner] || {};
      const select = mode => update({ mode, visible: true });
      return <div className="app">
        <button id="switch" onClick={() => switchTo(owner === "A" ? "B" : "A")}>Switch</button>
        <input id="chat"/>
        {(!visible || mode !== "browser") && <button id="globe" className="modern-chrome__icon-button"
          data-browser-state={snapshot?.tabs.length ? "background" : "idle"} onClick={() => select("browser")}>Open</button>}
        <WorkspaceDock key={owner} ownerTabId={owner} visible={visible} mode={mode} tabs={tabs}
          onTabsChange={tabs => update({ tabs })} onSelect={select} onBrowserState={report}
          browserAvailable onCollapse={() => update({ visible: false })} onMaximize={() => {}}>
          <div id="mode">{mode}</div>
        </WorkspaceDock>
      </div>;
    }
    const root = createRoot(document.getElementById("root"));
    root.render(<Fixture/>);
    window.showToolbar = ({ style, activity }) => {
      document.documentElement.dataset.uiStyle = style;
      root.render(<div className="app app--windows"><div className="layout">
        <AppChrome uiStyle={style} platform="windows" browserPreviewChrome browserAvailable
          workspaceLabel="Project" sessionLabel="Session" modelLabel="Model" statusLights={[]}
          browserActivity={activity} onOpenBrowser={() => window.calls.push(style + ":" + activity)} />
      </div></div>);
    };
  ` },
});

const browser = await chromium.launch({
  channel: process.argv[3] || undefined, headless: true,
  args: ["--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND", "--no-proxy-server"],
});
const failures = [];
async function check(name, run) {
  const context = await browser.newContext({ offline: true, serviceWorkers: "block" });
  try {
    const page = await context.newPage();
    const errors = [];
    page.on("pageerror", e => errors.push(e.message));
    page.setDefaultTimeout(2500);
    await page.setContent('<!doctype html><html data-ui-style="modern"><body><div id="root"></div></body></html>');
    await page.addStyleTag({ content: css + ".browser-panel__viewport{height:180px}.workbench-dock{width:640px}" });
    await page.addScriptTag({ content: bundle.outputFiles[0].text });
    const click = selector => page.locator(selector).click();
    const mode = name => page.locator(".workbench-dock--" + name + ":visible").waitFor();
    const ready = () => page.locator('.browser-panel[data-native-visible="true"]:visible').waitFor();
    const calls = () => page.evaluate(() => window.calls);
    await mode("context");
    await run({ page, click, mode, ready, calls });
    assert.deepEqual(errors, []);
    console.log("PASS", name);
  } catch (e) {
    failures.push(name);
    console.error("FAIL", name, e.message);
  } finally {
    await context.close();
  }
}

const closeTab = ".dock-tab.is-selected .dock-icon";
const address = ".browser-panel__address input";
const defer = (page, key = "hold") => page.evaluate(key => {
  window[key] = new Promise(resolve => { window.release = resolve; });
}, key);
const release = page => page.evaluate(async () => {
  window.release();
  await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
});
const focused = page => page.evaluate(() => document.activeElement.id);
try {
  for (const shortcut of [false, true]) {
    const method = shortcut ? "Ctrl+W" : "mouse";
    const close = async (page, click) => {
      if (shortcut) await page.locator(address).press("Control+w");
      else await click(closeTab);
    };
    await check(method + " last page, explicit reopen", async ({ page, click, mode, ready, calls }) => {
      await click("#globe");
      await ready();
      await close(page, click);
      await mode("new");
      assert.deepEqual(await calls(), ["A:new", "A:close"]);
      await click("#globe");
      await mode("browser");
      await ready();
      assert.deepEqual(await calls(), ["A:new", "A:close", "A:new"]);
    });
    await check(method + " returns to open tool", async ({ page, click, mode, ready }) => {
      await click(".dock-add");
      await click(".dock-start__choices .lucide-files");
      await mode("files");
      await click("#globe");
      await ready();
      await close(page, click);
      await mode("files");
    });
  }
  await check("multiple pages, failed close and keyboard Delete", async ({ page, click, mode, ready, calls }) => {
    await click("#globe");
    await ready();
    await page.locator(address).press("Control+t");
    await page.getByRole("tab", { name: "A2" }).waitFor();
    await page.locator(address).press("Control+w");
    await page.getByRole("tab", { name: "A1", selected: true }).waitFor();
    await page.evaluate(() => { window.failClose = true; });
    await click(closeTab);
    await page.getByRole("alert").waitFor();
    await mode("browser");
    await page.evaluate(() => { window.failClose = false; });
    await page.getByRole("tab", { selected: true }).press("Delete");
    await mode("new");
    await click(".dock-start__choices .lucide-globe");
    await ready();
    assert.deepEqual(await calls(), ["A:new", "A:new", "A:close", "A:close", "A:close", "A:new"]);
  });
  await check("no background creation while waiting for native owner", async ({ page, click, ready, calls }) => {
    await defer(page, "activation");
    await click("#globe");
    await page.waitForFunction(() => window.waiting);
    await click('[aria-label="rightDock.toOverview"]');
    await click("#chat");
    await release(page);
    assert.deepEqual(await calls(), []);
    assert.equal(await focused(page), "chat");
    await click("#globe");
    await ready();
    assert.deepEqual(await calls(), ["A:new"]);
  });
  await check("old owner handoff cannot duplicate an explicitly opened page", async ({ page, click, ready, calls }) => {
    await defer(page, "activation");
    await click("#globe");
    await page.waitForFunction(() => window.waiting);
    await click(".dock-add");
    await click(".dock-start__choices .lucide-globe");
    await ready();
    await release(page);
    assert.deepEqual(await calls(), ["A:new"]);
  });
  await check("reopen while first creation is in flight does not replay it", async ({ page, click, ready, calls }) => {
    await defer(page);
    await click("#globe");
    await page.waitForFunction(() => window.calls.length === 1);
    await click('[aria-label="rightDock.close"]');
    await click("#globe");
    await release(page);
    await ready();
    assert.deepEqual(await calls(), ["A:new"]);
  });
  await check("late new page stays behind overview", async ({ page, click, mode, calls }) => {
    await defer(page);
    await click(".dock-add");
    await page.locator(".dock-start input:focus").waitFor();
    await click(".dock-start__choices .lucide-globe");
    await click('[aria-label="rightDock.toOverview"]');
    await click("#chat");
    await release(page);
    await page.locator('#globe[data-browser-state="background"]').waitFor();
    await mode("context");
    assert.equal(await focused(page), "chat");
    assert.equal(await page.evaluate(() => window.views.some(([, shown]) => shown)), false);
    assert.deepEqual(await calls(), ["A:new"]);
  });
  await check("late close cannot select a page in another owner", async ({ page, click, mode, ready, calls }) => {
    await click("#globe");
    await ready();
    await defer(page);
    await page.locator(address).press("Control+w");
    await click("#switch");
    await click("#chat");
    await release(page);
    await mode("context");
    assert.equal(await focused(page), "chat");
    assert.equal(await page.locator(".browser-panel").getAttribute("data-owner-tab-id"), "B");
    assert.deepEqual(await calls(), ["A:new", "A:close"]);
  });
  await check("a tool closed during a pending last close stays closed", async ({ page, click, mode, ready }) => {
    await click(".dock-add");
    await click(".dock-start__choices .lucide-files");
    await click("#globe");
    await ready();
    await defer(page);
    await click(closeTab);
    await click(".dock-tab:not(.is-selected) .dock-icon");
    await release(page);
    await mode("new");
    assert.equal(await page.getByRole("tab").count(), 1);
  });
  await check("collapse, overview and switching owners preserve one page", async ({ page, click, ready, calls }) => {
    await click("#globe");
    await ready();
    await click('[aria-label="rightDock.close"]');
    await click('#globe[data-browser-state="background"]');
    await ready();
    await click('[aria-label="rightDock.toOverview"]');
    await page.locator('#globe[data-browser-state="background"]').waitFor();
    await click("#switch");
    await page.locator('#globe[data-browser-state="idle"]').waitFor();
    await click("#switch");
    await page.locator('#globe[data-browser-state="background"]').waitFor();
    await click('[aria-label="dock.back"]');
    await ready();
    await page.getByRole("tab", { name: "A1", selected: true }).waitFor();
    assert.deepEqual(await calls(), ["A:new"]);
  });
  await check("modern and classic background markers and approval priority", async ({ page, calls }) => {
    const base = readFileSync(new URL("../src/styles.css", import.meta.url), "utf8");
    await page.addStyleTag({ content: base + "\n" + css });
    const opened = [];
    for (const style of ["modern", "classic"]) {
      for (const width of [1280, 960]) {
        await page.setViewportSize({ width, height: 720 });
        let idle;
        for (const activity of ["idle", "background", "attention"]) {
          const label = [style, width, activity].join(" ");
          await page.mouse.move(10, 300);
          await page.evaluate(args => window.showToolbar(args), { style, activity });
          const button = page.locator('.app-chrome button[data-browser-state="' + activity + '"]');
          const snapshot = await button.evaluate(async el => {
            await Promise.all(el.getAnimations().map(animation => animation.finished));
            const r = el.getBoundingClientRect();
            const bar = el.closest(".modern-chrome__workspace-row, .app-chrome").getBoundingClientRect();
            const inside = r.width >= 20 && r.height >= 20 &&
              r.left >= Math.max(0, bar.left) && r.top >= Math.max(0, bar.top) &&
              r.right <= Math.min(innerWidth, bar.right) && r.bottom <= Math.min(innerHeight, bar.bottom);
            const hits = [0.2, 0.5, 0.8].every(x => [0.2, 0.5, 0.8].every(y =>
              el.contains(document.elementFromPoint(r.left + x * r.width, r.top + y * r.height))));
            const dot = getComputedStyle(el, "::after");
            return { inside, hits, box: [r.x, r.y, r.width, r.height], fill: getComputedStyle(el).backgroundColor,
              dot: [dot.content, dot.backgroundColor, dot.width, dot.height, dot.pointerEvents] };
          });
          assert.ok(snapshot.inside && snapshot.hits, label + " " + JSON.stringify(snapshot));
          if (activity === "idle") idle = snapshot;
          assert.deepEqual(snapshot.box, idle.box, label);
          assert.equal(snapshot.fill, activity === "attention" ? "rgb(165, 83, 7)" : idle.fill, label);
          if (activity === "background") {
            assert.deepEqual(snapshot.dot, ['""', "rgb(32, 115, 223)", "6px", "6px", "none"], label);
            // Check actual paint within the icon, independent of its CSS positioning scheme.
            const blue = await page.evaluate(async bytes => {
              const img = await createImageBitmap(new Blob([Uint8Array.from(bytes)], { type: "image/png" }));
              const ctx = new OffscreenCanvas(img.width, img.height).getContext("2d");
              ctx.drawImage(img, 0, 0);
              const { data } = ctx.getImageData(Math.floor(img.width / 2), 0, Math.floor(img.width / 2), Math.floor(img.height / 2));
              let count = 0;
              for (let i = 0; i < data.length; i += 4) {
                // Classic composites the entire button at reduced opacity.
                const [r, g, b] = data.subarray(i, i + 3);
                if (b >= 180 && b - g >= 60 && g - r >= 45) count++;
              }
              return count;
            }, [...await button.screenshot()]);
            assert.ok(blue >= 12 && blue <= 36, label + " blue pixels: " + blue);
            await button.click({ position: { x: snapshot.box[2] - 6, y: 6 } });
          } else {
            assert.equal(snapshot.dot[0], "none", label);
            await button.click();
          }
          opened.push(style + ":" + activity);
          assert.deepEqual(await calls(), opened, label);
        }
      }
    }
  });
  await check("owner tools and overview return", async ({ page, click, mode, calls }) => {
    for (const icon of ["files", "git-branch"]) {
      await click(".dock-add");
      await click(".dock-start__choices .lucide-" + icon);
    }
    await click('[aria-label="rightDock.toOverview"]');
    await click("#switch");
    assert.equal(await page.locator('[aria-label="dock.back"]').count(), 0);
    await click("#switch");
    await click('[aria-label="dock.back"]');
    await mode("changed");
    assert.equal(await page.getByRole("tab").count(), 2);
    await click(closeTab);
    await mode("files");
    await click("#switch");
    await click("#switch");
    assert.equal(await page.getByRole("tab").count(), 1);
    await click(".dock-add");
    await click("#switch");
    await click("#switch");
    await mode("new");
    assert.equal(await focused(page), "switch");
    assert.deepEqual(await calls(), []);
  });
} finally {
  await browser.close();
}
assert.deepEqual(failures, []);
