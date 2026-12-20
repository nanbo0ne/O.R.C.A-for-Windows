// node agent-tools.browser.cjs http://127.0.0.1:5296 .tmp/agent-tools-ui
// Only appPage's in-memory bridge and disposable browser contexts are used.
const qa = require('./transcript-layout.browser.cjs');
const fs = require('node:fs/promises');
const path = require('node:path');

const turnId = 'synthetic-live';
const session = 'cs_QATESTABCDEFGHIJKLMNOPQRST';
const chars = 'QA_STDIN\n';
const question = {id: 'q1', header: 'Format', prompt: 'Synthetic format?', options: [{label: 'Short'}, {label: 'Long'}]};
const command = { shell: 'powershell', workdir: 'QA_WORKDIR', command: 'node --label QA_ARG' };
const patchPath = 'QA_PATCH_DIR/report.js';
const imagePath = 'QA_IMAGE_DIR/pixel.png';
const destination = { destination_model: 'QA_PROVIDER/vision', destination_endpoint_id: 'sha256:' + '37'.repeat(32), fallback_from: 'QA_FALLBACK/text' };
const markers = ['QA_STDIN', 'QA_ARG', 'QA_WORKDIR', session, 'QA_OUTPUT', 'QA_PATCH_DIR', 'QA_PATCH_BODY',
  'QA_IMAGE_DIR', 'QA_QUESTION', 'QA_ANALYSIS', 'QA_PROVIDER', 'QA_FALLBACK', 'QA_OTHER_TAB', 'QA_ERROR',
  'QA_PROGRESS', 'QA_SHELL', 'data:image/', 'QA_IMAGE_DATA', question.prompt, destination.destination_endpoint_id];
const hits = text => markers.filter(marker => text.toLowerCase().includes(marker.toLowerCase()));
const commandOutput = (sequence, status, extra = {}) => JSON.stringify({
  session_id: session, shell: 'powershell', sequence, status, sandboxed: false, stdin_closed: status !== 'running',
  first_offset: 0, offset: (sequence - 1) * 11, next_offset: sequence * 11, end_offset: (sequence + Number(!!extra.has_more)) * 11,
  has_more: false, output: 'QA_OUTPUT_' + sequence, ...extra
});
const specs = [
  { name: 'exec_command', args: command, activity: '正在运行命令', output: commandOutput(1, 'running'), summary: ['PowerShell', '运行中'] },
  { name: 'write_stdin', args: {session_id: session, chars}, activity: '正在等待命令输出', output: commandOutput(2, 'running', {has_more: true}), summary: ['运行中', '还有输出'] },
  { name: 'job_output', args: {session_id: session}, readOnly: true, activity: '正在等待命令输出', output: commandOutput(3, 'completed', {exit_code: 0}), summary: ['退出码 0'] },
  { name: 'apply_patch', args: {patch: '*** Begin Patch\n*** Update File: ' + patchPath + '\n@@\n-old\n+QA_PATCH_BODY\n*** End Patch'}, activity: '正在编辑文件', output: 'Updated ' + patchPath },
  { name: 'view_image', args: {path: imagePath, prompt: 'QA_QUESTION'}, activity: '正在读取文件',
    profile: {model: destination.destination_model, effort: 'medium'}, output: 'Vision subtask (QA_PROVIDER/vision) analysis:\nQA_ANALYSIS' },
  { name: 'request_user_input_async', args: {questions: [{header: question.header, question: question.prompt, options: question.options}]},
    readOnly: true, activity: '正在运行工具', output: 'Question posted; no answer yet. Only continue independent work. Silence is never permission.' },
];
function tool(spec) {
  return {id: 'call-' + spec.name, name: spec.name, args: JSON.stringify(spec.args), readOnly: !!spec.readOnly, profile: spec.profile};
}
// CommandSessions.collect returns the command envelope alongside a non-nil
// error. The agent prefixes the envelope, and the UI also receives toolError.
const errors = [
  {status: 'failed', exit: 7, reason: 'command exited with code 7 under powershell'},
  {status: 'timed_out', exit: -1, reason: 'command timed out'},
].map(({status, exit, reason}) => {
  const session_id = session + '-' + status;
  const name = 'job_output';
  const args = JSON.stringify({session_id});
  const result = commandOutput(1, status, {session_id, exit_code: exit, output: 'QA_ERROR_' + status});
  return {id: 'call-' + status, name, args, readOnly: true, err: reason, output: 'error: ' + reason + '\n' + result};
});

