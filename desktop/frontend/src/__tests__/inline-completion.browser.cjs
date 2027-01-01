// node src/__tests__/inline-completion.browser.cjs [Playwright module path]
// In-memory page, real Composer, synthetic input only. No HTTP server or Wails.
const assert = require("node:assert/strict");
const path = require("node:path");
const { build } = require("esbuild");
const { chromium } = require(process.argv[2] || "playwright");
const root = path.resolve(__dirname, "../..");

const fixture = `
  import {createRoot} from "react-dom/client";
  import {Composer} from "./src/components/Composer";
  import {LocaleProvider} from "./src/lib/i18n";
  import {ToastProvider} from "./src/lib/toast";
  import * as settings from "./src/lib/inlineCompletionSettings";
  import { initialState, reducer } from "./src/lib/useController";
  import "./src/styles.css";
  const root = createRoot(document.getElementById("root"));
  const noop = () => {};
  const f = window.fixture = { settings, sent: [], stops: 0, cycles: 0, options: {}, calls: [] };
  f.predictions = [];
  f.finish = (turnId, outcome) => {
    let state = reducer(initialState, { type: "user", text: "请检查改动" });
    for (const e of [
      {kind:"turn_started"}, {kind:"message", text:"发现三处问题", messageId:"final"},
      {kind:"turn_done", outcome, finalMessageId:"final"},
    ]) state = reducer(state, { type:"event", e:{...e, turnId} });
    f.render({completionContext:{...state,sessionEpoch:6}, predictionModel:"gateway/demo"});
  };
  f.send = async value => {
    if (f.reject) throw new Error("Synthetic rejection");
    f.sent.push(value);
  };
  f.render = (next = {}) => {
    Object.assign(f.options, next);
    document.documentElement.dataset.uiStyle = f.options.uiStyle || "modern";
    document.documentElement.dataset.theme = "light";
    document.documentElement.dataset.themeStyle = "light";
    root.render(<LocaleProvider><ToastProvider>
      <Composer tabId="synthetic" uiStyle="modern" running={false} collaborationMode="normal"
        toolApprovalMode="ask" askWorkflowEnabled={false} stepThinkingEnabled={false}
        promptMode="assistant" modelLabel="Synthetic" ready onSend={f.send}
        onCancel={() => { f.stops++; }} onCycleMode={() => f.cycles++}
        onSetMode={noop} onSetCollaborationMode={noop} onSetToolApprovalMode={noop}
        onSetAskWorkflow={noop} onSetStepThinking={noop} onSetPromptMode={noop}
        onToggleYoloApprovalMode={noop} onSetGoal={noop} onClearGoal={noop}
        onSwitchModel={noop} onSetEffort={noop} {...f.options}/>
    </ToastProvider></LocaleProvider>);
  };
  f.render();
`;

