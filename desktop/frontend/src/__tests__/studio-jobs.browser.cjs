// node src/__tests__/studio-jobs.browser.cjs [Playwright module path]
// In-memory component fixture only. No desktop process, user profile or HTTP server.
const assert = require("node:assert/strict");
const path = require("node:path");
const { build } = require("esbuild");
const { chromium } = require(process.argv[2] || "playwright");
const root = path.resolve(__dirname, "../..");

const fixture = `
  import { createRoot } from "react-dom/client";
  import { StudioJobs } from "./src/components/StudioJobs";
  import { LocaleProvider } from "./src/lib/i18n";
  import { applyUIStyle } from "./src/lib/uiStyle";
  import "./src/styles.css";

  applyUIStyle(document.documentElement.dataset.uiStyle, { persist: false });
  const root = createRoot(document.getElementById("root"));
  const job = {
    id: "job-1", status: "running", kind: "test", label: "Build local index", startedAt: 1700000000000,
    finishedAt: 0, autoResume: true, truncated: false,
  };
  const f = window.f = {
    active: "a", collapsed: false, opens: [], calls: [], jumps: [], listeners: new Set(),
    limit: 7200, limitCalls: [],
    tabs: [{ id: "a", title: "Design review" }, { id: "b", title: "Release checks" }],
    jobs: { a: [{ ...job }], b: [
      { ...job, label: "Verify fixtures" },
      { ...job, id: "job-2", status: "failed", label: "Compile example", autoResume: false, exitCode: 7 },
      { ...job, id: "job-3", status: "timed_out", label: "Local test", autoResume: false, truncated: true },
    ] },
    emit: tabId => f.listeners.forEach(cb => cb({ tabId })),
    render: () => root.render(<LocaleProvider><nav style={{ width: f.collapsed ? 40 : 220 }}>
      <button className="open-background" onClick={() => dispatchEvent(new CustomEvent("orca:open-jobs"))}>Jobs</button>
      <StudioJobs tabs={f.tabs.map(tab => ({...tab}))} activeTabId={f.active}
        onActivateTab={id => f.jumps.push(id)} onOpenChange={value => f.opens.push(value)} />
    </nav></LocaleProvider>),
    unmount: () => root.unmount(),
  };
  window.runtime = { EventsOn(name, cb) {
    if (name !== "studio:jobs-changed") throw new Error("Unexpected channel");
    f.listeners.add(cb);
    return () => f.listeners.delete(cb);
  } };
  window.go = { main: { App: {
    async StudioBackgroundTimeout() {
      f.limitCalls.push("read");
      const value = f.limit;
      if (f.holdRead) await new Promise(resolve => f.finishRead = resolve);
      return value;
    },
    async SetStudioBackgroundTimeout(seconds) {
      f.limitCalls.push(seconds);
      if (f.holdWrite) await new Promise(resolve => f.finishWrite = resolve);
      if (f.failWrite) throw new Error("synthetic write error");
      f.limit = seconds;
    },
    async StudioJobsForTab(id) {
      f.calls.push(["list", id]);
      if (f.fail === id) throw new Error("synthetic internal error");
      return structuredClone(f.jobs[id]);
    },
    async StudioJobOutput(id, jobId) {
      f.calls.push(["preview", id, jobId]);
      if (f.outputError) throw "background job conversation unavailable";
      if (id === "a") await new Promise(resolve => f.finishPreview = resolve);
      return { output: id + ": <img src=x onerror=alert(1)> " + "x".repeat(125),
        status: "running", truncated: true };
    },
    async StopStudioJob(id, jobId) {
      f.calls.push(["stop", id, jobId]);
      await new Promise(resolve => f.finishStop = resolve);
      f.jobs[id][0].status = "killed";
      f.emit(id);
    },
    async DisableStudioJobResume(id, jobId) {
      f.calls.push(["disable", id, jobId]);
      f.jobs[id].forEach(job => { job.autoResume = false; });
      f.emit(id);
    },
  } } };
  f.render();
`;

