// From desktop/frontend: node scripts/test-studio-settings.cjs (Playwright on NODE_PATH).
// No Wails process, persistent browser profile, credentials or screenshot artifacts.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { chromium } = require("playwright");

// Serialized into Vite's bridge module, never imported by the desktop app.
function fixture(app, style) {
  const mock = { ...app };
  const calls = [];
  const seed = {
    name: "Sample", kind: "openai", builtIn: false, added: true,
    baseUrl: "https://sample.invalid/v1", modelsUrl: "https://sample.invalid/models",
    balanceUrl: "https://sample.invalid/balance", apiKeyEnv: "STUDIO_FAKE_SLOT",
    keySet: true, keyless: false, default: "base", models: ["base", "spare"],
    contextWindow: 8192, modelContextWindows: { base: 4096 }, reasoningProtocol: "", supportedEfforts: [], defaultEffort: "",
  };
  const ready = Promise.all([
    mock.RemoveProviderAccess("deepseek"), mock.SaveProvider(seed), mock.SetDefaultModel("Sample/base"),
    mock.SaveProvider({ ...seed, name: "Unset", baseUrl: "https://unset.invalid/v1",
      modelsUrl: "", balanceUrl: "", keySet: false, apiKeyEnv: "" }),
  ]);
  let finish, owner, release;
  let account = { signedIn: false };
  let next = "ok", rejectSave = false;
  const record = (op, input) => {
    const { studioDraft, ...fields } = input;
    calls.push({ op, ...structuredClone(fields), create: studioDraft?.create,
      key: studioDraft?.key, hasQA: "qaDraft" in input });
  };
  window.studioTest = {
    calls, next(value) { next = value; }, release() { release(["obsolete"]); },
    failSave() { rejectSave = true; },
    signedIn() {
      account = { signedIn: true, name: "Sample Account", email: "sample@example.invalid", models: ["base"] };
      finish(account);
    },
    async settings() {
      const { providers, defaultModel } = await app.Settings();
      return { providers, defaultModel };
    },
  };
  Object.assign(app, {
    // Exercise settings for an existing installation, independently of first run.
    async NeedsOnboarding() { return false; },
    async Settings() {
      await ready;
      return { ...await mock.Settings(), desktopLanguage: "zh", desktopUIStyle: style,
        checkUpdates: false, portableQA: false, providerKinds: ["openai", "alternate"] };
    },
    async FetchProviderModels(input) {
      record("read", input);
      if (!input.keySet && !input.keyless) throw new Error("Fixture: missing API key");
      const result = next;
      next = "ok";
      if (result === "empty") return [];
      if (result === "pending") return new Promise(resolve => { release = resolve; });
      if (Array.isArray(result)) return result;
      return ["lab/small", "lab/small", "lab/large"];
    },
    async SaveProvider(input) {
      record("save", input);
      if (!input.keySet && !input.keyless) throw new Error("Fixture: missing API key");
      if (rejectSave) {
        rejectSave = false;
        throw new Error("Fixture: save declined");
      }
      return mock.SaveProvider(input);
    },
    async UpdateProviderModels(name, models, value) {
      calls.push({ op: "update", name, models, value });
      return mock.UpdateProviderModels(name, models, value);
    },
    async SetDefaultModel(ref) {
      calls.push({ op: "default", ref });
      return mock.SetDefaultModel(ref);
    },
    async WhaleStackStatus() { return account; },
    async WhaleStackSignIn() {
      account = { signedIn: true, name: "Another Account", email: "other@example.invalid", models: ["base"] };
      return seed;
    },
    async WhaleStackRefreshModels() { return seed; },
    async WhaleStackStartSignIn(id) {
      owner = id;
      calls.push({ op: "start" });
      return { device: "fixture", code: "TEST-0000", verifyUrl: "https://account.invalid", expiresIn: 600 };
    },
    async WhaleStackFinishSignIn() { return new Promise(resolve => { finish = resolve; }); },
    async WhaleStackCancelSignIn(id) {
      calls.push({ op: "cancel", matched: Boolean(id && owner === id && finish) });
      finish?.({ signedIn: false });
    },
  });
}

const button = (root, name) => root.getByRole("button", { name, exact: true });
const calls = page => page.evaluate(() => window.studioTest.calls);
const detached = locator => locator.waitFor({ state: "detached" });
const panel = page => page.locator(".provider-add-panel");
const card = (page, name) => page.locator(".provider-access-card").filter({
  has: page.locator(".provider-access-card__title").filter({ hasText: name }),
});
const settle = page => page.evaluate(async () => {
  await document.fonts.ready;
  await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
});

