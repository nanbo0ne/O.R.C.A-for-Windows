import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { createServer } from "vite";

const { chromium } = await import(process.env.ORCA_PLAYWRIGHT_MODULE
  ? pathToFileURL(process.env.ORCA_PLAYWRIGHT_MODULE).href : "playwright");
const server = await createServer({ server: { port: 0, strictPort: false, host: "127.0.0.1" }, plugins: [{
  name: "whale-sign-in-fixture",
  configureServer(server) {
    server.middlewares.use("/__whale_fixture", async (_request, response) => {
      const html = await server.transformIndexHtml("/__whale_fixture", '<html><head></head><body><div id="root" style="position:absolute;left:24px;top:24px"></div><script type="module" src="/scripts/fixtures/whale-sign-in.tsx"></script></body></html>');
      response.setHeader("Content-Type", "text/html");
      response.end(html);
    });
  },
}] });
let browser;
try {
  await server.listen();
  const port = server.httpServer.address().port;
  browser = await chromium.launch({ channel: "msedge", headless: true });
  const output = resolve("../../.tmp/whale-sign-in-ui");
  await mkdir(output, { recursive: true });
  for (const style of ["modern", "classic"]) {
    for (const width of [1280, 640]) {
      const context = await browser.newContext({ viewport: { width, height: 800 }, locale: "en-US" });
      const page = await context.newPage();
      const errors = [];
      page.on("pageerror", (error) => errors.push(error.message));
      await page.goto(`http://127.0.0.1:${port}/__whale_fixture`);
      await page.evaluate((style) => {
        document.documentElement.dataset.uiStyle = style;
        if (style === "modern") document.documentElement.dataset.themeStyle = "slate";
        else delete document.documentElement.dataset.themeStyle;
      }, style);
      const capsule = page.locator(".account-capsule");
      await capsule.dblclick();
      await page.waitForFunction(() => window.whaleFixture.starts.length === 1);
      await page.getByRole("button", { name: "Cancel", exact: true }).click();
      await capsule.click();
      await page.waitForFunction(() => window.whaleFixture.starts.length === 2);
      await page.evaluate(() => window.whaleFixture.starts[0].resolve({ device: "old", code: "OLD", expiresIn: 60, verifyUrl: "https://login.aichat.diy/desktop" }));
      await page.evaluate(() => window.whaleFixture.starts[1].resolve({ device: "current", code: "SYNTHETIC-ONLY", expiresIn: 60, verifyUrl: "https://login.aichat.diy/desktop" }));
      await page.getByText("SYNTHETIC-ONLY", { exact: true }).waitFor();
      await page.waitForFunction(() => window.whaleFixture.finishes.length === 1);
      assert.equal(await page.evaluate(() => window.whaleFixture.finishes[0].device), "current");
      await page.locator(".account-popover__link").click();
      assert.deepEqual(await page.evaluate(() => window.whaleFixture.reopens), ["current"]);
      const bounds = await page.locator(".account-popover").boundingBox();
      await page.screenshot({ path: resolve(output, `${style}-${width}.png`) });
      assert.ok(bounds && bounds.x >= 0 && bounds.x + bounds.width <= width && bounds.y >= 0 && bounds.y + bounds.height <= 800, JSON.stringify(bounds));
      await page.getByRole("button", { name: "Cancel", exact: true }).click();
      await capsule.click();
      await page.waitForFunction(() => window.whaleFixture.starts.length === 3);
      await page.evaluate(() => window.whaleFixture.finishes[0].resolve({}));
      await page.evaluate(() => window.whaleFixture.starts[2].reject(new Error("Synthetic network unavailable")));
      await page.getByText("Synthetic network unavailable", { exact: true }).waitFor();
      assert.equal(await page.locator(".account-popover").isVisible(), true, "stale finish must not close current error");
      assert.deepEqual(errors, []);
      console.log(`PASS ${style} ${width}: double-click, cancelled start, stale finish, reopen, error, bounds`);
      await context.close();
    }
  }
} finally {
  await browser?.close();
  await server.close();
}
