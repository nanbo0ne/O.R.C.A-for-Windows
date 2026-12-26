// Run with Playwright on NODE_PATH. No dev server, build, or desktop process.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const http = require("node:http");
const path = require("node:path");
const { createHash } = require("node:crypto");

const dist = path.resolve(__dirname, "../dist");
const tmp = path.resolve(__dirname, "../../../.tmp");
const types = {
  html: "text/html", js: "text/javascript", css: "text/css", png: "image/png",
  svg: "image/svg+xml", woff: "font/woff", woff2: "font/woff2", ttf: "font/ttf",
};
const asset = /^\/assets\/[\w.-]+\.(?:js|css|png|svg|woff2?|ttf)$/;

async function serve() {
  const index = await fs.readFile(path.join(dist, "index.html"));
  const entry = index.toString().match(/src="\.?(\/assets\/index-[\w-]+\.js)"/)?.[1];
  assert.ok(entry, "Expected a production dist/index.html with a hashed entry");
  const bundle = await fs.readFile(path.join(dist, entry));
  console.log(entry, "sha256:", createHash("sha256").update(bundle).digest("hex"));
  const server = http.createServer(async (req, res) => {
    const url = req.url;
    if (req.method !== "GET" || !(url === "/" || asset.test(url))) return res.writeHead(404).end();
    try {
      const body = url === "/" ? index : url === entry ? bundle : await fs.readFile(path.join(dist, url));
      const ext = url === "/" ? "html" : path.extname(url).slice(1);
      res.writeHead(200, { "Content-Type": types[ext], "Cache-Control": "no-store" }).end(body);
    } catch {
      res.writeHead(404).end();
    }
  });
  await new Promise((resolve, reject) => server.once("error", reject).listen(0, "127.0.0.1", resolve));
  return { server, entry, origin: "http://127.0.0.1:" + server.address().port, index, bundle };
}

