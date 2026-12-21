// Test the React shell with deterministic synthetic receipts. Native browser
// operations and relay settlement have separate opt-in integration tests.
const qa = require('./transcript-layout.browser.cjs');
const fs = require('node:fs/promises');
const path = require('node:path');

async function sessionFixture(mock) {
  await mock.SetToolApprovalMode('yolo');
  const listTabs = mock.ListTabs.bind(mock);
  let runningTab, turnId;
  mock.ListTabs = async () => (await listTabs()).map(tab => tab.id === runningTab ? {...tab, running:true} : tab);
  mock.TurnStatusForTab = async id => ({running:id === runningTab, turnId});
  mock.SubmitDisplayToTab = mock.SubmitToTab = async id => {
    runningTab = id;
    turnId = turnId ? 'end-qa' : 'progress-qa';
  };
  const relay = window.__browserRegression.emit;
  window.__browserRegression.emit = event => {
    if (event.kind === 'turn_done') runningTab = undefined;
    relay(event);
  };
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
    composition: {system: 100, tools: 200, reasoning: 300, assistant: 150, user: 50, tool: 200},
    sessionTokens: 189000, sessionStats: {
      promptTokens: 180000, completionTokens: 9000, totalTokens: 189000, reasoningTokens: 3120,
      reasoningTokensAvailable: true, reasoningTokensPartial: false, cacheHitTokens: 152000, cacheMissTokens: 28000,
      requestCount: 14, usageRequestCount: 14, turnCount: 3, toolCount: 11, toolDurationMs: 6400,
      modelDurationMs: 29600, averageTTFTMs: 600, outputTPS: 235, ttftSampleCount: 14,
      latestTurn: {turnId:'previous', ttftMs:370, outputTPS:84, samples:2, requests:2,
        completionTokens:420, decodeMs:5000, reasoningTokens:168, reasoningMs:2050, reasoningPartial:false},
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
        giftAvailable: '7.000000', giftHeld: '1.000000', applicableGift: '2.000000', keyGroupId: 3, ...f.wallet },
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

async function checkRail(page, report, label) {
  const row = await page.locator('.session-rail').evaluate(rail => {
    const box = rail.getBoundingClientRect();
    const controls = [...rail.querySelectorAll('.session-rail__pill, .session-rail__danger')];
    const rects = controls.map(el => el.getBoundingClientRect());
    return {
      width: box.width, height: box.height, fit: rail.dataset.fit,
      text: rail.innerText, count: rects.length,
      aligned: rects.every(r => r.width > 0 && Math.abs(r.top + r.height/2 - box.top - box.height/2) < 1),
      fits: rects.every((r,i) => r.left >= box.left-1 && r.right <= box.right+1 && (!i || r.left >= rects[i-1].right)),
      overflow: rail.scrollWidth - rail.clientWidth,
    };
  });
  qa.check(report, row.count === 4 && row.aligned && row.fits && row.overflow < 2 && row.height <= 30, label + ' one aligned row with full access warning', row);
  return row;
}

async function liveActivity(page, report, capture, language) {
  const zh = language === 'zh';
  const label = page.locator('.process-activity-label');
  const emit = (...events) => qa.events(page, events.map(e => ({turnId: 'progress-qa', ...e})));
  const dispatch = (id, name) => ({kind:'tool_dispatch', tool:{id, name, args:'{"command":"private-fixture"}'}});
  const finish = (id, err = '') => ({kind:'tool_result', tool:{id, output:'private-result', err}});
  const summary = async (expected) => {
    await label.filter({hasText:expected}).waitFor();
    const text = await label.innerText();
    qa.check(report, !text.includes('private-') && await label.count() === 1,
      language + ' single safe activity: ' + expected, {text});
  };
  await page.evaluate(() => {
    window.__sentAnimations = [];
    document.addEventListener('animationstart', e => {
      if (e.animationName === 'message-send') window.__sentAnimations.push(e.target.innerText);
    });
  });
  const send = async text => {
    await page.locator('.composer__input').fill(text);
    await page.locator('.composer__btn--send').click();
    await qa.settle(page);
  };
  const message = zh ? '读取这份报告，再检查一下数据。' : 'Read the report and check the data.';
  await send(message);
  await summary(zh ? '正在思考' : 'Thinking');
  qa.check(report, !(await page.locator('.session-rail__pill--speed').innerText()).includes('tok/s'), language+' new turn does not borrow previous speed');
  await emit({kind:'turn_started'}, dispatch('read','read_file'));
  await summary(zh ? '正在读取文件' : 'Reading a file');
  await emit(finish('read'), dispatch('shell','bash'));
  await summary(zh ? '已读取文件，正在运行命令' : 'File read · Running a command');
  await qa.settle(page);
  await checkRail(page,report,language+' live command');
  const dots = () => label.locator('.process-activity-dots').evaluate(el=>getComputedStyle(el,'::after').animationName);
  qa.check(report, await dots() === 'activity-dots', language+' visible waiting feedback');
  const head = page.locator('.timeline-process-group:has(.process-activity-label) .timeline-process-group__head');
  if (await head.getAttribute('aria-expanded') === 'true') await head.click();
  await page.mouse.move(360,200);
  await qa.settle(page);
  await summary(zh ? '正在运行命令' : 'Running a command');
  await capture('command');
  await emit(finish('shell','private-error'));
  await summary(zh ? '工具执行出错' : 'Tool failed');
  await emit({kind:'retrying', retryAttempt:1, retryMax:3});
  await summary('1/3');
  await emit(dispatch('web','browser_task'));
  await summary(zh ? '正在浏览网页' : 'Browsing the web');
  await emit(finish('web'));
  await summary(zh ? '已收到浏览器结果，正在思考下一步' : 'Browser returned · Considering the next step');
  const preview = page.locator('.process-thinking-preview');
  qa.check(report, await preview.count() === 0, language+' no invented reasoning before a model delta');
  const line = zh ? '先对照每一笔交付记录，再检查截止日期和实际签收时间。' : 'Compare the promised date with the actual delivery date. ';
  await emit({kind:'reasoning',reasoning:line});
  await preview.filter({hasText:line.trim()}).waitFor();
  await qa.settle(page);
  const top = (await preview.boundingBox()).y;
  await emit({kind:'reasoning',text:('\n'+line).repeat(35)+'\n<em>fixture</em>'});
  await qa.settle(page);
  const scrolling = () => preview.evaluate(node => ({
    tail: node.scrollWidth-node.scrollLeft-node.clientWidth,
    left: node.scrollLeft, height: node.getBoundingClientRect().height,
    top:node.getBoundingClientRect().y,
    line: getComputedStyle(node).whiteSpace,
    escaped: !node.querySelector('em'),
    live: node.closest('[role=status]') !== null,
  }));
  const observed = await scrolling();
  qa.check(report, observed.escaped && !observed.live && observed.line==='nowrap' && observed.height<=21 &&
    Math.abs(observed.top-top)<1 && observed.left>0 && Math.abs(observed.tail)<2, language+' single-line plain text follows new reasoning without moving chat',observed);
  await emit({kind:'reasoning',text:zh
    ? ' 先核实两笔延迟订单的签收时间，排除重复记录，再按地区汇总。最后核对汇总数是否与原始清单一致。'
    : ' Check the two late deliveries and remove duplicate records. Group the results by region and compare the totals with the original list.'});
  await page.locator('.process-activity-mark').evaluate(el => el.style.maxWidth = '360px');
  await qa.settle(page);
  qa.check(report, Math.abs((await scrolling()).tail)<2,language+' follow on resize');
  await page.locator('.process-activity-mark').evaluate(el => el.style.removeProperty('max-width'));
  await qa.settle(page);
  await capture('thinking');
  await emit({kind:'text',text:zh?'已检查报告。':'Report checked.'});
  await summary(zh ? '正在整理回答' : 'Preparing the answer');
  qa.check(report, await preview.count() === 0,language+' answer removes preview');
  await emit({kind:'message',messageId:'final-qa',text:zh?'已检查报告。':'Report checked.'},
    {kind:'turn_done',outcome:'success',finalMessageId:'final-qa'});
  await label.waitFor({state:'detached'});
  const sent = await page.evaluate(()=>window.__sentAnimations);
  qa.check(report, sent.length === 1 && sent[0].includes(message), language+' send motion once only', {sent});
  await page.emulateMedia({reducedMotion:'reduce'});
  await send(zh ? '再试一次。' : 'Try again.');
  await summary(zh ? '正在思考' : 'Thinking');
  qa.check(report, await label.innerText() === (zh?'正在思考':'Thinking'), language+' no previous tool leaks across turns');
  const motion = await page.evaluate(()=>[...document.querySelectorAll('.process-activity-label > span,.process-activity-spinner,[data-sent] .msg__body')].map(el=>getComputedStyle(el).animationName));
  qa.check(report, await dots() === 'none' && motion.length >= 3 && motion.every(m=>m==='none'),language+' reduced motion', {motion});
  await emit({kind:'turn_started', turnId:'end-qa'}, {kind:'turn_done',turnId:'end-qa',outcome:'cancelled'});
  await label.waitFor({state:'detached'});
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
    await wallet.filter({hasText: '26.66'}).waitFor();
    if (await page.locator('.workbench-dock').isVisible()) await closePanel();
    await qa.settle(page);
    await fits(report, name + ' footer', page.locator('.session-rail'));
    await checkRail(page, report, name);
    if (width === 1366) {
      for (const w of [660, 530, 410, 340, 260, 188]) {
        await page.locator('.session-rail').evaluate((el, w) => el.style.setProperty('max-width', w + 'px', 'important'), w);
        await qa.settle(page);
        const row = await checkRail(page, report, name + ' constrained ' + w);
        if (w >= 410) qa.check(report, row.text.includes('26.66') && !row.text.includes('0.02'), name + ' compact amount ' + w, row);
      }
      await page.locator('.session-rail').evaluate(el => el.style.removeProperty('max-width'));
      await qa.settle(page);
    }
    await fits(report, name + ' composer selector', trigger);
    const collapsed = await wallet.innerText();
    qa.check(report, collapsed.includes('26.66') && collapsed.split('¥').length===2, name + ' only ledger sum when closed',{collapsed});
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
    for (const [kind, evidence] of [['speed', ['84 tok/s','0.37 s','11','TTFT','420 tok','168 tok','2.05 s']], ['tokens', ['152,000','28,000','84%']], ['wallet', ['26.659900','24.659900','18.659900','17.659900','8.000000','7.000000','2.000000','0.018239','0.012300','0.005939']]]) {
      await page.locator('.session-rail__pill--' + kind).click();
      const popup = page.locator('.session-rail__popover');
      await popup.waitFor();
      await qa.settle(page);
      await fits(report, name + ' ' + kind, popup);
      const body = await popup.innerText();
      qa.check(report, evidence.every(x => body.includes(x)), name + ' ' + kind + ' details', {body});
      if (kind === 'wallet') {
        const grid = await popup.getByRole('table').evaluate(table =>
          [...table.tBodies[0].rows].map(row => [...row.cells].slice(1).map(cell => cell.innerText)));
        qa.check(report, JSON.stringify(grid) === JSON.stringify([
          ['¥18.659900','¥8.000000','¥26.659900'],
          ['¥1.000000','¥1.000000','¥2.000000'],
          ['¥17.659900','¥7.000000','¥24.659900'],
        ]), name + ' cash, credits and totals by balance category', {grid});
      }
      if (kind === 'speed') qa.check(report, !body.includes('235 tok/s') && !body.includes('0.6 s'),name+' no lifetime TTFT/TPS');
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
    qa.check(report, ['10%','20%','30%','15%','5%'].every(s=>totals.includes(s)) && !totals.includes('180,000'), name + ' current sources only', {totals});
    qa.check(report, !await panel.locator('.session-distribution').count() && !await panel.getByText(zh?'累计用量':'Cumulative session usage',{exact:true}).count(),name+' no duplicate heading or distribution');
    const colors = await panel.locator('.context-panel__legend-dot').evaluateAll(els => els.map(s=>getComputedStyle(s).backgroundColor));
    qa.check(report, new Set(colors).size === 6 && !colors.includes('rgba(0, 0, 0, 0)'), name + ' accounting colors', {colors});
    const gauge = await panel.locator('.context-panel__usage-fill').evaluate(fill => ({
      length: fill.offsetWidth / fill.parentElement.offsetWidth,
      colors: [...fill.children].map(el => getComputedStyle(el).backgroundColor),
      visible: [...fill.children].every(el => el.getBoundingClientRect().width > 0),
      weights: [...fill.children].map(el => +getComputedStyle(el).flexGrow),
    }));
    qa.check(report, Math.abs(gauge.length - 15474 / 1048576) < .005 && gauge.visible &&
      gauge.colors.join() === colors.join() && gauge.weights.join() === '100,200,300,150,50,200',
      name + ' window length, visible nonzero shares and no double-counted reasoning', gauge);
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
    const geometry = await page.evaluate(() => {
      const box = selector => document.querySelector(selector)?.getBoundingClientRect();
      const title = box('.modern-chrome__workspace-row'), dock = box('.dock-header');
      const toolbar = box('.browser-panel__toolbar');
      return { split: !!document.querySelector('.layout--workspace-open'), toolbarHeight: toolbar.height,
        titleAligned: title && Math.abs(title.top-dock.top)<1 && Math.abs(title.bottom-dock.bottom)<1 && title.right<=dock.left+1 };
    });
    qa.check(report, geometry.toolbarHeight <= 46, name + ' navigation stays in one row', geometry);
    if (geometry.split) {
      if (style === 'modern') qa.check(report, geometry.titleAligned, name + ' titles share one row', geometry);
      await checkRail(page, report, name + ' split');
      if (zh) await capture('split');
      if (style === 'modern' && width === 1366) {
        await page.evaluate(()=>Object.assign(window.__sessionFixture.page,{taskState:'running', controlledTabId:'user'}));
        await page.locator('.browser-panel__task').waitFor();
        const nav = page.locator('.browser-panel__toolbar');
        await fits(report, name+' browser task controls', nav);
        qa.check(report, (await nav.boundingBox()).height<=46 && await nav.locator('.browser-panel__task button').count()===2,
          name+' stop and takeover stay inline');
        await page.evaluate(()=>Object.assign(window.__sessionFixture.page,{taskState:'failed', controlledTabId:'', staleTabId:'user'}));
        await page.locator('.browser-panel__task').waitFor({state:'detached'});
        await page.locator('.browser-panel__notice').waitFor();
        qa.check(report, await page.locator('.browser-panel[data-native-visible=true]').count() === 1,
          name+' expired observation stops automation without blanking the page');
        await page.evaluate(()=>Object.assign(window.__sessionFixture.page,{taskState:'idle', staleTabId:''}));
      }
    }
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
      await page.evaluate(()=>{Object.assign(window.__sessionFixture, {conflict:true, wallet:{
        billingExempt:true,cashBalance:'0.000000',cashAvailable:'0.000000',cashHeld:'0.000000',
        giftBalance:'0.451190',giftHeld:'0.338768',giftAvailable:'0.112422',applicableGift:'0.112422',
      }});});
      await wallet.click();
      await page.locator('.session-rail__popover').filter({hasText:'本对话已结算'}).waitFor();
      await wallet.filter({hasText:'0.45'}).waitFor();
      const exempt = await page.locator('.session-rail__popover').innerText();
      qa.check(report, ['免计费','0.451190','0.338768','0.112422'].every(x=>exempt.includes(x)),name+' held credit does not vanish or become spend');
      const held = await page.getByRole('row', {name:/^冻结/}).getByRole('cell').allInnerTexts();
      qa.check(report, held.join(',')==='¥0.000000,¥0.338768,¥0.338768',name+' hold is exclusively credit', {held});
      await qa.settle(page);
      await capture('holds');
      await checkRail(page, report, name+' partial receipt');
      await page.keyboard.press('Escape');
      await page.locator('.session-rail__popover').waitFor({state:'hidden'});
      await page.evaluate(()=>{Object.assign(window.__sessionFixture,{receipts:0,conflict:false,untracked:true});});
      await wallet.click();
      const popup = page.locator('.session-rail__popover');
      await popup.filter({hasText:'暂无回执'}).waitFor();
      qa.check(report, !await popup.getByText('赠金支出').count(), name+' missing history not recorded as free');
      await page.keyboard.press('Escape');
      await page.locator('.session-rail__popover').waitFor({state:'hidden'});
      await page.evaluate(()=>{window.__sessionFixture.untracked=false;});
      await wallet.click();
      await popup.waitFor();
      await popup.filter({hasText:'结算中'}).waitFor();
      await qa.settle(page);
      await checkRail(page, report, name+' pending');
      qa.check(report, !await popup.getByText('现金支出').count(), name + ' unsettled charge is not zero');
      await page.keyboard.press('Escape');
      await page.reload();
      await wallet.waitFor();
      qa.check(report, (await page.locator('.session-rail__pill--tokens').innerText()).includes('189'), name + ' reload receives lifetime usage');
    }
    if (style === 'modern' && width === 1366) await liveActivity(page,report,capture,language);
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
