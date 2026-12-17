// Test the React shell with deterministic synthetic receipts. Native browser
// operations and relay settlement have separate opt-in integration tests.
const qa = require('./transcript-layout.browser.cjs');
const fs = require('node:fs/promises');
const path = require('node:path');

function sessionFixture(mock) {
  const f = window.__sessionFixture = {
    levels: ['auto', 'none', 'low', 'high', 'xhigh'], defaultLevel: 'xhigh',
    displayName: 'Qwen4-35B-A3B-uncensored-Q5_K_M-engram_Q8',
    current: 'auto', source: 'catalog', capacity: 1048576, charges: 0, receipts: 14,
    page: { supported: true, tabs: [], activeTabId: '', busy: false, downloads: [], uploads: [], error: '' },
  };
  const ref = '鲸栈/lens-main';
  const oldContext = mock.ContextUsageForTab.bind(mock);
  mock.ContextUsageForTab = async id => ({
    ...await oldContext(id), window: 262144, windowConfirmed: true, used: 15474,
    contextUsedAvailable: true, contextUsedSource: 'last_request', modelRef: ref,
    promptTokens: 15357, completionTokens: 117, reasoningTokens: 30, totalTokens: 15474,
    sessionTokens: 189000, sessionStats: {
      promptTokens: 180000, completionTokens: 9000, totalTokens: 189000, reasoningTokens: 3120,
      reasoningTokensAvailable: true, reasoningTokensPartial: false, cacheHitTokens: 152000, cacheMissTokens: 28000,
      requestCount: 14, usageRequestCount: 14, turnCount: 3, toolCount: 11, toolDurationMs: 6400,
      modelDurationMs: 29600, averageTTFTMs: 600, outputTPS: 235, ttftSampleCount: 14,
      outputTPSSampleCount: 14, modelDurationSampleCount: 14, missing: [],
    },
  });
  mock.ModelsForTab = async () => [{
    provider: '鲸栈', model: 'lens-main', displayName: f.displayName, ref, current: true,
    contextSource: 'gateway', contextWindowConfirmed: true, contextWindow: f.capacity,
  }];
  mock.WhaleStackStatus = async () => ({ signedIn: true, name: 'ORCA QA', models: ['lens-main'] });
  mock.WhaleStackRefreshModels = async () => ({ name: '鲸栈', models: ['lens-main'] });
  mock.WhaleStackSessionCost = async tabId => {
    f.charges++;
    return {
      tabId, sessionId: 'demo', currency: 'CNY', scope: 'tracked_requests', requests: f.untracked ? 0 : 14,
      allTrackedSettled: f.receipts === 14 && !f.conflict, error: f.conflict ? 'whalestack_receipt_attribution_unknown' : '',
      settledRequests: f.receipts, pendingRequests: f.untracked ? 0 : 14 - f.receipts, unknownRequests: 0, reconcileRequests: 0,
      settled: f.receipts ? '0.018239' : '0.000000', cashSettled: '0.012300', giftSettled: '0.005939',
      wallet: { supported: true, currency: 'CNY', billingExempt: false, giftScopeKnown: true,
        cashBalance: '18.659900', cashAvailable: '17.659900', cashHeld: '1.000000', giftBalance: '8.000000',
        giftAvailable: '7.000000', giftHeld: '1.000000', applicableGift: '2.000000', keyGroupId: 3 },
    };
  };
  mock.EffortForTab = async () => ({
    source: f.source, supported: true, current: f.current, default: f.source === 'catalog' ? f.defaultLevel : 'auto', levels: f.levels,
  });
  mock.SetEffortForTab = async (_id, level) => { f.current = level; };
  mock.GetBrowserState = async () => structuredClone(f.page);
  mock.SetBrowserViewport = async (_id, bounds) => { f.viewport = bounds; };
  mock.BrowserCommand = async (_id, command) => {
    if (command.op === 'new') {
      f.page.tabs.push({ id: 'user', title: 'User tab', url: command.value || 'about:blank', zoom: 1 });
      f.page.activeTabId = 'user';
    } else if (command.op === 'select') f.page.activeTabId = command.tabId;
    return structuredClone(f.page);
  };
}

async function fits(report, label, locator) {
  const bounds = await locator.evaluate(e => {
    const r = e.getBoundingClientRect();
    return { x: r.x, y: r.y, w: r.width, h: r.height, vw: innerWidth, vh: innerHeight, overflow: e.scrollWidth - e.clientWidth };
  });
  qa.check(report, bounds.x >= -1 && bounds.y >= -1 && bounds.x + bounds.w <= bounds.vw + 1 &&
    bounds.y + bounds.h <= bounds.vh + 1 && bounds.w > 0 && bounds.overflow <= 1, label, bounds);
}