// Installed before the untouched production module reads the Wails bindings.
function boot(style) {
  const trace = window.smoke = { calls: [], unexpected: [], actions: [] };
  const localUI = /查找本机|(?:本机|本地)(?:推理|模型|运行时)|LM\s*Studio|Ollama|(?:localhost|127\.0\.0\.1):1234|local (?:model|inference|runtime)|find local/i;
  // Also catch transient startup prompts and hints that never become visible text.
  const observer = new MutationObserver(() => {
    if (!document.body) return;
    const hints = document.querySelectorAll("[title],[aria-label],[placeholder],input:not([type=password])");
    if (localUI.test(document.body.textContent) || Array.from(hints).some(el =>
      localUI.test([el.title, el.ariaLabel, el.placeholder, el.value].join(" ")))) {
      trace.unexpected.push("Local inference prompt or address");
      observer.disconnect();
    }
  });
  observer.observe(document, { childList: true, subtree: true, characterData: true,
    attributeFilter: ["title", "aria-label", "placeholder", "value"] });
  const settings = {
    desktopUIStyle: style, desktopLanguage: "", checkUpdates: false, defaultModel: "",
    providers: [], officialProviders: [], providerKinds: [], permissions: {}, sandbox: {},
    agent: {}, network: {}, bot: { connections: [] },
  };
  const tab = { id: "fixture", scope: "global", active: true, draft: true, ready: true,
    topicTitle: "", topicId: "", workspaceName: "Studio", workspaceRoot: "", label: "", cwd: "" };
  const meta = { ready: true, needsModel: true, label: "", cwd: "", promptMode: "assistant" };
  const values = {
    Platform: "windows", GetProductCapabilities: { edition: "engineering", promptModes: ["assistant"] },
    BetaCapabilities: { enabled: false }, Settings: settings, ListTabs: [tab],
    ListProjectTree: [{ key: "global_folder", kind: "global_folder", label: "Studio", children: [] }],
    Meta: meta, MetaForTab: meta, NeedsOnboarding: true, BrowserAvailable: false, GetWelcomeSuggestions: [],
    ContextUsageForTab: { used: 0, window: 0, windowConfirmed: false, sessionTokens: 0, compactRatio: 0.8 },
    BalanceForTab: { available: false }, WhaleStackStatus: { signedIn: false },
    Models: [], ModelsForTab: [], JobsForTab: [], StudioJobsForTab: [], Commands: [],
    SetTrayLocale: undefined, ReplayPendingPrompts: undefined, HistoryForTab: [], CheckpointsForTab: [],
    Version: "3.0.26", SaveWindowState: undefined, SetCollaborationModeForTab: undefined,
    SetToolApprovalModeForTab: undefined, SetAskWorkflowForTab: undefined, SetStepThinkingForTab: undefined,
    StudioBackgroundTimeout: 7200,
    EffortForTab: { supported: false, levels: [] },
    ContextPanel: { usedTokens: 0, windowTokens: 0, readFiles: [], changes: [], changedFiles: [] },
  };
  let login, check;
  const saveError = Error("Synthetic save failure");
  trace.accept = () => {
    const ref = "relay.example/demo/writer";
    meta.needsModel = false;
    meta.label = tab.label = "demo/writer";
    values.ModelsForTab = values.Models = [{ ref, provider: "relay.example", model: tab.label, current: true }];
    values.ContextUsageForTab.modelRef = ref;
    check.resolve({ code: "", applied: true, reference: ref, baseUrl: "https://relay.example/v1" });
    check = null;
  };
  const actions = {
    SetStudioBackgroundTimeout(seconds) {
      return new Promise((resolve, reject) => {
        trace.finishSave = ok => {
          if (!ok) return reject(saveError);
          values.StudioBackgroundTimeout = seconds;
          resolve();
        };
      });
    },
    SetDesktopLanguage(lang) { settings.desktopLanguage = lang; },
    WhaleStackStartSignIn(id) {
      login = { id };
      return { device: "fake-device", code: "DIST-0026", expiresIn: 600 };
    },
    WhaleStackFinishSignIn(device) {
      if (device !== "fake-device") throw Error("Wrong device");
      return new Promise(resolve => { login.finish = resolve; });
    },
    WhaleStackCancelSignIn(id) {
      if (!id || id !== login?.id) throw Error("Wrong sign-in id");
      login.finish({ signedIn: true }); // stale result must be ignored
      login = null;
    },
    InspectGatewayModels(address, key) {
      if (address !== "https://relay.example/v1" || key !== "fixture-only") throw Error("Wrong catalog input");
      return { baseUrl: address, code: "", models: [{ id: "demo/writer", context: 65536, tools: true }] };
    },
    ConnectGateway(input) {
      if (!input.requestId || input.address !== "https://relay.example/v1" || input.key !== "fixture-only" ||
          input.tabId !== tab.id || input.model !== "demo/writer" || input.manual || !input.makeDefault)
        throw Error("Wrong gateway input");
      return new Promise(resolve => { check = { id: input.requestId, resolve }; });
    },
    CancelGatewayCheck(id) {
      if (!id || id !== check?.id) throw Error("Wrong gateway id");
      check.resolve({ code: "cancelled", applied: false });
      check = null;
      return true;
    },
  };
  // Fail closed even if the UI catches a rejected probe or save.
  const App = new Proxy({}, { get(_, name) {
    return async (...args) => {
      trace.calls.push(name);
      if (Object.hasOwn(values, name)) return structuredClone(values[name]);
      if (Object.hasOwn(actions, name)) {
        trace.actions.push(name);
        try { return await actions[name](...args); }
        catch (err) { if (err !== saveError) trace.unexpected.push(err.message); throw err; }
      }
      trace.unexpected.push(name);
      throw Error("Unexpected bridge call: " + name);
    };
  } });
  window.go = { main: { App } };
  window.runtime = {
    EventsOn: () => () => {}, WindowSetLightTheme() {}, WindowSetBackgroundColour() {},
    BrowserOpenURL() { trace.unexpected.push("BrowserOpenURL"); },
    WindowIsMaximised: async () => false, WindowGetPosition: async () => ({ x: 0, y: 0 }),
    WindowGetSize: async () => ({ w: innerWidth, h: innerHeight }),
  };
}

