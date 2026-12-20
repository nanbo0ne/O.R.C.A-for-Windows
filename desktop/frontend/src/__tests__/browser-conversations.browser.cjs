// Click through the complete app; a panel-only owner swap cannot detect dock state leaks.
const qa = require('./transcript-layout.browser.cjs');
const fs = require('node:fs/promises');

async function setup(mock) {
  const initial = (await mock.ListTabs()).find(t => t.active);
  const f = window.__dockFixture = { first: initial.id, calls: [], shown: [], states: {}, reads: [] };
  // Wails can deliver page state before the native owner switch has settled.
  const activate = mock.SetActiveTab.bind(mock);
  mock.SetActiveTab = async id => {
    if (id === f.first) await new Promise(resolve => setTimeout(resolve, 380));
    return activate(id);
  };
  f.monitor = { early: 0, active: '', generation: 0, owner: '', polled: '' };
  mock.MonitorSubscribe = async id => {
    if (!(await mock.ListTabs()).some(t => t.active && t.id === id)) {
      f.monitor.early++;
      throw new Error('monitor requires the active tab');
    }
    f.monitor.owner = id;
    f.monitor.active = 'sub-'+(++f.monitor.generation);
    return { generation: f.monitor.active };
  };
  mock.MonitorUnsubscribe = async generation => {
    if (f.monitor.active === generation) f.monitor.active = '';
  };
  mock.MonitorSnapshot = async generation => {
    const expired = f.monitor.active !== generation;
    if (!expired) f.monitor.polled = f.monitor.owner;
    return { generation, cursor: 0, entries: [], evicted: 0, dropped: 0, expired };
  };
  const listeners = new Set();
  const browserListeners = new Set();
  const agentListeners = new Set();
  f.agent = event => {
    for (const listener of agentListeners) listener({...event, tabId:f.first, turnId:'narrow'});
  };
  f.changed = (owner = f.first) => {
    for (const fn of browserListeners) fn({ownerTabId:owner, state:structuredClone(f.states[owner])});
  };
  window.runtime = {
    EventsOn(name, callback) {
      if (name === 'session:rotated') listeners.add(callback);
      if (name === 'browser:state') browserListeners.add(callback);
      if (name === 'agent:event') agentListeners.add(callback);
      return () => { agentListeners.delete(callback); listeners.delete(callback); browserListeners.delete(callback); };
    },
    EventsEmit() {},
    WindowSetLightTheme() {},
    WindowSetDarkTheme() {},
    WindowSetSystemDefaultTheme() {},
    WindowSetBackgroundColour() {},
  };
  f.rotate = async (oldTabId, active) => {
    const selected = (await mock.ListTabs()).find(tab => tab.active).id;
    const topic = await mock.CreateTopic('global', '', active ? 'Slash new' : 'Background new');
    const next = await mock.OpenGlobalTab(topic.id);
    await mock.CloseTab(oldTabId);
    await mock.SetActiveTab(active ? next.id : selected);
    for (const listener of listeners) listener({oldTabId, newTabId:next.id, active});
    return next.id;
  };
  const snapshot = owner => f.states[owner] ??= {
    supported: true, tabs: [], activeTabId: '', busy: false, downloads: [], uploads: []
  };
  mock.EnsureBlankTab = async () => {
    const topic = await mock.CreateTopic('global', '', 'Independent QA');
    const meta = await mock.OpenGlobalTab(topic.id);
    f.second = meta.id;
    return meta;
  };
  mock.GetBrowserState = async owner => {
    f.reads.push(owner);
    const state = structuredClone(snapshot(owner));
    if (f.blockRead) {
      f.blockRead = false;
      await new Promise(resolve => { f.unblock = resolve; });
    }
    return state;
  };
  mock.BrowserCommand = async (owner, command) => {
    f.calls.push({ owner, ...command });
    if (!(await mock.ListTabs()).some(t => t.id === owner && t.active)) {
      f.early = (f.early || 0) + 1;
      return { supported:false, tabs:[], activeTabId:'', error:'inactive owner' };
    }
    const state = snapshot(owner);
    const tab = state.tabs.find(t => t.id === command.tabId);
    if (command.op === 'new') {
      state.activeTabId = owner + '-' + f.calls.length;
      state.tabs.push({ id: state.activeTabId, title: owner === f.first ? 'Source page' : 'Separate page',
        url: command.value || 'about:blank', zoom: 1 });
    } else if (!tab) throw new Error('foreign or missing browser tab');
    else if (command.op === 'select') { state.activeTabId = tab.id; state.pageReady = true; }
    else if (command.op === 'navigate') {
      tab.url = command.value;
      if (state.manualOpen) { state.manualOpen = false; state.pageReady = true; }
    }
    else if (command.op === 'close') {
      state.tabs = state.tabs.filter(t => t !== tab);
      if (state.activeTabId === tab.id) state.activeTabId = state.tabs.at(-1)?.id || '';
    }
    return structuredClone(state);
  };
  mock.SetBrowserViewport = async (owner, viewport) => {
    f.shown.push({owner, ...viewport});
  };
}