// ToolDispatch precedes validation. Invalid fields must not become titles
// even for calls that will be rejected. This sentinel contains no image bytes.
const rejected = [
  {name: 'view_image', args: {path: 'data:image/png,QA_IMAGE_DATA'}, err: 'a local image path or attachment name is required'},
  {name: 'exec_command', args: {...command, shell: 'QA_SHELL'}, err: 'invalid command scope'},
].map(({name, args, err}) => ({id: 'invalid-' + name, name, args: JSON.stringify(args), err, output: 'error: ' + err}));

function history() {
  const turnId = 'synthetic-history';
  const items = [{role: 'user', turnId, content: 'Synthetic history'}];
  const calls = specs.map(s => ({...tool(s), output: s.output}));
  for (const {id, name, args, output, err} of [...calls, ...errors, ...rejected]) {
    items.push({role: 'assistant', turnId, content: '', toolCalls: [{id, name, arguments: args}]},
      {role: 'tool', toolCallId: id, toolName: name, turnId, content: output, toolStatus: err ? 'error' : 'done', toolError: err});
  }
  items.push({role: 'assistant', turnId, content: 'Synthetic result', final: true}, {role: 'turn_stats', turnId, outcome: 'success', content: '', elapsedMs: 1234, tokens: 50});
  return items;
}

// Serialized by appPage before React subscribes. No native API is called.
function setup(mock) {
  const f = window.__agentUI = { approvals: [], answers: [], subscriptions: [], released: [], entries: [] };
  mock.ApproveTab = async (...args) => { f.approvals.push(args); };
  mock.AnswerQuestionForTab = async (...args) => { f.answers.push(args); };
  mock.MonitorSubscribe = async id => {
    f.subscriptions.push(id);
    return { generation: 'ui-test' };
  };
  mock.MonitorSnapshot = async (generation, cursor) => ({
    generation, cursor: f.entries.length, entries: f.entries.slice(cursor), dropped: 0, evicted: 0, expired: false, bytes: 0
  });
  mock.MonitorUnsubscribe = async id => { f.released.push(id); };
}

async function events(page, ...sequence) {
  await page.evaluate(({turnId, sequence}) => {
    for (const item of sequence) window.__browserRegression.emit({turnId, ...item});
  }, {turnId, sequence});
  await qa.settle(page);
}

async function surface(locator) {
  return locator.evaluateAll(nodes => nodes.map(node => {
    const labels = [node, ...node.querySelectorAll('[title],[aria-label]')].flatMap(el =>
      [el.getAttribute('title'), el.getAttribute('aria-label')].filter(Boolean));
    return [node.innerText, ...labels].join(' ');
  }).join('\n'));
}

async function compact(report, locator, where) {
  const text = await surface(locator);
  const exposed = hits(text);
  qa.check(report, text.trim().length > 0, 'Summary exists', where);
  qa.check(report, exposed.length === 0, 'Compact surface omits sensitive fields', {...where, exposed});
}

async function openRows(page) {
  const toggle = page.locator('.timeline-process-group__head:visible, .turn-stats-row button[aria-expanded]:visible').last();
  if (!await page.locator('.process-card.tool:visible').count()) await toggle.click();
  await page.locator('.process-card.tool:visible').first().waitFor();
}

