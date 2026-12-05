import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";
import { createServer } from "vite";

const { chromium } = await import(process.env.ORCA_PLAYWRIGHT_MODULE
  ? pathToFileURL(process.env.ORCA_PLAYWRIGHT_MODULE).href : "playwright");
const server = await createServer({ server: { host: "127.0.0.1", port: 0, strictPort: false }, plugins: [{
  name: "whale-signout-fixture",
  configureServer(server) {
    server.middlewares.use("/__whale_signout", async (_request, response) => {
      response.setHeader("Content-Type", "text/html");
      response.end(await server.transformIndexHtml("/__whale_signout", '<html><head></head><body><div id="root" style="position:absolute;left:24px;top:24px"></div><script type="module" src="/scripts/fixtures/whale-signout.tsx"></script></body></html>'));
    });
  },
}] });
let browser;
try {
  await server.listen();
  browser = await chromium.launch({ channel: "msedge", headless: true });
  for (const locale of ["en-US", "zh-CN"]) {
    for (const style of ["modern", "classic"]) {
      const context = await browser.newContext({ viewport: { width: 640, height: 800 }, locale });
      const page = await context.newPage();
      const errors = [];
      page.on("pageerror", (error) => errors.push(error.message));
      await page.goto(`http://127.0.0.1:${server.httpServer.address().port}/__whale_signout`);
      await page.evaluate((style) => { document.documentElement.dataset.uiStyle = style; }, style);
      const capsule = page.locator(".account-capsule");
      await capsule.filter({ hasText: "Synthetic account" }).waitFor();
      await capsule.click();
      const zh = locale === "zh-CN";
      const label = zh ? "仅退出此设备" : "Sign out on this device";
      await page.getByRole("button", { name: zh ? "刷新可用模型" : "Refresh available models", exact: true }).waitFor();
      await page.getByRole("button", { name: zh ? "在设置中管理" : "Manage in settings", exact: true }).waitFor();
      await page.getByRole("button", { name: label, exact: true }).click();
      assert.equal(await page.evaluate(() => window.whaleSignOutFixture.signouts.length), 0, "confirmation must precede signout");
      await page.getByRole("button", { name: zh ? "取消" : "Cancel", exact: true }).click();
      await page.getByRole("button", { name: label, exact: true }).click();
      await page.getByText(zh ? /已经发出的请求仍可能产生费用/ : /Requests already sent may still incur charges/).waitFor();
      const bounds = await page.locator(".account-popover").boundingBox();
      assert.ok(bounds && bounds.x >= 0 && bounds.x + bounds.width <= 640 && bounds.y + bounds.height <= 800);
      await page.getByRole("button", { name: label, exact: true }).last().dblclick();
      await page.waitForFunction(() => window.whaleSignOutFixture.signouts.length === 1);
      await page.evaluate(() => window.whaleSignOutFixture.signouts[0].reject(new Error("whalestack_signout_busy")));
      await page.getByRole("alert").filter({ hasText: zh ? "请先结束" : "Finish current" }).waitFor();
      assert.ok((await capsule.innerText()).includes("Synthetic account"));
      await page.evaluate(() => {
        window.whaleSignOutFixture.delayStatus = true;
        window.dispatchEvent(new Event("orca:whalestack-models"));
      });
      await page.waitForFunction(() => window.whaleSignOutFixture.statuses.length > 0);
      await page.getByRole("button", { name: label, exact: true }).last().click();
      await page.waitForFunction(() => window.whaleSignOutFixture.signouts.length === 2);
      await page.evaluate(() => window.whaleSignOutFixture.signouts[1].resolve());
      await page.locator(".account-capsule:not(.is-signed-in)").waitFor();
      await page.evaluate(() => window.whaleSignOutFixture.statuses[0]({ signedIn: true, name: "OLD ACCOUNT" }));
      assert.equal(await page.locator(".account-capsule.is-signed-in").count(), 0, "late status must not restore old account");
      assert.deepEqual(errors, []);
      console.log(`PASS ${locale} ${style}: confirmation, cancel, duplicate, busy refusal, local signout, stale status`);
      await context.close();
    }
  }
} finally {
  await browser?.close();
  await server.close();
}
