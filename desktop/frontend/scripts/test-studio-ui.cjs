// Run from desktop/frontend with Playwright on NODE_PATH. All data is synthetic.
const { chromium } = require("playwright");
const path = require("node:path");
const fs = require("node:fs/promises");
const assert = require("node:assert/strict");

// Install only into the Vite browser fixture. The desktop build never includes
// the synthetic service. All fields use reserved test values.
function fixture(app) {
  const service = {
    baseUrl: "https://relay.example/team/v1",
    models: [{id:"relay/sample-model", context:65536, tools:true, vision:true},
      {id:"relay/model-with-a-very-long-name/quantized-4bit-context-131072-instruct-2026",context:131072,tools:false}],
    code:""
  };
  const log = window.fixtureLog = [];
  let pending;
  if (location.search.includes("sources")) {
    const trace = window.switchTrace = {ref:"", submitted:[], fail:false, checked:[]};
    const change = app.SetModelForTab.bind(app);
    const send = app.Submit.bind(app);
    app.ModelsForTab = app.Models = async () => ["鲸栈", "relay.example"].flatMap(provider =>
      ["Writer", "Writer-Pro"].map(model => ({
        ref: provider+"/"+model, model, displayName:model, provider,
        current:trace.ref===provider+"/"+model, contextWindow:128000, contextWindowConfirmed:true,
      })));
    app.SetModelForTab = async (id,ref) => {
      trace.checked.push(ref);
      if (trace.fail) throw Error("synthetic source unavailable");
      await change(id,ref);
      trace.ref=ref;
    };
    app.Submit = async input => { trace.submitted.push(trace.ref); return send(input); };
  }
  const job = {id:"j1",kind:"exec_command",label:"整理批次 · 样本一",status:"running",startedAt:Date.now()-35000,finishedAt:0,autoResume:true,truncated:false};
  let owner;
  if (location.search.includes("fresh")) {
    let signedIn=false, activeLogin, finish;
    const relay=window.fixtureRelay={model:"",sent:[]};
    const label=()=>relay.model || (signedIn?"Writer":"");
    const send=app.Submit.bind(app);
    app.Submit=async text=>{relay.sent.push({model:label(),text});return send(text)};
    const account=window.fixtureSignIn={starts:0,reopens:0,cancels:0};
    const user = {signedIn:true,name:"工作账号",email:"studio@example.org",models:["Writer","Writer-Pro"]};
    const listTabs=app.ListTabs.bind(app);
    app.ListTabs=async()=> (await listTabs()).filter(t=>t.active).map(t=>({...t,
      scope:"global",draft:true,topicTitle:"新的会话",topicId:"",workspaceName:"独立工作区",workspaceRoot:"",
      label:label()
    }));
    app.ListProjectTree=async()=>[{key:"global_folder",kind:"global_folder",label:"独立工作区",children:[]}];
    app.ContextUsage=app.ContextUsageForTab=async()=>({used:0,window:0,windowConfirmed:false,sessionTokens:0,compactRatio:0.8});
    app.ContextPanel=async()=>({usedTokens:0,windowTokens:0,windowConfirmed:false,readFiles:[],changes:[],changedFiles:[]});
    app.BalanceForTab=app.Balance=async()=>({available:false});
    app.WhaleStackStatus=async()=>signedIn?user:{signedIn:false};
    window.fixtureSignouts=0;
    app.WhaleStackSignOut=async()=>{
      if (++window.fixtureSignouts === 1) throw Error("whalestack_signout_busy");
      signedIn=false;
    };
    app.WhaleStackRefreshModels=async()=>user;
    app.WhaleStackStartSignIn=async id=>{
      activeLogin=id;
      account.starts++;
      return {device:"fixture-device",code:"TEST-0026",expiresIn:600};
    };
    app.WhaleStackFinishSignIn=async()=>new Promise(resolve=>{finish=resolve;});
    app.WhaleStackCancelSignIn=async id=>{
      if(!activeLogin || id!==activeLogin) throw Error("foreign sign-in");
      activeLogin=undefined;
      account.cancels++;
      finish?.(user); // stale result after cancellation must not sign in
    };
    app.WhaleStackReopenSignIn=async device=>{
      if(device!=="fixture-device") throw Error("foreign device");
      account.reopens++;
    };
    account.complete=()=>{signedIn=true;finish(user)};
    for (const name of ["Meta","MetaForTab"]) {
      const read=app[name].bind(app);
      app[name]=async(...args)=>({...await read(...args),needsModel:!label(),label:label()});
    }
    app.ModelsForTab=app.Models=async()=>relay.model ? [{
      ref:"relay.example/"+relay.model,provider:"relay.example",model:relay.model,displayName:relay.model,current:true
    }] : signedIn ? user.models.map(model=>({
      ref:"鲸栈/"+model,provider:"鲸栈",model,displayName:model,current:model==="Writer"
    })) : [];
    app.NeedsOnboarding=async()=>!label();
  }
  Object.assign(app,{
    async BrowserAvailable(){return true},
    async InspectGatewayModels(address,key){
      log.push("read");
      if (address.includes("empty.example")) return {...service,models:[],code:"empty"};
      return key==="test" ? service : {...service,models:[],code:"auth"};
    },
    async ConnectGateway(input) {
      if (!input.manual && !window.fixtureRelay) {
        if (input.enabled?.length !== 1 || input.enabled[0] !== service.models[1].id) throw Error("selection lost");
      }
      log.push((input.manual ? "manual:" : "listed:") + input.model);
      if (window.fixtureRelay && input.makeDefault && input.key==="test" && input.address===service.baseUrl) {
        window.fixtureRelay.model=input.model;
        return {code:"",applied:true,ref:"relay.example/"+input.model};
      }
      return await new Promise(resolve=>{pending = {resolve,id:input.requestId}});
    },
    async CancelGatewayCheck(id){
      if (!pending || pending.id!==id) throw Error("mismatched cancellation");
      log.push("cancel"); pending.resolve({code:"cancelled"}); pending=undefined; return true;
    },
    async StudioJobsForTab(tab){
      if (location.search.includes("fresh")) return [];
      owner ||= tab;
      return tab===owner ? [{...job}] : [];
    },
    async DisableStudioJobResume(){job.autoResume=false; log.push("disable")},
    async StopStudioJob(){job.status="killed";job.autoResume=false;job.finishedAt=Date.now();log.push("stop")},
    async StudioJobOutput(){return {status:job.status, output:"12 / 32 · sample output", truncated:false}},
  });
}

