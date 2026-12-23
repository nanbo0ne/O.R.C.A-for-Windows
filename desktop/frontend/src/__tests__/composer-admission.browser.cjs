// Offline: only the production composer and controller, with an in-memory bridge.
const assert = require('node:assert/strict');
const path = require('node:path');
const { build } = require('esbuild');
const { chromium } = require('playwright');

const bridge = `
  const f = window.fixture = {
    active: 'A', statuses: {}, sends: [], unexpected: [], unavailable: true, draft: true,
    emit(kind, turnId, tabId = 'A', extra = {}) {
      if (kind === 'turn_started') f.draft = false;
      if (kind === 'turn_started' || kind === 'turn_done')
        f.statuses[tabId] = { turnId, running: kind === 'turn_started', outcome: extra.outcome };
      f.event({ kind, turnId, tabId, ...extra });
    },
  };
  const submit = async (id, display, input = display) => {
    f.sends.push({id, display, input});
    if (f.reject) throw new Error('Synthetic rejection');
    f.statuses[id] = {running:true, turnId:'turn-' + f.sends.length};
    if (f.hold) await new Promise(resolve => { f.releaseSend = resolve; });
    f.returned = f.sends.length;
  };
  const mock = {
    ListTabs: async () => ['A','B'].map(id => ({id, ready:true, active:f.active===id, draft:id==='A' && f.draft,
      running:!!f.statuses[id]?.running})),
    MetaForTab: async id => ({label:id, ready:true, modelUnavailable:f.unavailable}),
    HistoryForTab: async id => f.delayHistory && id==='A'
      ? new Promise(resolve => { f.releaseHistory = () => resolve([{role:'user',content:'stale history'}]); })
      : [],
    TurnStatusForTab: async id => f.statuses[id] || {running:false},
    SubmitToTab: submit, SubmitDisplayToTab: submit,
    Commands: async () => [], ModelsForTab: async () => [], JobsForTab: async () => [], CheckpointsForTab: async () => [],
    ContextUsageForTab: async () => ({}), EffortForTab: async () => ({}), BalanceForTab: async () => ({}),
    ReplayPendingPrompts: async () => {}, AttachmentDataURL: async () => '',
    SavePastedFile: async name => new Promise(resolve => { f.releaseFile = () => resolve(name); }),
    PreviewSession: async () => [{role:'user', content:'SYNTHETIC_BODY_NOT_FOR_STORAGE'}],
  };
  export const app = new Proxy(mock, {get(target, name) {
    if (name in target) return target[name];
    f.unexpected.push(name); throw new Error('Unexpected bridge method: ' + name);
  }});
  export const onEvent = cb => { f.event = cb; return () => {}; };
  export const onReady = cb => { f.ready = cb; return () => {}; };
  export const onFilesDropped = () => () => {};
  export const onRuntimeSwitchProgress = () => () => {};
  export const activateDesktopTab = async id => { f.active = id; };
  export const replyToApproval = () => { throw new Error('Unexpected approval'); };
  export const openExternal = () => { throw new Error('Unexpected navigation'); };
`;

const fixture = `
  import React from 'react';
  import {createRoot} from 'react-dom/client';
  import {Composer} from './src/components/Composer';
  import {useController} from './src/lib/useController';
  import {flushComposerDrafts, loadComposerDraft, persistComposerDraft} from './src/lib/composerDraftPersistence';
  import {LocaleProvider} from './src/lib/i18n';
  import {ToastProvider} from './src/lib/toast';
  const f = window.fixture;
  f.load = loadComposerDraft;
  f.flush = flushComposerDrafts;
  f.original = {
    tabId:'A', text:'  synthetic '.repeat(800) + 'end  ',
    attachments:[{id:'a1', status:'ready', path:'synthetic-broken.png', displayName:'diagram.png', previewUrl:'PRIVATE_BYTES'}],
    workspaceRefs:[{path:'synthetic-source', isDir:true}],
    sessionRefs:[{path:'synthetic-history', title:'Synthetic', preview:'PRIVATE_PREVIEW'}],
  };
  if (location.hash === '#seed') persistComposerDraft(f.original);
  function Root() {
    const c = useController();
    f.c = c;
    return c.activeTabId ? <Composer key={c.activeTabId} tabId={c.activeTabId} running={c.state.running}
      ready collaborationMode="normal" toolApprovalMode="ask" promptMode="assistant"
      onSend={async (display, input) => { await c.send(display, input); }} onCancel={c.cancel} /> : null;
  }
  createRoot(document.getElementById('root')).render(<LocaleProvider><ToastProvider><Root/></ToastProvider></LocaleProvider>);
`;

