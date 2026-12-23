// Full App + Composer. Exercise the admission boundary with in-memory Wails calls only.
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
  function emit(name, event) {
    for (const receive of listeners.get(name) || []) receive(event);
  }
  async function open(title) {
    const topic = await mock.CreateTopic('global', '', title);
    return (await mock.OpenGlobalTab(topic.id)).id;
  }
  await open('Other QA');
  // Mock topic and tab IDs are based on the current millisecond.
  await new Promise(resolve => setTimeout(resolve, 5));
  const origin = await open('Queue QA');
  const f = window.__queueQA = {origin, owner:origin, running:false, turn:0, sends:[], guides:[], stages:[], emit};
  const list = mock.ListTabs.bind(mock);
  mock.ListTabs = async () => (await list()).map(tab => tab.id === f.owner ? {...tab, running:f.running} : tab);
  mock.TurnStatusForTab = async id => ({running:f.running && id === f.owner, turnId:'q' + f.turn});
  f.run = running => {
    f.running = running;
    if (running) ++f.turn;
    emit('agent:event', {tabId:f.owner, kind:running ? 'turn_started' : 'turn_done', turnId:'q' + f.turn});
  };
  async function wait(stage) {
    f.stages.push(stage);
    if (f.hold !== stage) return;
    f.hold = '';
    await new Promise(resolve => { f.release = () => { delete f.release; resolve(); }; });
  }
  for (const method of ['SetModelForTab', 'SetCollaborationModeForTab', 'SetToolApprovalModeForTab',
    'SetAskWorkflowForTab', 'SetStepThinkingForTab']) {
    mock[method] = async () => wait(method);
  }
  mock.SteerDisplayForTab = async (...args) => { f.guides.push(args); await wait('guide'); };
  mock.ConfirmAction = async () => true;
  const requestMode = mock.RequestConversationModeForTab.bind(mock);
  mock.RequestConversationModeForTab = async (id, mode) => {
    await wait('mode:' + mode);
    if (f.rejectMode) {
      f.rejectMode = false;
      throw Error('Synthetic mode change failure');
    }
    return requestMode(id, mode);
  };
  mock.SubmitToTab = mock.SubmitDisplayToTab = async (id, display, input = display) => {
    f.sends.push({id, input});
    await wait('submit');
    if (f.failOnce) {
      f.failOnce = false;
      throw Error('Synthetic submission failure');
    }
    if (input === '/new') {
      const rotate = async () => {
        const next = await open('Fresh QA');
        await mock.CloseTab(id);
        f.owner = next;
        emit('session:rotated', {oldTabId:id, newTabId:next, active:true});
      };
      if (f.deferRotation) f.rotate = rotate;
      else await rotate();
    } else {
      f.run(true);
    }
  };
}

async function send(page, body) {
  const input = page.locator('.composer__input');
  await input.fill(body);
  await input.press('Enter');
  await qa.settle(page);
}

async function turn(page, running, hold) {
  await page.evaluate(({running,hold}) => {
    const f = window.__queueQA;
    f.hold = hold;
    f.run(running);
  }, {running,hold});
  if (hold) await page.waitForFunction(() => !!window.__queueQA.release);
  await qa.settle(page);
}

async function snapshot(page) {
  const state = await page.evaluate(() => {
    const {origin,owner,sends,guides,stages} = window.__queueQA;
    return {origin,owner,sends,guides,stages};
  });
  return {...state, draft:await page.locator('.composer__input').inputValue(),
    queue:await page.locator('.queued-prompts__text').allTextContents(),
    message:(await page.locator('.composer__prompt').allTextContents()).join('')};
}

function sent(state, ...texts) {
  return state.sends.length === texts.length && state.guides.length === 0 &&
    texts.every((input,i) => state.sends[i].id === state.origin && state.sends[i].input === input);
}