async function scenario(browser, report, url, output, style) {
  const { page, context } = await qa.appPage(browser, report, {
    url, style, width: 1540, browserAvailable: true, beforeMount: setup
  });
  try {
    const selected = page.locator('.project-tree__topic--active .project-tree__topic-label').first();
    const title = await selected.innerText();
    const globe = page.locator('.app-chrome [data-browser-state]');
    const dock = page.locator('.workbench-dock--browser:visible');
    await globe.click();
    await dock.getByRole('tab', { name: 'Source page' }).waitFor();
    const input = page.locator('.browser-panel__address input');
    await input.fill('localhost:4567/first');
    await input.press('Enter');
    await page.waitForFunction(() => window.__dockFixture.calls.some(c => c.op === 'navigate'));
    await page.locator('.sidebar__new').click();
    await page.locator('.new-session__primary').click();
    await page.waitForFunction(() => {
      const f = window.__dockFixture;
      return f.second && f.second !== f.first && f.reads.includes(f.second);
    });
    await qa.settle(page);
    const result = await page.evaluate(() => {
      const f = window.__dockFixture;
      return { calls: f.calls.filter(c => c.owner === f.second), shown: f.shown.filter(v => v.owner === f.second && v.visible) };
    });
    qa.check(report, !(await dock.count()), 'New session does not inherit the browser panel', { style, result });
    qa.check(report, !result.calls.length && !result.shown.length, 'No implicit tab creation or native show in a new session', { style, result });
    await qa.screenshot(page, report, output, style+'-new-session.png');
    if (!(await dock.count())) await globe.click();
    await dock.getByRole('tab', { name: 'Separate page' }).waitFor();
    await page.locator('.dock-header .dock-icon').last().click();
    await page.evaluate(style=>{
      const f=window.__dockFixture;
      f.states[f.first].pageReady=style==='modern'; // classic simulates a suspended page.
    },style);
    await page.locator('button.sidebar__navitem:has(svg.lucide-activity)').click();
    await page.waitForFunction(() => window.__dockFixture.monitor.polled === window.__dockFixture.second);
    await page.locator('.project-tree__topic-main').filter({hasText:title}).first().click();
    await qa.settle(page);
    await page.waitForFunction(() => window.__dockFixture.reads.at(-1) === window.__dockFixture.first);
    await qa.settle(page);
    qa.check(report, await dock.count() === 1 && await input.inputValue() === 'http://localhost:4567/first',
      'Returning to first conversation restores its own selected page and open state', {style});
    await page.waitForFunction(async () => (await window.go.main.App.ListTabs()).some(t=>t.active&&t.id===window.__dockFixture.first));
    await qa.settle(page);
    const activity = await page.evaluate(()=>{
      const f=window.__dockFixture;
      return { early:f.early||0, selects:f.calls.filter(c=>c.op==='select'&&c.owner===f.first).length,
        shown:document.querySelector('.browser-panel')?.dataset.nativeVisible };
    });
    qa.check(report, activity.early===0 && activity.shown==='true' && activity.selects===(style==='modern'?0:1),
      'Wait for active owner, present live page directly, wake suspended page once',{style,activity});
    const monitor = await page.evaluate(() => {
      const {monitor, first} = window.__dockFixture;
      return { early:monitor.early, reading:monitor.polled === first && !!monitor.active };
    });
    qa.check(report, monitor.early === 0 && monitor.reading,
      'Work monitor waits for backend activation, then follows the restored conversation', { style, monitor });
    await qa.screenshot(page, report, output, style+'-restored.png');
    await page.locator('.work-monitor__heading button').click();
    await page.locator('.project-tree__topic-main').filter({hasText:'Independent QA'}).first().click();
    await qa.settle(page);
    qa.check(report, !(await page.locator('.workbench-dock:visible').count()), 'Second conversation remains collapsed', {style});
    const counts = await page.evaluate(() => {
      const f = window.__dockFixture;
      return [f.first,f.second].map(owner => f.calls.filter(c => c.owner === owner && c.op === 'new').length);
    });
    qa.check(report, counts.every(n => n === 1), 'Returning never opens a duplicate page', {style, counts});
    await globe.click();
    await dock.getByRole('tab', { name:'Separate page' }).waitFor();
    const rotated = await page.evaluate(() => window.__dockFixture.rotate(window.__dockFixture.second, true));
    await page.waitForFunction(id => window.__dockFixture.reads.includes(id), rotated);
    await qa.settle(page);
    qa.check(report, !(await dock.count()) && await page.evaluate(id => !window.__dockFixture.calls.some(c => c.owner === id), rotated),
      'Foreground slash-new retires the old browser and opens no extra page', {style});
    await globe.click();
    await dock.getByRole('tab', { name:'Separate page' }).waitFor();
    await input.fill('localhost:4567/current');
    await input.press('Enter');
    await page.waitForFunction(id => window.__dockFixture.calls.some(c => c.op === 'navigate' && c.owner === id), rotated);
    const background = await page.evaluate(() => window.__dockFixture.rotate(window.__dockFixture.first, false));
    await qa.settle(page);
    qa.check(report, await dock.count() === 1 && await input.inputValue() === 'http://localhost:4567/current' &&
      await page.evaluate(id => !window.__dockFixture.shown.some(v => v.owner === id && v.visible), background),
      'Background slash-new does not take the active page or show the inactive browser', {style});
    report.cases.push({style,counts});
  } finally { await context.close(); }
}
async function hiddenUpdates(browser, report, url, output, style) {
  const {page, context} = await qa.appPage(browser, report, {
    url, style, width:1540, browserAvailable:true, beforeMount:setup
  });
  try {
    const globe = page.locator('.app-chrome [data-browser-state]');
    const dock = page.locator('.workbench-dock--browser:visible');
    await globe.waitFor();
    await page.waitForFunction(() => window.__dockFixture.reads.length > 0);
    await qa.settle(page);
    await page.evaluate(() => {
      const f = window.__dockFixture;
      f.blockRead = true;
      f.before = f.reads.length;
      f.changed();
    });
    await page.waitForFunction(() => !!window.__dockFixture.unblock);
    await page.evaluate(() => {
      const f = window.__dockFixture;
      const state = f.states[f.first];
      state.tabs = [{id:'owned',title:'Local page',url:'http://localhost:4567/',zoom:1}];
      state.activeTabId = 'owned';
      state.pageReady = true;
      for(let i=0;i<15;i++) f.changed();
      f.unblock();
    });
    await qa.settle(page);
    const reads = await page.evaluate(() => window.__dockFixture.reads.length - window.__dockFixture.before);
    qa.check(report, await globe.getAttribute('data-browser-state') === 'background' && !await dock.count(),
      style+' a page arriving during a blocked read updates the background indicator without opening the dock');
    qa.check(report, reads === 2, style+' coalesces 15 notifications into one trailing read, observed '+reads+' total');
    const title = await page.locator('.project-tree__topic--active .project-tree__topic-label').first().innerText();
    const close = page.locator('.dock-header .dock-icon:visible').last();
    if (await close.count()) await close.click();
    const notify = async (id, approval = false) => {
      await page.evaluate(({id,approval}) => {
        const f = window.__dockFixture, state = f.states[f.first];
        Object.assign(state,{taskId:id, controlledTabId:'owned', busy:true,
          taskState:approval?'awaiting_approval':'running',
          approval:approval?{id:'confirm',origin:'http://localhost:4567',reason:'Synthetic consent'}:null});
        f.changed();
      }, {id, approval});
      await qa.settle(page);
    };
    await notify('task-1');
    qa.check(report, await dock.count() === 1 && await dock.locator('[data-native-visible=true]').count() === 1,
      style+' the active conversation opens a new browser task without sending select/new');
    if (await dock.count()) await close.click();
    await notify('task-1',true);
    qa.check(report, !await dock.count() && await globe.getAttribute('data-browser-state') === 'attention'
      && await page.locator('.app-chrome .browser-task-status button:visible').count() === 1,
      style+' same-task consent update respects manual collapse, still offers attention and stop');
    await notify('task-1');
    qa.check(report, !await dock.count(), style+' subsequent navigation stays collapsed');
    await page.locator('.sidebar__new').click();
    await page.locator('.new-session__primary').click();
    await page.waitForFunction(() => window.__dockFixture.reads.includes(window.__dockFixture.second));
    await notify('task-1',true);
    qa.check(report, !await dock.count() && await globe.getAttribute('data-browser-state') === 'idle',
      style+' background conversation notification leaves the new conversation alone');
    await page.locator('.project-tree__topic-main').filter({hasText:title}).first().click();
    await page.waitForFunction(() => window.__dockFixture.reads.at(-1) === window.__dockFixture.first);
    await qa.settle(page);
    qa.check(report, !await dock.count() && await globe.getAttribute('data-browser-state') === 'attention',
      style+' switching back to the same task preserves its collapsed state');
    await notify('task-2',true);
    qa.check(report, await dock.count() === 1 && await dock.locator('.browser-panel__approval:visible').count() === 1,
      style+' the next task opens its initial consent prompt');
    await notify('task-2');
    qa.check(report, await dock.locator('[data-native-visible=true]').count() === 1 &&
      await page.evaluate(()=>window.__dockFixture.calls.length===0),
      style+' authorized page becomes visible without extra commands');
    await qa.screenshot(page, report, output, style+'-auto-open.png');
  } finally { await context.close(); }
}