function editor(root) {
  const form = root.locator(".provider-editor");
  return {
    form, name: form.locator(":scope > input").first(),
    base: form.getByPlaceholder(/base_url/), key: form.locator("input[type=password]"),
    keyless: form.locator(":scope > .set-check input"),
    models: form.getByPlaceholder(/逗号分隔/),
    read: form.locator(".provider-model-fetch-row button"),
    cancel: button(form, "取消"), save: button(form, "保存"),
  };
}

async function layout(page, label, check) {
  await settle(page);
  const issues = await page.evaluate(() => {
    const bad = [];
    for (const node of document.querySelectorAll([
      ".settings-modal", ".settings-center__content", ".settings-subtabs", ".provider-access-grid",
      ".provider-access-card", ".provider-add-panel", ".provider-editor", ".prov-card__actions",
      ".settings-model-picker__menu", ".account-popover",
    ].join(","))) {
      const r = node.getBoundingClientRect();
      if (!r.width) continue;
      if (node.scrollWidth > node.clientWidth + 2 || r.left < -1 || r.right > innerWidth + 1 ||
          (node.matches(".settings-modal,.account-popover,.settings-model-picker__menu") &&
            (r.top < -1 || r.bottom > innerHeight + 1))) {
        bad.push(node.classList[0] + " " + [node.clientWidth, node.scrollWidth,
          Math.round(r.x), Math.round(r.y), Math.round(r.bottom)].join("/"));
      }
    }
    return bad;
  });
  check(!issues.length, page.viewportSize().width + " " + label +
    " overflow (client/scroll/x/y/bottom): " + issues.join(", "));
}

async function account(page, check) {
  const capsule = page.locator(".account-capsule:visible");
  const popover = page.locator(".account-popover");
  await capsule.click();
  await popover.getByText("TEST-0000").waitFor();
  await layout(page, "account", check);
  // A center click alone can miss a narrow resizer cutting through the dialog.
  const hits = await popover.evaluate(el => {
    const r = el.getBoundingClientRect();
    const results = [];
    for (const bar of document.querySelectorAll(".sidebar-resizer, .workspace-panel-resizer")) {
      const b = bar.getBoundingClientRect();
      const top = Math.max(r.top + 10, b.top), bottom = Math.min(r.bottom - 10, b.bottom);
      const x = Math.floor(b.x + b.width / 2);
      if (!b.width || x <= r.left || x >= r.right || bottom <= top) continue;
      for (let y = Math.ceil(top); y < bottom; y += 5) {
        const target = document.elementFromPoint(x, y);
        results.push({ x, y, blocked: !el.contains(target), by: target?.getAttribute("class") });
      }
    }
    return results;
  });
  await button(popover, "取消").click();
  await detached(popover);
  assert.deepEqual(await calls(page), [{ op: "start" }, { op: "cancel", matched: true }]);
  check(hits.length, "account: no resizer intersection exercised");
  const blocked = hits.find(hit => hit.blocked);
  check(!blocked, "account: intercepted at " + JSON.stringify(blocked));
}

async function manageAccount(page, check) {
  await page.keyboard.press("Escape");
  await detached(page.locator(".settings-modal"));
  const capsule = page.locator(".account-capsule:visible");
  const popover = page.locator(".account-popover");
  await capsule.click();
  await popover.getByText("TEST-0000").waitFor();
  await page.evaluate(() => window.studioTest.signedIn());
  await detached(popover);
  await page.locator(".account-capsule.is-signed-in:visible").click();
  await popover.getByText("Sample Account").waitFor();
  await page.setViewportSize({ width: 390, height: 740 });
  await layout(page, "signed in", check);
  await button(popover, "仅退出此设备").click();
  await button(popover, "取消").click();
  await button(popover, "在设置中管理").click();
  await detached(popover);
  await page.locator(".settings-modal .provider-access-grid").waitFor();
  await layout(page, "manage sources", check);
}

async function noDraftLeaks(page) {
  const leaks = await page.evaluate(async () => {
    // Exclude the test spy. Only inspect the isolated app surfaces against fake markers.
    const surfaces = {
      settings: await window.studioTest.settings(),
      document: document.body.innerHTML,
      inputs: [...document.querySelectorAll("input,textarea")].map(node => node.value),
      local: localStorage, session: sessionStorage,
    };
    return Object.keys(surfaces).filter(key => JSON.stringify(surfaces[key]).includes("fixture-"));
  });
  assert.deepEqual(leaks, []);
}

