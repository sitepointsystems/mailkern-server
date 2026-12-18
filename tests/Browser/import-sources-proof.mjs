// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Real-browser proof of "Import sources" (work item #1095; tests/Browser/README.md): headless Chrome at 1440 and 375 px
// wide, with Microsoft as the scripted fake (router.php). An owner's way through the page: nothing set yet; an ID that is
// not one refused under its field; a test without the tenant ID, and one with an unknown app, each naming its cause;
// a test that works; the save with its toast; and taking the app away again. Every page fits its width, and no browser
// dialog is used. Screenshots and a JSON report go to the out dir. Exits 1 when a check fails.
//
//   node import-sources-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

// The one app the fake knows (router.php).
const APP = '11111111-2222-3333-4444-555555555555';
const DIRECTORY = 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee';

const viewports = { w1440: { width: 1440, height: 900 }, w375: { width: 375, height: 812, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
const dialogs = [];
try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const context = await browser.createBrowserContext();
    const page = await context.newPage();
    await page.setViewport(viewport);
    await page.setCookie({ name: 'mk_session', value: seed.token, url: base });
    page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
    const shot = (name) => page.screenshot({ path: `${outDir}/import-sources-${name}-${vp}.png`, fullPage: true });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth);
    const text = (selector) => page.$eval(selector, (el) => el.textContent.replace(/\s+/g, ' ').trim()).catch(() => '');
    const attr = (selector, name) => page.$eval(selector, (el, n) => el.getAttribute(n), name).catch(() => null);
    const value = (name) => page.$eval(`input[name="${name}"]`, (i) => i.value);
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    const fill = async (clientId, tenant) => {
      for (const [name, v] of [['client_id', clientId], ['tenant', tenant]]) {
        await page.$eval(`input[name="${name}"]`, (i) => { i.value = ''; });
        if (v !== '') await page.type(`input[name="${name}"]`, v);
      }
    };

    await page.goto(`${base}/tenants/${seed.tenant}/import-sources`, { waitUntil: 'networkidle0' });
    check(`${vp}: the page opens`, (await text('h1')) === 'Import sources', {});
    check(`${vp}: the section is marked`, (await text('[data-tenant-tabs] a[aria-current="page"]')) === 'Import sources', {});
    check(`${vp}: nothing set: the mail server's app`, (await attr('[data-m365-from]', 'data-m365-from')) === 'installation', {});
    check(`${vp}: the start fits`, await fits(), {});
    await shot('1-start');

    await fill('my app', DIRECTORY);
    await submit('[data-save]');
    check(`${vp}: an ID that is not one is refused under its field`, (await text('[data-error-for="client_id"]')).includes('Application (client) ID'), {});
    check(`${vp}: what was typed stays`, (await value('client_id')) === 'my app' && (await value('tenant')) === DIRECTORY, {});
    check(`${vp}: the refused form fits`, await fits(), {});
    await shot('2-refused');

    await fill(APP, '');
    await submit('[data-test]');
    check(`${vp}: a test without the tenant ID says it is needed`, (await attr('[data-m365-test]', 'data-m365-test')) === 'tenant_needed' && (await text('[data-test-message]')).includes('Fill in the Directory (tenant) ID'), {});
    check(`${vp}: with Microsoft's own error`, (await text('[data-test-microsoft]')).includes('AADSTS50059'), {});
    check(`${vp}: the tested ID stays, unsaved`, (await value('client_id')) === APP && (await attr('[data-m365-from]', 'data-m365-from')) === 'installation', {});
    check(`${vp}: the failed test fits`, await fits(), {});
    await shot('3-tenant-needed');

    await fill('99999999-2222-3333-4444-555555555555', DIRECTORY);
    await submit('[data-test]');
    check(`${vp}: an unknown app is said as such`, (await attr('[data-m365-test]', 'data-m365-test')) === 'app_not_found', {});
    await shot('4-app-not-found');

    await fill(APP, DIRECTORY);
    await submit('[data-test]');
    check(`${vp}: the app works`, (await attr('[data-m365-test]', 'data-m365-test')) === 'ok', {});
    check(`${vp}: the good test fits`, await fits(), {});
    await shot('5-works');

    await submit('[data-save]');
    check(`${vp}: saved, with its toast`, (await attr('[data-m365-from]', 'data-m365-from')) === 'tenant' && (await text('[data-toast="ok"] span')).startsWith('Microsoft 365 app saved'), {});
    check(`${vp}: the saved page fits`, await fits(), {});
    await shot('6-saved');

    // Taken away again, so the next width starts from nothing too.
    await submit('[data-clear]');
    check(`${vp}: taken away`, (await attr('[data-m365-from]', 'data-m365-from')) === 'installation' && (await value('client_id')) === '', {});

    await context.close();
  }
  check('no browser dialog was used', dialogs.length === 0, { dialogs });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-import-sources.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
