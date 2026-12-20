// Full App + real Composer and controller. No native bindings, persisted profile or remote requests.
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
  const emit = (name, event) => {
    for (const receive of listeners.get(name) || []) receive(event);
  };
  async function create(title) {
    const topic = await mock.CreateTopic('global', '', title);
    return (await mock.OpenGlobalTab(topic.id)).id;
  }
  const a = await create('Origin QA');
  // Mock topic and tab IDs use the current millisecond.
  await new Promise(resolve => setTimeout(resolve, 5));
  const b = await create('Elevated QA');
  await mock.SetActiveTab(a);
  const f = window.__submitQA = { a, b, calls: [], reads: [], histories: [], browserReads: [], shown: [], pending: '', running: '' };
  await new Promise(resolve => setTimeout(resolve, 5));
  const unopened = await mock.CreateTopic('global', '', 'Reopen QA');
  const open = mock.OpenGlobalTab.bind(mock);
  mock.OpenGlobalTab = async topicId => {
    const tab = await open(topicId);
    if (topicId !== unopened.id || f.next) return tab;
    f.next = f.pending = tab.id;
    return {...tab, ready:false};
  };
  mock.GetBrowserState = async id => {
    f.browserReads.push(id);
    return {supported:true, busy:false, pageReady:true, activeTabId:'blank-' + id, downloads:[], uploads:[],
      tabs:[{id:'blank-' + id, title:'Page ' + id, url:'about:blank', zoom:1}]};
  };
  mock.SetBrowserViewport = async (id, viewport) => { if (viewport.visible) f.shown.push(id); };
  f.hold = (method, id = a) => {
    f.calls = [];
    f.gate = {method, id};
  };
  async function wait(method, id) {
    if (method !== f.gate?.method || id !== f.gate.id) return;
    f.gate = undefined;
    await new Promise(resolve => { f.release = () => { delete f.release; resolve(); }; });
  }
  f.turn = (id, running) => {
    f.running = running ? id : '';
    emit('agent:event', {kind: running ? 'turn_started' : 'turn_done', tabId: id, turnId: 'turn-' + id});
  };
  const list = mock.ListTabs.bind(mock);
  const meta = mock.MetaForTab.bind(mock);
  const prefs = id => ({
    ready: f.pending !== id, running: f.running === id, mode: id === b ? 'yolo' : 'normal',
    toolApprovalMode: id === b ? 'yolo' : 'ask', autoApproveTools: id === b, bypass: id === b,
    askWorkflowEnabled: id === b, stepThinkingEnabled: id === b,
  });
  mock.ListTabs = async () => (await list()).map(tab => ({...tab, ...prefs(tab.id)}));
  mock.MetaForTab = async id => {
    const snapshot = {...await meta(id), ...prefs(id)};
    f.reads.push({id, ready: snapshot.ready});
    await wait('MetaForTab', id);
    return snapshot;
  };
  // appPage has its own HistoryForTab override, so intercept it at the same boundary.
  window.go.main.App = new Proxy(window.go.main.App, { get(target, key) {
    if (key !== 'HistoryForTab') return target[key];
    return async id => {
      f.histories.push({id, ready: f.pending !== id});
      return f.pending === id ? [] : [{role:'user', content:'Loaded ' + id, turnId: 'history-' + id}];
    };
  }});
  for (const method of ['SetCollaborationModeForTab', 'SetToolApprovalModeForTab', 'SetStepThinkingForTab',
    'SetAskWorkflowForTab', 'SetGoalForTab', 'SetModelForTab', 'SubmitToTab', 'SubmitDisplayToTab', 'Submit', 'SubmitDisplay']) {
    mock[method] = async (id, value, input) => {
      f.calls.push({method, id, value, input});
      await wait(method, id);
      if (f.rejectApproval && method === 'SetToolApprovalModeForTab') {
        throw Error('Synthetic policy rejection: ' + 'long-path-'.repeat(100));
      }
      if (method.startsWith('Submit')) f.turn(id, true);
    };
  }
  f.rotate = async slow => {
    const next = await create('Rotated QA');
    await mock.CloseTab(a);
    await mock.SetActiveTab(b);
    f.next = f.pending = next;
    if (slow) f.hold('MetaForTab', next);
    emit('session:rotated', {oldTabId:a, newTabId:next, active:false});
  };
  f.ready = signal => {
    f.pending = '';
    if (signal) emit('agent:ready');
  };
}