async function nextPromptPreference(page) {
  const openGeneral = async () => {
    await page.locator(".sidebar__navitem").filter({ hasText: "设置" }).click();
    await page.locator(".settings-center__navitem").filter({ has: page.getByText("通用", { exact: true }) }).click();
  };
  const group = page.getByRole("group", { name: "下一句预测" });
  const saved = () => page.evaluate(() => localStorage.getItem("orca.composer.nextPrompt"));
  await openGeneral();
  assert.equal(await button(group, "开启").getAttribute("aria-pressed"), "true");
  await button(group, "关闭").click();
  await button(group, "关闭").click();
  assert.equal(await saved(), "false");
  await page.reload({ waitUntil: "networkidle" });
  await openGeneral();
  assert.equal(await button(group, "关闭").getAttribute("aria-pressed"), "true");
  await button(group, "开启").click();
  assert.equal(await saved(), "true");
  await page.locator(".settings-modal").press("Escape");
  await detached(page.locator(".settings-modal"));
}

async function openModels(page) {
  await page.locator(".sidebar__navitem").filter({ hasText: "设置" }).click();
  const models = page.locator(".settings-center__navitem").filter({ has: page.locator("span").filter({hasText: /^模型$/}) });
  await models.click();
  assert.equal(await models.getAttribute("aria-current"), "page");
  await button(page.locator(".settings-subtabs"), "接入").click();
  await page.locator(".provider-access-grid").waitFor();
}

async function cancelCustom(page, check) {
  const before = await calls(page);
  const f = await custom(page, "Discard");
  await f.key.fill("fixture-cancel");
  await bulk(f, "discard/test");
  await f.cancel.click();
  await detached(f.form);
  await custom(page);
  for (const field of [f.name, f.base, f.key, f.models]) {
    check(!await field.inputValue(), "custom draft survived cancel/reopen: " + field);
  }
  await f.cancel.click();
  assert.deepEqual(await calls(page), before);
}

async function cancelAccountForm(page, check) {
  const signIn = button(page, "用鲸栈账号登录");
  const form = page.locator(".settings-modal form").filter({ has: page.locator("input[type=password]") });
  const password = form.locator("input[type=password]");
  await signIn.click();
  await form.locator("input[autocomplete=username]").fill("sample@example.invalid");
  await password.fill("fixture-discard-password");
  await button(form, "取消").click();
  await detached(form);
  await signIn.click();
  check(!await password.inputValue(), "settings account password survived cancel/reopen");
  check(!await form.locator("input[autocomplete=username]").inputValue(), "account name survived cancel/reopen");
  await password.fill("");
  await button(form, "取消").click();
}

async function signInFromSettings(page) {
  await page.setViewportSize({width:1280, height:820});
  const modal = page.locator(".settings-modal");
  await button(modal, "用鲸栈账号登录").click();
  const form = modal.locator("form").filter({has:page.locator("input[autocomplete=username]")});
  await form.locator("input[autocomplete=username]").fill("other@example.invalid");
  await form.locator("input[type=password]").fill("fixture-account-secret");
  await button(form,"登录").click();
  await detached(form);
  await page.locator(".account-capsule__label").filter({hasText:"Another Account"}).waitFor();
}

async function narrow(page, check) {
  for (const [width, height] of [[760, 480], [390, 740]]) {
    await page.setViewportSize({ width, height });
    await layout(page, "cards", check);
    const f = await custom(page, "Narrow");
    await f.key.fill("fixture-narrow");
    await bulk(f, "lab/" + "m".repeat(100));
    await f.form.locator(".provider-editor-advanced summary").click();
    await f.save.scrollIntoViewIfNeeded();
    await layout(page, "custom", check);
    await f.save.click({ trial: true });
    await f.cancel.click();
  }
  await page.setViewportSize({ width: 1280, height: 820 });
}

async function custom(page, name) {
  const section = page.locator(".settings-section").filter({ has: page.locator(".provider-access-grid") });
  await section.locator(".source-add").click();
  const p = panel(page);
  await p.waitFor();
  const tab = p.getByRole("tab", { name: /自定义|中转/ });
  if (await tab.isVisible()) await tab.click();
  const f = editor(p);
  await f.form.waitFor();
  if (name) {
    await f.name.fill(name);
    await f.base.fill("https://" + name.toLowerCase() + ".invalid/v1");
  }
  return f;
}

async function savedSource(page, name) {
  const state = await page.evaluate(() => window.studioTest.settings());
  return state.providers.find(p => p.name === name);
}

function assertDraft(actual, op, name, create, key, keyless = false) {
  assert.deepEqual([actual.op, actual.name, actual.create, actual.key, actual.keyless,
    actual.keySet, actual.hasQA], [op, name, create, key, keyless, !keyless, false]);
  if (keyless) assert.equal(actual.apiKeyEnv, "");
}

