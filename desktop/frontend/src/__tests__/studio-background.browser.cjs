// node src/__tests__/studio-background.browser.cjs [Playwright module path]
// Real controller, rAF batching, transcript and jobs dialog. In-memory Wails fixture only.
const assert = require("node:assert/strict");
const path = require("node:path");
const { build } = require("esbuild");
const { chromium } = require(process.argv[2] || "playwright");
const root = path.resolve(__dirname, "../..");

const bridge = `
  const f = window.f = {
    active: "a", tabs: [{id:"a",title:"First"}, {id:"b",title:"Second"}],
    history: [], statuses: {}, submits: [], opened: [], unexpected: [], timeoutReads: 0,
    emit(kind, turnId, fields = {}) {
      const tabId = "a";
      if (kind === "turn_started" || kind === "turn_done") {
        f.statuses[tabId] = {running: kind === "turn_started", turnId, outcome: fields.outcome};
      }
      f.event({kind, tabId, turnId, ...fields});
    },
  };
  const methods = {
    GetWelcomeSuggestions: async () => [],
    ListTabs: async () => f.tabs.map(tab => ({ ...tab, active: f.active === tab.id, ready:true, running:false,
      ...(tab.id === "a" && f.staleList ? {running:true, turnId:"missed"} : f.statuses[tab.id]) })),
    MetaForTab: async id => ({label:id, ready:true}),
    HistoryForTab: async id => {
      if (id !== "a") return [];
      if (!f.holdHistory) return f.history;
      return new Promise(resolve => {
        f.releaseHistory = () => { f.holdHistory = false; resolve([{role:"user", content:"Stale snapshot"}]); };
      });
    },
    TurnStatusForTab: async id => f.statuses[id] || {running:false},
    SubmitToTab: async (tab, input) => { f.submits.push([tab, input]); },
    ReplayPendingPrompts: async () => {},
    CheckpointsForTab: async () => [], JobsForTab: async () => [],
    ContextUsageForTab: async () => ({}), BalanceForTab: async () => ({}), EffortForTab: async () => ({}),
    StudioBackgroundTimeout: async () => { f.timeoutReads++; return 7200; },
    StudioJobsForTab: async id => id === "a" ? [{id:"sample", label:"Example task", status:"running", startedAt:1}] : [],
  };
  export const app = new Proxy(methods, {get(target, name) {
    if (name in target) return target[name];
    f.unexpected.push(name); throw new Error("Unexpected method: " + name);
  }});
  window.go = { main: { App: app } };
  window.runtime = { EventsOn: () => () => {} };
  export const activateDesktopTab = async id => { f.active = id; };
  export const onEvent = cb => { f.event = cb; return () => {}; };
  export const onReady = () => () => {};
  export const onWelcomeSuggestions = () => () => {};
  export const onRuntimeSwitchProgress = () => () => {};
  export const openExternal = () => { throw new Error("Unexpected navigation"); };
  export const replyToApproval = () => { throw new Error("Unexpected approval"); };
`;

const fixture = `
  import {createRoot} from "react-dom/client";
  import {Transcript} from "./src/components/Transcript";
  import {StudioJobs} from "./src/components/StudioJobs";
  import {useController} from "./src/lib/useController";
  import {LocaleProvider} from "./src/lib/i18n";
  import {ToastProvider} from "./src/lib/toast";
  import "./src/styles.css";
  function Harness() {
    const c = useController(), f = window.f;
    f.c = c;
    return <>
      <nav style={{width:220}}><StudioJobs tabs={f.tabs} activeTabId={c.activeTabId} onActivateTab={c.switchTab}
        onOpenChange={value => f.opened.push(value)}/></nav>
      <Transcript key={c.activeTabId} items={c.state.items} running={c.state.running} live={c.state.live}
        jobs={c.state.jobs} processDisplayMode="compact"/>
    </>;
  }
  createRoot(document.getElementById("root")).render(<LocaleProvider><ToastProvider><Harness/></ToastProvider></LocaleProvider>);
`;