async function consent(browser, report, url, output, style, language, width) {
  const { page, context } = await qa.appPage(browser, report, {
    url, style, language, width, browserAvailable: true, beforeMount: setup
  });
  try {
    await page.waitForFunction(() => window.__dockFixture.reads.length > 0);
    await qa.settle(page);
    const what = { style, language, width };
    const ask = page.locator('.browser-consent:visible');
    const push = async kind => {
      await page.evaluate(kind => {
        const f = window.__dockFixture, state = f.states[f.first];
        const url = 'http://localhost:4567/form?' + 'source=fixture'.repeat(11);
        Object.assign(state, {
          taskId: 'narrow', taskState: 'awaiting_approval', activeTabId:'form', controlledTabId:'form',
          busy:true, pageReady:true, tabs:[{id:'form',title:'Input',url,zoom:1}],
          approval: { id: kind, kind:'action', url, origin:'http://localhost:4567',
            target:kind==='type'?'Search field':'Search', reason:'EXACT_' + kind,
            action:{kind,elementId:'input-1',text:kind==='type'?'测试\n简报':'',x:0,y:0,url:'',key:''} }
        });
        f.changed();
      },kind);
      await qa.settle(page);
    };
    await push('type');
    await ask.waitFor();
    const localized = language === 'zh' ? '允许输入这些文字？' : 'Enter this text?';
    const input = await ask.locator('dl dd').last().textContent();
    qa.check(report, await ask.locator('strong').innerText() === localized &&
      JSON.parse(input) === '测试\n简报' &&
      await page.locator('[data-native-visible=true]').count() === 0,
      'Consent states the exact pending input and covers the native page',what);
    await ask.locator('summary').click();
    qa.check(report, (await ask.innerText()).includes('EXACT_type') &&
      await ask.evaluate(el=>el.scrollWidth<=el.clientWidth+1), 'Full confirmation fits a long address',what);
    await push('click');
    qa.check(report, !await ask.locator('details[open]').count() &&
      (await ask.locator('dl').innerText()).includes('Search') &&
      !(await ask.innerText()).includes('测试'), 'Changing approval clears the previous details and input',what);
    await qa.screenshot(page,report,output,style+'-'+language+'-'+width+'-approval.png');
    const allow = ask.locator('button:has(svg.lucide-check)');
    await allow.dispatchEvent('click',{detail:2});
    qa.check(report, await page.evaluate(()=>window.__dockFixture.calls.length===0),
      'A second click from the prior prompt cannot approve a new action',what);
    await allow.click();
    const calls = await page.evaluate(()=>window.__dockFixture.calls);
    qa.check(report, calls.length===1 && calls[0].op==='approve' && calls[0].allow &&
      calls[0].approvalId==='click', 'Only the current action can be granted once',{...what,calls});
    report.cases.push({ ...what, consent: true });
  } finally { await context.close(); }
}

