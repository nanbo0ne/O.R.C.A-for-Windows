// Isolated full App with a synthetic Wails event bus. Never connects to native bindings.
const qa = require('./transcript-layout.browser.cjs');
const path = require('node:path');
const fs = require('node:fs/promises');

async function setup(mock) {
  const listeners = new Map();
  window.runtime = {
    EventsOn(name, callback) {
      if (!listeners.has(name)) listeners.set(name, new Set());
      listeners.get(name).add(callback);
      return () => listeners.get(name).delete(callback);
    },
    EventsEmit() {}, WindowSetLightTheme() {}, WindowSetDarkTheme() {},
    WindowSetSystemDefaultTheme() {}, WindowSetBackgroundColour() {},
  };
  const f = window.__approvalQA = { tabs:{}, modes:[], answers:[], replies:[] };
  const modes = new Map();
  for (const mode of ['ask', 'auto', 'yolo']) {
    const topic = await mock.CreateTopic('global', '', 'QA ' + mode);
    const {id} = await mock.OpenGlobalTab(topic.id);
    modes.set(id, mode);
    f.tabs[mode] = id;
    // Mock IDs use the current millisecond.
    await new Promise(resolve => setTimeout(resolve, 5));
  }
  await mock.SetActiveTab(f.tabs.ask);
  const list = mock.ListTabs.bind(mock);
  const meta = mock.MetaForTab.bind(mock);
  const prefs = id => ({
    ready:true, running:true, mode:modes.get(id) === 'yolo' ? 'yolo' : 'normal',
    toolApprovalMode:modes.get(id), autoApproveTools:modes.get(id) === 'yolo',
    bypass:modes.get(id) === 'yolo',
  });
  mock.ListTabs = async () => (await list()).map(tab => modes.has(tab.id) ? {...tab, ...prefs(tab.id)} : tab);
  mock.MetaForTab = async id => ({...await meta(id), ...prefs(id)});
  mock.TurnStatusForTab = async id => ({running:true, turnId:'turn-' + id});
  mock.ApproveTab = async (...args) => {
    f.replies.push(args);
    if (f.fail) throw Error('Synthetic failure');
  };
  mock.AnswerQuestionForTab = async (...args) => { f.answers.push(args); };
  mock.SetToolApprovalModeForTab = async (id, mode) => {
    f.modes.push([id,mode]);
    if (id === f.hold) {
      f.hold = '';
      await new Promise(resolve => { f.release = () => { delete f.release; resolve(); }; });
    }
  };
  f.emit = (mode, e) => {
    const tabId = f.tabs[mode];
    for (const receive of listeners.get('agent:event') || []) receive({...e, tabId});
  };
}

async function select(page, mode) {
  const title = 'QA ' + mode;
  await page.locator('.project-tree__topic-main').filter({hasText:title}).first().click();
  await page.locator('.project-tree__topic--active .project-tree__topic-label').filter({hasText:title}).first().waitFor();
  await qa.settle(page);
}