async function walk(page,shot) {
  const loc = s=>page.locator(s).first();
  const click = async s=>loc(s).click();
  const press = async key=>page.keyboard.press(key);
  const fit = async s=>{
    const {width,height}=page.viewportSize();
    // Measure only after Chromium has applied the new dynamic viewport units.
    await page.waitForFunction(([w,h])=>innerWidth===w && innerHeight===h,[width,height]);
    await page.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))));
    const rect = await loc(s).boundingBox();
    assert.ok(rect && rect.x>=-1 && rect.y>=-1 && rect.x+rect.width<=width+1 && rect.y+rect.height<=height+1, s+" outside viewport "+JSON.stringify(rect));
  };
  const closeDialog = async s=>{
    await press("Escape");
    await loc(s).waitFor({state:"hidden"});
  };
  assert.deepEqual(await page.evaluate(()=>window.fixtureLog),[]);
  await apiFromSettings(page);
  const address=loc("#studio-address");
  await address.fill("relay.example/team/v1/chat/completions");
  await press("Enter");
  const key=loc(".studio-connect input[type=password]");
  assert.ok(await key.evaluate(el=>document.activeElement===el));
  await key.fill("synthetic-invalid");
  await press("Enter");
  await loc(".studio-connect [role=alert]").waitFor();
  await key.fill("test");
  await press("Enter");
  const catalog = page.locator("dialog.source-catalog");
  await catalog.getByRole("checkbox").first().check();
  await catalog.getByRole("checkbox").last().check();
  await shot("select-models");
  await catalog.locator(".btn--primary").click();
  await loc("#studio-model").waitFor();
  await shot("auth");
  assert.equal(await page.locator("#studio-model option").count(), 2);
  await click(".studio-connect-end footer button:first-child");
  await loc(".source-advanced .provider-editor").waitFor();
  assert.equal(await loc(".source-advanced input[type=password]").inputValue(), "test");
  assert.equal(await page.locator(".source-advanced .source-models > div").count(), 2);
  await shot("advanced-draft");
  await click(".source-advanced .prov-card__actions button:first-child");
  assert.equal(await key.inputValue(),"test");
  await page.setViewportSize({width:760,height:480});
  await fit(".studio-connect [role=status]");
  await fit(".studio-connect .studio-primary");
  await shot("short-api");
  await page.setViewportSize({width:1280,height:820});
  await click(".studio-primary");
  await loc(".studio-connect .studio-spin").waitFor();
  await press("Escape");
  await loc(".studio-connect .studio-spin").waitFor({state:"hidden"});
  await address.fill("empty.example");
  assert.equal(await key.inputValue(),"");
  await key.fill("test");
  await press("Enter");
  await loc(".studio-connect input#studio-model").waitFor();
  await page.setViewportSize({width:760,height:480});
  await fit(".studio-connect [role=alert]");
  await fit(".studio-connect .studio-primary");
  await page.setViewportSize({width:1280,height:820});
  await loc("#studio-model").fill("manual-fixture");
  await fit(".studio-connect");
  await shot("services");
  await click(".studio-primary");
  await loc(".studio-connect .studio-spin").waitFor();
  await press("Escape");
  await loc(".studio-connect .studio-spin").waitFor({state:"hidden"});
  await closeDialog(".studio-connect");
  await loc(".settings-modal").waitFor();
  await closeDialog(".settings-modal");
  assert.deepEqual(await page.evaluate(()=>window.fixtureLog),["read","read","listed:relay/sample-model","cancel","read","manual:manual-fixture","cancel"]);
  await click(".modelsw:not(.effortsw) .modelsw__trigger");
  await page.locator('.modelsw__menu--portal[data-ready="true"]').waitFor();
  await fit(".modelsw__menu--portal");
  await shot("picker");
  await closeDialog(".modelsw__menu--portal");
  if (await page.locator(".modern-chrome__menu summary").first().isVisible()) {
    await page.locator(".modern-chrome__menu summary").nth(2).click();
    await fit(".modern-chrome__menu[open] .modern-chrome__menu-panel");
    await shot("menu");
    await page.getByRole("menuitem",{name:"后台任务"}).click();
  } else await page.evaluate(()=>window.dispatchEvent(new CustomEvent("orca:open-jobs")));
  await loc('[role="dialog"],dialog[open]').waitFor();
  await shot("jobs");
  await click('.studio-jobs__actions [aria-expanded="false"]');
  await page.getByText("12 / 32 · sample output").waitFor();
  await click('.studio-jobs__actions [aria-description]');
  await loc('.studio-jobs__actions [aria-description]').waitFor({state:"detached"});
  assert.ok(await loc(".studio-jobs__stop").isVisible());
  await shot("jobs-output");
  await click('.studio-jobs__stop');
  await loc(".studio-jobs__stop").waitFor({state:"detached"});
  assert.deepEqual(await page.evaluate(()=>window.fixtureLog.slice(-2)),["disable","stop"]);
  await press("Escape");
  await page.locator(".sidebar__navitem").last().click();
  await loc(".settings-modal").waitFor();
  await page.waitForTimeout(350);
  await fit(".settings-modal");
  await shot("settings");
  const nav=page.locator('.settings-center__navitem:not([aria-haspopup="dialog"])');
  const overflow = [];
  for (const item of await nav.all()) {
    const label = (await item.locator("span").first().innerText()).trim();
    await item.click();
    assert.equal(await item.getAttribute("aria-current"),"page");
    const row = await item.boundingBox();
    assert.ok(row.height >= 24 && row.width > 0, "unusable navigation row: "+label);
    await page.waitForTimeout(160);
    const metrics=await loc(".settings-center__content").evaluate(el=>[el.clientWidth,el.scrollWidth]);
    if (metrics[1]>metrics[0]+2) overflow.push([label,...metrics]);
    if (label==="外观") {
      const original = await page.evaluate(()=>document.documentElement.dataset.uiStyle);
      assert.ok(["modern","classic"].includes(original));
      await shot("appearance");
      for (const next of [original === "classic" ? "modern" : "classic",original]) {
        await page.getByRole("button",{name:next==="classic"?"经典":"现代",exact:true}).click();
        await page.waitForFunction(next=>localStorage.getItem("orca-ui-style")===next,next);
        assert.equal(await page.evaluate(()=>document.documentElement.dataset.uiStyle),original);
        await page.locator(".settings-modal").getByRole("button",{name:/稍后|以后/}).click();
      }
    }
  }
  assert.deepEqual(overflow, [], "scrolling settings pages: "+JSON.stringify(overflow));
  assert.equal(await page.locator(".sidebar__navitem").count(), 2);
  await page.locator(".settings-center__nav").getByRole("button",{name:"归档的对话"}).click();
  await loc(".settings-modal").waitFor({state:"hidden"});
  assert.equal(await loc(".history-modal__title").innerText(), "归档的对话");
  await click(".history-modal__head button[aria-label]");
  await loc(".history-modal").waitFor({state:"hidden"});
  await page.locator(".app-chrome").getByRole("button",{name:"历史",exact:true}).click();
  assert.equal(await loc(".history-modal__title").innerText(), "历史");
  await click(".history-modal__head button[aria-label]");
  await loc(".history-modal").waitFor({state:"hidden"});
  await page.evaluate(()=>window.dispatchEvent(new CustomEvent("orca:manage-models")));
  await loc(".studio-quick-add").waitFor();
  await shot("providers");
  await click(".studio-quick-add");
  await loc(".studio-connect").waitFor();
  await closeDialog(".studio-connect");
  await loc(".settings-modal").waitFor();
  await closeDialog(".settings-modal");
  const textarea=loc(".composer-card textarea");
  await textarea.fill("展示本地测试的结果，并附一份 Markdown 摘要。");
  await press("Enter");
  await page.locator(".chat-pane:not([data-studio-empty])").waitFor();
  await loc(".turn-actions").waitFor({timeout:15000});
  await page.waitForFunction(()=>document.querySelector(".composer-card textarea").value==="");
  await fit(".turn-actions");
  await fit(".composer-card");
  await shot("chat");
  await textarea.fill("一段很长的输入。".repeat(450));
  await fit(".composer-card");
  await shot("long");
  await textarea.fill("");
  await page.waitForTimeout(500);
}