async function deletion(page, report, phase) {
  const model = phase === 'model';
  const rejected = phase === 'rejected' || phase === 'retry';
  const admitted = phase === 'submit' || rejected;
  const switching = phase === 'switch';
  await turn(page, true);
  if (model) await send(page, '/model synthetic-slow');
  await send(page, 'Withdraw me');
  if (model || switching) await send(page, 'Keep me');
  await turn(page, false, model ? 'SetModelForTab' : admitted ? 'submit' : 'SetStepThinkingForTab');
  const before = await snapshot(page);
  qa.check(report, before.queue[0] === 'Withdraw me' && (admitted ? sent(before, 'Withdraw me') : sent(before)),
    'Pause at precisely the requested boundary', {phase,before});
  const row = page.locator('.queued-prompts__item').first();
  const remove = row.locator('.queued-prompts__remove');
  const guide = row.locator('.queued-prompts__guide');
  if (admitted) {
    qa.check(report, await remove.isDisabled() && await guide.isDisabled(),
      'An already submitted message cannot be withdrawn or guided twice', {phase});
  } else {
    await remove.click();
    const afterClick = await snapshot(page);
    qa.check(report, !afterClick.queue.includes('Withdraw me') && sent(afterClick),
      'Message removed before admission', {phase,afterClick});
  }
  const select = async title => {
    await page.locator('.project-tree__topic-main').filter({hasText:title}).first().click();
    await page.locator('.project-tree__topic--active .project-tree__topic-label').filter({hasText:title}).first().waitFor();
    await qa.settle(page);
  };
  if (switching) await select('Other QA');
  if (rejected) await page.evaluate(() => { window.__queueQA.failOnce = true; });
  await page.evaluate(() => window.__queueQA.release());
  await qa.settle(page);
  if (switching) {
    const other = await snapshot(page);
    qa.check(report, sent(other) && !other.queue.length, 'Another tab cannot receive a withdrawn item or its tail', {other});
    await select('Queue QA');
  }
  if (rejected) {
    const failed = await snapshot(page);
    qa.check(report, sent(failed, 'Withdraw me') && failed.queue.length === 1 && await remove.isEnabled(),
      'A failed submission stays removable without an automatic resend', {failed});
    if (phase === 'retry') {
      await row.getByRole('button', {name:/重试|Retry/}).click();
      await qa.settle(page);
      const retried = await snapshot(page);
      qa.check(report, sent(retried, 'Withdraw me', 'Withdraw me') && !retried.queue.length,
        'Only explicit retry issues a second submit', {retried});
      return;
    }
    if (failed.queue.length) await remove.click();
  }
  const after = await snapshot(page);
  const expected = model || switching ? ['Keep me'] : admitted ? ['Withdraw me'] : [];
  qa.check(report, sent(after, ...expected) && !after.queue.length,
    'No withdrawn send; remaining FIFO head admitted exactly once', {phase,after});
}

async function firstDraftDuringModeSwitch(page, report) {
  const line = 'Keep this unsent draft';
  const input = page.locator('.composer__input');
  const button = page.locator('.composer__btn--send');
  await input.fill(line);
  await page.evaluate(() => { window.__queueQA.hold = 'mode:coding'; });
  await page.locator('.composer-enhanced__button').click();
  await page.locator('.composer-prompt-mode-menu__item[aria-selected="false"]').click();
  await page.waitForFunction(() => !!window.__queueQA.release);
  await input.press('Enter');
  await qa.settle(page);
  const pending = await snapshot(page);
  qa.check(report, await button.isDisabled() && await input.isEditable() && pending.draft === line &&
    !pending.queue.length && sent(pending), 'Pending mode change keeps the editable first message out of the volatile queue', {pending});
  const select = async title => {
    await page.locator('.project-tree__topic-main').filter({hasText:title}).first().click();
    await page.locator('.project-tree__topic--active .project-tree__topic-label').filter({hasText:title}).first().waitFor();
    await qa.settle(page);
  };
  await select('Other QA');
  const stored = await page.evaluate(() =>
    JSON.parse(localStorage.getItem('orca.composer-draft.v1:' + window.__queueQA.origin))?.text);
  qa.check(report, stored === line && !await input.inputValue(), 'Only the original tab owns the persisted draft');
  await page.evaluate(() => window.__queueQA.release());
  await select('Queue QA');
  const restored = await snapshot(page);
  qa.check(report, sent(restored) && restored.draft === line && !restored.queue.length && await button.isEnabled(),
    'Completing the switch does not send the draft until the user confirms', {restored});
  await button.click();
  await qa.settle(page);
  const after = await snapshot(page);
  qa.check(report, sent(after, line) && !after.draft, 'After switching, the first message is accepted exactly once', {after});
}

async function modeFailure(page, report) {
  const change = async () => {
    await page.locator('.composer-enhanced__button').click();
    await page.locator('.composer-prompt-mode-menu__item[aria-selected="false"]').click();
    await qa.settle(page);
  };
  await turn(page, true);
  await send(page, 'After mode change');
  await page.evaluate(() => { window.__queueQA.rejectMode = true; });
  await change();
  await turn(page, false);
  const failed = await snapshot(page);
  qa.check(report, failed.stages.filter(s => s === 'mode:coding').length === 1 &&
    sent(failed) && failed.queue.length === 1 && failed.queue[0] === 'After mode change',
    'A failed mode change keeps the queue without sending under the old mode', {failed});
  await change();
  const retried = await snapshot(page);
  qa.check(report, retried.stages.filter(s => s === 'mode:coding').length === 2 &&
    sent(retried, 'After mode change') && !retried.queue.length,
    'A successful mode retry drains the original queue once', {retried});
}

async function guide(page, report) {
  await turn(page, true);
  await send(page, 'Guide now');
  await page.evaluate(() => { window.__queueQA.hold = 'guide'; });
  const button = page.locator('.queued-prompts__guide');
  await button.click();
  await page.waitForFunction(() => !!window.__queueQA.release);
  qa.check(report, await button.isDisabled() && await page.locator('.queued-prompts__remove').isDisabled(),
    'In-flight guidance cannot be removed or repeated');
  await turn(page, false);
  await page.evaluate(() => window.__queueQA.release());
  await qa.settle(page);
  const after = await snapshot(page);
  const [id,display,input,turnId] = after.guides[0] || [];
  qa.check(report, !after.sends.length && after.guides.length === 1 && !after.queue.length &&
    id === after.origin && display === 'Guide now' && input === display && turnId === 'q1',
    'A turn ending during guidance does not also submit the message', {after});
}