async function scenario(browser, url, report, output, style, language, width) {
  const zh = language === 'zh';
  const name = [style, language, width].join('-');
  const history = [
    { role: 'user', turnId: 'one', content: zh ? '帮我看一下本周的交付情况。' : 'How did this week’s deliveries go?' },
    { role: 'assistant', turnId: 'one', content: zh ? '本周交付了 **14 个订单**，其中 12 个按时送达。\n\n| 区域 | 订单 | 按时 |\n|---|---:|---:|\n| 华东 | 8 | 7 |\n| 华南 | 6 | 5 |' : '**14 orders** shipped this week. 12 arrived on time.' },
    { role: 'user', turnId: 'two', content: zh ? '哪两单晚了？' : 'Which two arrived late?' },
    { role: 'assistant', turnId: 'two', content: zh ? '单号 A-019 和 A-031 都晚了一天。' : 'A-019 and A-031 arrived one day late.' },
  ];
  const { page, context } = await qa.appPage(browser, report, {
    url, style, language, width, history, browserAvailable: true, beforeMount: sessionFixture,
  });
  const capture = s => qa.screenshot(page, report, output, name + '-' + s + '.png');
  const closePanel = () => page.locator('.dock-header > .dock-icon:last-child').click();
  const trigger = page.locator('.effortsw__trigger');
  const wallet = page.locator('.session-rail__pill--wallet');
  const globe = page.locator('[data-browser-state]');
  try {
    await wallet.filter({hasText: '17.66'}).waitFor();
    if (await page.locator('.workbench-dock').isVisible()) await closePanel();
    await qa.settle(page);
    await fits(report, name + ' footer', page.locator('.session-rail'));
    await fits(report, name + ' composer selector', trigger);
    qa.check(report, (await wallet.innerText()).includes('0.02'), name + ' two decimal spend');
    await trigger.click();
    const list = page.locator('.effortsw__menu');
    await list.getByRole('option').last().waitFor();
    await qa.settle(page);
    await fits(report, name + ' effort popover', list);
    const optionNames = () => list.getByRole('option').evaluateAll(items => items.map(i => i.dataset.level));
    const levels = await optionNames();
    qa.check(report, levels.join(',') === 'auto,none,low,high,xhigh', name + ' Qwen4 only distinct efforts', {levels});
    const size = await list.evaluate(el => ({width:el.clientWidth, overflow:el.scrollWidth-el.clientWidth}));
    qa.check(report, size.width >= 210 && size.overflow <= 1, name + ' full width non-scrolling effort menu', size);
    if (zh) await capture('effort');
    await list.locator('[data-level=xhigh]').click();
    await trigger.filter({hasText:'xhigh'}).waitFor();
    for (const [kind, evidence] of [['speed', ['235','11','TTFT']], ['tokens', ['152,000','28,000','84%']], ['wallet', ['17.659900','7.000000','2.000000','0.018239']]]) {
      await page.locator('.session-rail__pill--' + kind).click();
      const popup = page.locator('.session-rail__popover');
      await popup.waitFor();
      await qa.settle(page);
      await fits(report, name + ' ' + kind, popup);
      const body = await popup.innerText();
      qa.check(report, evidence.every(x => body.includes(x)), name + ' ' + kind + ' details', {body});
      if (zh && (width === 1366 || width === 760)) await capture(kind);
      await page.keyboard.press('Escape');
      await popup.waitFor({state:'hidden'});
    }
    await page.evaluate(() => {
      Object.assign(window.__sessionFixture, {levels:['auto','low','medium','high','xhigh','max'], source:'manual', current:'auto'});
      window.dispatchEvent(new Event('orca:whalestack-models'));
    });
    await trigger.click();
    await list.waitFor();
    await qa.settle(page);
    qa.check(report, await list.getByRole('option').count() === 6 && !await list.locator('select').count(), name + ' manual levels in composer');
    await list.getByRole('option', {name:'high', exact:true}).click();
    await trigger.filter({hasText:'high'}).waitFor();
    if (!await page.locator('.workbench-dock').isVisible()) {
      await page.locator('.modern-chrome__workspace-actions button[aria-pressed], .app-chrome__panel-toggle--right').click();
    }
    const panel = page.locator('.workbench-dock--context');
    await panel.waitFor();
    await qa.settle(page);
    await fits(report, name + ' overview', panel);
    const occupancy = panel.locator('.context-panel__usage-copy');
    const totals = await panel.locator('.context-panel__breakdown').innerText();
    const used = await occupancy.innerText();
    qa.check(report, used.includes('15,474') && used.includes('1,048,576'), name + ' current occupancy and live limit', {used});
    qa.check(report, ['180,000','5,880','3,120','189,000'].every(s=>totals.includes(s)), name + ' lifetime totals', {totals});
    const colors = await panel.locator('.session-distribution span').evaluateAll(els => els.map(s=>getComputedStyle(s).backgroundColor));
    qa.check(report, new Set(colors).size === 3 && !colors.includes('rgba(0, 0, 0, 0)'), name + ' accounting colors', {colors});
    qa.check(report, !await panel.getByRole('tab').count(), name + ' standalone overview');
    if (zh || width === 1024) await capture('overview');
    await page.evaluate(() => {
      Object.assign(window.__sessionFixture,{capacity:262144, levels:['auto','none','low','medium','xhigh'], defaultLevel:'medium',
        displayName:'Qwen3.8-Flash-Next-IQ3_S', current:'auto', source:'catalog'});
      window.dispatchEvent(new Event('orca:whalestack-models'));
    });
    await occupancy.filter({hasText:'262,144'}).waitFor();
    await panel.locator('.dock-add').click();
    await page.locator('.dock-start').waitFor();
    await qa.settle(page);
    await fits(report,name + ' tool choices',page.locator('.dock-start__choices'));
    if (zh) await capture('new');
    await page.locator('.dock-start__choices button').nth(1).click();
    await page.locator('.workbench-dock--sideChat').waitFor();
    await page.locator('.dock-add').click();
    await page.locator('.dock-start__choices button').first().click();
    await page.locator('.dock-tab.is-selected').filter({hasText:'User tab'}).waitFor();
    await qa.settle(page);
    qa.check(report, await page.locator('.dock-tabs [role=tab]').count() === 2, name + ' chat plus user browser tab');
    await closePanel();
    await page.locator('[data-browser-state=background]').waitFor();
    await globe.click();
    await page.locator('.dock-tab.is-selected').filter({hasText:'User tab'}).waitFor();
    await page.locator('.dock-header > .dock-icon').first().click();
    await panel.waitFor();
    await closePanel();
    await qa.settle(page);
    await trigger.filter({hasText:'medium'}).waitFor();
    await trigger.click();
    await list.waitFor();
    const flash = await optionNames();
    qa.check(report, flash.join(',') === 'auto,none,low,medium,xhigh', name + ' switched to Flash-Next distinct levels', {flash});
    await page.keyboard.press('Escape');
    await list.waitFor({state:'hidden'});
    if (width === 1366 && zh) {
      await page.evaluate(()=>{window.__sessionFixture.conflict=true;});
      await wallet.click();
      await wallet.filter({hasText: '本对话已结算'}).waitFor();
      await page.keyboard.press('Escape');
      await page.locator('.session-rail__popover').waitFor({state:'hidden'});
      await page.evaluate(()=>{Object.assign(window.__sessionFixture,{receipts:0,conflict:false,untracked:true});});
      await wallet.click();
      await wallet.filter({hasText:'暂无回执'}).waitFor();
      qa.check(report, !(await wallet.innerText()).includes('¥0.00'), name+' missing history not recorded as free');
      await page.keyboard.press('Escape');
      await page.locator('.session-rail__popover').waitFor({state:'hidden'});
      await page.evaluate(()=>{window.__sessionFixture.untracked=false;});
      await wallet.click();
      const popup = page.locator('.session-rail__popover');
      await popup.waitFor();
      await wallet.filter({hasText:'结算中'}).waitFor();
      await qa.settle(page);
      qa.check(report, !(await wallet.innerText()).includes('¥0.00'), name + ' unsettled charge is not zero');
      await page.keyboard.press('Escape');
      await page.reload();
      await wallet.waitFor();
      qa.check(report, (await page.locator('.session-rail__pill--tokens').innerText()).includes('189'), name + ' reload receives lifetime usage');
    }
    report.cases.push(name);
  } catch (error) {
    await capture('failure');
    console.error('case', name, report.pageErrors.slice(-2), report.consoleErrors.slice(-2));
    throw error;
  } finally { await context.close(); }
}

(async () => {
  const { url } = qa.configuration();
  const output = path.resolve(process.argv[3] || path.join(__dirname, '../../../../.tmp/session-workspace-qa'));
  await fs.mkdir(output, {recursive:true});
  const report = qa.newReport('session-workspace');
  const browser = await qa.chromium.launch({headless:true,executablePath:qa.executablePath});
  try {
    for (const style of ['modern','classic']) for (const language of ['zh','en']) for (const width of [1366,760,1024,1920]) {
      await scenario(browser,url,report,output,style,language,width);
    }
  } finally { await browser.close(); }
  await qa.finish(report,output,'report.json');
})().catch(error=>{console.error(error);process.exitCode=1;});