async function inspectRows(page, report, style, phase) {
  await openRows(page);
  const rows = page.locator('.process-card.tool');
  const names = await rows.locator('.tool__name').allInnerTexts();
  const expectedNames = phase === 'history' ? specs.concat(errors, rejected) : specs;
  qa.check(report, names.join() === expectedNames.map(s => s.name).join(), 'Exactly one ordered row per call', {style, phase, names});
  for (const spec of specs) {
    const where = {style, phase, tool: spec.name};
    const row = rows.filter({has: page.locator('.tool__name', {hasText: spec.name})}).first();
    const head = row.locator('.process-card__head');
    await compact(report, head, where);
    qa.check(report, await row.evaluate(el => el.classList.contains('tool--done') && el.dataset.open === 'false'),
      'Completed card is collapsed', where);
    await head.click();
    const body = row.locator('.process-card__body');
    const text = await body.innerText();
    const expected = spec.summary ? JSON.parse(spec.output).output : spec.name === 'apply_patch' ? 'QA_PATCH_BODY' : spec.output;
    qa.check(report, text.includes(expected),
      'Expanded detail is bound to the right call', where);
    if (spec.summary) {
      const summary = await surface(row.locator('.tool__summary'));
      qa.check(report, spec.summary.every(label => summary.includes(label)) && hits(summary).length === 0,
        'Process state, exit code and pagination in result summary', where);
    }
    await head.click();
  }
}

function dispatchOf({id, name, args, readOnly}) {
  return {id, name, args, readOnly};
}

async function inspectErrors(page, report, style, phase) {
  const failed = page.locator('.process-card.tool--error');
  const all = errors.concat(rejected);
  qa.check(report, await failed.count() === all.length, 'Failure, timeout and rejected calls are errors', {style, phase});
  for (const [index, call] of all.entries()) {
    const where = {style, phase, tool: call.name, call: call.id};
    const row = failed.nth(index);
    const head = row.locator('.process-card__head');
    await compact(report, head, where);
    await head.click();
    qa.check(report, await row.locator('.tool__err').innerText() === call.err &&
      (await row.locator('.process-card__body').innerText()).includes(call.output),
      'Repeated calls keep the correct error and detail', where);
    await head.click();
  }
}

async function approval(page, report, output, style, name, scope, allow) {
  const where = {style, tool: name, phase: 'approval', allow};
  const subject = typeof scope === 'string' ? scope : JSON.stringify(scope);
  const id = 'approval-' + name + '-' + allow;
  await events(page, {kind: 'approval_request', approval: {id, tool: name, subject}});
  const shelf = page.locator('.prompt-shelf:has(#tool-approval-title)');
  await shelf.waitFor();
  qa.check(report, await shelf.locator('.tool__name').innerText() === name && !await page.locator('#ask-shelf-title:visible').count(),
    'Approval has priority and the correct tool', where);
  await compact(report, shelf.locator('.prompt-shelf__summary'), where);
  const preview = await shelf.locator('.prompt-shelf__summary').innerText();
  const required = {
    exec_command: ['PowerShell', 'node'], write_stdin: [Buffer.byteLength(chars) + ' 字节'],
    apply_patch: ['report.js'], view_image: ['pixel.png'], read_file: ['pixel.png'],
    image_send: ['回退', 'vision', destination.destination_endpoint_id.slice(7, 17)],
  };
  qa.check(report, required[name].every(label => preview.includes(label)),
    'Approval identifies operation or target before expansion', where);
  const controls = await shelf.locator('.prompt-action__label').allInnerTexts();
  if (['write_stdin','image_send'].includes(name)) {
    qa.check(report, !controls.some(text => /本会话|总是|session|always/i.test(text)), 'No reusable grants on one-shot operations', {...where, controls});
  } else {
    qa.check(report, controls.some(text => text.includes('本会话')) && controls.some(text => text.includes('总是')),
      'Reusable grants remain available for eligible scopes', where);
  }
  if (name === 'image_send' || name === 'exec_command') await qa.screenshot(page, report, output, style + '-' + name + '-approval-' + allow + '.png');
  await shelf.locator('.prompt-detail-toggle').click();
  if (['exec_command', 'image_send', 'apply_patch'].includes(name)) {
    const decoded = await shelf.locator('.approval-target dd').allInnerTexts();
    qa.check(report, Object.values(scope).every(value => decoded.includes(value)),
      'Decoded details show every canonical approval field', where);
    if (allow) await qa.screenshot(page, report, output, style + '-' + name + '-details.png');
    await shelf.locator('.approval-raw summary').click();
  }
  await shelf.locator('.approval-subject').waitFor();
  qa.check(report, (await shelf.locator('.approval-subject').innerText()) === subject, 'Full approval target inspectable on demand', where);
  qa.check(report, !(await shelf.textContent()).includes('QA_STDIN'), 'No input in approval details', where);
  await shelf.locator('.prompt-action').filter({hasText: allow ? '允许一次' : '拒绝'}).click();
  await shelf.waitFor({state: 'hidden'});
  const ok = await page.evaluate(({id, allow}) => {
    const calls = window.__agentUI.approvals.filter(a => a[1] === id);
    return calls.length === 1 && JSON.stringify(calls[0]) === JSON.stringify([window.__browserRegression.tabId, id, allow, false, false]);
  }, {id, allow});
  qa.check(report, ok, 'Approval sent once, for current tab and exact request', where);
}

