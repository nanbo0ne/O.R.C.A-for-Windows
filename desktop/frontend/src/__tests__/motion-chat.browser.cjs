// node src/__tests__/motion-chat.browser.cjs [Playwright module path]
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const path = require("node:path");
const { build } = require("esbuild");
const { chromium } = require(process.argv[2] || "playwright");
const root = path.resolve(__dirname, "../..");

const fixture = `
  import { createRoot } from "react-dom/client";
  import { LocaleProvider } from "./src/lib/i18n";
  import { Transcript } from "./src/components/Transcript";
  import { TodoPanel } from "./src/components/TodoPanel";
  const tool = { kind: "tool", id: "tool", name: "read", args: "{}", output: "result", status: "done" };
  const items = [
    { kind: "user", id: "u", text: "question" },
    tool,
    { kind: "assistant", id: "a", text: "done", reasoning: "detail", streaming: false, final: true },
    { kind: "turn_stats", id: "stats", success: true, outcome: "success" },
    { kind: "user", id: "u2", text: "next" },
    { ...tool, id: "tool2" },
    { kind: "assistant", id: "a2", text: "answer", reasoning: "detail", streaming: false },
  ];
  createRoot(document.getElementById("root")).render(
    <LocaleProvider>
      <Transcript items={items} processDisplayMode="detailed" onRewind={() => {}} />
      <TodoPanel todoId="list" todos={[{ content: "task", status: "in_progress" }]} onDismiss={() => {}} />
    </LocaleProvider>
  );
`;

async function run() {
  const bundle = await build({
    stdin: { contents: fixture, loader: "tsx", resolveDir: root },
    jsx: "automatic", bundle: true, write: false, loader: { ".css": "empty", ".png": "dataurl" },
    define: { "import.meta.env.DEV": "false" },
  });
  const css = ["styles.css", "motion-chat.css"].map(file => readFileSync(path.join(root, "src", file), "utf8")).join("\n");
  const browser = await chromium.launch({ channel: process.argv[3] || "msedge", args: ["--disable-background-networking"] });
  try {
    for (const theme of ["light", "dark", null]) {
      const page = await browser.newPage({ offline: true, reducedMotion: "no-preference" });
      page.setDefaultTimeout(3000);
      page.on("pageerror", error => { throw error; });
      await page.setContent(`<html ${theme ? 'data-study="a" data-theme="' + theme + '"' : ""}><body><div id="root"></div></body></html>`);
      await page.addStyleTag({ content: css });
      await page.addScriptTag({ content: bundle.outputFiles[0].text });
      const panel = page.locator(".turn-process-panel");
      const toggle = panel.locator("button[aria-expanded]").first();
      await toggle.waitFor({ state: "attached" });
      assert.equal(await toggle.getAttribute("aria-expanded"), "false");
      assert.equal(await panel.locator(".completed-turn__details").count(), 0);
      const group = page.locator(".timeline-process-group__head");
      assert.equal(await group.getAttribute("aria-expanded"), "true");
      const menu = page.locator('.turn-actions [aria-haspopup="menu"]').first();
      await menu.evaluate(button => button.click());
      await page.keyboard.press("Escape");
      if (!theme) {
        assert.equal(await menu.getAttribute("aria-expanded"), "true");
        assert.equal(await page.locator(".motion-chat").count(), 0);
        await page.close();
        continue;
      }
      assert.equal(await menu.getAttribute("aria-expanded"), "false");
      await toggle.evaluate(button => button.click());
      const fold = panel.locator(":scope > .motion-chat");
      await panel.locator(".reasoning__body").waitFor({ state: "visible" });
      assert.equal(await fold.evaluate(el => getComputedStyle(el).transitionDuration), "0.14s");
      const toolButton = panel.locator(".tool > button");
      assert.equal(await toolButton.getAttribute("aria-expanded"), "false");
      await toolButton.evaluate(button => button.click());
      await panel.locator(".tool .process-card__body").waitFor({ state: "visible" });
      await fold.evaluate(el => Promise.all(el.getAnimations({ subtree: true }).map(a => a.finished)));
      const closing = await toggle.evaluate(async button => {
        button.click();
        await Promise.resolve();
        const frame = button.nextElementSibling;
        const result = [frame.inert, !!frame.querySelector(".tool"), getComputedStyle(frame).transitionDuration];
        button.click();
        return result;
      });
      assert.deepEqual(closing, [true, true, "0.115s"]);
      await fold.evaluate(el => Promise.allSettled(el.getAnimations().map(a => a.finished)));
      assert.equal(await toolButton.getAttribute("aria-expanded"), "true");
      await toggle.evaluate(button => button.click());
      await panel.locator(".completed-turn__details").waitFor({ state: "detached" });
      await page.locator(".todobar__trigger").focus();
      const todo = page.locator('.todo-popover[data-ready="true"]');
      await todo.waitFor({ state: "visible" });
      assert.equal(await todo.evaluate(el => getComputedStyle(el).transitionDuration), "0.14s");
      await page.keyboard.press("Escape");
      await todo.waitFor({ state: "detached" });
      await page.emulateMedia({ reducedMotion: "reduce" });
      await group.evaluate(button => button.click());
      assert.equal(await page.locator(".timeline-process-group__details").count(), 0);
      assert.equal(await fold.evaluate(el => getComputedStyle(el).transitionDuration), "0s");
      await page.close();
    }
  } finally {
    await browser.close();
  }
  console.log("motion-chat: ok");
}
run().catch(error => { console.error(error); process.exitCode = 1; });