async function bulk(f, ids) {
  if (!await f.models.isVisible()) await f.form.locator(".source-bulk summary").click();
  await f.models.fill(ids);
}

async function acceptCatalog(f) {
  const picker = f.form.locator(".source-catalog");
  await picker.waitFor();
  await picker.getByRole("button", {name: "全选", exact: true}).click();
  await button(picker, "更新列表").click();
  await detached(picker);
}

async function catalogSelection(page, check) {
  const f = await custom(page, "Preview");
  await f.key.fill("fixture-preview");
  await bulk(f, "saved/not-listed");
  const discover = async () => {
    await page.evaluate(() => window.studioTest.next(["chat/first", "chat/second", "extra"]));
    await f.read.click();
    const picker = f.form.locator(".source-catalog");
    await picker.waitFor();
    return picker;
  };
  const p = await discover();
  await p.getByRole("searchbox").fill("chat/");
  await button(p, "全选匹配项").click();
  await page.keyboard.press("Escape");
  await detached(p);
  assert.equal(await f.models.inputValue(), "saved/not-listed");
  await discover();
  await p.getByRole("checkbox", {name:"chat/second"}).check();
  await button(p, "更新列表").click();
  assert.equal(await f.models.inputValue(), "saved/not-listed, chat/second");
  await f.form.getByTitle("上移", {exact:true}).last().click();
  assert.equal(await f.models.inputValue(), "chat/second, saved/not-listed");
  await f.form.getByRole("button", {name:"移除 chat/second"}).click();
  assert.equal(await f.models.inputValue(), "saved/not-listed");
  await f.cancel.click();
  assert.equal(await savedSource(page, "Preview"), undefined);
}

async function modelOwnership(page, check) {
  const f = await custom(page, "FromA");
  const before = (await calls(page)).length;
  await f.key.fill("fixture-first");
  await page.evaluate(() => window.studioTest.next(["a/one", "a/two", "a/three"]));
  await f.read.click();
  await acceptCatalog(f);
  assert.equal(await f.models.inputValue(), "a/one, a/two, a/three");
  await f.base.fill("https://b.invalid/v1");
  assert.equal(await f.key.inputValue(), "");
  await f.key.fill("fixture-second");
  assert.equal(await f.models.inputValue(), "");
  assert.equal(await f.form.locator(".source-models > div").count(), 0);
  assert.ok(await f.read.isEnabled() && await f.save.isDisabled());
  assert.deepEqual((await calls(page)).slice(before).map(c => c.op), ["read"]);
  const notice = f.form.getByRole("status");
  assert.match(await notice.innerText(), /重新读取.*手动/);
  await layout(page, "changed model source", check);
  await page.evaluate(() => window.studioTest.next(["b/only"]));
  await f.read.click();
  await acceptCatalog(f);
  await detached(notice);
  await f.save.click();
  await detached(f.form);
  const saved = (await calls(page)).at(-1);
  assertDraft(saved, "save", "FromA", true, "fixture-second");
  assert.equal(saved.baseUrl, "https://b.invalid/v1");
  assert.deepEqual(saved.models, ["b/only"]);
  assert.equal(saved.default, "b/only");
}

async function mixedModelOrigins(page, check) {
  const f = await custom(page, "Mixed");
  await bulk(f, "manual/early");
  await f.key.fill("fixture-mixed");
  await page.evaluate(() => window.studioTest.next(["auto/one", "manual/early", "auto/two"]));
  await f.read.click();
  await acceptCatalog(f);
  assert.equal(await f.models.inputValue(), "manual/early, auto/one, auto/two");
  await bulk(f, " auto/two, manual/early, manual/late, auto/one ");
  await f.key.fill("  fixture-mixed  ");
  assert.equal(await f.form.locator(".source-models > div").count(), 4);
  await f.key.fill("fixture-rotated");
  assert.equal(await f.models.inputValue(), "manual/early, manual/late");
  await f.read.click();
  await acceptCatalog(f);
  await f.keyless.check();
  assert.equal(await f.models.inputValue(), "manual/early, manual/late");
  await f.read.click();
  await acceptCatalog(f);
  await f.form.locator(".provider-editor-advanced summary").click();
  await f.form.locator(".provider-editor-advanced input.mem-input").first().fill("https://catalog.invalid/models");
  assert.equal(await f.models.inputValue(), "manual/early, manual/late");
  await page.setViewportSize({ width: 390, height: 740 });
  await layout(page, "mixed model origins", check);
  await page.setViewportSize({ width: 1280, height: 820 });
  await page.evaluate(() => window.studioTest.next("empty"));
  await f.read.click();
  await f.form.locator(".provider-fetch-status--error").waitFor();
  assert.ok(await f.save.isEnabled());
  await f.base.fill("https://new.invalid/v1");
  assert.equal(await f.models.inputValue(), "manual/early, manual/late");
  await f.save.click();
  await detached(f.form);
  const saved = (await calls(page)).at(-1);
  assertDraft(saved, "save", "Mixed", true, "", true);
  assert.deepEqual(saved.models, ["manual/early", "manual/late"]);
  assert.equal(saved.modelsUrl, "");
}