async function layout(page, ...selectors) {
  const errors = await page.evaluate(async selectors => {
    await document.fonts.ready;
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    const errors = [], seen = [];
    if (document.documentElement.scrollWidth > innerWidth + 1) errors.push("page overflows");
    for (const selector of selectors) {
      const el = document.querySelector(selector);
      if (!el) { errors.push("missing: " + selector); continue; }
      const box = el.getBoundingClientRect();
      const { left, right, top, bottom, width, height } = box;
      if (!width || !height || left < -1 || top < -1 || right > innerWidth + 1 || bottom > innerHeight + 1)
        errors.push(selector + " outside viewport " + JSON.stringify(box));
      if (!el.contains(document.elementFromPoint(left + width / 2, top + height / 2)))
        errors.push(selector + " obscured");
      if (el.scrollWidth > el.clientWidth + 2) errors.push(selector + " overflows");
      for (const prev of seen) {
        if (Math.min(prev.box.right, right) > Math.max(prev.box.left, left) + 1 &&
            Math.min(prev.box.bottom, bottom) > Math.max(prev.box.top, top) + 1)
          errors.push(selector + " overlaps " + prev.selector);
      }
      seen.push({ box, selector });
    }
    return errors;
  }, selectors);
  assert.deepEqual(errors, [], "Layout " + JSON.stringify(page.viewportSize()) + ": " + errors.join(", "));
}

const desktop = { width: 1280, height: 820 }, small = { width: 760, height: 480 };

async function openJobs(page) {
  if (await page.locator(".modern-chrome").count()) {
    await page.locator(".modern-chrome__menu summary").nth(2).click();
    await page.locator(".modern-chrome__menu[open] [role=menuitem]").filter({hasText:/后台任务|background/i}).first().click();
  } else {
    await page.evaluate(() => window.dispatchEvent(new CustomEvent("orca:open-jobs")));
  }
}

async function timeLimit(page, shot) {
  const jobs = page.locator("dialog.studio-jobs");
  const limit = jobs.getByRole("combobox", { name: "新命令时限" });
  const busy = jobs.locator('select[aria-busy="true"]');
  await openJobs(page);
  await jobs.locator('select[aria-busy="false"]:enabled').waitFor();
  assert.equal(await limit.inputValue(), "7200");
  assert.match(await limit.locator("option:checked").innerText(), /2 小时.*默认/);
  assert.deepEqual(await limit.locator("option").evaluateAll(opts => opts.map(o => Number(o.value))),
    [900, 1800, 3600, 7200, 14400, 28800, 86400]);
  assert.match(await limit.getAttribute("aria-description"), /不影响当前任务/);
  await layout(page, ".studio-jobs");
  await shot("jobs");
  await page.setViewportSize(small);
  await limit.selectOption("900");
  await busy.waitFor();
  await page.evaluate(() => window.smoke.finishSave(false));
  await jobs.getByRole("alert").filter({ hasText: "未能保存时限" }).waitFor();
  assert.equal(await limit.inputValue(), "7200");
  await layout(page, ".studio-jobs__limit label", ".studio-jobs__limit select", ".studio-jobs__limit [role=alert]");
  await shot("small-jobs-error");
  await limit.selectOption("14400");
  await busy.waitFor();
  await page.keyboard.press("Escape");
  await jobs.waitFor({ state: "detached" });
  await page.setViewportSize(desktop);
  await openJobs(page);
  await busy.waitFor();
  assert.ok(await limit.isDisabled(), "Must wait for pending write on reopen");
  await page.evaluate(() => window.smoke.finishSave(true));
  await busy.waitFor({ state: "hidden" });
  assert.equal(await limit.inputValue(), "14400");
  await jobs.getByRole("button", { name: "关闭", exact: true }).click();
  await jobs.waitFor({ state: "detached" });
}