async function newSession(page, report, phase) {
  const deferred = phase === 'rotating' || phase === 'rotation-error' || phase === 'in-place';
  const idle = phase === 'idle' || deferred;
  const busyQueue = phase === 'draining';
  if (deferred) await page.evaluate(() => { window.__queueQA.deferRotation = true; });
  if (!idle) {
    await turn(page, true);
    await send(page, 'First');
    if (busyQueue) await turn(page, false, 'SetStepThinkingForTab');
  }
  // A trailing space closes command completion like selecting the /new suggestion.
  await send(page, '/new ');
  if (deferred) {
    const input = page.locator('.composer__input');
    await page.waitForFunction(() => !!window.__queueQA.rotate);
    qa.check(report, await input.isDisabled(),
      'The old tab cannot accept a tail while waiting for session:rotated');
    if (await input.isEnabled()) await send(page, 'Unreachable tail');
    const waiting = await snapshot(page);
    qa.check(report, sent(waiting, '/new') && !waiting.queue.length,
      'A pending rotation never acquires a queued message', {waiting});
    await page.evaluate(phase => {
      const f = window.__queueQA;
      if (phase === 'rotating') return f.rotate();
      // The desktop reports a rejected /new with an info notice, and some
      // project chats rotate the transcript while keeping the same tab ID.
      const [event, payload] = phase === 'rotation-error'
        ? ['agent:event', {tabId:f.owner, kind:'notice', level:'info', text:'Synthetic /new rejection'}]
        : ['session:rotated', {oldTabId:f.owner, newTabId:f.owner, active:true}];
      window.__queueQA.emit(event, payload);
    }, phase);
    await qa.settle(page);
    qa.check(report, await input.isEnabled(), 'Composer is usable after rotation or rejection', {phase});
    if (phase !== 'rotating') {
      await send(page, 'After rotation');
      const resumed = await snapshot(page);
      qa.check(report, sent(resumed, '/new', 'After rotation') && !resumed.queue.length,
        'Same owner resumes ordinary sends', {phase,resumed});
      return;
    }
  }
  const before = await snapshot(page);
  if (idle) {
    qa.check(report, sent(before, '/new') && before.owner !== before.origin && !before.draft && !before.queue.length,
      'Idle /new reaches its own tab once and rotates normally', {phase,before});
    return;
  }
  qa.check(report, before.draft === '/new ' && before.message.includes('/new') &&
    before.queue.length === 1 && before.queue[0] === 'First' && sent(before),
    'Refuse /new with a visible reason, original text and queue intact', {phase,before});
  if (busyQueue) {
    await page.evaluate(() => window.__queueQA.release());
    await qa.settle(page);
    const after = await snapshot(page);
    qa.check(report, sent(after, 'First') && after.owner === after.origin && after.draft === '/new ',
      'No rotation or draft loss while head is preparing', {phase,after});
    return;
  }
  await send(page, 'Tail');
  await turn(page, false);
  await turn(page, false);
  const after = await snapshot(page);
  qa.check(report, sent(after, 'First', 'Tail') && after.owner === after.origin && !after.queue.length,
    'Tail remains reachable and drains on the original conversation', {phase,after});
}

async function main() {
  const root = path.resolve(__dirname, '../../../../.tmp/queued-dispatch-ui');
  process.argv[2] ||= 'http://127.0.0.1:5296';
  process.argv[3] ||= root;
  const {url, output} = qa.configuration();
  if (url.href !== 'http://127.0.0.1:5296/?platform=windows&mock=demo' || output !== root) {
    throw Error('Only the local mock on 5296 and WT/.tmp/queued-dispatch-ui are supported.');
  }
  await fs.mkdir(root, {recursive:true});
  const dir = await fs.mkdtemp(path.join(root, 'run-'));
  const report = qa.newReport('queued-dispatch');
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
    for (const phase of ['first-draft','mode','guide','model','last-pref','submit','switch','rejected','retry','running','draining','idle','rotating','rotation-error','in-place']) {
      const language = phase === 'draining' ? 'en' : 'zh';
      const style = phase === 'mode' || phase === 'first-draft' ? 'classic' : 'modern';
      const {page,context} = await qa.appPage(isolated, report, {url, language, style, width:1540, beforeMount:setup});
      try {
        page.setDefaultTimeout(4500);
        if (['model','last-pref','submit','switch','rejected','retry'].includes(phase)) await deletion(page, report, phase);
        else if (phase === 'first-draft') await firstDraftDuringModeSwitch(page, report);
        else if (phase === 'mode') await modeFailure(page, report);
        else if (phase === 'guide') await guide(page, report);
        else await newSession(page, report, phase);
        report.cases.push({phase,language,style});
      } catch (err) {
        qa.check(report, false, 'Scenario could not complete', {phase,language, error:err.stack.slice(0,750)});
        await qa.screenshot(page, report, dir, phase + '-error.png');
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