async function run() {
  const result = await build({
    stdin: { contents: fixture, loader: "tsx", resolveDir: root },
    absWorkingDir: root, bundle: true, write: false, outfile: "fixture.js", jsx: "automatic",
    plugins: [{ name: "offline", setup(b) {
      b.onResolve({ filter: /\/bridge$/ }, () => ({ path: "mock", namespace: "test" }));
      b.onLoad({ filter: /.*/, namespace: "test" }, () => ({ contents: `
        export const app = new Proxy({}, {get: (_, name) => async (...args) => {
          window.fixture.calls.push(name);
          if (name === "PredictNextPrompt") return new Promise(resolve => window.fixture.predictions.push({args, resolve}));
          if (name === "Commands") return [{name:"review", description:"Synthetic"}];
          return [];
        }});
        export const onFilesDropped = () => () => {};
        export const activateDesktopTab = () => {}, onEvent = () => {}, onReady = () => {},
          onRuntimeSwitchProgress = () => {}, replyToApproval = () => {};
      ` }));
    } }],
  });
  const browser = await chromium.launch({ channel: "msedge", headless: true,
    args: ["--disable-gpu", "--disable-background-networking", "--disable-sync"] });
  const errors = [];
  try {
    const page = await browser.newPage({ locale: "en-US", viewport: { width: 780, height: 650 }, serviceWorkers: "block" });
    page.setDefaultTimeout(3000);
    page.on("pageerror", error => errors.push(error.message));
    await page.route("**/*", route => {
      if (route.request().url() !== "https://fixture.invalid/") {
        errors.push("Unexpected network request");
        return route.abort();
      }
      return route.fulfill({contentType: "text/html", body: '<!doctype html><div id="root"></div>'});
    });
    await page.goto("https://fixture.invalid/");
    for (const asset of result.outputFiles) {
      if (asset.path.endsWith(".css")) await page.addStyleTag({ content: asset.text });
      else await page.addScriptTag({ content: asset.text });
    }
    const input = page.locator("textarea.composer__input");
    const ghost = page.locator(".composer__inline-completion");
    const type = async value => {
      await input.fill("");
      await input.focus();
      await page.keyboard.insertText(value);
    };
    const none = async () => {
      await page.waitForTimeout(220);
      assert.equal(await ghost.isVisible(), false);
    };
    const visible = async expected => {
      await ghost.waitFor({state:"visible"});
      assert.equal(await ghost.textContent(), expected);
      const bounds = await input.boundingBox(), result = await ghost.boundingBox();
      assert.ok(result.x > bounds.x && result.x + result.width <= bounds.x + bounds.width + 1);
      assert.ok(result.y >= bounds.y - 1 && result.y + result.height <= bounds.y + bounds.height + 1);
      const advance = await input.evaluate(node => {
        const ctx = document.createElement("canvas").getContext("2d");
        ctx.font = getComputedStyle(node).font;
        return ctx.measureText(node.value.slice(node.value.lastIndexOf("\n") + 1)).width;
      });
      assert.ok(Math.abs(result.x - bounds.x - advance - 1) < 2, "ghost starts at the caret");
    };
    await type("请用中文");
    await visible("回答");
    assert.equal(await input.inputValue(), "请用中文");
    assert.equal(await input.getAttribute("aria-autocomplete"), "inline");
    assert.equal(await page.evaluate(() => JSON.parse(localStorage.getItem("orca.composer-draft.v1:synthetic")).text), "请用中文");
    assert.deepEqual(await page.evaluate(() => fixture.calls.filter(x => !["Commands", "ModelsForTab"].includes(x))), []);
    await input.press("Tab");
    assert.equal(await input.inputValue(), "请用中文回答");
    assert.deepEqual(await page.evaluate(() => fixture.sent), []);
    await input.press("Control+z");
    assert.equal(await input.inputValue(), "请用中文");
    await none();
    await type("Please rev");
    await visible("iew the changes");
    await input.press("Escape");
    await none();
    await input.press("Tab");
    assert.equal(await input.evaluate(node => node === document.activeElement), false);
    await type("请帮我检");
    await visible("查这段代码");
    await input.press("Enter");
    assert.deepEqual(await page.evaluate(() => fixture.sent), ["请帮我检"]);
    await none();
    console.log("PASS draft isolation, visible suffix, native undo, Esc, Tab traversal and literal Enter");

    await type("请用");
    const ime = await page.context().newCDPSession(page);
    await ime.send("Input.imeSetComposition", { text: "zhongwen", selectionStart: 8, selectionEnd: 8 });
    await none();
    await input.dispatchEvent("keydown", {key: "Enter", isComposing: true, keyCode: 229});
    await ime.send("Input.insertText", {text: "中文"});
    await input.dispatchEvent("keydown", {key: "Enter"});
    assert.equal(await page.evaluate(() => fixture.sent.length), 1);
    assert.equal(await input.inputValue(), "请用中文");
    await visible("回答");
    await input.press("Shift+Tab");
    assert.equal(await page.evaluate(() => fixture.cycles), 1);
    assert.equal(await input.inputValue(), "请用中文");
    await input.press("Shift+Enter");
    await none();
    assert.equal(await input.inputValue(), "请用中文\n");
    await page.keyboard.insertText("解释一下");
    await visible("这段代码");
    await input.press("ArrowLeft");
    await none();
    await page.keyboard.insertText("一");
    await none();
    await type("请检查");
    await visible("一下有没有遗漏");
    await input.press("Shift+ArrowLeft");
    await none();
    await type("/rev");
    await page.locator(".slashmenu").waitFor();
    await input.press("Tab");
    assert.equal(await input.inputValue(), "/review ");
    await none();
    console.log("PASS composition, mode shortcut, newline, non-tail edits, selection and slash priority");

    await type("请检查当前项目的测试覆盖");
    await input.press("Enter");
    await type("请检查当前");
    await visible("项目的测试覆盖");
    await page.evaluate(() => fixture.render({onSend: value => fixture.send(value)}));
    await none();
    await type("请检查当前");
    await visible("改动并指出潜在风险");
    await page.evaluate(() => { fixture.reject = true; });
    await type("请检查当前项目的测试覆盖");
    await input.press("Enter");
    await page.locator(".composer__prompt").waitFor();
    await page.evaluate(() => { fixture.reject = false; });
    await type("请检查当前");
    await visible("改动并指出潜在风险");
    await page.evaluate(() => fixture.render({running: true}));
    await input.press("Escape");
    assert.equal(await page.evaluate(() => fixture.stops), 0);
    await input.press("Escape");
    assert.equal(await page.evaluate(() => fixture.stops), 1);
    await type("请检查当前项目的测试覆盖");
    await input.press("Enter");
    await page.evaluate(() => fixture.render({running: false}));
    await type("请检查当前");
    await visible("改动并指出潜在风险");
    assert.equal(await page.evaluate(() => localStorage.getItem("orca.composer.history")), null);
    console.log("PASS local learning, same-tab rotation, rejection, queue isolation and Esc before Stop");

    await page.evaluate(() => {
      fixture.notify = [];
      window.addEventListener("orca:inline-completion-changed", event => fixture.notify.push(event.detail));
    });
    await page.locator(".composer-action-trigger").click();
    const toggle = page.locator(".composer-intent-menu__item[aria-pressed]");
    await toggle.click();
    assert.equal(await toggle.getAttribute("aria-pressed"), "false");
    assert.deepEqual(await page.evaluate(() => fixture.notify), [{enabled: false}]);
    assert.equal(await page.evaluate(() => localStorage.getItem("orca.composer.inlineCompletion")), "false");
    await page.keyboard.press("Escape");
    await toggle.waitFor({state:"hidden"});
    await type("请用中文");
    await none();
    await page.evaluate(() => fixture.settings.setInlineCompletionEnabled(true));
    await type("请用中文");
    await input.blur();
    await none();
    await type("请用中文");
    await page.keyboard.insertText("以外");
    await none();
    await type("请用中文");
    await page.evaluate(() => fixture.settings.setInlineCompletionEnabled(false));
    await none();
    await page.evaluate(() => fixture.settings.setInlineCompletionEnabled(true));
    await type("请用中文");
    await visible("回答");
    const modifiers = await input.evaluate(node => ["ctrlKey", "altKey", "metaKey", "repeat", "isComposing"].map(key =>
      node.dispatchEvent(new KeyboardEvent("keydown", {key: "Tab", [key]: true, bubbles: true, cancelable: true}))));
    assert.ok(modifiers.every(Boolean));
    assert.equal(await input.inputValue(), "请用中文");
    await page.evaluate(() => {
      localStorage.setItem("orca.composer.inlineCompletion", "false");
      window.dispatchEvent(new StorageEvent("storage", {key: "orca.composer.inlineCompletion"}));
    });
    await none();
    await page.evaluate(() => {
      fixture.settings.setInlineCompletionEnabled(true);
      fixture.render({uiStyle: "classic", completionContext: {sessionEpoch: 5, items: [
        {kind:"user", id:"a", text:"请检查当前项目的测试覆盖"},
        {kind:"assistant", id:"b", text:"请检查当前文件"},
      ]}});
    });
    await type("请检查当前");
    await visible("项目的测试覆盖");
    await page.evaluate(() => fixture.render({completionContext:{sessionEpoch: 6, items: []}}));
    await none();
    await type("请检查当前");
    await visible("改动并指出潜在风险");
    console.log("PASS menu control, external preference events, classic UI and explicit transcript isolation");

    const suggest = "先修复前两处，再跑一次测试";
    const finish = async (id, outcome = "success") => {
      await page.evaluate(([id, outcome]) => fixture.finish(id, outcome), [id, outcome]);
      await page.waitForTimeout(310);
    };
    const resolve = async (i) => {
      await page.waitForFunction(i => fixture.predictions.length > i, i);
      await page.evaluate(([i, value]) => fixture.predictions[i].resolve(value), [i, suggest]);
    };
    const waitSuggestion = async () => page.waitForFunction(s =>
      document.querySelector("textarea.composer__input")?.placeholder === s, suggest);
    await finish("draft");
    await input.fill("");
    await finish("failed", "failed");
    await finish("cancelled", "cancelled");
    await finish("background", "background");
    assert.equal(await page.evaluate(() => fixture.predictions.length), 0);
    await finish("ok");
    await resolve(0);
    await waitSuggestion();
    const args = await page.evaluate(() => fixture.predictions[0].args);
    assert.equal(args.length, 3);
    assert.deepEqual(args.slice(0, 2), ["synthetic", "gateway/demo"]);
    const sentBefore = await page.evaluate(() => fixture.sent.length);
    assert.equal(await input.inputValue(), "");
    assert.equal(await page.evaluate(() => (localStorage.getItem("orca.composer-draft.v1:synthetic") || "").includes("先修复")), false);
    await input.press("Tab");
    assert.equal(await input.inputValue(), suggest);
    assert.equal(await page.evaluate(() => fixture.sent.length), sentBefore);
    await input.press("Control+z");
    assert.equal(await input.inputValue(), "");
    await finish("ok");
    assert.equal(await page.evaluate(() => fixture.predictions.length), 1);
    await finish("late");
    await type("我自己写");
    await resolve(1);
    assert.ok(await page.evaluate(() => fixture.calls.includes("CancelNextPrompt")));
    assert.equal(await input.inputValue(), "我自己写");
    await input.fill("");
    assert.notEqual(await input.getAttribute("placeholder"), suggest);
    await finish("dismiss");
    await resolve(2);
    await waitSuggestion();
    await input.press("Escape");
    assert.notEqual(await input.getAttribute("placeholder"), suggest);
    await finish("skip");
    await resolve(3);
    await waitSuggestion();
    await page.keyboard.insertText("新的想法");
    assert.equal(await input.inputValue(), "新的想法");
    await input.fill("");
    await finish("switch");
    await page.evaluate(() => fixture.render({completionContext:{sessionEpoch:7, items:[]}}));
    await resolve(4);
    assert.notEqual(await input.getAttribute("placeholder"), suggest);
    await page.locator(".composer-action-trigger").click();
    const prediction = page.locator(".composer-intent-menu__item[role=switch]");
    assert.equal(await prediction.getAttribute("aria-checked"), "true");
    await prediction.click();
    assert.equal(await page.evaluate(() => localStorage.getItem("orca.composer.nextPrompt")), "false");
    await page.keyboard.press("Escape");
    await finish("disabled");
    await finish("disabled2");
    assert.equal(await page.evaluate(() => fixture.predictions.length), 5);
    await page.evaluate(() => fixture.render({uiStyle:"modern"}));
    await page.locator(".composer-action-trigger").click();
    await prediction.click();
    await page.keyboard.press("Escape");
    await page.waitForTimeout(310);
    assert.equal(await page.evaluate(() => fixture.predictions.length), 5);
    await finish("newModel");
    await page.evaluate(() => fixture.render({predictionModel:"other/demo"}));
    await resolve(5);
    assert.notEqual(await input.getAttribute("placeholder"), suggest);
    await finish("modern");
    await resolve(6);
    await waitSuggestion();
    await input.press("Tab");
    assert.equal(await input.inputValue(), suggest);
    assert.equal(await page.evaluate(() => fixture.sent.length), sentBefore);
    await page.evaluate(() => fixture.render({uiStyle:"classic"}));
    console.log("PASS next prompt after live successful turn, empty draft, Tab without send, undo, manual typing, cancel, isolation and opt-out");

    await type("这是第一行\n".repeat(18) + "请用中文");
    await visible("回答");
    await input.evaluate(node => { node.scrollTop = 0; });
    await none();
    await input.evaluate(node => { node.scrollTop = node.scrollHeight; });
    await visible("回答");
    await type("请先给");
    await visible("出计划，暂时不要修改代码");
    await page.setViewportSize({width: 320, height: 580});
    await page.evaluate(() => { document.querySelector(".composer-wrap").style.width = "180px"; });
    await page.waitForFunction(() => {
      const ghost = document.querySelector(".composer__inline-completion");
      return ghost && ghost.textContent.length > 0 && ghost.textContent.length < "出计划，暂时不要修改代码".length;
    });
    const part = await ghost.textContent();
    await visible(part);
    await input.press("Tab");
    assert.equal(await input.inputValue(), "请先给" + part);
    assert.equal(await input.evaluate(node => node.selectionStart === node.value.length), true);
    console.log("PASS scroll synchronization, live resize, narrow-window visible-only acceptance");
  } finally {
    await browser.close();
    assert.deepEqual(errors, []);
  }
}
run().catch(error => { console.error(error); process.exitCode = 1; });