async function select(page, title) {
  await page.locator('.project-tree__topic-main').filter({hasText:title}).first().click();
  await page.locator('.project-tree__topic--active .project-tree__topic-label').filter({hasText:title}).first().waitFor();
  await qa.settle(page);
}

async function send(page, body) {
  const input = page.locator('.composer__input');
  await input.fill(body);
  if (body === '/new') await page.locator('.composer__btn--send').click();
  else await input.press('Enter');
}

async function inspect(page) {
  return page.evaluate(() => {
    const {a,b,calls} = window.__submitQA;
    return {a,b, sends:calls.filter(c => c.method.startsWith('Submit')),
      leaks:calls.filter(c => c.id === a && (c.value === 'yolo' || c.value === true)),
      elevated:calls.some(c => c.id === b && c.method === 'SetToolApprovalModeForTab' && c.value === 'yolo')};
  });
}

async function switching(page, report, phase) {
  const queue = phase.startsWith('queued');
  const model = phase === 'model' || phase === 'deferred';
  const roundTrip = phase.endsWith('round-trip');
  const text = phase === 'new' ? '/new' : 'Private draft ' + phase;
  const input = page.locator('.composer__input');
  if (phase === 'reference') {
    await select(page, 'Elevated QA');
    await page.evaluate(() => localStorage.setItem('orca.composer-draft.v1:' + window.__submitQA.a,
      JSON.stringify({text:'', workspaceRefs:[{path:'synthetic-ref.md'}]})));
    await select(page, 'Origin QA');
  }
  const running = queue || phase === 'deferred';
  if (running) {
    await page.evaluate(() => { const f = window.__submitQA; f.turn(f.a, true); });
    await qa.settle(page);
  }
  await page.evaluate(method => window.__submitQA.hold(method),
    model ? 'SetModelForTab' : roundTrip ? 'SetStepThinkingForTab' : 'SetCollaborationModeForTab');
  if (model) await send(page, '/model synthetic-model');
  if (!model || running) await send(page, text);
  if (running) {
    await page.locator('.queued-prompts').waitFor();
    await page.evaluate(() => { const f = window.__submitQA; f.turn(f.a, false); });
  }
  await page.waitForFunction(() => !!window.__submitQA.release);
  await select(page, 'Elevated QA');
  if (phase === 'queued-independent') {
    await page.evaluate(() => { const f = window.__submitQA; f.turn(f.b, true); });
    await qa.settle(page);
    await send(page, 'Queued B');
    await page.locator('.queued-prompts').waitFor();
    await page.evaluate(() => { const f = window.__submitQA; f.turn(f.b, false); });
    await qa.settle(page);
    const other = await inspect(page);
    qa.check(report, other.sends.length === 1 && other.sends[0].id === other.b && other.sends[0].value === 'Queued B',
      'B drains its own queue while A is suspended', {phase, other});
  }
  await input.fill('Independent B');
  if (roundTrip) await select(page, 'Origin QA');
  await page.evaluate(() => window.__submitQA.release());
  await qa.settle(page);
  const snapshot = await inspect(page);
  qa.check(report, snapshot.elevated, 'The second conversation really is in YOLO mode', {phase, snapshot});
  qa.check(report, !snapshot.leaks.length, 'No elevated permission or workflow copied to origin', {phase, snapshot});
  if (!queue || !roundTrip) {
    qa.check(report, snapshot.sends.length === (phase === 'queued-independent' ? 1 : 0),
      'Switch cancels a not-yet-admitted submission', {phase, snapshot});
  }
  if (!roundTrip) {
    qa.check(report, await input.inputValue() === 'Independent B', 'Second draft is not cleared', {phase});
    await select(page, 'Origin QA');
  }
  if (phase === 'model') return;
  if (!running) {
    qa.check(report, await input.inputValue() === text, 'Unsent text remains on origin', {phase});
    await send(page, text);
  }
  await qa.settle(page);
  const after = await inspect(page);
  const last = after.sends.at(-1);
  const preserved = phase === 'reference' ? last?.method === 'SubmitDisplayToTab' && last.value.includes(text) &&
    last.input.includes(text) && last.input.includes('synthetic-ref.md') : last?.value === text;
  qa.check(report, after.sends.length === (phase === 'queued-independent' ? 2 : 1) && last?.id === after.a && preserved,
    running ? 'Queue resumes exactly once on its owner' : 'Only explicit resubmission reaches origin', {phase, after});
  qa.check(report, !(await page.locator('.queued-prompts').count()), 'Accepted item leaves queue', {phase});
}

