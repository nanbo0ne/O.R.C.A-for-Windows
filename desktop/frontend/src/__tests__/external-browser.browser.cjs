// Run from desktop/frontend with the same Playwright setup as browser-panel.browser.cjs.
// Keep the bundle in memory: no dev server, dist writes or real browser hand-offs.
const assert = require('node:assert/strict');
const { chromium, executablePath } = require('./transcript-layout.browser.cjs');

(async () => {
  const { build } = await import('vite');
  const { output } = await build({
    configFile: false, publicDir: false, logLevel: 'error',
    build: { write: false, target: 'es2021', minify: false },
    plugins: [{
      name: 'synthetic-browser-capability',
      transform(code, id) {
        if (id.endsWith('/src/lib/bridge.ts')) return code + '\nwindow.mockApp = getMock;';
        if (id.endsWith('/src/main.tsx')) return `
          const mock = window.mockApp();
          mock.BrowserAvailable = async () => window.nativeAvailable;
          const settings = mock.Settings.bind(mock);
          mock.Settings = async () => ({...await settings(), desktopLanguage: window.testLanguage});
        ` + code;
      },
    }],
  });
  const assets = new Map(output.map(asset => ['/' + asset.fileName, asset]));
  const origin = 'https://orca.test';
  const browser = await chromium.launch({ headless: true, executablePath });
  try {
    for (const [platform, style, language, width, native] of [
      ['darwin', 'classic', 'zh', 1024, false], ['linux', 'modern', 'en', 1366, false],
      ['linux', 'classic', 'en', 1280, false], ['darwin', 'modern', 'zh', 760, false],
      ['windows', 'classic', 'en', 1024, false], ['windows', 'modern', 'zh', 1366, true],
      ['darwin', 'classic', 'en', 1280, true],
    ]) {
      const page = await browser.newPage({ viewport: { width, height: 900 } });
      page.setDefaultTimeout(5000);
      const errors = [];
      page.on('pageerror', e => errors.push(e.message));
      await page.route('**/*', route => {
        const url = new URL(route.request().url());
        if (url.origin !== origin) { errors.push('unexpected external request'); return route.abort(); }
        const asset = assets.get(url.pathname);
        if (!asset) return route.abort();
        const contentType = asset.type === 'chunk' ? 'text/javascript' : url.pathname.endsWith('.css') ? 'text/css' :
          url.pathname.endsWith('.html') ? 'text/html' : 'application/octet-stream';
        return route.fulfill({ contentType, body: asset.type === 'chunk' ? asset.code : asset.source });
      });
      await page.addInitScript(({ style, language, native }) => {
        localStorage.setItem('orca-ui-style', style);
        window.testLanguage = language;
        window.nativeAvailable = native;
        window.opened = [];
        window.open = (...args) => window.opened.push(args);
      }, { style, language, native });
      await page.goto(origin + '/index.html?mock=demo&platform=' + platform);
      await page.locator('.startup-splash').waitFor({ state: 'detached' });
      await page.locator('.app--' + platform + ' .app-chrome').waitFor();
      const label = language === 'zh' ? '在系统浏览器中打开' : 'Open in system browser';
      const entry = page.locator('.app-chrome').getByRole('button', { name: label, exact: true });
      const opened = () => page.evaluate(() => window.opened);
      assert.deepEqual(await opened(), []);
      if (native || platform === 'windows') {
        assert.equal(await entry.count(), 0);
        const embedded = page.locator('.app-chrome [data-browser-state]');
        if (native) { await embedded.click(); await page.locator('.browser-panel').waitFor(); }
        else assert.equal(await embedded.count(), 0);
      } else {
        await entry.click();
        const input = page.locator('#external-browser-url');
        const open = page.locator('.dock-start').getByRole('button', { name: label, exact: true });
        assert.equal(await input.inputValue(), '');
        await input.fill('http://127.0.0.1:8000/');
        await open.click();
        await page.locator('.dock-error[role=alert]').waitFor();
        await input.fill('https://example.com/path?x=1#link');
        await input.press('Enter');
        assert.deepEqual(await opened(), []);
        if (platform === 'darwin') await page.evaluate(() => {
          window.runtime = { BrowserOpenURL: url => window.opened.push([url]) };
        });
        await open.click();
        assert.deepEqual(await opened(), [['https://example.com/path?x=1#link',
          ...platform === 'darwin' ? [] : ['_blank', 'noopener,noreferrer']]]);
        assert.equal(await input.inputValue(), '');
        assert.equal(await page.locator('.browser-panel').count(), 0);
      }
      assert.deepEqual(errors, []);
      console.log('PASS', platform, style, language, width, { native });
      await page.close();
    }
  } finally { await browser.close(); }
})().catch(error => { console.error(error); process.exitCode = 1; });