async function live(page, report, style, output) {
  await events(page, {kind: 'turn_started'});
  const label = page.locator('.process-activity-label:visible').last();
  for (const spec of specs) {
    const call = tool(spec);
    const where = {style, phase: 'live', tool: spec.name};
    await events(page, {kind: 'tool_dispatch', tool: call});
    await label.waitFor();
    const text = await label.innerText();
    qa.check(report, text.includes(spec.activity), 'Accurate running activity', {...where, text});
    await compact(report, page.locator('.timeline-process-group__head:visible, .process-activity-label:visible'), where);
    if (spec.name === 'exec_command') {
      await approval(page, report, output, style, spec.name, {...command, workdir: 'C:\\synthetic\\QA_WORKDIR'}, true);
    } else if (spec.name === 'write_stdin') {
      await approval(page, report, output, style, spec.name, {session_id: session, input_bytes: Buffer.byteLength(chars)}, true);
    } else if (spec.name === 'apply_patch') {
      await approval(page, report, output, style, spec.name, ['C:\\synthetic\\QA_PATCH_DIR\\report.js'], true);
    } else if (spec.name === 'view_image') {
      const path = 'C:\\synthetic\\QA_IMAGE_DIR\\pixel.png';
      await approval(page, report, output, style, spec.name, path, true);
      await approval(page, report, output, style, 'read_file', path, true);
      await approval(page, report, output, style, 'image_send', destination, true);
    } else if (spec.name === 'request_user_input_async') {
      await events(page, {kind: 'ask_request', ask: {id: 'optional', async: true, questions: [question]}});
    }
    await openRows(page);
    const row = page.locator('.process-card.tool--running').last();
    qa.check(report, await row.locator('.tool__name').innerText() === spec.name, 'Live card running for correct call', where);
    await compact(report, row.locator('.process-card__head'), {...where, phase: 'running card'});
    await events(page, {kind: 'tool_result', tool: {...call, durationMs: 37, output: spec.output}});
  }
  await qa.screenshot(page, report, output, style + '-live.png');
  await inspectRows(page, report, style, 'settled');
}