async function apiFromSettings(page) {
  await page.locator(".sidebar__navitem").last().click();
  await page.locator(".settings-center__navitem > span").filter({hasText:/^模型$/}).click();
  await page.locator(".studio-quick-add").click();
}

async function dismissSettings(page) {
  await page.locator(".settings-modal").waitFor();
  await page.keyboard.press("Escape");
  await page.locator(".settings-modal").waitFor({state:"detached"});
}

async function firstRelay(page,shot) {
  const area=page.locator(".composer-card textarea").first();
  const draft="请核对以下合成样例。";

  await area.fill(draft);
  await apiFromSettings(page);
  const address=page.locator("#studio-address");
  assert.equal(await address.inputValue(),"");
  assert.match(await address.getAttribute("placeholder"),/^https:\/\//);
  await address.fill("relay.example/team/v1/chat/completions");
  await page.locator("#studio-key").fill("test");
  await page.locator("#studio-key").press("Enter");
  const picker = page.locator(".source-catalog");
  await picker.getByRole("checkbox").first().check();
  await picker.locator(".btn--primary").click();
  await page.locator("select#studio-model").waitFor();
  assert.equal(await address.inputValue(),"https://relay.example/team/v1");
  await page.locator("dialog.studio-connect .studio-primary").click();
  await page.locator(".studio-connect").waitFor({state:"detached"});
  await dismissSettings(page);
  await page.waitForFunction(()=>document.querySelector(".modelsw:not(.effortsw) .modelsw__label")?.textContent.includes("sample-model"));
  assert.equal(await area.inputValue(),draft);
  assert.deepEqual(await page.evaluate(()=>window.fixtureRelay.sent),[]);
  assert.deepEqual(await page.evaluate(()=>window.fixtureLog),["read","listed:relay/sample-model"]);
  assert.equal(await page.locator(".account-capsule.is-signed-in").count(),0);
  await shot("first-relay");
  await area.press("Enter");
  await page.waitForFunction(()=>window.fixtureRelay.sent.length===1);
  assert.deepEqual(await page.evaluate(()=>window.fixtureRelay.sent),[{model:"relay/sample-model",text:draft}]);
}

async function signIn(page,shot) {
  const button = page.locator(".account-capsule:not(.is-signed-in)").first();
  await button.click();
  await page.getByText("TEST-0026").waitFor();
  await page.locator(".account-popover__link").click();
  await page.locator(".account-popover__text:not(.account-popover__link)").click();
  await page.locator(".account-popover").waitFor({state:"hidden"});
  assert.equal(await page.locator(".account-capsule.is-signed-in").count(),0);
  await button.click();
  await page.getByText("TEST-0026").waitFor();
  await page.evaluate(()=>window.fixtureSignIn.complete());
  await page.locator(".account-capsule.is-signed-in").waitFor();
  await button.waitFor({state:"detached"});
  await page.locator(".account-capsule").click();
  await page.locator(".account-popover__chip").first().waitFor();
  assert.deepEqual(await page.locator(".account-popover__chip").allTextContents(),["Writer","Writer-Pro"]);
  assert.deepEqual(await page.evaluate(()=>JSON.parse(JSON.stringify(window.fixtureSignIn))),{starts:2,reopens:1,cancels:1});
  assert.deepEqual(await page.evaluate(()=>window.fixtureLog),[]);
  await shot("signed-in");
  await page.keyboard.press("Escape");
  await page.locator(".account-popover").waitFor({state:"hidden"});
  const area=page.locator(".composer-card textarea").first();
  const draft="未发送的草稿";
  await area.fill(draft);
  await page.locator(".account-capsule.is-signed-in").click();
  await page.getByRole("button",{name:"仅退出此设备",exact:true}).click();
  const confirm=page.locator(".account-popover__text").filter({hasText:"仅退出此设备"});
  await confirm.click();
  await page.locator(".account-popover [role=alert]").filter({hasText:"标题"}).waitFor();
  assert.equal(await page.locator(".account-capsule.is-signed-in").count(),1);
  assert.equal(await area.inputValue(),draft);
  await confirm.click();
  await button.waitFor();
  assert.equal(await page.locator(".account-capsule.is-signed-in").count(),0);
  assert.equal(await area.inputValue(),draft);
  assert.equal(await page.evaluate(()=>window.fixtureSignouts),2);
  assert.deepEqual(await page.evaluate(()=>window.fixtureRelay.sent),[]);
}

async function sources(page,shot) {
  const picker=page.locator(".modelsw:not(.effortsw) .modelsw__trigger").first();
  const area=page.locator(".composer-card textarea").first();
  const menu=page.locator(".modelsw__menu--portal [role=listbox]");
  async function choose(ref) {
    await picker.click();
    await menu.locator('button[title="'+ref+'"]').click();
  }
  await choose("relay.example/Writer");
  await page.waitForFunction(()=>window.switchTrace.ref==="relay.example/Writer");
  await page.waitForFunction(()=>document.querySelector(".modelsw:not(.effortsw) .modelsw__label")?.textContent.includes("relay.example"));
  await picker.click();
  await menu.locator('button[aria-selected=true][title="relay.example/Writer"]').waitFor();
  await menu.locator('[role=option]').first().waitFor();
  await shot("sources");
  assert.equal(await menu.isVisible(),true);
  assert.equal(await menu.locator('button[aria-selected=true]').getAttribute('title'),"relay.example/Writer");
  assert.deepEqual(await page.evaluate(()=>window.switchTrace.checked),["relay.example/Writer"]);
  await page.keyboard.press("Escape");
  await area.fill("整理以下合成数据。");
  await area.press("Enter");
  await page.waitForFunction(()=>window.switchTrace.submitted.length===1);
  await page.evaluate(()=>{window.switchTrace.fail=true});
  await choose("鲸栈/Writer-Pro");
  await page.locator(".turn-actions").first().waitFor({timeout:15000});
  const message="合成消息二";
  await area.fill(message);
  await area.press("Enter");
  await page.waitForFunction(()=>window.switchTrace.checked.at(-1)==="鲸栈/Writer-Pro");
  await page.waitForFunction(()=>!document.querySelector(".modelsw:not(.effortsw) .modelsw__label")?.textContent.includes("Writer-Pro"));
  assert.match(await picker.innerText(),/relay\.example.*Writer/);
  assert.equal(await area.inputValue(),message);
  assert.deepEqual(await page.evaluate(()=>window.switchTrace.submitted),["relay.example/Writer"]);
  await page.evaluate(()=>{window.switchTrace.fail=false});
  await choose("鲸栈/Writer-Pro");
  await page.waitForFunction(()=>window.switchTrace.ref==="鲸栈/Writer-Pro");
  await area.press("Enter");
  await page.waitForFunction(()=>window.switchTrace.submitted.length===2);
  assert.deepEqual(await page.evaluate(()=>window.switchTrace.submitted),["relay.example/Writer","鲸栈/Writer-Pro"]);
}

async function main() {
  const { createServer } = await import("vite");
  const server = await createServer({ logLevel:"error",server:{host:"127.0.0.1",port:54162,strictPort:false,open:false,hmr:false,watch:null} });
  let browser;
  try {
    await server.listen();
    const origin = new URL(server.resolvedUrls.local[0]).origin;
    const output = path.resolve(process.env.STUDIO_SHOTS || "../../.tmp/studio-checks");
    await fs.mkdir(output,{recursive:true});
    browser = await chromium.launch({ channel:process.env.CHROME_CHANNEL || "msedge",headless:true,args:["--disable-gpu","--disable-background-networking"] });
    const errors = [], outbound=[];
    for (const style of ["modern", "classic"]) {
      const page = await browser.newPage({ locale: "zh-CN", viewport: {width:1280,height:820}, reducedMotion:"reduce" });
      page.setDefaultTimeout(14000);
      page.on("pageerror", err=> errors.push(err.message.slice(0,280)));
      await page.route("**/*",route=>{
        const url=new URL(route.request().url());
        if (url.origin===origin || ["blob:","data:"].includes(url.protocol)) return route.continue();
        outbound.push(url.origin);
        return route.abort();
      });
      await page.route(/\/src\/lib\/bridge\.ts(\?|$)/, async route=>{
        const response = await route.fetch();
        await route.fulfill({response,body:(await response.text())+"\n("+fixture.toString()+")(getMock());\n"});
      });
      await page.addInitScript(style=>localStorage.setItem("orca-ui-style",style),style);
      const shot = async name=>{
        await page.evaluate(()=>document.fonts.ready);
        await page.screenshot({path:path.join(output,style+"-"+name+".png"),animations:"disabled"});
      };
      await page.goto(origin+"?fresh", {waitUntil:"networkidle"});
      await page.waitForTimeout(600);
      const modal = page.locator("dialog.studio-connect");
      assert.equal(await modal.count(),0);
      assert.equal(await page.locator(".studio-source-actions button").count(),0);
      assert.equal(await page.getByText(/查找本机服务|连接本地模型|LM Studio|Ollama/).count(),0);
      await shot("fresh");
      await apiFromSettings(page);
      await modal.waitFor();
      await shot("setup");
      await modal.locator("footer button:first-child").click();
      await modal.locator(".source-advanced .provider-editor").waitFor();
      await page.keyboard.press("Escape");
      await modal.locator("#studio-address").waitFor();
      await page.keyboard.press("Escape");
      await modal.waitFor({state:"detached"});
      await dismissSettings(page);
      try { await firstRelay(page,shot); }
      catch(error){await shot("failed-relay");console.error(errors);throw error;}
      await page.goto(origin+"?fresh", {waitUntil:"networkidle"});
      try { await signIn(page,shot); }
      catch(error){await shot("failed-login");console.error(errors);throw error;}
      await page.goto(origin,{waitUntil:"networkidle"});
      await page.waitForTimeout(600);
      assert.equal(await page.locator(".studio-source-actions button").count(),0);
      await shot("blank");
      console.log(style,await page.evaluate(()=>{
        const sizes = {};
        for (const sel of ['.layout','.app-chrome','.modern-chrome__brand','.sidebar','.chat-pane','.main','.transcript','.welcome','.footer','.composer-card','textarea','.workspace-dock']) {
          const el = document.querySelector(sel);
          if (!el) continue;
          const {x,y,width,height} = el.getBoundingClientRect();
          sizes[sel] = [x,y,width,height].map(Math.round);
        }
        return sizes;
      }));
      if (process.env.STUDIO_QUICK) { await page.close(); continue; }
      if (process.env.STUDIO_WALK !== "0") {
        try { await walk(page,shot); }
        catch(error) { await shot("failed"); console.error(errors); throw error; }
        await page.goto(origin+"?sources",{waitUntil:"networkidle"});
        try { await sources(page,shot); }
        catch (error) { await shot("source-failed"); console.error(await page.evaluate(()=>window.switchTrace)); throw error; }
        await page.goto(origin,{waitUntil:"networkidle"});
      }
      await page.setViewportSize({width:1860,height:1080});
      await page.waitForTimeout(300);
      await shot("wide");
      await page.setViewportSize({width:760,height:480});
      await page.waitForTimeout(350);
      await shot("small");
      await page.setViewportSize({width:390,height:740});
      await page.waitForTimeout(350);
      await shot("narrow");
      await page.close();
    }
    assert.deepEqual(errors,[]);
    assert.deepEqual(outbound,[]);
    console.log("UI screenshots:",output);
  } finally {
    await browser?.close();
    await server.close();
  }
}
main().catch(e=>{console.error(e);process.exitCode=1;});