async function admission(page, report, phase) {
  const body = 'Admission QA';
  const input = page.locator('.composer__input');
  if (phase === 'policy-rejected') {
    await page.evaluate(() => { window.__submitQA.rejectApproval = true; });
    await send(page, body);
    await page.getByText(/Synthetic policy rejection/).waitFor();
    qa.check(report, !(await inspect(page)).sends.length, 'No submission after failed policy update', {phase});
    qa.check(report, await input.inputValue() === body, 'Policy rejection preserves draft', {phase});
    for (const width of [1540, 1000]) {
      await page.setViewportSize({width, height: 720});
      await qa.settle(page);
      const layout = await page.locator('.composer__prompt').evaluate(prompt => {
        const parent = prompt.closest('.composer-card').getBoundingClientRect();
        const field = prompt.parentElement.querySelector('textarea').getBoundingClientRect();
        const box = prompt.getBoundingClientRect();
        return {
          fits: prompt.scrollWidth <= prompt.clientWidth + 1 && box.right <= parent.right && box.left >= parent.left,
          editable: field.width > 120 && field.bottom <= box.top + 1 && prompt.textContent.endsWith('long-path-'),
          bounded: box.height <= 100 && box.bottom <= parent.bottom && parent.bottom <= innerHeight
        };
      });
      qa.check(report, layout.fits && layout.editable && layout.bounded, 'Long error fits without covering draft or pane', {width, layout});
    }
    await input.fill('Corrected draft');
    qa.check(report, !(await page.locator('.composer__prompt').count()), 'Editing dismisses previous error', {phase});
    return;
  }
  await page.evaluate(() => window.__submitQA.hold('SubmitToTab'));
  await send(page, body);
  await page.waitForFunction(() => !!window.__submitQA.release);
  await select(page, 'Elevated QA');
  await input.fill('Another draft');
  await page.evaluate(() => window.__submitQA.release());
  await qa.settle(page);
  qa.check(report, await input.inputValue() === 'Another draft', 'Late acknowledgement cannot clear B', {phase});
  await select(page, 'Origin QA');
  const after = await inspect(page);
  qa.check(report, after.sends.length === 1 && after.sends[0].id === after.a && after.sends[0].value === body,
    'Admitted message stays on origin with no replay', {phase, after});
  qa.check(report, await input.inputValue() === '', 'Acknowledged unchanged draft is cleared', {phase});
}