async function configuredModelOrigins(page) {
  const source = card(page, "Unset");
  // A card refresh for A may finish after the editor has already saved B.
  await page.evaluate(() => window.studioTest.next("pending"));
  await button(source, "刷新模型").click();
  await page.waitForFunction(() => window.studioTest.calls.at(-1)?.op === "read");
  await source.locator(".provider-access-card__actions [aria-expanded=false]").click();
  const f = editor(source);
  await page.evaluate(() => window.studioTest.next(["base", "extra/one"]));
  await f.read.click();
  await acceptCatalog(f);
  assert.equal(await f.models.inputValue(), "base, spare, extra/one");
  await f.key.fill("fixture-rotated");
  assert.equal(await f.models.inputValue(), "base, spare");
  assert.ok(await f.save.isEnabled());
  await f.read.click();
  await acceptCatalog(f);
  await f.form.locator(":scope > select").selectOption("alternate");
  assert.equal(await f.key.inputValue(), "");
  assert.ok(await f.read.isDisabled());
  await f.key.fill("fixture-alternate");
  assert.equal(await f.models.inputValue(), "");
  assert.ok(await f.save.isDisabled());
  await page.evaluate(() => window.studioTest.next(["new/first", "base"]));
  await f.read.click();
  await acceptCatalog(f);
  assert.equal(await f.models.inputValue(), "new/first, base");
  await f.save.click();
  await detached(f.form);
  const saved = (await calls(page)).at(-1);
  assertDraft(saved, "save", "Unset", false, "fixture-alternate");
  assert.equal(saved.kind, "alternate");
  assert.equal(saved.default, "new/first");
  assert.deepEqual(saved.models, ["new/first", "base"]);
  assert.equal(saved.modelContextWindows, undefined);
  await page.evaluate(() => window.studioTest.release());
  await settle(page);
  assert.equal(await source.locator(".provider-model-draft").count(), 0);
  assert.equal(await source.locator(".provider-card-status--ok").count(), 0);
  assert.equal(saved.apiKeyEnv, "");
  assert.equal((await calls(page)).at(-2).apiKeyEnv, "");
}

async function editConfigured(page, check) {
  const source = card(page, "Sample");
  const start = () => source.locator(".provider-access-card__actions [aria-expanded=false]").click();
  const f = editor(source);
  const before = await calls(page);
  await start();
  assert.equal(await f.name.inputValue(), "Sample");
  assert.ok(await f.name.isDisabled());
  assert.equal(await f.key.inputValue(), "");
  assert.equal(await f.key.getAttribute("autocomplete"), "new-password");
  assert.ok(await f.read.isEnabled());
  await f.key.fill("fixture-rotate");
  await f.base.fill("https://other.invalid/v1");
  assert.equal(await f.models.inputValue(), "");
  check(!await f.key.inputValue() && await f.read.isDisabled() && await f.save.isDisabled(),
    "changed base URL retained authorization");
  await f.form.locator(".provider-editor-advanced summary").click();
  const overrides = f.form.locator(".provider-editor-advanced input.mem-input");
  check(!await overrides.nth(0).inputValue() && !await overrides.nth(1).inputValue(),
    "old endpoint overrides retained");
  await f.key.fill("fixture-protocol");
  await f.form.locator(":scope > select").selectOption("alternate");
  check(!await f.key.inputValue() && await f.read.isDisabled(), "changed protocol retained key");
  await f.key.fill("fixture-alternate");
  await f.cancel.click();
  await detached(f.form);
  assert.deepEqual(await calls(page), before);
  await start();
  assert.equal(await f.key.inputValue(), "");
  assert.equal(await f.base.inputValue(), "https://sample.invalid/v1");
  await f.read.click();
  await acceptCatalog(f);
  const probe = (await calls(page)).at(-1);
  assertDraft(probe, "read", "Sample", false, "");
  assert.equal(probe.apiKeyEnv, "STUDIO_FAKE_SLOT");
  assert.equal(probe.modelsUrl, "https://sample.invalid/models");
  assert.deepEqual((await f.models.inputValue()).split(/,\s*/), ["base", "spare", "lab/small", "lab/large"]);
  assert.deepEqual((await savedSource(page, "Sample")).models, ["base", "spare"]);
  await bulk(f, "  lab/large, base, lab/small  ");
  await f.save.click();
  await detached(f.form);
  const saved = (await calls(page)).at(-1);
  assertDraft(saved, "save", "Sample", false, "");
  assert.equal(saved.default, "base");
  assert.deepEqual(saved.modelContextWindows, { base: 4096 });
  assert.deepEqual(saved.models, ["lab/large", "base", "lab/small"]);
  assert.equal((await savedSource(page, "Sample")).apiKeyEnv, "STUDIO_FAKE_SLOT");
  await start();
  assert.equal(await f.models.inputValue(), "lab/large, base, lab/small");
  await f.cancel.click();
}