async function run() {
  const { outputFiles } = await build({
    stdin: { contents: fixture, loader: "tsx", resolveDir: root },
    absWorkingDir: root, bundle: true, write: false, outfile: "fixture.js", jsx: "automatic",
    define: { "import.meta.env": JSON.stringify({ DEV: false }) },
  });
  const browser = await chromium.launch({
    headless: true, channel: "msedge",
    args: ["--disable-gpu", "--disable-webgl", "--disable-background-networking", "--disable-sync"],
  });
  const errors = [];
  try {
    for (const [locale, style, width] of [["en-US", "modern", 1180], ["zh-CN", "classic", 390]]) {
      const page = await browser.newPage({ locale, viewport: { width, height: 780 }, serviceWorkers: "block", offline: true });
      page.setDefaultTimeout(3500);
      page.on("pageerror", e => errors.push(e.message));
      await page.route("**/*", route => { errors.push("Unexpected network request"); return route.abort(); });
      await page.setContent('<!doctype html><html data-ui-style="' + style +
        '" data-theme="light"><body><div id="root"></div></body></html>');
      for (const asset of outputFiles) {
        if (asset.path.endsWith(".css")) await page.addStyleTag({ content: asset.text });
        else await page.addScriptTag({ content: asset.text });
      }
      await exercise(page, locale);
      await page.close();
    }
    assert.deepEqual(errors, []);
    console.log("StudioJobs browser: OK");
  } finally {
    await browser.close();
  }
}

run().catch(error => { console.error(error); process.exitCode = 1; });

