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
    await page.evaluate(() => fixture.render({predictionContext:{sessionEpoch:7, items:[]}}));
    await resolve(4);
    assert.notEqual(await input.getAttribute("placeholder"), suggest);
    await page.locator(".composer-action-trigger").click();
    assert.equal(await page.getByText(/Offline inline completion|离线输入补全/).count(), 0);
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
  } finally {
    await browser.close();
    assert.deepEqual(errors, []);
  }
}
run().catch(error => { console.error(error); process.exitCode = 1; });
