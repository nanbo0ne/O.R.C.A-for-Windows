// Standalone: no app entry point, Wails bindings, account service or dev server.
const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');
const { build } = require('esbuild');
const src = path.resolve(__dirname, '..');

const cases = [
  // 1860 x 1080 physical pixels at 150% scaling.
  { width: 1240, height: 720, scale: 1.5, style: 'modern', workspace: true, theme: 'light' },
  { width: 1240, height: 720, scale: 1.5, style: 'modern', workspace: true, theme: 'dark', emailOnly: true },
  { width: 1280, height: 720, scale: 1, style: 'classic', theme: 'light', sidebar: 360, browser: true },
  { width: 760, height: 540, scale: 1.5, style: 'classic', theme: 'dark', browser: true },
  { width: 1240, height: 720, scale: 1.5, style: 'classic', theme: 'dark', themedTabs: true },
  { width: 960, height: 540, scale: 2, style: 'modern', theme: 'light', noModels: true },
  { width: 360, height: 280, scale: 2, style: 'modern', theme: 'dark', emailOnly: true },
  { width: 320, height: 280, scale: 1, style: 'classic', theme: 'light', failed: true },
];

async function fixture() {
  const css = (await Promise.all(['styles.css', 'workspace.css'].map(f => fs.readFile(path.join(src, f), 'utf8')))).join('\n');
  const bundle = await build({
    stdin: { resolveDir: src, loader: 'tsx', contents: `
      import {createRoot} from 'react-dom/client';
      import {AppChrome} from './components/AppChrome';
      const {style, theme, workspace, themedTabs, sidebar = 264} = window.sample;
      const root = document.documentElement;
      Object.assign(root.dataset, {uiStyle: style, theme});
      if (style === 'modern' || themedTabs) root.dataset.themeStyle = 'slate';
      // The current shells pin light colors. Also exercise a dark host palette.
      if (theme === 'dark') root.style.cssText = '--bg:#090a0c;--bg-soft:#111319;--fg:#f4f5f7;--fg-dim:#c0c4cc;--fg-faint:#aab0ba';
      window.resizeStarts = 0;
      window.chromeClicks = [];
      createRoot(document.getElementById('root')).render(
        <div className="app app--windows">
          <div className={workspace ? 'layout layout--workspace-open' : 'layout'} style={{'--sidebar-expanded-width': sidebar + 'px'}}>
            <AppChrome uiStyle={style} platform="windows" statusLights={[]} workspacePanelRenderable={workspace}
              browserAvailable={window.sample.browser} browserActivity="background"
              onOpenPalette={() => window.chromeClicks.push('search')} onOpenBrowser={() => window.chromeClicks.push('browser')} />
            <button className="sidebar-resizer" role="separator" onPointerDown={() => window.resizeStarts++} />
          </div>
        </div>);
    ` },
    bundle: true, write: false, jsx: 'automatic', tsconfigRaw: {}, define: { 'process.env.NODE_ENV': '"production"' },
    plugins: [{ name: 'synthetic-account', setup(builder) {
      const mocks = /^\.\.\/lib\/(bridge|i18n|whaleCatalogSync|betaBridge|browserTask)$|^\.\/Tooltip$|^\.\.\/\.\.\/wailsjs\/runtime\/runtime$/;
      builder.onResolve({ filter: mocks }, ({ path }) => ({ path, namespace: 'mock' }));
      builder.onLoad({ filter: /.*/, namespace: 'mock' }, () => ({ contents: `
        export const useT = () => key => key.startsWith('account.') ? key : 'Menu';
        export const UNKNOWN_ACCOUNT_SUMMARY = {};
        export const Tooltip = ({children}) => children;
        export const browserTaskLabel = () => '';
        export const Quit = () => {}, WindowMinimise = () => {}, WindowToggleMaximise = () => {};
        export const syncWhaleCatalog = async () => {};
        export const resetWhaleCatalogSync = () => {};
        export const app = {
          WhaleStackStatus: async () => ({
            signedIn: !window.sample.failed,
            name: window.sample.emailOnly ? '' : 'LongName'.repeat(18),
            email: 'migrated.' + 'ab'.repeat(64) + '@accounts.invalid',
            models: window.sample.noModels ? [] : Array.from({length: 8}, (_, i) => 'model'.repeat(20) + i)
          }),
          WhaleStackStartSignIn: async () => { throw new Error('failure'.repeat(80)); },
        };
      ` }));
    } }],
  });
  return { css, script: bundle.outputFiles[0].text };
}

