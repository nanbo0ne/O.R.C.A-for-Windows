// Run against a loopback Vite server only. No real profile or model is used.
const qa = require('./transcript-layout.browser.cjs');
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
  const topic = await mock.CreateTopic('global', '', 'Original QA');
  const first = await mock.OpenGlobalTab(topic.id);
  const f = window.draftQA = { first: first.id, selected: '', switched: [], submissions: [] };
  const meta = mock.MetaForTab.bind(mock);
  const list = mock.ListTabs.bind(mock);
  const info = id => id !== f.first ? {} : {
    ready: true,
    label: f.selected || '鲸栈/lens-main',
    startupErr: f.selected ? '' : 'unknown model "鲸栈/lens-main" (configured: relay)',
    modelUnavailable: !f.selected
  };
  mock.ListTabs = async () => (await list()).map(t => ({ ...t, ...info(t.id) }));
  mock.MetaForTab = async id => ({ ...await meta(id), ...info(id) });
  mock.ModelsForTab = async id => ['relay', '鲸栈'].map(provider => ({
    provider, model: 'lens-main', displayName: 'Lens', ref: provider + '/lens-main',
    current: id === f.first && f.selected === provider + '/lens-main'
  }));
  mock.SetModelForTab = async (id, ref) => {
    f.switched.push({ id, ref });
    if (id !== f.first || ref !== '鲸栈/lens-main') throw Error('wrong provider or tab');
    f.selected = ref;
  };
  window.go.main.App = new Proxy(window.go.main.App, { get(target, key) {
    if (key !== 'HistoryForTab') return target[key];
    return async id => id === f.first
      ? [{ role:'user', content:'Synthetic question' }, { role:'assistant', content:'Saved response 702' }]
      : [];
  }});
  const submit = mock.SubmitToTab.bind(mock);
  mock.SubmitToTab = async (id, value) => {
    f.submissions.push({ id, value });
    emit('agent:event', {kind:'turn_started', tabId:id, turnId:'one'});
    await submit(id, value);
    emit('project-tree:changed');
    emit('agent:event', {kind:'turn_done', tabId:id, turnId:'one'});
  };
  f.active = async () => (await mock.ListTabs()).find(tab => tab.active);
}

async function scenario(browser, report, url, output, style, language) {
  const { page, context } = await qa.appPage(browser, report, {
    url, style, language, width:1240, beforeMount:setup
  });
  const check = (ok, name) => qa.check(report, ok, name, { style });
  const input = page.locator('.composer__input');
  const list = page.locator('.project-tree__topic-main');
  const saved = page.locator('.transcript').getByText('Saved response 702');
  const dialog = page.locator('.new-session');
  async function openNew() {
    await page.locator('.sidebar__new').click();
    await dialog.waitFor();
    await qa.settle(page);
  }
  async function selectBlank() {
    await dialog.locator('.new-session__primary').click();
    await dialog.waitFor({state:'detached'});
    await page.waitForFunction(async () => (await window.draftQA.active()).draft);
    await qa.settle(page);
  }
  async function back() {
    await list.filter({ hasText:'Original QA' }).first().click();
    await saved.waitFor();
    await qa.settle(page);
  }
  try {
    await page.setViewportSize({ width:1240, height:720 });
    await saved.waitFor();
    const banner = page.locator('.banner--model');
    await banner.waitFor();
    check(await input.isDisabled(), 'A missing model cannot receive a message');
    check(!await page.locator('.banner--error').count() && (await banner.textContent()).includes('鲸栈/lens-main'), 'Actionable notice names the unavailable source');
    check(!await page.locator('.transcript .msg__action--edit').count(), 'Read-only history does not expose a no-op edit button');
    check(!(await page.locator('body').innerText()).includes('unknown model'), 'No internal CLI diagnostics');
    check(await page.locator('.transcript .turn-actions').count() > 0 &&
      !await page.locator('.transcript .turn-actions__btn').count(), 'Unavailable model allows copying without unusable action menus');
    const before = await list.allTextContents();
    await qa.screenshot(page,report,output,style + '-unavailable.png');
    await openNew();
    await selectBlank();
    const draft = await page.evaluate(() => window.draftQA.active());
    check(await input.isEnabled() && !await saved.count(), 'No state bleed into the blank draft');
    await back();
    check(JSON.stringify(before) === JSON.stringify(await list.allTextContents()), 'No unsent sidebar entry');
    check(!await page.evaluate(() => window.draftQA.switched.length), 'No implicit provider switch');
    await page.locator('.modelsw__trigger:not(.effortsw__trigger):visible').first().click();
    const options = page.locator('.modelsw__item');
    await options.first().waitFor();
    check(await options.count() === 2 && new Set(await options.locator('.modelsw__provider').allTextContents()).size === 2, 'Same model IDs have distinct source labels');
    await options.filter({has:page.locator('[title="鲸栈/lens-main"]')}).click();
    await banner.waitFor({state:'detached'});
    await qa.settle(page);
    check(await input.isEnabled() && await saved.isVisible(), 'Manual retry keeps the original history and unlocks composer');
    check(await page.locator('.transcript .turn-actions__group').count() > 0, 'Conversation action menus return after recovery');
    check(await page.evaluate(() => window.draftQA.switched.length === 1 && !window.draftQA.submissions.length), 'One explicit choice, no implicit send');
    check(await page.locator('.transcript .msg__action--edit').count() > 0, 'User message editing returns after recovery');
    await openNew();
    check(!await dialog.locator('.new-session__drafts').count(), 'Truly blank pages are not listed as drafts');
    await selectBlank();
    check(await page.evaluate(async id => (await window.draftQA.active()).id === id, draft.id), 'Empty owner reused');
    await input.fill('Synthetic draft 966');
    await qa.settle(page);
    await back();
    await openNew();
    const resume = dialog.locator('.new-session__drafts button').filter({hasText:'Synthetic draft 966'});
    await resume.waitFor();
    await qa.screenshot(page,report,output,style + '-resume.png');
    await selectBlank();
    check((await input.inputValue()) === '' && await page.evaluate(async id => (await window.draftQA.active()).id !== id, draft.id), 'Choosing New does not consume a saved draft');
    await openNew();
    await resume.waitFor();
    await resume.click();
    await dialog.waitFor({state:'detached'});
    await qa.settle(page);
    check(await input.inputValue() === 'Synthetic draft 966', 'Unsent text restored');
    await input.press('Enter');
    await page.waitForFunction(async () => !(await window.draftQA.active()).draft);
    await page.waitForFunction(n => document.querySelectorAll('.project-tree__topic-main').length === n + 1, before.length);
    check(await page.evaluate(id => window.draftQA.submissions.length === 1 && window.draftQA.submissions[0].id === id, draft.id), 'First submit registers exactly one real conversation under its original ID');
    await qa.screenshot(page,report,output,style + '-sent.png');
    report.cases.push({style,language});
  } catch (error) {
    await qa.screenshot(page, report, output, style + '-failure.png');
    console.error(report.pageErrors,report.consoleErrors);
    throw error;
  } finally { await context.close(); }
}

(async () => {
  const {url,output} = qa.configuration();
  await fs.mkdir(output,{recursive:true});
  const report = qa.newReport('conversation-draft-model-recovery');
  const browser = await qa.chromium.launch({headless:true,executablePath:qa.executablePath});
  try {
    await scenario(browser,report,url,output,'modern','zh');
    await scenario(browser,report,url,output,'classic','en');
  } finally { await browser.close(); }
  await qa.finish(report,output,'report.json');
})().catch(error => { console.error(error); process.exitCode=1; });