async function exercise(page, locale) {
  const zh = locale === "zh-CN";
  const trigger = page.locator("button.open-background");
  const dialog = page.getByRole("dialog");
  const a = dialog.getByRole("region", { name: "Design review" });
  const b = dialog.getByRole("region", { name: "Release checks" });
  const button = (parent, name) => parent.getByRole("button", { name, exact: true });
  const open = async () => {
    await trigger.click();
    await dialog.waitFor();
    await dialog.locator('.studio-jobs__body[aria-busy="false"]').waitFor();
    assert.equal(await dialog.count(), 1);
  };
  await page.waitForFunction(() => f.calls.length === 2);
  await page.evaluate(() => { f.emit("b"); f.emit("unknown"); f.render(); });
  await page.waitForFunction(() => f.calls.length >= 3);
  assert.deepEqual(await page.evaluate(() => f.calls), [["list", "a"], ["list", "b"], ["list", "b"]]);
  assert.deepEqual(await page.evaluate(() => f.limitCalls), []);
  await trigger.focus();
  await page.keyboard.press("Enter");
  await b.waitFor();
  assert.deepEqual(await dialog.evaluate(el => {
    const panel = getComputedStyle(el);
    const picker = getComputedStyle(el.querySelector(".studio-jobs__limit select"));
    return [document.documentElement.dataset.uiStyle, picker.color === panel.color,
      picker.backgroundColor === panel.backgroundColor];
  }), [zh ? "classic" : "modern", true, true]);
  assert.equal(await dialog.evaluate(el => el.matches(":modal") && el.contains(document.activeElement)), true);
  await page.keyboard.press("Tab");
  assert.ok(await dialog.evaluate(el => el.contains(document.activeElement)));
  await dialog.getByRole("button").last().focus();
  await page.keyboard.press("Tab");
  assert.ok(await dialog.evaluate(el => el.contains(document.activeElement)), "Tab stays inside the dialog");
  await page.keyboard.press("Shift+Tab");
  assert.ok(await dialog.evaluate(el => el.contains(document.activeElement)), "Shift+Tab stays inside the dialog");
  await page.evaluate(() => { f.active = "b"; f.render(); });
  await b.getByText(zh ? "当前会话" : "Current conversation").waitFor();
  assert.deepEqual(await page.evaluate(() => f.limitCalls), ["read"]);
  assert.deepEqual(await page.evaluate(() => f.opens), [true]);
  assert.equal(await page.evaluate(() => f.calls.some(([kind]) => kind === "preview")), false);
  await b.getByText(zh ? "失败" : "Failed", { exact: true }).waitFor();
  await b.getByText(zh ? "已超时" : "Timed out", { exact: true }).waitFor();
  await b.getByText(zh ? "退出码 7" : "Exit code 7").waitFor();
  const output = zh ? "查看输出" : "View output";
  await button(a, output).click();
  await a.getByText(zh ? "正在读取输出…" : "Loading output…").waitFor();
  await button(b, output).first().click();
  await b.locator("pre").waitFor();
  await page.evaluate(() => f.finishPreview());
  assert.match(await dialog.locator("pre").textContent(), /^b: <img src=x/);
  assert.equal(await dialog.locator("img").count(), 0);
  await b.locator("li").first().getByText(zh ? "输出已截断" : "Output truncated").waitFor();
  await checkLayout(page);
  // Synthetic paper and cool palettes exercise the body portal on a live token change.
  const colors = await dialog.evaluate((panel, paper) => {
    const style = document.documentElement.style;
    style.setProperty("--bg-elev", paper ? "#fffdf7" : "#ffffff");
    style.setProperty("--bg-soft", paper ? "#f5f1e7" : "#f4f7f8");
    style.setProperty("--fg", paper ? "#342d25" : "#202428");
    style.setProperty("--accent", paper ? "#985739" : "#126b9a");
    return [getComputedStyle(panel).backgroundColor, getComputedStyle(panel.querySelector(".studio-jobs__heading")).backgroundColor,
      getComputedStyle(panel.querySelector('[data-status="running"]')).color];
  }, zh);
  assert.deepEqual(colors, zh
    ? ["rgb(255, 253, 247)", "rgb(245, 241, 231)", "rgb(152, 87, 57)"]
    : ["rgb(255, 255, 255)", "rgb(244, 247, 248)", "rgb(18, 107, 154)"]);
  if (process.argv[3] === "--preview") {
    const image = await page.screenshot({ type: "jpeg", quality: 85, animations: "disabled" });
    console.log("image:" + image.toString("base64"));
  }
  await page.setViewportSize({ width: 390, height: 630 });
  await checkLayout(page);
  await page.evaluate(() => {
    f.jobs.a[0].label = "task".repeat(65);
    f.emit("a");
  });
  await a.getByText("task".repeat(65)).waitFor();
  await checkLayout(page);
  const previews = () => page.evaluate(() => f.calls.filter(([name]) => name === "preview").length);
  const seen = await previews();
  await page.evaluate(() => { f.tabs.pop(); f.render(); });
  await b.waitFor({ state: "detached" });
  await page.evaluate(() => { f.tabs.push({ id: "b", title: "Release checks" }); f.render(); });
  await b.waitFor();
  assert.equal(await previews(), seen, "a reopened tab cannot inherit a previous output selection");
  assert.equal(await dialog.locator("pre").count(), 0);
  await page.keyboard.press("Escape");
  await dialog.waitFor({ state: "hidden" });
  assert.equal(await trigger.evaluate(el => el === document.activeElement), true);
  assert.deepEqual(await page.evaluate(() => f.opens), [true, false]);
  await open();
  await button(b, zh ? "仅取消自动继续" : "Cancel auto-resume only").click();
  const stop = button(b, zh ? "停止任务" : "Stop job");
  await stop.focus();
  await page.keyboard.press("Enter");
  await b.getByText(zh ? "正在停止…" : "Stopping…").waitFor();
  assert.ok(await dialog.evaluate(el => el.contains(document.activeElement)), "a pending action retains modal focus");
  assert.deepEqual(await page.evaluate(() => f.calls.filter(([name]) => ["stop", "disable"].includes(name))),
    [["disable", "b", "job-1"], ["stop", "b", "job-1"]]);
  await page.evaluate(() => { f.active = "a"; f.render(); f.finishStop(); });
  await b.getByText(zh ? "已停止" : "Stopped").waitFor();
  assert.ok(await dialog.evaluate(el => el.contains(document.activeElement)), "a removed action retains modal focus");
  await b.getByRole("button", { name: /Release checks/ }).click();
  await dialog.waitFor({ state: "hidden" });
  assert.deepEqual(await page.evaluate(() => f.jumps), ["b"]);
  assert.deepEqual(await page.evaluate(() => f.opens), [true, false, true, false]);

  await page.evaluate(() => {
    f.fail = "a"; f.emit("a");
    f.outputError = true; f.collapsed = false; f.render();
  });
  await open();
  assert.equal(await dialog.locator('[data-status="running"]').count(), 0);
  await a.getByText(zh ? "无法读取任务列表" : "Could not load jobs").waitFor();
  assert.ok(!(await dialog.textContent()).includes("synthetic internal error"));
  await button(b, output).first().click();
  await b.getByText(zh ? "任务已结束或来源会话已失效" : "Job finished or conversation no longer available").waitFor();
  await page.evaluate(() => { f.fail = ""; f.jobs.a = []; f.jobs.b = []; });
  await button(dialog, zh ? "刷新任务" : "Refresh jobs").click();
  await dialog.getByText(zh ? "暂无后台任务" : "No background jobs").waitFor();
  await button(dialog, zh ? "关闭" : "Close").click();
  await dialog.waitFor({ state: "hidden" });
  await open();
  await page.mouse.click(2, 2);
  await dialog.waitFor({ state: "hidden" });
  await open();
  await dialog.evaluate(panel => panel.close());
  await page.locator("dialog").waitFor({ state: "detached" });
  assert.deepEqual(await page.evaluate(() => f.opens.slice(-2)), [true, false]);
  await open();
  assert.equal(await page.evaluate(() => f.listeners.size), 1);
  assert.deepEqual(await page.evaluate(() => f.opens), [...Array.from({length: 5}, () => [true, false]).flat(), true]);
  await checkTimeLimit(page, zh, dialog, open);
  await page.evaluate(() => f.unmount());
  assert.equal(await page.evaluate(() => f.listeners.size), 0);
  assert.deepEqual(await page.evaluate(() => f.opens.slice(-2)), [true, false]);
}