async function chatDecision(browser, report, url, output, style, negative = false) {
  const {page,context} = await qa.appPage(browser, report, {
    url, style, width:1000, language:'zh', browserAvailable:true, beforeMount:setup,
  });
  try {
    if (negative) {
      await page.route('**/src/App.tsx*', async route => {
        const source = await route.fetch();
        const body = (await source.text()).replace(/&&\s*!\(workspacePanelMaximized && chatDecision\)/, '');
        await route.fulfill({ response: source, body });
      });
      await page.reload();
    }
    await page.waitForFunction(() => window.__dockFixture.reads.length > 0);
    await qa.settle(page);
    const dock = page.locator('.workbench-dock--browser:visible');
    await page.evaluate(() => {
      const f = window.__dockFixture;
      f.agent({kind:'turn_started',turnId:'narrow'});
      window.go.main.App.ApproveTab = async (...reply) => { f.decision = reply; };
      Object.assign(f.states[f.first], { taskId:'task', taskState:'running', activeTabId:'page', controlledTabId:'page',
        busy:true, pageReady:true, tabs:[{id:'page',title:'Form',url:'http://localhost:4567/form',zoom:1}] });
      f.changed();
    });
    await qa.settle(page);
    qa.check(report, await dock.count()===1 && await page.locator('.layout--workspace-maximized').count()===1,
      'Narrow window shows active browser controls', {style});
    await page.evaluate(() => {
      const f = window.__dockFixture;
      Object.assign(f.states[f.first], {busy:false, controlledTabId:'', taskState:'succeeded'});
      f.changed();
      f.agent({kind:'approval_request',turnId:'narrow',
        approval:{id:'file-approval',tool:'write_file',subject:'result.txt'}});
    });
    await qa.settle(page);
    const approval = page.locator('.prompt-shelf:has(#tool-approval-title)');
    const shown = await approval.isVisible();
    if (negative) {
      const obscured = !shown && await approval.count() === 1 && await dock.count() === 1;
      qa.check(report, obscured, 'The old maximized layout masks the same live approval', {style});
      report.negativeControls.push({style, kind:'maximized-chat-hidden', obscured});
      return;
    }
    qa.check(report, shown && !(await dock.count()), 'File approval remains reachable after narrow browser task', {style});
    await qa.screenshot(page, report, output, style+'-narrow-decision.png');
    if (shown) {
      await approval.locator('.prompt-action').filter({hasText:'拒绝'}).click();
      await qa.settle(page);
      const denied = await page.evaluate(() => window.__dockFixture.decision?.[2] === false);
      qa.check(report, await approval.isVisible(), 'RPC alone does not dismiss the unresolved request', {style});
      await page.evaluate(() => window.__dockFixture.agent({kind:'approval_resolved',approvalId:'file-approval'}));
      await qa.settle(page);
      qa.check(report, denied && await dock.count()===1 && await dock.locator('[data-native-visible=true]').count()===1,
        'Answering restores the same previously visible page without a new navigation', {style});
    }
    report.cases.push({ style, chatDecision:true });
  } finally { await context.close(); }
}

