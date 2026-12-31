// Exercise the real renderer with an offline, synthetic context measurement.
const { chromium } = require("playwright");
const assert = require("node:assert/strict");

async function run() {
  const { createServer } = await import("vite");
  const server = await createServer({logLevel:"error", server:{
    host:"127.0.0.1", open:false, port:54184, hmr:false, watch:null,
  }});
  let browser;
  try {
    await server.listen();
    const origin = server.resolvedUrls.local[0];
    browser = await chromium.launch({channel:process.env.CHROME_CHANNEL || "msedge",
      args:["--disable-gpu", "--disable-background-networking"]});
    const errors = [];
    for (const [platform, style, reducedMotion, locale] of [
      ["windows","modern","no-preference","zh-CN"],
      ["windows","classic","reduce","en-US"],
      ["linux","modern","no-preference","zh-CN"],
      ["darwin","modern","no-preference","en-US"],
    ]) {
      const page = await browser.newPage({locale, reducedMotion, viewport:{width:1280,height:800}});
      page.setDefaultTimeout(9000);
      page.on("pageerror", err=>errors.push(err.message));
      await page.addInitScript(style=>localStorage.setItem("orca-ui-style",style),style);
      await page.route("**/*",route=>route.request().url().startsWith(origin) ? route.continue() : route.abort());
      await page.route(/\/src\/lib\/bridge\.ts(\?|$)/, async route=>{
        const response = await route.fetch();
        await route.fulfill({response,body:(await response.text())+`
          const svc = getMock(), panel = svc.ContextPanel.bind(svc);
          svc.ContextPanel = async tab => ({...await panel(tab), mock:false, contextUsedAvailable:true,
            usedTokens:42124, windowConfirmed:true, windowTokens:1048576,
            composition:{system:4,tools:16,reasoning:7,assistant:23,user:3,tool:47}});
        `});
      });
      await page.goto(origin+"?platform="+platform,{waitUntil:"networkidle"});
      const input = page.locator(".composer-card textarea").first();
      await input.fill("Describe the synthetic fixture.");
      await input.press("Enter");
      await page.locator(".turn-actions").first().waitFor({timeout:15000});
      const button = page.locator(".usage-disclosure");
      const track = page.locator(".context-panel__usage-track");
      await track.waitFor();
      if (platform !== "windows") {
        assert.equal(await button.count(),0);
        assert.equal(await page.locator("html[data-study]").count(),0);
      } else {
        await page.locator(".usage-disclosure:enabled").waitFor();
        const read = () => track.evaluate(el=>{
          const style=getComputedStyle(el);
          return [el.offsetHeight, style.filter, style.outlineColor, style.transitionDuration];
        });
        const start=await read();
        assert.equal(start[0],7);
        await track.hover();
        await page.waitForTimeout(180);
        const hover=await read();
        assert.notEqual(start[1],hover[1]);
        assert.notEqual(start[2],hover[2]);
        if (reducedMotion==="reduce") assert.equal(start[3],"0s");
        await track.click();
        await page.waitForTimeout(220);
        assert.equal((await read())[0],14);
        const amounts=await page.locator(".usage-amount").allTextContents();
        assert.equal(amounts.length,6);
        assert.equal(amounts.reduce((n,v)=>n+Number(v.replace(/\D/g,"")),0),42124);
        assert.equal(await page.locator(".usage-fold").evaluate(el=>el.offsetHeight>100),true);
        if (process.env.MOTION_SHOTS) await page.screenshot({path:process.env.MOTION_SHOTS+"/"+style+"-context.png"});
        await button.press("Space");
        await page.waitForTimeout(185);
        assert.equal((await read())[0],7);
        await button.press("Enter");
        await button.evaluate(async el=>{for(let i=0;i<7;i++){el.click();await new Promise(r=>setTimeout(r,25));}});
        await page.waitForTimeout(220);
        assert.equal(await page.locator(".usage-fold").evaluate(el=>el.offsetHeight),0);
      }
      await page.close();
      console.log("PASS",platform,style,reducedMotion,locale);
    }
    assert.deepEqual(errors,[]);
  } finally {
    await browser?.close();
    await server.close();
  }
}
run().catch(err=>{console.error(err);process.exitCode=1;});