async function checkTimeLimit(page, zh, dialog, open) {
  const picker = dialog.getByRole("combobox", { name: zh ? "新命令时限" : "New command time limit", exact: true });
  const ready = value => page.waitForFunction(seconds => {
    const select = document.querySelector(".studio-jobs__limit select");
    return select?.value === String(seconds) && select.getAttribute("aria-disabled") === "false";
  }, value);
  const close = async () => {
    await page.keyboard.press("Escape");
    await dialog.waitFor({ state: "detached" });
  };
  const calls = () => page.evaluate(() => f.limitCalls);
  await ready(7200);
  assert.deepEqual(await picker.evaluate(el => Array.from(el.options, o => Number(o.value))),
    [900, 1800, 3600, 7200, 14400, 28800, 86400]);
  assert.match(await picker.locator("option:checked").textContent(), zh ? /默认/ : /default/);
  await page.setViewportSize({ width: 320, height: 480 });
  await checkLayout(page);
  await page.evaluate(() => { f.limitCalls = []; f.calls = []; });
  await picker.focus();
  await page.keyboard.press("Tab");
  assert.ok(await dialog.evaluate(el => el.querySelector("button") === document.activeElement));
  await page.keyboard.press("Shift+Tab");
  assert.ok(await picker.evaluate(el => el === document.activeElement));
  await page.keyboard.press("ArrowDown");
  await ready(14400);
  assert.ok(await picker.evaluate(el => el === document.activeElement));
  await page.evaluate(() => { f.failWrite = true; });
  await picker.selectOption("1800");
  await dialog.getByText(zh ? "未能保存时限" : "Could not save time limit").waitFor();
  await ready(14400);
  await checkLayout(page);
  assert.deepEqual(await calls(), [14400, 1800]);
  assert.deepEqual(await page.evaluate(() => f.calls), [], "a setting change must not refresh or operate on jobs");
  await close();

  await page.evaluate(() => { f.holdRead = true; f.failWrite = false; });
  await open();
  await page.waitForFunction(() => !!f.finishRead);
  assert.ok(await picker.isDisabled());
  assert.equal(await picker.inputValue(), "");
  await picker.evaluate(el => { el.value = "7200"; el.dispatchEvent(new Event("change", { bubbles: true })); });
  assert.deepEqual(await calls(), [14400, 1800, "read"]);
  await close();
  await page.evaluate(() => { f.holdRead = false; f.limit = 86399; });
  await open();
  await ready(86399);
  await page.evaluate(() => { f.finishRead(); f.render(); });
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  assert.equal(await picker.inputValue(), "86399");
  assert.match(await picker.locator("option:checked").textContent(), zh ? /86399 秒/ : /86399 s/);
  await checkLayout(page);

  await page.evaluate(() => { f.limitCalls = []; f.holdWrite = true; });
  await picker.selectOption("900");
  await page.waitForFunction(() => !!f.finishWrite);
  assert.equal(await picker.inputValue(), "86399");
  assert.ok(await picker.isDisabled());
  await close();
  await open();
  assert.ok(await picker.isDisabled());
  assert.deepEqual(await calls(), [900]);
  await page.evaluate(() => f.finishWrite());
  await ready(900);
  assert.deepEqual(await calls(), [900, "read"]);
  await close();

  await page.evaluate(() => { f.limit = 0; });
  await open();
  await dialog.getByText(zh ? "无法读取时限" : "Could not load time limit", { exact: false }).waitFor();
  assert.ok(await picker.isDisabled());
  assert.equal(await picker.inputValue(), "");
  await checkLayout(page);
  await page.evaluate(() => { f.limit = 1; });
  await dialog.getByRole("button", { name: zh ? "重试" : "Retry" }).press("Enter");
  await ready(1);
  assert.ok(await picker.evaluate(el => el === document.activeElement), "keyboard retry focuses the loaded value");
  assert.deepEqual(await calls(), [900, "read", "read", "read"]);
  await close();
  await page.evaluate(() => { f.limit = 86401; });
  await open();
  await page.evaluate(() => { f.holdRead = true; f.finishRead = undefined; f.limit = 86400; });
  await dialog.getByRole("button", { name: zh ? "重试" : "Retry" }).press("Enter");
  await page.waitForFunction(() => !!f.finishRead);
  await page.keyboard.press("Tab");
  assert.ok(await dialog.evaluate(el => el.querySelector("button") === document.activeElement));
  await page.evaluate(() => f.finishRead());
  await ready(86400);
  assert.ok(await dialog.evaluate(el => el.querySelector("button") === document.activeElement), "retry does not steal focus");
}

async function checkLayout(page) {
  assert.deepEqual(await page.locator("dialog").evaluate(dialog => {
    const bounds = dialog.getBoundingClientRect();
    const bad = [];
    if (bounds.left < 0 || bounds.right > innerWidth || bounds.top < 0 || bounds.bottom > innerHeight) bad.push("viewport");
    for (const el of [dialog, ...dialog.querySelectorAll("div,header,section,li,pre,button,select,label")]) {
      if (el.scrollWidth > el.clientWidth + 1) bad.push(el.className || el.tagName);
    }
    return bad;
  }), []);
}