async function optionalAsk(page, report, style, output) {
  const shelf = page.locator('.prompt-shelf:has(#ask-shelf-title)');
  const where = {style, phase: 'async ask'};
  await shelf.waitFor();
  const call = dispatchOf(errors[0]);
  await events(page, {kind: 'tool_dispatch', tool: call}, {kind: 'tool_progress', tool: {id: call.id, output: 'QA_PROGRESS'}});
  qa.check(report, await shelf.isVisible() && (await shelf.innerText()).includes(question.prompt)
    && await page.locator('.process-card.tool--running .tool__name').last().innerText() === call.name,
    'Optional question survives subsequent tool activity', where);
  await compact(report, page.locator('.process-activity-label:visible, .tool--running .process-card__head'), where);
  const activity = await page.locator('.process-activity-label:visible').allInnerTexts();
  report.cases.push({...where, title: await shelf.locator('#ask-shelf-title').innerText(), activity});
  qa.check(report, activity.some(s => s.includes('正在等待命令输出')), 'Optional ask does not mask ongoing work', {...where, activity});
  await qa.screenshot(page, report, output, style + '-ask.png');
  await events(page, {kind: 'tool_result', tool: errors[0]});
  await approval(page, report, output, style, 'image_send', destination, false);
  await shelf.waitFor();
  qa.check(report, (await shelf.innerText()).includes(question.prompt) && await page.evaluate(() => window.__agentUI.answers.length === 0),
    'Denying approval restores the unanswered question', where);
  await shelf.locator('.prompt-action').filter({hasText: 'Short'}).click();
  await page.waitForFunction(() => window.__agentUI.answers.length > 0);
  await shelf.waitFor({state: 'hidden'});
  await events(page, {kind: 'tool_dispatch', tool: dispatchOf(errors[1])},
    {kind: 'tool_result', tool: errors[1]});
  for (const rejectedCall of rejected) {
    await events(page, {kind: 'tool_dispatch', tool: dispatchOf(rejectedCall)});
    const head = page.locator('.process-card.tool--running .process-card__head').last();
    await compact(report, head, {style, phase: 'before validation', tool: rejectedCall.name});
    await events(page, {kind: 'tool_result', tool: rejectedCall});
  }
  await inspectErrors(page, report, style, 'live errors');
  qa.check(report, await page.evaluate(question => JSON.stringify(window.__agentUI.answers) ===
    JSON.stringify([[window.__browserRegression.tabId, 'optional', [{questionId: question.id, selected: ['Short']}]]]), question),
    'Answer delivered exactly once for the right tab, request and option', where);
  await events(page, {kind: 'ask_request', ask: {id: 'unanswered', async: true, questions: [question]}});
  await shelf.waitFor();
  await events(page, {kind: 'turn_done', outcome: 'cancelled'});
  qa.check(report, !await shelf.isVisible() && await page.evaluate(() => window.__agentUI.answers.length === 1),
    'Turn cancellation clears unanswered ask without implicitly answering', where);
}

async function shortcuts(page, report, style, output) {
  const shelf = page.locator('.prompt-shelf:has(#tool-approval-title)');
  const turn = 'synthetic-shortcuts';
  await events(page, {kind: 'turn_started', turnId: turn});
  for (const [tool, scope] of [['write_stdin', {session_id: session, chars, close_stdin: true}],
    ['image_send', destination]]) {
    for (const key of ['2', '3']) {
      const id = tool + '-hotkey-' + key;
      await events(page, {kind: 'approval_request', turnId: turn, approval: {id, tool, subject: JSON.stringify(scope)}});
      await shelf.waitFor();
      if (tool === 'write_stdin') {
        await shelf.locator('.prompt-detail-toggle').click();
        const details = await shelf.textContent();
        qa.check(report, !details.includes('QA_STDIN') && details.includes('关闭输入') && details.includes(session),
          'Even legacy stdin details show scope and EOF, never chars', {style, key});
      }
      await page.keyboard.press(key);
      await qa.settle(page);
      if (await shelf.isVisible()) await shelf.locator('.prompt-action').filter({hasText: '拒绝'}).click();
      await shelf.waitFor({state: 'hidden'});
      const decisions = await page.evaluate(id => window.__agentUI.approvals.filter(a => a[1] === id).map(a => a.slice(2)), id);
      qa.check(report, decisions.length === 1 && decisions[0].length === 3 && decisions[0].every(v => v === false),
        'One-shot approvals cannot be granted by session/persist hotkeys', {style, tool, key, decisions});
    }
  }
  const viewport = page.viewportSize();
  try {
    await page.setViewportSize({width: 880, height: 740});
    const cases = [
      ['image_send', destination, '1', [true, false, false]],
      ['write_stdin', {session_id: session, close_stdin: true}, '4', [false, false, false]],
      ['exec_command', command, '2', [true, true, false]],
      ['exec_command', command, '3', [true, true, true]],
    ];
    for (const [tool, scope, key, expected] of cases) {
      const id = 'narrow-' + tool + key;
      const where = {style, tool, key, phase: 'narrow'};
      await events(page, {kind: 'approval_request', turnId: turn, approval: {id, tool, subject: JSON.stringify(scope)}});
      await shelf.waitFor();
      await page.keyboard.press('Control+1');
      await qa.settle(page);
      qa.check(report, await shelf.isVisible() && await page.evaluate(id => !window.__agentUI.approvals.some(a => a[1] === id), id),
        'Modified shortcut never approves', where);
      await compact(report, shelf.locator('.prompt-shelf__summary'), where);
      qa.check(report, await shelf.evaluate(el => {
        const bounds = el.getBoundingClientRect();
        return el.scrollWidth <= el.clientWidth + 1 && [...el.querySelectorAll('button, .prompt-shelf__meta')].every(item => {
          const r = item.getBoundingClientRect();
          return r.left >= bounds.left - 1 && r.right <= bounds.right + 1 && item.scrollWidth <= item.clientWidth + 1;
        });
      }), 'Narrow approval labels and actions fit', where);
      if (tool === 'image_send') {
        await shelf.locator('.prompt-detail-toggle').click();
        await qa.screenshot(page, report, output, style + '-narrow-route.png');
      }
      await page.keyboard.press(key);
      await shelf.waitFor({state: 'hidden'});
      const decisions = await page.evaluate(id => window.__agentUI.approvals.filter(a => a[1] === id).map(a => a.slice(2)), id);
      qa.check(report, JSON.stringify(decisions) === JSON.stringify([expected]), 'Eligible shortcuts keep their exact scope', where);
    }
  } finally {
    await page.setViewportSize(viewport);
  }
  await events(page, {kind: 'turn_done', turnId: turn, outcome: 'cancelled'});
}