async function main() {
  const {outputFiles} = await build({
    absWorkingDir: root, stdin: {contents:fixture, loader:"tsx", resolveDir:root},
    outfile:"fixture.js", bundle:true, write:false, jsx:"automatic", define:{"import.meta.env":JSON.stringify({DEV:false})},
    plugins:[{name:"offline", setup(builder) {
      builder.onResolve({filter:/(^|\/)bridge$/}, () => ({path:"bridge", namespace:"fixture"}));
      builder.onResolve({filter:/katex\.min\.css$|\.(png|svg|jpg)$/}, () => ({path:"unused", namespace:"fixture"}));
      builder.onLoad({filter:/.*/, namespace:"fixture"}, args => ({
        contents: args.path === "bridge" ? bridge : 'export default "";',
      }));
    }}],
  });
  const browser = await chromium.launch({headless:true, channel:"msedge",
    args:["--disable-gpu", "--disable-webgl", "--disable-background-networking", "--disable-sync"]});
  try {
    for (const [locale, width] of [["zh-CN",390], ["en-US",1120]]) {
      const page = await browser.newPage({locale, viewport:{width,height:760}, serviceWorkers:"block", offline:true});
      const errors = [];
      page.setDefaultTimeout(4000);
      page.on("pageerror", error => { errors.push(error.message); console.error(error.message); });
      await page.route("**/*", route => { errors.push("Unexpected network"); return route.abort(); });
      await page.setContent('<!doctype html><html data-ui-style="modern" data-theme-style="slate"><body>' +
        '<div id="root" style="display:flex;flex-direction:column;height:100vh"></div></body></html>');
      for (const asset of outputFiles) {
        if (asset.path.endsWith(".css")) await page.addStyleTag({content:asset.text});
        else await page.addScriptTag({content:asset.text});
      }
      await page.waitForFunction(() => window.f?.c?.state.meta?.ready && !f.c.state.loading);
      await exercise(page, locale === "zh-CN");
      assert.deepEqual(await page.evaluate(() => f.unexpected), []);
      assert.deepEqual(errors, []);
      await page.close();
    }
    console.log("PASS background handoff, jobs shortcut, cross-tab stream, independent receipts and inert replay");
  } finally {
    await browser.close();
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });

