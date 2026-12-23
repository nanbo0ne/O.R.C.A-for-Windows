// Run with Playwright available: node src/__tests__/classic-layout.browser.cjs <dev URL> <evidence directory>
const qa = require('./transcript-layout.browser.cjs');
const fs = require('node:fs/promises');
const path = require('node:path');

const { url, output } = qa.configuration();
const widths = [760, 820, 821, 900, 960, 961, 1024, 1180, 1181, 1366, 1920];
const official = 'DeepSeek V4.1 Flash';
const longModel = 'deepseek-flash-custom-provider-long-model-label-1234567890';
const report = { ...qa.newReport('classic-layout'), console: [] };
const modelTrigger = '.modelsw:not(.effortsw) .modelsw__trigger';
function check(ok, name, details) {
  report.assertions++;
  if (!ok) report.failures.push({ name, ...details });
}
async function screenshot(page, name) {
  await page.screenshot({ path: path.join(output, name), animations: 'disabled' });
  report.screenshots.push(name);
}

async function measure(page) {
  return page.evaluate(() => {
    const visible = el => el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true }) && el.getBoundingClientRect().width > 0;
    const box = el => {
      const { left, right, top, bottom, width, height } = el.getBoundingClientRect();
      return { left, right, top, bottom, width, height };
    };
    const intersects = (a, b) => Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 && Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1;
    const contains = (a, b) => b.left >= a.left - 1 && b.right <= a.right + 1 && b.top >= a.top - 1 && b.bottom <= a.bottom + 1;
    const header = document.querySelector('.app-chrome');
    // With the dock open, modern chrome delegates its grid boxes to the two rows.
    const rows = [...header.querySelectorAll('.modern-chrome__menu-row, .modern-chrome__workspace-row')];
    const headerBox = getComputedStyle(header).display === 'contents'
      ? new DOMRect(0, 0, innerWidth, Math.max(...rows.map(row => box(row).bottom))).toJSON()
      : box(header);
    const buttons = [...header.querySelectorAll('button,summary,.app-chrome__window-control')].filter(visible);
    const controls = buttons.map(el => ({ label: el.getAttribute('aria-label') || el.textContent.trim(), ...box(el) }));
    const headerCollisions = [];
    for (let i = 0; i < controls.length; i++) for (let j = i + 1; j < controls.length; j++) {
      if (intersects(controls[i], controls[j])) headerCollisions.push([controls[i].label, controls[j].label]);
    }
    const headerClipping = buttons.flatMap(el => {
      const range = document.createRange(); range.selectNodeContents(el);
      const text = range.getBoundingClientRect();
      const rail = box(el.closest('.modern-chrome__menu-row, .modern-chrome__workspace-row') || header);
      return !contains(headerBox, box(el)) || !contains(rail, box(el)) || (text.height && (text.top < rail.top - 1 || text.bottom > rail.bottom + 1)) ? [el.textContent.trim() || el.getAttribute('aria-label')] : [];
    });
    const truncatedHeaderLabels = [...header.querySelectorAll('.app-chrome__action span, .app-chrome__command .tabbar__command-text')]
      .filter(visible).filter(el => el.scrollWidth > el.clientWidth + 1).map(el => el.textContent);
    const search = header.querySelector('.app-chrome__command');
    const searchAccessible = search && visible(search) && Boolean(search.getAttribute('aria-label')) &&
      visible(search.querySelector('.tabbar__command-icon'));
    const bar = document.querySelector('.statusbar'), barBox = box(bar);
    const texts = [];
    const walker = document.createTreeWalker(bar, NodeFilter.SHOW_TEXT);
    let source = 0;
    while (walker.nextNode()) {
      source++;
      const node = walker.currentNode, parent = node.parentElement;
      if (!node.textContent.trim() || !visible(parent)) continue;
      const range = document.createRange(); range.selectNode(node);
      for (const rect of range.getClientRects()) {
        let { left, right, top, bottom } = rect;
        for (let el = parent; el; el = el.parentElement) {
          const css = getComputedStyle(el), clip = box(el);
          if (['hidden', 'clip', 'auto', 'scroll'].includes(css.overflowX)) { left = Math.max(left, clip.left); right = Math.min(right, clip.right); }
          if (['hidden', 'clip', 'auto', 'scroll'].includes(css.overflowY)) { top = Math.max(top, clip.top); bottom = Math.min(bottom, clip.bottom); }
        }
        if (right > left && bottom > top) texts.push({ source, text: node.textContent.trim(), left, right, top, bottom });
      }
    }
    for (const el of bar.querySelectorAll('img, svg')) if (visible(el)) texts.push({ source: ++source, text: el.alt || el.getAttribute('class'), ...box(el) });
    const statusCollisions = [];
    for (let i = 0; i < texts.length; i++) for (let j = i + 1; j < texts.length; j++) {
      // An ellipsized text node may return overlapping range fragments.
      if (texts[i].source !== texts[j].source && intersects(texts[i], texts[j])) statusCollisions.push([texts[i].text, texts[j].text]);
    }
    const statusClipping = [...bar.querySelectorAll('.session-rail__main, .session-rail__pill, .session-rail__flags, img')].filter(visible)
      .filter(el => !contains(barBox, box(el)) || el.scrollWidth > el.clientWidth + 1).map(el => el.className);
    const label = [...document.querySelectorAll('.modelsw:not(.effortsw) .modelsw__label')].find(visible);
    return { headerBox, headerClipping, headerCollisions, truncatedHeaderLabels, searchAccessible, headerControls: controls, statusCollisions, statusClipping,
      label: { text: label.textContent, width: label.clientWidth, scrollWidth: label.scrollWidth, overflow: getComputedStyle(label).textOverflow,
        accessibleName: label.closest('button').getAttribute('aria-label') },
      documentOverflow: document.documentElement.scrollWidth - innerWidth,
      baseline: { headerBackground: getComputedStyle(header).backgroundColor, headerFontSize: getComputedStyle(header).fontSize, statusFontSize: getComputedStyle(bar).fontSize },
    };
  });
}