async function walk(page, style, shot) {
  const account = page.locator(".account-capsule");
  const showAPI = async () => {
    await page.locator(".sidebar__navitem").filter({hasText:/^(设置|Settings)$/}).click();
    await page.locator(".settings-center__navitem > span").filter({hasText:/^(模型|Models)$/}).click();
    await page.locator(".studio-quick-add").click();
  };
  const dismissSettings = async () => {
    await page.locator(".settings-modal").waitFor();
    await page.keyboard.press("Escape");
    await page.locator(".settings-modal").waitFor({state:"detached"});
  };
  const dialog = page.locator("dialog.studio-connect");
  const address = dialog.locator("#studio-address");
  const key = dialog.locator("input[type=password]");
  const listModels = async () => {
    await address.fill("https://relay.example/v1");
    await key.fill("fixture-only");
    await key.press("Enter");
    await dialog.locator("select#studio-model").waitFor();
    assert.equal(await dialog.locator("#studio-model").inputValue(), "demo/writer");
  };
  const fresh = async () => {
    assert.equal(await page.locator(".welcome__ex").count(), 4);
    assert.equal(await page.locator(".studio-source-actions,.studio-app-menu,.studio-nav-item,.studio-welcome").count(), 0);
    assert.equal(await page.locator("dialog[open], .account-capsule.is-signed-in, .settings-modal").count(), 0);
    await layout(page, ".composer-card");
    const box = await page.locator(".composer-card").boundingBox();
    assert.ok(box.y + box.height > page.viewportSize().height * 0.75);
  };
  await page.locator(".welcome__title").waitFor();
  await page.locator(".startup-splash").waitFor({ state: "detached" });
  assert.equal(await page.locator("html").getAttribute("data-ui-style"), style);
  assert.equal(await page.locator(".modern-chrome__menu summary").count(), style === "modern" ? 4 : 0);
  assert.equal(await page.locator("html").getAttribute("lang"), "zh-CN");
  const trace = await page.evaluate(() => window.smoke);
  for (const method of ["WhaleStackStatus", "ListTabs", "MetaForTab", "Settings"])
    assert.ok(trace.calls.includes(method), "Missing production binding: " + method);
  assert.deepEqual(trace.actions, []);
  assert.deepEqual(trace.unexpected, []);

  await fresh();
  await shot("fresh");
  await page.setViewportSize(small);
  await fresh();
  await shot("small");
  await page.setViewportSize(desktop);
  await account.click();
  await page.getByText("DIST-0026", { exact: true }).waitFor();
  await layout(page, ".account-popover");
  await shot("account");
  await page.locator(".account-popover__text:not(.account-popover__link)").click();
  await page.locator(".account-popover").waitFor({ state: "hidden" });
  await fresh();

  await showAPI();
  await dialog.waitFor();
  assert.equal(await address.inputValue(), "");
  assert.equal(await key.inputValue(), "");
  assert.ok(await dialog.locator(".studio-primary").isDisabled());
  await layout(page, ".studio-connect");
  await layout(page, "#studio-address", ".studio-connect input[type=password]", ".studio-primary");
  await shot("api");
  await listModels();
  await page.setViewportSize(small);
  await layout(page, ".studio-connect");
  await layout(page, ".studio-connect [role=status]", ".studio-primary", ".studio-connect footer button:nth-child(2)");
  await shot("small-model");
  await dialog.locator(".studio-primary").click();
  await dialog.locator(".studio-spin").waitFor();
  await dialog.getByRole("button", { name: "取消测试", exact: true }).click();
  await dialog.locator(".studio-spin").waitFor({ state: "detached" });
  assert.ok(await dialog.isVisible());
  await page.keyboard.press("Escape");
  await dialog.waitFor({ state: "detached" });
  await dismissSettings();
  await fresh();
  await page.setViewportSize(desktop);
  await showAPI();
  assert.equal(await address.inputValue(), "");
  assert.equal(await key.inputValue(), "");
  assert.equal(await dialog.locator("#studio-model").count(), 0);
  await dialog.locator("header button").click();
  await dialog.waitFor({ state: "detached" });
  await dismissSettings();
  await fresh();
  assert.equal(await page.evaluate(() => [localStorage, sessionStorage].some(storage =>
    JSON.stringify(storage).includes("fixture-only"))), false, "Cancelled key left in Web Storage");
  const cancelled = [
    "WhaleStackStartSignIn", "WhaleStackFinishSignIn", "WhaleStackCancelSignIn",
    "InspectGatewayModels", "ConnectGateway", "CancelGatewayCheck",
  ];
  assert.deepEqual(await page.evaluate(() => window.smoke.actions), cancelled);
  await timeLimit(page, shot);
  await page.locator(".sidebar__navitem").filter({ hasText: /^设置$/ }).click();
  const settings = page.locator(".settings-modal");
  await settings.getByRole("button", { name: "English", exact: true }).click();
  await page.locator('html[lang="en"] .set-seg__btn--on').filter({ hasText: "English" }).waitFor();
  await page.keyboard.press("Escape");
  await settings.waitFor({ state: "detached" });
  await fresh();

  await openJobs(page);
  const englishLimit = page.getByRole("combobox", { name: "New command time limit", disabled: false });
  assert.equal(await englishLimit.inputValue(), "14400");
  await layout(page, ".studio-jobs__limit label", ".studio-jobs__limit select");
  await page.keyboard.press("Escape");
  await page.locator("dialog.studio-jobs").waitFor({ state: "detached" });
  await showAPI();
  assert.match(await dialog.locator("h2").innerText(), /connect.*API/i);
  await layout(page, ".studio-connect");
  await shot("en-api");
  await listModels();
  await dialog.locator(".studio-primary").click();
  await dialog.locator(".studio-spin").waitFor();
  await page.evaluate(() => window.smoke.accept());
  await dialog.waitFor({ state: "detached" });
  await dismissSettings();
  await page.locator(".modelsw__trigger").filter({ hasText: /writer/i }).first().waitFor();
  assert.deepEqual(await page.evaluate(() => window.smoke.actions), [
    ...cancelled, "SetStudioBackgroundTimeout", "SetStudioBackgroundTimeout",
    "SetDesktopLanguage", "InspectGatewayModels", "ConnectGateway",
  ]);
  await shot("connected");
}