async function main() {
  const root = path.resolve(__dirname, '../..');
  const result = await build({
    absWorkingDir: root, stdin: {contents:fixture, loader:'tsx', resolveDir:root}, outfile:'fixture.js',
    bundle:true, write:false, format:'iife', platform:'browser', jsx:'automatic',
    define:{'process.env.NODE_ENV':'"development"'},
    plugins:[{name:'offline-bridge', setup(builder) {
      builder.onResolve({filter:/(^|\/)bridge$/}, () => ({path:'synthetic',namespace:'fixture'}));
      builder.onLoad({filter:/.*/,namespace:'fixture'}, () => ({contents:bridge,loader:'js'}));
    }}],
  });
  const browser = await chromium.launch({headless:true, executablePath: process.env.ORCA_BROWSER_EXECUTABLE ||
    (process.platform==='win32' ? 'C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe' : undefined),
    args:['--disable-background-networking','--disable-sync','--disable-extensions','--no-first-run']});
  const failures = [];
  async function scenario(name, test) {
    const context = await browser.newContext({offline:true, serviceWorkers:'block'});
    const errors = [];
    const page = await context.newPage();
    page.setDefaultTimeout(4500);
    page.on('pageerror', e => errors.push(e.message));
    await context.route('**/*', route => {
      if (route.request().url() === 'http://synthetic.invalid/') {
        return route.fulfill({contentType:'text/html', body:'<!doctype html><div id="root"></div>'});
      }
      errors.push('unexpected request'); return route.abort();
    });
    const mount = async seed => {
      await page.goto('http://synthetic.invalid/' + (seed ? '#seed' : ''));
      await page.addScriptTag({content:result.outputFiles[0].text});
      await page.waitForFunction(() => window.fixture?.c?.state.meta?.ready && !fixture.c.state.loading);
    };
    const input = page.locator('.composer__input');
    const send = async () => {
      await input.press('Enter');
      await page.waitForFunction(() => fixture.returned > 0);
      await page.evaluate(() => new Promise(requestAnimationFrame));
    };
    try {
      await test({page, input, mount, send});
      assert.deepEqual(await page.evaluate(() => fixture.unexpected), []);
      assert.deepEqual(errors, []);
      console.log('PASS', name);
    } catch (e) {
      failures.push(name);
      console.error('FAIL', name, errors, e.message.slice(0,350));
    } finally {
      await context.close();
    }
  }
  try {
    await scenario('unconfirmed submission survives flush and reload', async ({page, input, mount, send}) => {
      await mount(true);
      const original = await page.evaluate(() => fixture.load('A'));
      await send();
      await page.evaluate(() => fixture.flush());
      assert.ok(await page.evaluate(() => fixture.sends[0].input.includes('SYNTHETIC_BODY_NOT_FOR_STORAGE')));
      assert.ok(await page.evaluate(() => !/PRIVATE_|SYNTHETIC_BODY_NOT_FOR_STORAGE|<attachments/.test(JSON.stringify(localStorage))));
      assert.deepEqual(await page.evaluate(() => fixture.load('A')), original);
      await page.reload();
      await mount(false);
      assert.equal(await input.inputValue(), original.text);
      assert.deepEqual(await page.evaluate(() => fixture.load('A')), original);
      assert.equal(await page.evaluate(() => fixture.sends.length), 0);
    });
    await scenario('failed image validation before start restores editable references', async ({page, input, mount, send}) => {
      await mount(true);
      const original = await page.evaluate(() => fixture.load('A'));
      await send();
      await page.evaluate(() => fixture.emit('turn_done','turn-1','A',{err:'synthetic bad image',outcome:'failed'}));
      await page.waitForFunction(() => !fixture.c.state.running);
      assert.equal(await input.inputValue(), original.text);
      assert.deepEqual(await page.evaluate(() => fixture.load('A')), original);
      assert.equal(await page.locator('.composer-context__item').count(), 3);
    });
    await scenario('a real start clears only its own draft, never an unrelated start or a running status', async ({page, input, mount, send}) => {
      await mount(false);
      await input.fill('pending first request');
      await send();
      await page.evaluate(() => {
        fixture.event({kind:'turn_started', tabId:'B', turnId:'turn-1'});
        fixture.event({kind:'turn_started', tabId:'A', turnId:'old-turn'});
      });
      await page.evaluate(() => new Promise(requestAnimationFrame));
      assert.equal(await page.evaluate(() => fixture.load('A')?.text), 'pending first request');
      await page.evaluate(() => fixture.emit('turn_started','turn-1'));
      await page.waitForFunction(() => !fixture.load('A') && !document.querySelector('textarea').value);
      await page.evaluate(() => fixture.flush());
      assert.equal(await page.evaluate(() => fixture.load('A')), null);
    });
    await scenario('start before the submit reply waits for both acknowledgements', async ({page, input, mount}) => {
      await mount(false);
      await page.evaluate(() => { fixture.hold=true; });
      await input.fill('ack race');
      await input.press('Enter');
      await page.waitForFunction(() => fixture.releaseSend);
      await page.evaluate(() => fixture.emit('turn_started','turn-1'));
      assert.equal(await input.inputValue(), 'ack race');
      await page.evaluate(() => fixture.releaseSend());
      await page.waitForFunction(() => !fixture.load('A') && !document.querySelector('textarea').value);
    });
    await scenario('acknowledgement after switching back clears the unchanged remount', async ({page, input, mount, send}) => {
      await mount(true);
      await send();
      await page.evaluate(() => fixture.c.switchTab('B'));
      await input.fill('independent B');
      await page.evaluate(() => fixture.c.switchTab('A'));
      await page.waitForFunction(() => fixture.c.activeTabId==='A' && document.querySelector('textarea').value===fixture.original.text);
      await page.evaluate(() => fixture.emit('turn_started','turn-1'));
      await page.waitForFunction(() => !document.querySelector('textarea').value && !fixture.load('A'));
      await page.evaluate(() => fixture.flush());
      assert.equal(await page.locator('.composer-context__item').count(), 0);
      assert.equal(await page.evaluate(() => fixture.load('A')), null);
      assert.equal(await page.evaluate(() => fixture.load('B')?.text), 'independent B');
    });
    for (const fail of [false,true]) {
      await scenario('new input survives ' + (fail?'pre-start failure':'acceptance') + ' on a remounted tab', async ({page,input,mount,send}) => {
        await mount(false);
        await input.fill('old');
        await send();
        await page.evaluate(() => fixture.c.switchTab('B'));
        await page.evaluate(() => fixture.c.switchTab('A'));
        await page.waitForFunction(() => fixture.c.activeTabId==='A' && document.querySelector('textarea').value==='old');
        await input.fill('new text');
        await page.evaluate(fail => fixture.emit(fail?'turn_done':'turn_started','turn-1','A',fail?{outcome:'failed'}:{}), fail);
        await page.waitForFunction(fail => fail ? !fixture.c.state.running : fixture.c.state.turnActive, fail);
        await page.evaluate(() => fixture.flush());
        assert.equal(await input.inputValue(),'new text');
        assert.equal(await page.evaluate(() => fixture.load('A')?.text),'new text');
      });
    }
    await scenario('rejected bridge preserves attachment metadata and permits explicit retry', async ({page,input,mount,send}) => {
      await mount(true);
      const original = await page.evaluate(() => fixture.load('A'));
      await page.evaluate(() => { fixture.reject=true; });
      await input.press('Enter');
      await page.waitForFunction(() => document.querySelector('.composer__prompt')?.textContent.includes('Synthetic rejection'));
      assert.equal(await input.inputValue(), original.text);
      assert.deepEqual(await page.evaluate(() => fixture.load('A')), original);
      await page.evaluate(() => { fixture.reject=false; });
      await send();
      await page.evaluate(() => fixture.emit('turn_started','turn-2'));
      await page.waitForFunction(() => !fixture.load('A'));
      assert.equal(await page.evaluate(() => fixture.sends.length),2);
    });
    await scenario('published tab keeps the existing submit contract', async ({page,input,mount,send}) => {
      await mount(false);
      await page.evaluate(() => { fixture.draft=false; });
      await input.fill('follow up');
      await send();
      await page.waitForFunction(() => !document.querySelector('textarea').value && !fixture.load('A'));
    });
    await scenario('recovery without any send still hydrates history', async ({page,mount}) => {
      await mount(false);
      await page.evaluate(() => { fixture.unavailable=false; fixture.delayHistory=true; fixture.ready(); });
      await page.waitForFunction(() => fixture.releaseHistory && !fixture.c.state.meta.modelUnavailable);
      await page.evaluate(() => fixture.releaseHistory());
      await page.waitForFunction(() => !fixture.c.state.loading && !fixture.c.state.hydrating);
      assert.deepEqual(await page.evaluate(() => fixture.c.state.items.map(item => item.text)), ['stale history']);
    });
    await scenario('a tab-scoped legacy start needs proof of publication', async ({page,input,mount,send}) => {
      await mount(false);
      await input.fill('legacy confirmation');
      await send();
      await page.evaluate(() => fixture.emit('turn_started',undefined));
      await page.waitForFunction(() => !fixture.load('A') && !document.querySelector('textarea').value);
    });
    await scenario('late start of failed attempt cannot clear an identical retry', async ({page,input,mount,send}) => {
      await mount(false);
      await input.fill('retry unchanged');
      await send();
      await page.evaluate(() => fixture.emit('turn_done','turn-1','A',{outcome:'failed',err:'synthetic failure'}));
      await page.waitForFunction(() => !fixture.c.state.running);
      await input.press('Enter');
      await page.waitForFunction(() => fixture.returned===2);
      await page.evaluate(() => fixture.event({tabId:'A',kind:'turn_started',turnId:'turn-1'}));
      await page.evaluate(() => new Promise(requestAnimationFrame));
      assert.equal(await page.evaluate(() => fixture.load('A')?.text),'retry unchanged');
      await page.evaluate(() => fixture.emit('turn_started','turn-2'));
      await page.waitForFunction(() => !fixture.load('A') && !document.querySelector('textarea').value);
    });
    await scenario('a new attachment in progress survives a late start on a remount', async ({page,input,mount,send}) => {
      await mount(false);
      await input.fill('editable');
      await send();
      await page.evaluate(() => fixture.c.switchTab('B'));
      await page.evaluate(() => fixture.c.switchTab('A'));
      await page.waitForFunction(() => fixture.c.activeTabId==='A' && document.querySelector('textarea').value==='editable');
      await page.locator('input[type=file]').first().setInputFiles({name:'added.txt',mimeType:'text/plain',buffer:Buffer.from('synthetic')});
      await page.waitForFunction(() => fixture.releaseFile);
      await page.evaluate(() => fixture.emit('turn_started','turn-1'));
      await page.evaluate(() => new Promise(requestAnimationFrame));
      await page.evaluate(() => fixture.releaseFile());
      await page.waitForFunction(() => fixture.load('A')?.attachments[0]?.path==='added.txt');
      assert.equal(await input.inputValue(),'editable');
    });
    await scenario('delayed recovery history cannot replace a newer turn', async ({page, input, mount, send}) => {
      await mount(false);
      await page.evaluate(() => { fixture.unavailable=false; fixture.delayHistory=true; fixture.ready(); });
      await page.waitForFunction(() => fixture.releaseHistory && !fixture.c.state.meta.modelUnavailable);
      await input.fill('fresh message');
      await send();
      await page.evaluate(() => { fixture.emit('turn_started','turn-1'); fixture.releaseHistory(); });
      await page.waitForFunction(() => !fixture.c.state.loading && !fixture.c.state.hydrating);
      assert.deepEqual(await page.evaluate(() => fixture.c.state.items.map(item => item.text)), ['fresh message']);
    });
  } finally {
    await browser.close();
  }
  assert.deepEqual(failures, []);
}
main().catch(error => { console.error(error); process.exitCode=1; });