async function check(page, sample) {
  await page.waitForSelector(sample.failed ? '.account-capsule' : '.account-capsule.is-signed-in');
  if (sample.browser) {
    // The native Windows frame has no preview controls to offset the globe.
    const search = page.locator('.app-chrome__command');
    const browser = page.locator('.app-chrome__browser-toggle');
    const a = await search.boundingBox(), b = await browser.boundingBox();
    assert.ok(a.x + a.width <= b.x, 'native search and background browser do not overlap');
    await search.click();
    await browser.click();
    assert.deepEqual(await page.evaluate(() => window.chromeClicks), ['search', 'browser']);
  }
  await page.click('.account-capsule');
  await page.waitForSelector(sample.failed ? '.account-popover__error' : '.account-popover__name');
  const metrics = await page.evaluate(() => {
    const menu = document.querySelector('.account-popover');
    const bounds = menu.getBoundingClientRect();
    const clipped = [...menu.querySelectorAll('.account-popover__name, .account-popover__email, .account-popover__chip')];
    const trigger = document.querySelector('.account-capsule').getBoundingClientRect();
    return {
      inside: bounds.top >= trigger.bottom && bounds.left >= 0 && bounds.right <= innerWidth &&
        bounds.bottom <= innerHeight && menu.scrollWidth <= menu.clientWidth,
      dark: getComputedStyle(menu).backgroundColor === 'rgb(9, 10, 12)' && getComputedStyle(menu).color === 'rgb(244, 245, 247)',
      truncated: clipped.filter(el => el.scrollWidth > el.clientWidth && el.title === el.textContent &&
        getComputedStyle(el).textOverflow === 'ellipsis' && getComputedStyle(el).overflow === 'hidden').length,
      scrollable: menu.scrollHeight > menu.clientHeight && getComputedStyle(menu).overflowY === 'auto',
    };
  });
  assert.ok(metrics.inside, 'account content stays within the menu and viewport');
  if (sample.theme === 'dark') assert.ok(metrics.dark, 'dark surface and text colors follow the host');
  if (!sample.failed) {
    const expected = (sample.emailOnly ? 1 : 2) + (sample.noModels ? 0 : 8);
    assert.equal(metrics.truncated, expected, 'identity and long models retain full text');
  }
  if (sample.height < 300) {
    assert.ok(metrics.scrollable, 'short windows keep all actions reachable');
    assert.ok(await page.evaluate(() => {
      const last = [...document.querySelectorAll('.account-popover button')].at(-1);
      last.scrollIntoView({ block: 'nearest' });
      const b = last.getBoundingClientRect();
      return last.contains(document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2));
    }), 'last action is clickable after scrolling');
  }

  if (sample.width > 820) {
    const point = await page.evaluate(() => {
      const separator = document.querySelector('.sidebar-resizer');
      const bar = separator.getBoundingClientRect();
      const buttons = [...document.querySelectorAll('.account-popover__secondary')];
      const x = bar.left + bar.width / 2;
      const hits = buttons.map(button => {
        const b = button.getBoundingClientRect();
        const y = b.top + b.height / 2;
        return x > b.left && x < b.right && y > bar.top && y < bar.bottom && button.contains(document.elementFromPoint(x, y));
      });
      const last = buttons.at(-1).getBoundingClientRect();
      const y = last.top + last.height / 2;
      const outside = document.elementFromPoint(x, bar.bottom - 5) === separator;
      const overlay = document.createElement('div');
      overlay.style.cssText = 'position:fixed;inset:0;z-index:var(--z-drawer-backdrop)';
      document.body.append(overlay);
      const covered = document.elementFromPoint(x, y) === overlay;
      overlay.remove();
      return { x, y, hits, outside, covered };
    });
    assert.deepEqual(point.hits, [true, true, true], 'all three buttons win hit testing over the separator');
    assert.ok(point.outside, 'the exposed separator remains draggable');
    assert.ok(point.covered, 'the menu stays below drawer backdrops');
    await page.mouse.click(point.x, point.y);
    await page.waitForSelector('.account-popover__row');
    assert.equal(await page.evaluate(() => window.resizeStarts), 0, 'click opens confirmation without starting a drag');
    await page.keyboard.press('Escape');
    await page.waitForSelector('.account-popover', { state: 'detached' });
    await page.mouse.click(point.x, point.y);
    assert.equal(await page.evaluate(() => window.resizeStarts), 1, 'same point starts resizing once dismissed');
  }
}

async function main() {
  const { chromium } = require('playwright');
  const { css, script } = await fixture();
  const browser = await chromium.launch({ headless: true, executablePath: process.env.ORCA_BROWSER_EXECUTABLE ||
    (process.platform === 'win32' ? 'C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe' : undefined) });
  try {
    for (const sample of cases) {
      const { width, height, scale } = sample;
      const page = await browser.newPage({ viewport: { width, height }, deviceScaleFactor: scale });
      await page.route('**/*', route => route.abort());
      await page.setContent('<!doctype html><div id="root"></div>');
      await page.addStyleTag({ content: css });
      await page.evaluate(data => { window.sample = data; }, sample);
      await page.addScriptTag({ content: script });
      await check(page, sample);
      await page.close();
    }
    console.log('account-popover:', cases.length, 'synthetic cases passed');
  } finally {
    await browser.close();
  }
}

module.exports = { cases, fixture, check };
if (require.main === module) main().catch(error => { console.error(error); process.exitCode = 1; });