async function test(browser, site, output, style) {
  const context = await browser.newContext({
    locale: "zh-CN", viewport: desktop, reducedMotion: "reduce",
    serviceWorkers: "block", acceptDownloads: false,
  });
  const errors = [];
  await context.route("**/*", route => {
    const req = route.request(), url = new URL(req.url());
    if (url.origin === site.origin && req.method() === "GET" && !url.search &&
        (url.pathname === "/" || asset.test(url.pathname))) return route.continue();
    errors.push("Blocked: " + req.method() + " " + url.origin);
    return route.abort();
  });
  await context.routeWebSocket(/.*/, socket => {
    errors.push("Blocked WebSocket: " + new URL(socket.url()).origin);
    return socket.close();
  });
  await context.addInitScript(boot, style);
  const page = await context.newPage();
  context.on("page", () => errors.push("Unexpected popup"));
  page.setDefaultTimeout(6000);
  page.on("pageerror", err => errors.push(err.message));
  page.on("console", msg => { if (msg.type() === "error") errors.push(msg.text().slice(0, 180)); });
  page.on("response", r => { if (!r.ok()) errors.push(r.status() + " " + new URL(r.url()).pathname); });
  const shot = name => page.screenshot({ path: path.join(output, style + "-" + name + ".png"), animations: "disabled" });
  try {
    const [loaded] = await Promise.all([
      page.waitForResponse(site.origin + site.entry),
      page.goto(site.origin, { waitUntil: "load" }),
    ]);
    assert.ok(loaded.ok() && site.bundle.equals(await loaded.body()), "Production entry bytes differ");
    assert.ok(await page.evaluate(() => Array.from(document.styleSheets).some(sheet =>
      sheet.href?.includes("/assets/index-") && sheet.cssRules.length)), "Missing production stylesheet");
    await walk(page, style, shot);
    assert.deepEqual(await page.evaluate(() => window.smoke.unexpected), []);
    assert.deepEqual(errors, []);
  } catch (err) {
    console.error(style, errors, await page.evaluate(() => window.smoke).catch(() => null));
    await shot("failed").catch(() => {});
    throw err;
  } finally {
    await context.close();
  }
  assert.deepEqual(errors, []);
  console.log(style, "PASS: fresh, account, API cancel/connect, time limit, zh/en, layout, isolation");
}

async function main() {
  await fs.mkdir(tmp, { recursive: true });
  const output = await fs.mkdtemp(path.join(tmp, "dist-smoke-"));
  console.log("Artifacts:", output);
  process.env.TEMP = process.env.TMP = process.env.TMPDIR = output;
  const { chromium } = require("playwright");
  const site = await serve();
  let browser;
  try {
    browser = await chromium.launch({
      channel: "msedge", headless: true,
      args: ["--disable-gpu", "--disable-background-networking", "--no-proxy-server",
        "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"],
    });
    for (const style of ["modern", "classic"]) await test(browser, site, output, style);
    assert.ok(site.index.equals(await fs.readFile(path.join(dist, "index.html"))) &&
      site.bundle.equals(await fs.readFile(path.join(dist, site.entry))), "dist changed; rerun");
  } finally {
    await browser?.close();
    await new Promise(resolve => site.server.close(resolve));
  }
}
main().catch(err => { console.error(err); process.exitCode = 1; });