async function missingKey(page, check) {
  const source = card(page, "Unset");
  await source.locator(".provider-access-card__actions [aria-expanded=false]").click();
  const f = editor(source);
  assert.equal(await f.key.inputValue(), "");
  assert.ok(!await f.keyless.isChecked());
  // Disabled controls or inline validation are both fine; an unauthenticated bridge call is not.
  const before = (await calls(page)).length;
  for (const action of [f.save, f.read]) {
    if (await action.isEnabled()) await action.click();
    await settle(page);
  }
  const attempts = (await calls(page)).slice(before).map(c => c.op);
  check(!attempts.length, "no stored key, no draft, not keyless: bridge received " + attempts.join(", "));
  await f.key.fill("fixture-supplied");
  await f.save.click();
  await detached(f.form);
  assertDraft((await calls(page)).at(-1), "save", "Unset", false, "fixture-supplied");
  assert.ok((await savedSource(page, "Unset")).keySet);
}

async function cancelRead(page) {
  const f = await custom(page, "Discard");
  await f.key.fill("fixture-stale");
  await page.evaluate(() => window.studioTest.next("pending"));
  await f.read.click();
  await page.waitForFunction(() => window.studioTest.calls.at(-1)?.name === "Discard");
  assert.ok(await f.read.isDisabled() && await f.save.isDisabled() && await f.base.isDisabled());
  await f.cancel.click();
  await detached(f.form);
  const fresh = await custom(page, "Fresh");
  await page.evaluate(() => window.studioTest.release());
  await settle(page);
  assert.equal(await fresh.key.inputValue(), "");
  assert.equal(await fresh.models.inputValue(), "");
  assert.equal(await fresh.form.locator(".provider-fetch-status").count(), 0);
  assert.equal(await savedSource(page, "Discard"), undefined);
  await fresh.cancel.click();
}

async function keyedSource(page) {
  const f = await custom(page, "Example");
  assert.ok(await f.read.isDisabled() && await f.save.isDisabled());
  await f.key.fill("fixture-dropped");
  await f.name.fill("ExampleAPI");
  assert.equal(await f.key.inputValue(), "");
  await f.key.fill("fixture-muted");
  await f.keyless.check();
  assert.equal(await f.key.inputValue(), "");
  await f.key.fill("  fixture-manual  ");
  assert.ok(!await f.keyless.isChecked());
  assert.ok(await f.save.isDisabled());
  await f.read.click();
  await acceptCatalog(f);
  assertDraft((await calls(page)).at(-1), "read", "ExampleAPI", true, "fixture-manual");
  assert.equal(await f.models.inputValue(), "lab/small, lab/large");
  await page.evaluate(() => window.studioTest.failSave());
  await f.save.click();
  const error = page.getByRole("alert").filter({ hasText: "Fixture: save declined" });
  await error.waitFor();
  assert.equal(await savedSource(page, "ExampleAPI"), undefined);
  assert.equal(await f.key.inputValue(), "  fixture-manual  ");
  assert.ok(await f.save.isEnabled());
  await f.save.click();
  await detached(error);
  await detached(f.form);
  const saved = (await calls(page)).at(-1);
  assertDraft(saved, "save", "ExampleAPI", true, "fixture-manual");
  assert.deepEqual(saved.models, ["lab/small", "lab/large"]);
  assert.equal(saved.default, "lab/small");
  const source = card(page, "ExampleAPI");
  await source.locator(".provider-access-card__actions [aria-expanded=false]").click();
  const update = editor(source);
  assert.equal(await update.key.inputValue(), "");
  assert.ok(await update.read.isEnabled());
  await update.key.fill("fixture-rotate");
  await update.save.click();
  await detached(update.form);
  assertDraft((await calls(page)).at(-1), "save", "ExampleAPI", false, "fixture-rotate");
  const updated = await savedSource(page, "ExampleAPI");
  assert.ok(updated.keySet && updated.apiKeyEnv && !updated.studioDraft);
  await source.locator(".provider-access-card__actions [aria-expanded=false]").click();
  assert.equal(await update.key.inputValue(), "");
  await update.cancel.click();
}