async function monitor(page, report, style, output) {
  const where = {style, phase: 'monitor'};
  await qa.panels(page, style, true, false);
  // Opaque IDs ensure the tool name must actually be displayed. Use the
  // host's sanitized image placeholder, never an image or a provider request.
  const dispatches = specs.map((spec, index) => ({id: 'm' + index, name: spec.name, args: JSON.stringify(spec.args)}));
  await page.evaluate(({calls, turnId}) => {
    const f = window.__agentUI;
    const {tabId} = window.__browserRegression;
    f.add = (kind, data, phase, tab = tabId) => {
      const seq = f.entries.length + 1;
      f.entries.push({generation: 'ui-test', seq, tabId: tab, turnId, requestId: 'req',
        time: Date.now() + seq, kind, data, phase, incomplete: kind === 'request'});
    };
    f.add('request', {body: {model: 'synthetic-model', messages: [
      {role: 'user', content: [{type: 'image_url', omitted: true}]}
    ]}});
    f.add('tool', {kind: 'tool_dispatch', name: 'QA_OTHER_TAB', id: 'wrong'}, undefined, 'other-tab');
    for (const call of calls) f.add('tool', {...call, kind: 'tool_dispatch', failed: false, partial: false, output: ''});
    f.add('phase', undefined, 'tool');
  }, {calls: dispatches, turnId});
  await page.getByRole('button', {name: '工作监控', exact: true}).click();
  const pane = page.locator('.work-monitor');
  const rows = pane.locator('.work-monitor__entry');
  const badge = pane.locator('.work-monitor__badge');
  await pane.locator('[data-phase="tool"]').waitFor();
  const messages = await pane.locator('details[open]').first().innerText();
  qa.check(report, (await badge.innerText()).includes('部分') && messages.includes('image_url') &&
    messages.includes('omitted') && !messages.includes('data:image/') && !await pane.locator('img').count(),
    'Sanitized monitor image remains an omitted, incomplete observation', where);
  const text = await rows.allInnerTexts();
  qa.check(report, text.length === specs.length && specs.every((s, i) => text[i].includes(s.name))
    && !text.join().includes('QA_OTHER_TAB') && (await badge.getAttribute('title')).includes(specs.length + ' 工具'),
    'Only the current tab contributes ordered tools and outstanding count', where);
  await compact(report, pane.locator('header, select, summary, .phase-drum'), where);
  const visible = hits(text.join());
  report.cases.push({...where, dispatchBody: visible});
  qa.check(report, visible.length === 0 && !(await rows.allTextContents()).join().includes('QA_STDIN'),
    'Monitor hides arguments by default and never renders terminal input', {...where, visible});
  await rows.first().locator('details summary').click();
  qa.check(report, (await rows.first().innerText()).includes('QA_ARG'), 'Non-stdin monitor details are inspectable', where);
  await rows.first().locator('details summary').click();
  await rows.nth(1).scrollIntoViewIfNeeded();
  await qa.screenshot(page, report, output, style + '-monitor.png');
  await page.evaluate(calls => {
    const f = window.__agentUI;
    for (const call of calls) f.add('tool', {...call, kind: 'tool_result', failed: false, partial: false});
    f.add('phase', undefined, 'wait');
  }, dispatches.map((call, index) => ({...call, output: specs[index].output})));
  await pane.locator('[data-phase="wait"]').waitFor();
  const results = (await rows.allInnerTexts()).slice(dispatches.length);
  qa.check(report, (await badge.getAttribute('title')).includes('0 工具') && results.length === specs.length
    && specs.every((s, index) => results[index].includes(s.name) && results[index].includes('tool_result')),
    'Result events clear all tools before turn termination', where);
  report.cases.push({...where, resultBody: hits(results.join())});
  qa.check(report, hits(results.join()).length === 0 && !(await rows.allTextContents()).join().includes('QA_STDIN'),
    'Monitor results never repeat terminal input and collapse payloads', where);
  await compact(report, pane.locator('header, select, summary, .phase-drum'), {...where, stage: 'results'});
  await pane.getByRole('button', {name: '关闭工作监控'}).click();
  await pane.waitFor({state: 'hidden'});
  await qa.settle(page);
  qa.check(report, await page.evaluate(() => {
    const {subscriptions, released} = window.__agentUI;
    return subscriptions.length > 0 && subscriptions.every(id => id === window.__browserRegression.tabId)
      && released.length === subscriptions.length && released.every(id => id === 'ui-test');
  }), 'Active tab subscriptions released on close', where);
}

