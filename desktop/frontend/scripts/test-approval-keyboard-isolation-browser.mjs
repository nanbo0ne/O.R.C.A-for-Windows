// Run against the existing local Vite server. No desktop bindings or real turns.
import assert from "node:assert/strict";
import { mkdir, mkdtemp, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const { chromium } = await import(process.env.ORCA_PLAYWRIGHT_MODULE
  ? pathToFileURL(process.env.ORCA_PLAYWRIGHT_MODULE).href : "playwright");
const origin = "http://127.0.0.1:5296";
const tmp = fileURLToPath(new URL("../../../.tmp/", import.meta.url));
await mkdir(tmp, { recursive: true });
const out = await mkdtemp(join(tmp, "approval-keyboard-"));
console.log("Output:", out);
const results = [];
const browser = await chromium.launch({
  channel: "msedge", headless: true,
  args: ["--disable-background-networking", "--no-proxy-server", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"],
});
try {
  for (const locale of ["zh-CN", "en-US"]) {
    const zh = locale === "zh-CN";
    const context = await browser.newContext({ locale, viewport: { width: 1280, height: 840 }, serviceWorkers: "block" });
    const errors = [];
    await context.route("**/*", async route => {
      const url = new URL(route.request().url());
      if (url.origin !== origin || route.request().method() !== "GET") return route.abort();
      if (url.pathname !== "/__keyboard_isolation") return route.continue();
      return route.fulfill({ contentType: "text/html", body: `<!doctype html>
        <meta charset="utf-8"><div id="root"></div><script type="module">
          import Refresh from "/@react-refresh";
          Refresh.injectIntoGlobalHook(window);
          window.$RefreshReg$ = () => {};
          window.$RefreshSig$ = () => type => type;
          window.__vite_plugin_react_preamble_installed__ = true;
          await import("/scripts/fixtures/approval-keyboard-isolation.tsx");
        </script>` });
    });
    const page = await context.newPage();
    page.setDefaultTimeout(5000);
    page.on("pageerror", e => errors.push(e.message));
    await page.goto(origin + "/__keyboard_isolation");
    await page.waitForFunction(() => !!window.keyboardFixture, null, { timeout: 20000 }).catch(e => {
      throw new Error(errors.join("; ") || e.message);
    });
    const bar = page.locator(".prompt-shelf__bar");
    const settings = page.getByRole("dialog", { name: zh ? "设置" : "Settings", exact: true });
    const key = k => page.keyboard.press(k);
    const calls = () => page.evaluate(() => [...window.keyboardFixture.calls]);
    const show = async (tool = "read_file", running = true) => {
      const id = await page.evaluate(([name, active]) => window.keyboardFixture.show(name, active), [tool, running]);
      await page.locator(`main[data-scene="${id}"] #open`).waitFor();
      if (tool) await bar.waitFor();
    };
    const open = async () => {
      await page.locator("#open").click();
      await settings.locator(".settings-center__navitem").first().click();
      assert.ok(await page.locator("main[inert]").count());
      assert.ok(await settings.locator(".settings-center__navitem:focus").count());
    };
    const check = async (name, expected) => {
      const actual = await calls();
      const ok = JSON.stringify(actual) === JSON.stringify(expected);
      results.push({ locale, name, actual, expected, ok });
      if (!ok) console.error("FAIL", locale, name, { actual, expected });
    };

    await show();
    await bar.getByText(zh ? "允许一次" : "Allow once", { exact: true }).waitFor();
    await open();
    await page.screenshot({ path: join(out, locale + "-settings.png") });
    for (const digit of ["1", "2", "3", "4"]) await key(digit);
    await check("covered digits", []);
    await show();
    await open();
    await key("Escape");
    await settings.waitFor({ state: "detached", timeout: 1000 }).catch(() => {});
    await check("settings Escape before approval and stop", ["close"]);
    await show("");
    await open();
    await key("Escape");
    await settings.waitFor({ state: "detached", timeout: 1000 }).catch(() => {});
    await check("settings Escape before stop", ["close"]);
    await show("exit_plan_mode", false);
    await open();
    await key("2");
    await key("Escape");
    await settings.waitFor({ state: "detached", timeout: 1000 }).catch(() => {});
    await check("covered plan", ["close"]);

    await show();
    await bar.focus();
    await key("Escape");
    await check("approval refusal before stop", ["deny"]);
    await show("exit_plan_mode");
    await bar.focus();
    await key("Escape");
    await check("plan exit before stop", ["exit-plan"]);
    await show();
    await page.locator("#outside").click();
    await key("1");
    await key("3");
    await check("unrelated focus", []);
    await show();
    await page.locator("#editing").fill("draft");
    await key("1");
    await key("Escape");
    await check("editing with pending approval", []);
    await show();
    await bar.focus();
    for (const digit of ["1", "2", "3", "4"]) await key(digit);
    await check("visible keyboard choices", ["once", "session", "save", "deny"]);
    await show("task");
    await bar.focus();
    for (const digit of ["2", "3", "1", "4"]) await key(digit);
    await check("one-shot keyboard choices", ["once", "deny"]);
    await show("");
    await open();
    await page.evaluate(() => window.keyboardFixture.arrive());
    await bar.waitFor();
    assert.ok(await settings.locator(".settings-center__navitem:focus").count(), "late approval stole modal focus");
    await key("1");
    await key("3");
    await check("late approval", []);
    await page.evaluate(() => window.keyboardFixture.openPopover());
    const popup = page.locator("[data-anchored-popover=active]");
    await popup.locator("button").focus();
    await key("Escape");
    await popup.waitFor({ state: "detached" });
    await check("portal before settings", ["popover"]);
    await settings.locator(".settings-center__navitem").first().focus();
    await key("Escape");
    await key("1");
    await key("3");
    await settings.waitFor({ state: "detached" });
    await page.locator("#open:focus").waitFor();
    await check("exit animation and focus return", ["popover", "close"]);
    await bar.getByText(zh ? "拒绝" : "Deny", { exact: true }).click();
    await check("refusal after modal", ["popover", "close", "deny"]);

    await show();
    await bar.focus();
    await page.evaluate(() => window.keyboardFixture.openPopover());
    await popup.waitFor();
    await key("3");
    await key("Escape");
    await popup.waitFor({ state: "detached" });
    await check("non-inert portal covers focused approval", ["popover"]);
    await show();
    const save = bar.locator(".prompt-action").filter({ hasText: zh ? "总是允许" : "Always allow" });
    await save.focus();
    await page.evaluate(() => window.keyboardFixture.openPopover());
    await popup.waitFor();
    await key("Enter");
    await key("Space");
    await check("covered native button activation", []);
    await show();
    await save.focus();
    await page.keyboard.down("Space");
    await page.evaluate(() => window.keyboardFixture.openPopover());
    await popup.waitFor();
    await page.keyboard.up("Space");
    await check("portal during Space press", []);
    await show();
    await save.focus();
    await key("Enter");
    await key("Space");
    await check("uncovered native button activation", ["save", "save"]);
    await show();
    await key("1");
    await check("approval owns initial focus", ["once"]);
    await show();
    await bar.focus();
    await bar.dispatchEvent("keydown", { key: "3", isComposing: true });
    await bar.dispatchEvent("keydown", { key: "1", repeat: true });
    await key("Control+3");
    await check("composition, repeats and modifiers", []);
    await show("exit_plan_mode");
    await bar.focus();
    await key("1");
    await page.locator(".plan-revision__input").fill("draft");
    await key("2");
    await key("Escape");
    await check("revision editor", []);
    await show("");
    await page.locator("#editing").evaluate(input => {
      input.addEventListener("keydown", e => e.preventDefault(), { once: true });
      input.focus();
    });
    await key("Escape");
    await check("local preventDefault before stop", []);
    await page.locator("#editing").dispatchEvent("keydown", { key: "Escape", isComposing: true });
    await page.locator("#editing").dispatchEvent("keydown", { key: "Escape", repeat: true });
    await check("ignored stop keys", []);
    await show("");
    await key("Escape");
    await check("unobstructed turn", ["cancel"]);
    assert.deepEqual(errors, []);
    console.log(locale, "scenarios:", results.filter(r => r.locale === locale).length);
    await context.close();
  }
} finally {
  await browser.close();
  await writeFile(join(out, "results.json"), JSON.stringify(results, null, 2));
}
assert.equal(results.filter(r => !r.ok).length, 0, "keyboard isolation regressions");
console.log("PASS", results.length);
