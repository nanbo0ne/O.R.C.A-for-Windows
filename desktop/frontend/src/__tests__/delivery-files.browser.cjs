// Only an in-memory bridge records clicks. No native file is opened.
const qa = require('./transcript-layout.browser.cjs');
const fs = require('node:fs/promises');

async function record(mock) {
  window.__deliveries = [];
  window.__deliveryOwner = (await mock.ListTabs()).find(tab => tab.active)?.id;
  for (const name of ['OpenWorkspacePath', 'RevealWorkspacePath', 'OpenPath', 'OpenPathWith', 'RevealPath']) {
    mock[name] = async (...args) => { window.__deliveries.push([name, ...args]); };
  }
}

(async () => {
  const { url, output } = qa.configuration();
  await fs.mkdir(output, { recursive: true });
  const report = qa.newReport('delivery-files');
  const browser = await qa.chromium.launch({ headless: true, executablePath: qa.executablePath });
  try {
    for (const style of ['modern', 'classic']) for (const language of ['zh','en']) {
      const path = 'Example Files/中文 (1) #50%.md';
      const content = '[中文 (1) #50%.md](#orca-file/Example%20Files/%E4%B8%AD%E6%96%87%20%281%29%20%2350%25.md)\n\n' +
        '[parent](#orca-file/%2E%2E/demo.txt) [drive](#orca-file/C%3A/demo.txt) [broken](#orca-file/%AB) [slash](#orca-file/a%2Fb)' +
        '\n\n[ordinary](./docs/test%20case.pdf) [program](sample.exe) [traversal](../other.txt) [root](/tmp/sample.txt) ' +
        '[encoded](%2e%2e/outside.txt) [share](//unknown/hidden.txt) [web](https://example.invalid/safe)';
      const { page, context } = await qa.appPage(browser, report, {
        url, style, language, beforeMount: record,
        history: [{ role:'user', content:'Show the report' }, { role:'assistant', content }]
      });
      try {
        const link = page.locator('.md-file-link:visible').first();
        await link.waitFor({ timeout: 12000 });
        qa.check(report, await page.locator('a[href*="orca-file"]:visible').count() === 1, 'Malformed file links are inert', {style});
        qa.check(report, await link.getAttribute('title') === path, 'Literal name survives Markdown', {style});
        await link.click();
        await link.click({ button:'right' });
        await page.getByText(language==='zh' ? '在文件夹中显示' : 'Show in folder',{exact:true}).last().click({timeout:4000});
        const ordinary = page.locator('.md-file-link:visible').filter({hasText:'ordinary'});
        await ordinary.click();
        await ordinary.click({button:'middle'});
        await page.locator('.md-file-link:visible').filter({hasText:'program'}).click();
        const {calls, owner} = await page.evaluate(() => ({calls:window.__deliveries, owner:window.__deliveryOwner}));
        qa.check(report, !!owner && JSON.stringify(calls) === JSON.stringify([
          ['OpenWorkspacePath',owner,path],['RevealWorkspacePath',owner,path],
          ['OpenWorkspacePath',owner,'docs/test case.pdf'],['OpenWorkspacePath',owner,'sample.exe']
        ]), 'Only tab-bound workspace handlers, including for ordinary links', {style,calls});
        qa.check(report, await page.locator('.md-file-link:visible').count() === 3 &&
          await page.locator('.md a:visible').filter({hasText:/^(traversal|root|encoded|share)$/}).count() === 0,
          'Invalid relative and absolute paths are inert', {style});
        qa.check(report, await page.locator('a[href="https://example.invalid/safe"]:visible').count() === 1,
          'Ordinary web link remains available', {style});
        await qa.panels(page, style, true, true);
        await page.locator('.dock-header .dock-add').click();
        await page.locator('.dock-start__choices button').filter({hasText: language === 'zh' ? '文件' : 'Files'}).first().click();
        const row = page.locator('.workspace-tree__row:visible').filter({hasText:'README.md'}).first();
        await row.click({button:'right'});
        await page.getByText(language === 'zh' ? '在文件管理器中显示' : 'Show in file manager', {exact:true}).last().click();
        const reveal = await page.evaluate(() => window.__deliveries.slice(-1)[0]);
        qa.check(report, JSON.stringify(reveal) === JSON.stringify(['RevealWorkspacePath', owner, 'README.md']),
          'File tree reveal uses the active conversation', {style, language, reveal});
        report.cases.push({style,language,calls});
      } finally { await context.close(); }
    }
  } finally { await browser.close(); }
  await qa.finish(report,output,'report.json');
})().catch(error => { console.error(error); process.exitCode = 1; });