async function run(page, report, language) {
  const check = (ok, description) => qa.check(report, ok, description, {language});
  const question = {id:'q', prompt:'Optional style?', options:[{label:'Short'},{label:'Full'}]};
  const ask = (id, optional) => ({kind:'ask_request', ask:{id, async:optional, questions:[question]}});
  const request = (id, tool) => ({kind:'approval_request', approval:{id, tool, subject:'Synthetic ' + id}});
  const resolved = approvalId => ({kind:'approval_resolved', approvalId});
  async function emit(mode, ...events) {
    await page.evaluate(({mode,events}) => {
      for (const e of events) window.__approvalQA.emit(mode, e);
    }, {mode, events});
    await qa.settle(page);
  }
  const tool = page.locator('.prompt-shelf:has(#tool-approval-title) .tool__name');
  const plan = page.locator('#plan-approval-title');
  const shelf = page.locator('.prompt-shelf:has(#ask-shelf-title)');
  const title = shelf.locator('#ask-shelf-title');
  const input = page.locator('.composer__input');
  const zh = language === 'zh';

  await input.fill('QA draft');
  await emit('ask', ask('optional', true));
  check(await title.innerText() === (zh ? '可选问题，任务仍在继续' : 'Optional question, work continues'),
    'Optional title makes ongoing work explicit');
  check(await input.isEnabled() && await input.evaluate(el => el === document.activeElement),
    'Optional ask keeps the composer enabled and focused');
  await emit('ask', request('ask-a','automation_edit'));
  await emit('auto', request('auto-b','bash'));
  await emit('yolo', request('plan-c','exit_plan_mode'));
  check(!await shelf.isVisible() && await tool.innerText() === 'automation_edit', 'Approval takes priority over the optional ask');

  await select(page, 'auto');
  check(await tool.innerText() === 'bash', 'Auto leaves an explicit ask waiting');
  await select(page, 'yolo');
  check(await plan.isVisible(), 'YOLO leaves the plan waiting');
  await emit('yolo', resolved('auto-b'), resolved(''), resolved('stale'));
  check(await plan.isVisible(), 'Wrong ID and missing ID cannot settle a plan');
  await emit('auto', resolved('plan-c'));
  await select(page, 'auto');
  check(await tool.innerText() === 'bash', 'Wrong tab cannot consume the prompt');
  await emit('yolo', resolved('plan-c'));
  check(await tool.innerText() === 'bash', 'Background resolution does not clear the active tab');
  await select(page, 'yolo');
  check(!await plan.isVisible(), 'Returning to the background tab reflects its resolution');

  await emit('yolo', request('edit-c','automation_edit'));
  await select(page, 'ask');
  check(await tool.innerText() === 'automation_edit', 'Ask reactivation preserves a waiting edit');
  await select(page, 'yolo');
  check(await tool.innerText() === 'automation_edit', 'YOLO reactivation preserves a waiting edit');
  await page.evaluate(() => { const f = window.__approvalQA; f.hold = f.tabs.auto; });
  await select(page, 'auto');
  await page.waitForFunction(() => !!window.__approvalQA.release);
  await emit('auto', resolved('auto-b'), request('edit-b','automation_edit'), resolved('auto-b'));
  await select(page, 'yolo');
  await page.evaluate(() => window.__approvalQA.release());
  await qa.settle(page);
  check(await tool.innerText() === 'automation_edit', 'Delayed mode completion does not clear another tab');
  await select(page, 'auto');
  check(await tool.innerText() === 'automation_edit', 'Delayed mode completion and duplicate ID cannot clear a newer approval');
  check(await page.evaluate(() => {
    const {tabs, modes, replies} = window.__approvalQA;
    return replies.length === 0 && Object.entries(tabs).every(([mode, id]) =>
      modes.some(([tab,value]) => tab === id && value === mode));
  }), 'All three real mode callbacks ran without submitting an approval');

  await select(page, 'ask');
  await page.evaluate(() => { window.__approvalQA.fail = true; });
  await page.keyboard.press('4');
  await qa.settle(page);
  check(await tool.isVisible(), 'RPC failure leaves the prompt actionable');
  await page.evaluate(() => { window.__approvalQA.fail = false; });
  await page.keyboard.press('4');
  await qa.settle(page);
  check(await tool.isVisible() && await page.evaluate(() => {
    const f = window.__approvalQA;
    return f.replies.length === 2 && f.replies.every(reply =>
      JSON.stringify(reply) === JSON.stringify([f.tabs.ask, 'ask-a', false, false, false]));
  }), 'RPC success without an authoritative ID cannot dismiss a pending decision');
  await emit('ask', resolved('ask-a'));
  check(await shelf.isVisible() && await input.isEnabled(), 'Matching ID restores the optional question');
  await shelf.getByRole('button', {name:zh ? '跳过' : 'Skip', exact:true}).click();
  await shelf.waitFor({state:'hidden'});
  check(await page.evaluate(() => {
    const f = window.__approvalQA;
    return JSON.stringify(f.answers) === JSON.stringify([[f.tabs.ask, 'optional', []]]);
  }) && await input.inputValue() === 'QA draft', 'Skip closes only this question and keeps the draft');
  await emit('ask', ask('required', false));
  check(await title.innerText() === (zh ? '需要你决定' : 'Need your decision') &&
    await shelf.getByRole('button', {name:zh ? '只是聊聊' : 'Just chat', exact:true}).isVisible() &&
    !await input.isEnabled(), 'Blocking question still asks for a decision and blocks input');
}

async function main() {
  const root = path.resolve(__dirname, '../../../../.tmp/approval-resolution-ui');
  process.argv[2] ||= 'http://127.0.0.1:5296';
  process.argv[3] ||= root;
  const {url, output} = qa.configuration();
  if (url.href !== 'http://127.0.0.1:5296/?platform=windows&mock=demo' || output !== root) {
    throw Error('Only the local mock on 5296 and WT/.tmp/approval-resolution-ui are supported.');
  }
  await fs.mkdir(root, {recursive:true});
  const dir = await fs.mkdtemp(path.join(root, 'run-'));
  const report = qa.newReport('approval-resolution');
  const browser = await qa.chromium.launch({headless:true, executablePath:qa.executablePath,
    args:['--disable-background-networking','--disable-sync','--no-first-run','--disable-extensions']});
  const isolated = {
    async newContext(options) {
      const context = await browser.newContext({...options, serviceWorkers:'block'});
      await context.routeWebSocket(/.*/, socket => {
        const origin = new URL(socket.url()).origin;
        if (origin !== 'ws://' + url.host) report.externalRequests.push(origin);
      });
      return context;
    },
  };
  try {
    for (const language of ['zh','en']) {
      const {page,context} = await qa.appPage(isolated, report, {url, language, width:1540, beforeMount:setup});
      try {
        page.setDefaultTimeout(4500);
        await run(page, report, language);
        report.cases.push({language});
      } catch (err) {
        qa.check(report, false, 'Scenario could not complete', {language, error:err.stack.slice(0,750)});
        await qa.screenshot(page, report, dir, language + '-error.png');
      } finally {
        await context.close();
      }
    }
  } finally {
    await browser.close();
  }
  console.log(dir);
  await qa.finish(report, dir, 'report.json');
}

main().catch(error => { console.error(error); process.exitCode = 1; });
