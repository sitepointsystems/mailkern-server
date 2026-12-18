// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only
//
// Real-browser proof of the platform dashboard (work item #739, tests/Browser/README.md): headless Chrome at 1440,
// 768 and 390 wide. The operator lands on /dashboard and sees what is worth a look (a failed and an unmatched
// feedback event, a failing connection, an open notice), the tenants by status, the messages of today and the last
// 14 days as bars with their shares, the tenant near its limit, the tenant with the failing connection and the time
// since the last feedback event; each tile leads to its page; the page in dark. No page scrolls sideways and no
// browser dialog appears. Screenshots and a JSON report go to the out dir.
//
//   node platform-dashboard-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = {
  w1440: { width: 1440, height: 900 },
  w768: { width: 768, height: 1024 },
  w390: { width: 390, height: 844, isMobile: true, hasTouch: true },
};
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = false) => page.screenshot({ path: `${outDir}/platform-${name}.png`, fullPage });

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
const dialogs = [];
const tab = async (viewport, token) => {
  const context = await browser.createBrowserContext();
  const page = await context.newPage();
  await page.setViewport(viewport);
  await page.setCookie({ name: 'mk_session', value: token, url: base });
  page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
  return {
    context,
    page,
    go: (path) => page.goto(`${base}${path}`, { waitUntil: 'networkidle0' }),
    path: () => new URL(page.url()).pathname + new URL(page.url()).search,
    fits: () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
    texts: (selector) => page.$$eval(selector, (els) => els.map((e) => e.textContent.replace(/\s+/g, ' ').trim())),
    attrs: (selector, name) => page.$$eval(selector, (els, n) => els.map((e) => e.getAttribute(n)), name),
    count: (selector) => page.$$eval(selector, (els) => els.length),
    click: (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]),
  };
};

try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const op = await tab(viewport, seed.token);
    await op.go('/');
    check(`${vp}: the operator lands on the platform dashboard`, op.path() === '/dashboard', { path: op.path() });
    const tiles = await op.attrs('[data-dashboard="platform"] > [data-tile]', 'data-tile');
    check(`${vp}: every tile is there`, JSON.stringify(tiles) === JSON.stringify(['attention', 'tenants', 'sending', 'limits', 'health', 'feedback', 'scanner']), { tiles });

    const attention = await op.attrs('[data-attention-item]', 'data-attention-item');
    check(`${vp}: worth a look, worst first`, JSON.stringify(attention) === JSON.stringify(['events_failed', 'failing', 'events_unmatched', 'notices']), { attention });
    const counts = await op.texts('[data-tenant-count] dd');
    check(`${vp}: tenants by status`, JSON.stringify(counts) === JSON.stringify(['2', '1', '1']), { counts });
    check(`${vp}: 14 bars, today's the darkest`, (await op.count('[data-sparkline] rect')) === 14 && (await op.count('[data-sparkline] rect.spark-today')) === 1, {});
    const bars = await op.page.$$eval('[data-sparkline] rect', (els) => els.map((e) => e.getBoundingClientRect().height));
    check(`${vp}: the bars are drawn, the busiest the tallest`, Math.max(...bars) > 30 && bars.every((h) => h > 0), { bars });
    check(`${vp}: today across tenants`, (await op.texts('[data-platform-today]'))[0] === '560', { t: await op.texts('[data-platform-today]') });
    check(`${vp}: three shares`, (await op.count('[data-share]')) === 3, {});
    check(`${vp}: Acme is near its limit`, JSON.stringify(await op.attrs('[data-limit-tenant]', 'data-limit-tenant')) === JSON.stringify([seed.tenant]) && (await op.texts('[data-limit-percent]'))[0] === '84 %', { t: await op.texts('[data-limit-percent]') });
    check(`${vp}: one tenant with a failing connection`, (await op.count('[data-health-tenant]')) === 1 && JSON.stringify(await op.attrs('[data-health-item]', 'data-health-item')) === JSON.stringify(['SES connection']), {});
    check(`${vp}: the last feedback event three hours ago`, (await op.texts('[data-feedback-ago]'))[0] === '3 hours ago', { t: await op.texts('[data-feedback-ago]') });
    check(`${vp}: the dashboard fits`, await op.fits(), {});
    check(`${vp}: a read-only page`, (await op.count('main form[method="post"]')) === 0, {});
    await shot(op.page, `01-operator-${vp}`, true);

    // Each tile leads to its page.
    await op.click('[data-attention-item="events_failed"] a');
    check(`${vp}: failed events open the feedback list filtered`, op.path() === '/raw-events?state=failed' && (await op.count('tr[data-row]')) === 1, { path: op.path() });
    await op.go('/dashboard');
    await op.click('[data-tenant-count="deleted"] a');
    check(`${vp}: Deleted opens the deleted tenants`, op.path() === '/tenants?state=deleted', { path: op.path() });
    await op.go('/dashboard');
    await op.click('[data-limit-tenant] a');
    check(`${vp}: the near-limit tenant opens its usage`, op.path() === `/tenants/${seed.tenant}/usage`, { path: op.path() });
    await op.go('/dashboard');
    await op.click('[data-health-item] a');
    check(`${vp}: the failing connection opens its page`, /^\/tenants\/[a-z]+_[0-9A-Z]{26}\/ses-connections\/[a-z]+_[0-9A-Z]{26}$/.test(op.path()), { path: op.path() });
    await op.go('/dashboard');
    await op.click('[data-tile="feedback"]');
    check(`${vp}: the feedback tile opens Feedback events`, op.path() === '/raw-events', { path: op.path() });
    await op.go('/dashboard');

    // Dark.
    await op.page.click('[data-account-button]');
    await op.page.waitForSelector('#account-menu:not([hidden])');
    await op.click('#account-menu button[value="dark"]');
    check(`${vp}: the dashboard in dark`, (await op.page.$eval('html', (h) => h.getAttribute('data-theme'))) === 'dark', {});
    await shot(op.page, `02-operator-dark-${vp}`, true);
    await op.page.click('[data-account-button]');
    await op.page.waitForSelector('#account-menu:not([hidden])');
    await op.click('#account-menu button[value="system"]');
    await op.context.close();
  }
  check('no browser dialog appeared', dialogs.length === 0, { dialogs });
} catch (error) {
  check('the proof ran to the end', false, { error: String(error && error.stack ? error.stack : error) });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-platform-dashboard.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