(async () => {
  await fs.mkdir(output, { recursive: true });
  // Concurrent headless Edge instances can stall at the first screenshot on Windows.
  const browser = await qa.chromium.launch({ headless: true, executablePath: qa.executablePath,
    args: process.platform === 'win32' ? ['--disable-gpu'] : [] });
  try {
    for (const style of ['classic', 'modern']) for (const lang of ['zh', 'en']) {
      const { page, context } = await qa.appPage(browser, report, { url, style, language: lang });
      check(await page.evaluate(({ style, lang }) => document.documentElement.dataset.uiStyle === style &&
        document.documentElement.lang.split('-')[0] === lang, { style, lang }), 'Requested chrome and language are active', { style, lang });
      page.on('console', msg => { if (['warning', 'warn', 'error'].includes(msg.type())) report.console.push({ style, lang, type: msg.type(), message: msg.text() }); });
      const trigger = page.locator(modelTrigger).filter({ visible: true });
      const speed = page.locator('.session-rail__pill--speed');
      await speed.waitFor();
      await page.evaluate(async model => {
        const app = window.go.main.App;
        const settings = await app.Settings();
        await app.SaveProvider({ ...settings.providers[0], name: 'ui-fixture', builtIn: false, models: [model], default: model, baseUrl: 'https://ui-fixture.invalid', apiKeyEnv: 'UI_FIXTURE_ONLY', keySet: true });
      }, longModel);
      for (const model of [official, longModel]) {
        await trigger.click();
        await page.locator('.modelsw__menu:not(.effortsw__menu) [role="option"]').filter({ hasText: model }).click();
        await trigger.locator('.modelsw__label').filter({ hasText: model }).waitFor();
        await page.locator('.modelsw__menu').waitFor({ state: 'detached' });
        for (const width of widths) {
          await page.setViewportSize({ width, height: 900 });
          for (const sidebar of [false, true]) for (const workspace of [false, true]) {
            const panels = await qa.panels(page, style, sidebar, workspace);
            await page.mouse.move(width / 2, 200);
            const dimensions = { style, lang, width, sidebar, workspace, model, panels };
            check(width < 1180 ? !panels.left && !panels.right : panels.left === sidebar && panels.right === workspace,
              'Panel fixture follows the compact breakpoint', dimensions);
            const geometry = await measure(page);
            report.cases.push({ ...dimensions, ...geometry });
            check(!geometry.headerClipping.length && !geometry.headerCollisions.length, 'Header controls stay within one rail without overlap', { ...dimensions, clipping: geometry.headerClipping, collisions: geometry.headerCollisions });
            check(!geometry.truncatedHeaderLabels.length, 'Visible header action labels stay readable', { ...dimensions, labels: geometry.truncatedHeaderLabels });
            if (style === 'classic') check(geometry.searchAccessible, 'Classic search keeps its icon and accessible name', dimensions);
            check(!geometry.statusCollisions.length && !geometry.statusClipping.length, 'Status text and logo fit without overlap or clipping', { ...dimensions, clipping: geometry.statusClipping, collisions: geometry.statusCollisions });
            check(geometry.documentOverflow <= 1, 'Document has no horizontal overflow', dimensions);
            check(geometry.label.text === model && geometry.label.accessibleName === model && geometry.label.width >= 60 &&
              geometry.label.overflow === 'ellipsis' && (model !== longModel || geometry.label.scrollWidth > geometry.label.width),
              'Model control keeps its full accessible name and truncates long labels in a usable region', { ...dimensions, label: geometry.label });
            if (sidebar && workspace) {
              await screenshot(page, `${style}-${lang}-${width}-${model === official ? 'official' : 'long'}.png`);
            }
            await speed.click();
            const metrics = page.locator('.session-rail__popover[data-ready="true"][data-state="open"]');
            await metrics.waitFor();
            const details = await metrics.evaluate(el => {
              const b = el.getBoundingClientRect(), values = [...el.querySelectorAll('dl > dd')];
              const model = values[0];
              const label = model.getBoundingClientRect();
              return { count: values.length, model: model.textContent, width: model.clientWidth, scrollWidth: model.scrollWidth,
                readable: label.top >= b.top && label.bottom <= b.bottom && model.scrollHeight <= model.clientHeight + 1,
                inside: b.left >= -1 && b.right <= innerWidth + 1 && b.top >= 0 && b.bottom <= innerHeight + 1 &&
                  el.scrollWidth <= el.clientWidth + 1 && values.every(v => v.checkVisibility() && v.clientHeight > 0) };
            });
            check(details.count === 10 && details.inside, 'All speed metrics fit in the viewport', { ...dimensions, details });
            check(details.model === model && details.readable && details.width >= 60 && details.scrollWidth <= details.width + 1,
              'Status details show the full selected model without clipping', { ...dimensions, details });
            if (sidebar && workspace && model === official && [760, 1024, 1920].includes(width)) {
              await screenshot(page, `${style}-${lang}-${width}-details.png`);
            }
            await page.keyboard.press('Escape');
            await metrics.waitFor({ state: 'hidden' });
          }
        }
      }
      await context.close();
      console.log(`Completed ${style}/${lang}: ${report.cases.length} cases, ${report.failures.length} failures`);
    }
  } finally {
    await browser.close();
    await fs.writeFile(path.join(output, 'results.json'), JSON.stringify(report, null, 2));
  }
  console.log(JSON.stringify({ cases: report.cases.length, assertions: report.assertions, failures: report.failures.length, screenshots: report.screenshots.length, console: report.console.length, pageErrors: report.pageErrors.length, requestFailures: report.requestFailures.length }));
  if (report.failures.length || report.pageErrors.length || report.consoleErrors.length || report.requestFailures.length || report.externalRequests.length) process.exitCode = 1;
})().catch(error => { console.error(error); process.exitCode = 1; });