async function chooseModels(page) {
  const source = card(page, "ExampleAPI");
  const refresh = button(source, "刷新模型");
  const draft = source.locator(".provider-model-draft");
  const save = draft.locator(".btn--primary");
  const changes = () => page.evaluate(() => window.studioTest.calls.filter(c => c.op === "update"));
  await page.evaluate(() => window.studioTest.next("empty"));
  await refresh.click();
  await source.locator(".provider-card-status--warn").waitFor();
  assert.equal(await draft.count(), 0);
  await refresh.click();
  await draft.locator("input[type=text], .provider-model-draft__search").fill("missing");
  await draft.locator(".provider-model-draft__empty").waitFor();
  await button(draft, "取消").click();
  await detached(draft);
  assert.deepEqual(await changes(), []);
  await refresh.click();
  await button(draft, "清空").click();
  assert.ok(await save.isDisabled());
  await draft.getByRole("checkbox", { name: "lab/large" }).check();
  await save.click();
  await detached(draft);
  assert.deepEqual(await changes(), [
    { op: "update", name: "ExampleAPI", models: ["lab/large"], value: "lab/large" },
  ]);
  assert.deepEqual((await savedSource(page, "ExampleAPI")).models, ["lab/large"]);
}

async function keylessSource(page) {
  const f = await custom(page, "Relay");
  await f.key.fill("fixture-forgotten");
  await f.keyless.check();
  assert.equal(await f.key.inputValue(), "");
  await bulk(f, "manual/only");
  await page.evaluate(() => window.studioTest.next("empty"));
  await f.read.click();
  await f.form.locator(".provider-fetch-status--error").waitFor();
  assertDraft((await calls(page)).at(-1), "read", "Relay", true, "", true);
  assert.equal(await f.models.inputValue(), "manual/only");
  assert.ok(await f.save.isEnabled());
  await bulk(f, "manual/only, , manual/other");
  await detached(f.form.locator(".provider-fetch-status"));
  await f.save.click();
  await detached(f.form);
  const saved = (await calls(page)).at(-1);
  assertDraft(saved, "save", "Relay", true, "", true);
  assert.deepEqual(saved.models, ["manual/only", "manual/other"]);
  assert.equal(saved.default, "manual/only");
  const source = card(page, "Relay");
  await source.locator(".provider-access-card__actions [aria-expanded=false]").click();
  const edit = editor(source);
  assert.ok(await edit.keyless.isChecked() && await edit.read.isEnabled());
  assert.equal(await edit.key.inputValue(), "");
  await edit.keyless.uncheck();
  assert.ok(await edit.read.isDisabled() && await edit.save.isDisabled());
  await edit.cancel.click();
}

async function defaultModel(page, check) {
  const usage = button(page.locator(".settings-subtabs"), "使用");
  const trigger = page.locator(".settings-model-picker__trigger").first();
  const menu = page.locator(".settings-model-picker__menu");
  const search = menu.locator("input");
  const ref = "Relay/manual/other";
  const before = await calls(page);
  await usage.click();
  await trigger.click();
  await search.fill("no-match.invalid");
  await menu.locator(".settings-model-picker__empty").waitFor();
  await page.keyboard.press("Escape");
  await detached(menu);
  assert.ok(await trigger.isVisible(), "Escape also closed settings");
  assert.deepEqual(await calls(page), before);
  await page.setViewportSize({ width: 390, height: 740 });
  await settle(page);
  await trigger.click();
  assert.equal(await search.inputValue(), "");
  await search.fill("manual/other");
  await layout(page, "default picker", check);
  const option = menu.getByRole("option");
  assert.equal(await option.count(), 1);
  assert.equal(await option.locator("strong").getAttribute("title"), ref);
  await option.click();
  await detached(menu);
  assert.deepEqual((await calls(page)).slice(before.length), [{ op: "default", ref }]);
  await page.locator(".settings-model-current strong").filter({ hasText: "manual/other" }).waitFor();
  await page.locator('.settings-modal[aria-busy="false"]').waitFor();
  await page.setViewportSize({ width: 1280, height: 820 });
  await page.waitForFunction(() => window.innerWidth === 1280);
  await settle(page);
  await detached(page.locator("[data-anchored-popover='active']"));
  // Selecting a model removes the focused portal. Exercise the dialog itself.
  const settings = page.locator(".settings-modal");
  await settings.focus();
  await settings.press("Escape");
  await detached(page.locator(".settings-modal"));
  await openModels(page);
  await usage.click();
  await trigger.click();
  assert.equal(await menu.locator('[aria-selected=true] strong').getAttribute("title"), ref);
  await page.keyboard.press("Escape");
  await detached(menu);
  await button(page.locator(".settings-subtabs"), "接入").click();
}