async function main() {
  const root = path.resolve(__dirname, '../../../../.tmp/agent-tools-ui');
  process.argv[2] ||= 'http://127.0.0.1:5296';
  process.argv[3] ||= root;
  const {url, output} = qa.configuration();
  if (url.href !== 'http://127.0.0.1:5296/?platform=windows&mock=demo' || output !== root) {
    throw Error('Use the local mock on 5296 and the worktree .tmp/agent-tools-ui directory only.');
  }
  await fs.mkdir(output, {recursive: true});
  const report = qa.newReport('agent-tools');
  const browser = await qa.chromium.launch({headless: true, executablePath: qa.executablePath,
    args: ['--disable-background-networking', '--disable-sync', '--no-first-run', '--no-default-browser-check', '--disable-extensions']});
  // Keep the shared Vite server running normally for other worktrees/clients.
  // A hot reload mid-turn would discard the mocked event bus and approvals.
  const isolated = {
    async newContext(options) {
      const context = await browser.newContext({...options, serviceWorkers: 'block'});
      await context.routeWebSocket(/.*/, socket => {
        const origin = new URL(socket.url()).origin;
        if (origin !== 'ws://' + url.host) report.externalRequests.push(origin);
        // No connectToServer(): even the local HMR socket stays in memory.
      });
      return context;
    }
  };
  try {
    for (const style of ['modern', 'classic']) {
      for (const phase of ['history', 'live']) {
        const {page, context} = await qa.appPage(isolated, report, {url, style, language: 'zh', width: 1540,
          beforeMount: setup, history: phase === 'history' ? history() : [{role: 'user', turnId, content: 'Synthetic live'}]});
        page.setDefaultTimeout(4000);
        const run = async (phase, test) => {
          try {
            await test(page, report, style, output);
            report.cases.push({style, phase, completed: true});
          } catch (err) {
            qa.check(report, false, 'Scenario could not complete', {style, phase, error: err.message.slice(0, 700)});
            await qa.screenshot(page, report, output, style + '-' + phase + '-error.png');
          }
        };
        try {
          if (phase === 'history') {
            await run(phase, async () => {
              await compact(report, page.locator('.transcript'), {style, phase, stage: 'initial'});
              await inspectRows(page, report, style, phase);
              await inspectErrors(page, report, style, phase);
              await qa.screenshot(page, report, output, style + '-history.png');
            });
          } else {
            await run(phase, live);
            await run('optional', optionalAsk);
            await run('shortcuts', shortcuts);
            await run('monitor', monitor);
          }
        } finally {
          await context.close();
        }
      }
    }
  } finally {
    await browser.close();
  }
  await qa.finish(report, output, 'report.json');
}

main().catch(error => { console.error(error); process.exitCode = 1; });