async function exercise(page, zh) {
  const handoff = page.locator('[data-outcome="background"]');
  const ready = zh ? "可以继续输入" : "You can send another message.";
  const label = zh ? "任务已转入后台" : "Moved to the background";
  const shortcut = page.getByRole("button", {name: zh ? "查看后台任务" : "View background jobs"});
  const userRows = page.locator(".timeline-entry--user");
  await page.evaluate(async () => {
    await f.c.send("Synthetic question");
    f.emit("turn_started", "original");
    f.emit("message", "original", {messageId:"progress", text:"Launching test"});
    const tool = {id:"call", name:"task", args:"{}", readOnly:false};
    f.emit("tool_dispatch", "original", {tool});
    f.emit("tool_result", "original", {tool:{...tool, output:"started"}});
    f.emit("turn_done", "original", {outcome:"background", turnTokens:42});
  });
  await shortcut.waitFor();
  assert.equal(await page.evaluate(() => f.c.state.running), false);
  assert.ok((await handoff.innerText()).includes(ready));
  assert.ok((await handoff.innerText()).includes(label));
  assert.ok((await handoff.innerText()).includes("42"));
  assert.equal(await handoff.evaluate(el => el.scrollWidth <= el.clientWidth + 1), true);
  assert.equal(await page.locator(".timeline-entry--actions").count(), 0);
  assert.equal(await page.locator(".timeline-entry--completed").count(), 0);
  if (process.argv[3] === "--preview") {
    console.log("image:" + (await page.screenshot({type:"jpeg", quality:85})).toString("base64"));
  }
  assert.equal(await page.evaluate(() => f.timeoutReads), 0);
  await shortcut.click();
  await page.getByRole("dialog").getByText("Example task").waitFor();
  await page.keyboard.press("Escape");
  await page.getByRole("dialog").waitFor({state:"hidden"});
  assert.deepEqual(await page.evaluate(() => f.opened), [true, false]);
  assert.equal(await page.evaluate(() => f.timeoutReads), 1);
  await page.evaluate(() => { f.holdHistory = true; f.load = f.c.syncActiveTab(); });
  await page.waitForFunction(() => !!f.releaseHistory);
  await page.evaluate(() => f.c.switchTab("b"));
  await page.waitForFunction(() => f.c.activeTabId === "b" && !f.c.state.loading);
  await page.evaluate(() => {
    f.emit("turn_started", "resume");
    f.emit("reasoning", "resume", {messageId:"answer", itemId:"thought", reasoning:"Synthetic reasoning"});
    f.emit("text", "resume", {messageId:"answer", itemId:"part", text:"Live "});
    f.emit("text", "resume", {messageId:"answer", itemId:"part", text:"fragment"});
  });
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  assert.equal(await page.locator(".timeline-entry--assistant").count(), 0);
  await page.evaluate(async () => { f.releaseHistory(); await f.load; });
  await page.evaluate(() => f.c.switchTab("a"));
  await page.getByText("Live fragment", {exact:true}).waitFor();
  assert.equal(await page.getByText("Stale snapshot").count(), 0);
  assert.equal(await page.evaluate(() => f.c.state.currentTurnId), "resume");
  assert.equal(await page.evaluate(() => f.c.state.running), true);
  assert.equal(await shortcut.count(), 0);
  assert.equal(await userRows.count(), 1);
  assert.equal(await userRows.getAttribute("data-sent"), null);
  assert.equal(await page.locator(".timeline-entry--process .process-activity-label").count(), 0);
  await page.evaluate(() => {
    f.emit("message", "resume", {messageId:"answer", itemId:"part", text:"Finished reply"});
    f.emit("answer_committed", "resume", {finalMessageId:"answer"});
    f.emit("turn_done", "resume", {outcome:"success", finalMessageId:"answer", turnTokens:91});
  });
  await page.getByText("Finished reply", {exact:true}).waitFor();
  assert.equal(await handoff.count(), 1);
  assert.equal(await shortcut.count(), 0);
  assert.equal(await userRows.count(), 1);
  assert.equal(await page.locator(".timeline-entry--actions").count(), 1);
  assert.deepEqual(await page.locator(".turn-stats-row").evaluateAll(rows => rows.map(row => /42/.test(row.innerText) ? 42 : /91/.test(row.innerText) ? 91 : 0)), [42,91]);

  await page.evaluate(() => {
    f.history = [
      {role:"user", turnId:"a1", content:"Replay only"},
      {role:"turn_stats", turnId:"a1", content:"", outcome:"background", tokens:10},
      {role:"turn_stats", turnId:"a2", content:"", outcome:"background", tokens:20},
      {role:"assistant", turnId:"a3", content:"Historical answer", messageId:"final", final:true},
      {role:"turn_stats", turnId:"a3", content:"", outcome:"success", finalMessageId:"final", tokens:30},
    ];
    f.emit("session_updated");
  });
  await page.getByText("Historical answer", {exact:true}).waitFor();
  assert.equal(await handoff.count(), 2);
  assert.equal(await page.locator(".turn-stats-row").count(), 3);
  assert.equal(await shortcut.count(), 0);
  assert.equal((await page.locator(".transcript").innerText()).includes(ready), false);
  assert.equal(await userRows.count(), 1);
  assert.equal(await page.evaluate(() => f.c.state.running), false);
  assert.deepEqual(await page.evaluate(() => f.submits), [["a","Synthetic question"]]);

  // A tab switch may first discover a missed TurnDone from ListTabs.
  await page.evaluate(async () => {
    f.emit("external_user", "missed", {text:"External question"});
    f.emit("turn_started", "missed");
    await f.c.switchTab("b");
    f.statuses.a = {running:false, turnId:"missed", outcome:"background"};
    await f.c.switchTab("a");
  });
  await shortcut.waitFor();
  assert.equal(await page.evaluate(() => f.c.state.running), false);
  assert.equal(await handoff.count(), 3);
  await page.evaluate(() => f.emit("turn_done", "missed", {outcome:"background", turnTokens:77}));
  await handoff.last().getByText(/77/).waitFor();
  assert.equal(await handoff.count(), 3);
  await page.evaluate(async () => {
    await f.c.switchTab("b");
    f.staleList = true;
    await f.c.switchTab("a");
    f.staleList = false;
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  });
  assert.equal(await page.evaluate(() => f.c.state.running), false, "a stale ListTabs cannot relock the released input");
}