async function deferredPage(browser, report, url, output, style) {
  const {page, context} = await qa.appPage(browser, report, {
    url, style, width:1450, language:'zh', browserAvailable:true, beforeMount:setup,
  });
  try {
    await page.waitForFunction(() => window.__dockFixture.reads.length > 0);
    await page.evaluate(() => {
      const f = window.__dockFixture;
      Object.assign(f.states[f.first], { activeTabId:'saved', manualOpen:true, pageReady:false,
        tabs:[{id:'saved',title:'Saved page',url:'http://localhost:4567/declined',zoom:1}] });
      f.changed();
    });
    await qa.settle(page);
    await page.locator('.app-chrome [data-browser-state]').click();
    const open = page.getByRole('button', {name:'打开此网页',exact:true});
    await open.waitFor();
    await qa.settle(page);
    qa.check(report, await page.evaluate(() => !window.__dockFixture.calls.length &&
      !window.__dockFixture.shown.some(v => v.visible)), 'Declined pages do not reload on activation', {style});
    await qa.screenshot(page, report, output, style+'-deferred-page.png');
    await open.click();
    await qa.settle(page);
    const actions = await page.evaluate(() => window.__dockFixture.calls.map(c => c.op));
    qa.check(report, actions.join() === 'navigate' && await page.locator('.browser-panel[data-native-visible=true]').count()===1,
      'Opening the saved page needs exactly one explicit navigation', {style,actions});
    report.cases.push({style, deferredPage:true});
  } finally { await context.close(); }
}

(async () => {
  const {url,output} = qa.configuration();
  await fs.mkdir(output,{recursive:true});
  const report = qa.newReport('browser-independent-conversations');
  const browser = await qa.chromium.launch({headless:true,executablePath:qa.executablePath});
  try {
    for (const style of ['modern','classic']) {
      if (style === 'modern') await chatDecision(browser, report, url, output, style, true);
      await deferredPage(browser, report, url, output, style);
      await chatDecision(browser, report, url, output, style);
      await consent(browser, report, url, output, style, 'zh', 1240);
      await consent(browser, report, url, output, style, 'en', 760);
      await hiddenUpdates(browser, report, url, output, style);
      await scenario(browser, report, url, output, style);
    }
  } finally { await browser.close(); }
  await qa.finish(report,output,'report.json');
})().catch(error => { console.error(error); process.exitCode = 1; });