async function readiness(page, report, phase) {
  const signal = phase !== 'ready-missed';
  const slow = phase === 'ready-inflight';
  const reopen = phase === 'ready-reopen';
  const title = reopen ? 'Reopen QA' : 'Rotated QA';
  if (reopen) await select(page, title);
  await select(page, 'Elevated QA');
  await page.locator('.composer__input').fill('Keep B active');
  if (!reopen) await page.evaluate(slow => window.__submitQA.rotate(slow), slow);
  await page.waitForFunction(() => {
    const f = window.__submitQA;
    return f.reads.some(m => m.id === f.next && !m.ready);
  });
  await qa.settle(page);
  const beforeHistory = await page.evaluate(() => {
    const f = window.__submitQA;
    return f.histories.filter(h => h.id === f.b).length;
  });
  await page.evaluate(signal => window.__submitQA.ready(signal), signal);
  await qa.settle(page);
  if (slow) {
    await page.evaluate(() => window.__submitQA.release());
    await qa.settle(page);
  }
  const before = await page.evaluate(() => {
    const f = window.__submitQA;
    return {fresh:f.reads.some(m => m.id === f.next && m.ready),
      history:f.histories.some(m => m.id === f.next && m.ready)};
  });
  if (signal) qa.check(report, before.fresh && before.history, 'Ready hydrates background owner', {phase, before});
  qa.check(report, await page.evaluate(count => {
    const f = window.__submitQA;
    return f.histories.filter(h => h.id === f.b).length === count;
  }, beforeHistory), 'Ownerless ready does not overwrite the active transcript', {phase});
  qa.check(report, await page.locator('.composer__input').inputValue() === 'Keep B active', 'Active draft survives ready', {phase});
  await select(page, title);
  const id = await page.evaluate(() => window.__submitQA.next);
  qa.check(report, await page.locator('.composer__input').isEnabled(), 'Rotated composer is ready', {phase});
  qa.check(report, (await page.locator('.transcript').allInnerTexts()).join('').includes('Loaded ' + id),
    'Rotated history is loaded even after a missed event', {phase});
  await page.locator('.app-chrome [data-browser-state]').click();
  await page.getByRole('tab', {name:'Page ' + id}).waitFor();
  await page.waitForFunction(id => window.__submitQA.shown.includes(id), id);
  qa.check(report, await page.evaluate(id => window.__submitQA.browserReads.includes(id) &&
    window.__submitQA.shown.every(owner => owner === id), id), 'Browser shows only the recovered owner', {phase});
}

async function main() {
  const root = path.resolve(__dirname, '../../../../.tmp/tab-submit-ui');
  process.argv[2] ||= 'http://127.0.0.1:5296';
  process.argv[3] ||= root;
  const {url, output} = qa.configuration();
  if (url.href !== 'http://127.0.0.1:5296/?platform=windows&mock=demo' || output !== root) {
    throw Error('Use the local mock on 5296 and the worktree .tmp/tab-submit-ui directory only.');
  }
  await fs.mkdir(output, {recursive: true});
  const report = qa.newReport('tab-submit');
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
    }
  };
  try {
    for (const phase of ['plain','reference','new','round-trip','queued','queued-round-trip','queued-independent','model','deferred',
      'policy-rejected','admitted','ready-background','ready-missed','ready-inflight','ready-reopen']) {
      const {page,context} = await qa.appPage(isolated, report,
        {url, width:1540, browserAvailable:phase.startsWith('ready-'), beforeMount:setup});
      try {
        page.setDefaultTimeout(4500);
        await qa.settle(page);
        if (phase.startsWith('ready-')) await readiness(page, report, phase);
        else if (phase === 'admitted' || phase === 'policy-rejected') await admission(page, report, phase);
        else await switching(page, report, phase);
        report.cases.push({phase});
      } catch (err) {
        qa.check(report, false, 'Scenario could not complete', {phase, error:err.message.slice(0,650)});
        await qa.screenshot(page, report, output, phase + '-error.png');
      } finally {
        await context.close();
      }
    }
  } finally {
    await browser.close();
  }
  await qa.finish(report, output, 'report.json');
}

main().catch(error => { console.error(error); process.exitCode = 1; });
