// node src/__tests__/next-prompt.browser.cjs [Playwright module path]
// In-memory page, real Composer, synthetic input only. No HTTP server or Wails.
const assert = require("node:assert/strict");
const path = require("node:path");
const { build } = require("esbuild");
const { chromium } = require(process.argv[2] || "playwright");
const root = path.resolve(__dirname, "../..");

const fixture = `
  import {createRoot} from "react-dom/client";
  import {Composer} from "./src/components/Composer";
  import {SettingsPanel} from "./src/components/SettingsPanel";
  import {LocaleProvider} from "./src/lib/i18n";
  import {ToastProvider} from "./src/lib/toast";
  import { initialState, reducer } from "./src/lib/useController";
  import "./src/styles.css";
  const root = createRoot(document.getElementById("root"));
  const noop = () => {};
  const f = window.fixture = { sent: [], stops: 0, cycles: 0, options: {}, calls: [] };
  f.predictions = [];
  f.finish = (turnId, outcome) => {
    let state = reducer(initialState, { type: "user", text: "请检查改动" });
    for (const e of [
      {kind:"turn_started"}, {kind:"message", text:"发现三处问题", messageId:"final"},
      {kind:"turn_done", outcome, finalMessageId:"final"},
    ]) state = reducer(state, { type:"event", e:{...e, turnId} });
    f.render({predictionContext:{...state,sessionEpoch:6}, predictionModel:"gateway/demo"});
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
      {f.settings && <SettingsPanel onClose={() => { f.settings = false; f.render(); }}
        onChanged={noop} productCapabilities={{promptModes:["assistant"]}} />}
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
          if (name === "Settings") return {};
          if (name === "Version") return "fixture";
          if (name === "PredictNextPrompt") return new Promise(resolve => window.fixture.predictions.push({args, resolve}));
          if (name === "Commands") return [{name:"review", description:"Synthetic"}];
          return [];
        }});
        export const onFilesDropped = () => () => {};
        export const onComputerUseChanged = () => () => {}, onLocalAIChanged = () => () => {}, openExternal = () => {};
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
    const type = async value => {
      await input.fill("");
      await input.focus();
      await page.keyboard.insertText(value);
    };
    // An old opt-in must not revive prefix matching, even with a known phrase.
    await page.evaluate(() => {
      localStorage.setItem("orca.composer.inlineCompletion", "true");
      fixture.render({uiStyle:"classic",predictionContext:{sessionEpoch:6}});
    });
    await type("请检查当前");
    await page.waitForTimeout(310);
    assert.equal(await input.getAttribute("aria-autocomplete"), null);
    assert.equal(await page.locator(".composer__inline-completion").count(), 0);
    assert.equal(await input.inputValue(), "请检查当前");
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
    const placeholderOpacity = () => input.evaluate(el => Number(getComputedStyle(el, "::placeholder").opacity));
    const normalOpacity = await placeholderOpacity();
    await finish("ok");
    await resolve(0);
    await waitSuggestion();
    assert.equal(await placeholderOpacity(), 0.36);
    const args = await page.evaluate(() => fixture.predictions[0].args);
    assert.equal(args.length, 3);
    assert.deepEqual(args.slice(0, 2), ["synthetic", "gateway/demo"]);
    const sentBefore = await page.evaluate(() => fixture.sent.length);
    assert.equal(await input.inputValue(), "");
    assert.equal(await page.evaluate(() => (localStorage.getItem("orca.composer-draft.v1:synthetic") || "").includes("先修复")), false);
    await input.press("Tab");
    assert.equal(await input.inputValue(), suggest);
    assert.equal(await placeholderOpacity(), normalOpacity);
    assert.equal(await input.evaluate(el => getComputedStyle(el).opacity), "1");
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
    await page.evaluate(() => fixture.render({predictionContext:{sessionEpoch:7, items:[]}}));
    await resolve(4);
    assert.notEqual(await input.getAttribute("placeholder"), suggest);
    const changePrediction = async enabled => {
      await page.locator(".composer-action-trigger").click();
      const menu = page.locator(".composer-intent-menu");
      await menu.waitFor();
      assert.equal(await menu.getByText(/Offline inline completion|离线输入补全|Next prompt prediction|下一句预测/).count(), 0);
      await page.keyboard.press("Escape");
      await menu.waitFor({state: "hidden"});
      await page.evaluate(() => { fixture.settings = true; fixture.render(); });
      const group = page.getByRole("group", {name: "Next prompt prediction"});
      const choice = group.getByRole("button", {name: enabled ? "On" : "Off", exact: true});
      assert.equal(await choice.getAttribute("aria-pressed"), "false");
      await choice.click();
      assert.equal(await choice.getAttribute("aria-pressed"), "true");
      await page.keyboard.press("Escape");
      await page.locator(".settings-modal").waitFor({state: "detached"});
    };
    await changePrediction(false);
    assert.equal(await page.evaluate(() => localStorage.getItem("orca.composer.nextPrompt")), "false");
    await finish("disabled");
    await finish("disabled2");
    assert.equal(await page.evaluate(() => fixture.predictions.length), 5);
    await page.evaluate(() => fixture.render({uiStyle:"modern"}));
    await changePrediction(true);
    assert.equal(await page.evaluate(() => localStorage.getItem("orca.composer.nextPrompt")), "true");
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
    await input.fill("");
    await finish("pending-opt-out");
    await page.waitForFunction(() => fixture.predictions.length === 8);
    const cancellations = () => page.evaluate(() => fixture.calls.filter(name => name === "CancelNextPrompt").length);
    const before = await cancellations();
    await changePrediction(false);
    assert.equal(await cancellations(), before + 1);
    await resolve(7);
    assert.notEqual(await input.getAttribute("placeholder"), suggest);
    assert.equal(await input.inputValue(), "");
    await changePrediction(true);
    await page.evaluate(() => fixture.render({disabled:true}));
    await finish("fast-reply-before-submit-ack");
    assert.equal(await page.evaluate(() => fixture.predictions.length), 8);
    await page.evaluate(() => fixture.render({disabled:false}));
    await resolve(8);
    await waitSuggestion();
    await input.press("Escape");
    await page.evaluate(() => { fixture.finish("awaiting-model", "success"); fixture.render({predictionModel:undefined}); });
    await page.waitForTimeout(320);
    assert.equal(await page.evaluate(() => fixture.predictions.length), 9);
    await page.evaluate(() => fixture.render({predictionModel:"gateway/demo"}));
    await resolve(9);
    await waitSuggestion();
    await input.press("Escape");
    await page.evaluate(() => { fixture.finish("queued", "success"); fixture.render({predictionModel:""}); });
    await page.waitForTimeout(300);
    await page.evaluate(() => fixture.render({predictionModel:"gateway/demo"}));
    await page.waitForTimeout(300);
    assert.equal(await page.evaluate(() => fixture.predictions.length), 10);
    await type("请列出具体问题");
    await page.locator(".composer__btn--send").click();
    await page.waitForFunction(() => fixture.sent.length === 1);
    await finish("mouse-send");
    await resolve(10);
    await waitSuggestion();
    // locator.press() would silently focus the editor, masking a lost Tab.
    assert.equal(await input.evaluate(e => document.activeElement === e), true);
    await page.keyboard.press("Tab");
    assert.equal(await input.inputValue(), suggest);
    assert.equal(await page.evaluate(() => fixture.sent.length), 1);
    console.log("PASS next prompt after live successful turn, empty draft, Tab without send, undo, manual typing, cancel, isolation and opt-out");
  } finally {
    await browser.close();
    assert.deepEqual(errors, []);
  }
}
run().catch(error => { console.error(error); process.exitCode = 1; });