async function run(browser, origin, style) {
  const context = await browser.newContext({ locale: "zh-CN", reducedMotion: "reduce",
    viewport: { width: 1280, height: 820 }, serviceWorkers: "block", permissions: [] });
  const errors = [];
  try {
    const page = await context.newPage();
    page.setDefaultTimeout(20000);
    page.setDefaultNavigationTimeout(90000);
    page.on("pageerror", e => errors.push(e.message.slice(0, 200)));
    await context.routeWebSocket("**/*", ws => {
      const url = new URL(ws.url());
      // Vite tries the assigned port, then its configured port (0). Never forward either.
      if (url.origin !== origin.replace("http:", "ws:") && url.origin !== "ws://127.0.0.1:0")
        errors.push("blocked WebSocket " + url.origin);
      return ws.close();
    });
    await context.route("**/*", route => { errors.push("unexpected popup request"); return route.abort(); });
    await page.route("**/*", async route => {
      const request = route.request();
      const url = new URL(request.url());
      if (url.origin !== origin || request.method() !== "GET") {
        errors.push("blocked " + request.method() + " " + url.origin);
        return route.abort();
      }
      if (url.pathname !== "/src/lib/bridge.ts") return route.continue();
      const response = await route.fetch({ maxRedirects: 0 });
      const body = (await response.text()) + "\n(" + fixture.toString() + ")(getMock()," + JSON.stringify(style) + ");\n";
      await route.fulfill({ response, body });
    });
    await page.addInitScript(value => {
      localStorage.setItem("orca-ui-style", value);
      Object.defineProperty(navigator, "clipboard", { value: undefined });
      document.execCommand = () => false;
    }, style);
    await page.goto(origin, { waitUntil: "networkidle" });
    await page.locator(`html[data-ui-style="${style}"]`).waitFor();
    assert.deepEqual(await calls(page), []);
    for (const test of [nextPromptPreference, account, openModels, cancelAccountForm, cancelCustom, narrow,
      catalogSelection, modelOwnership, mixedModelOrigins, editConfigured, missingKey, configuredModelOrigins,
      cancelRead, keyedSource, keylessSource, defaultModel, chooseModels,
      manageAccount, signInFromSettings, noDraftLeaks]) {
      const start = errors.length;
      const check = (ok, message) => {
        if (ok) return;
        errors.push(test.name + ": " + message);
        console.error("FAIL", style, test.name, message);
      };
      try {
        await test(page, check);
        if (errors.length === start) console.log("PASS", style, test.name);
      } catch (err) {
        check(false, err.stack.slice(0, 750));
        break;
      }
    }
  } finally {
    await context.close();
  }
  return errors;
}

async function main() {
  const { createServer } = await import("vite");
  const { default: react } = await import("@vitejs/plugin-react");
  const root = path.resolve(__dirname, "..");
  // Keep concurrent Vite runs and the developer's dependency cache independent.
  const cache = fs.mkdtempDisposableSync(path.join(root, "node_modules", ".studio-settings-"));
  let server, browser;
  try {
    server = await createServer({
      root, configFile: false, envFile: false, plugins: [react()], cacheDir: cache.path, logLevel: "error",
      server: { host: "127.0.0.1", port: 54172, strictPort: false, open: false, hmr: false, watch: null },
    });
    await server.listen();
    const origin = new URL(server.resolvedUrls.local[0]).origin;
    browser = await chromium.launch({ channel: "msedge", headless: true,
      args: ["--disable-gpu", "--disable-background-networking", "--no-proxy-server",
        "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"] });
    const failures = [];
    for (const style of ["modern", "classic"]) {
      const errors = await run(browser, origin, style);
      failures.push(...errors.map(message => style + ": " + message));
    }
    if (failures.length) throw Error(failures.length + " failures:\n" + failures.join("\n"));
  } finally {
    await browser?.close();
    await server?.close();
    cache.remove();
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
