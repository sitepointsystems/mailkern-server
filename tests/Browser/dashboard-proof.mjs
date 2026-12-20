// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only
//
// Real-browser proof of the tenant dashboard (work item #738, tests/Browser/README.md): headless Chrome at 1440, 768
// and 390 wide. The owner of a busy tenant sees sending against the limit with 14 bars, the shares, health with
// "Check now", mailboxes with the paused ones, quarantine, the last traces and audit entries; "Check now" opens the
// section's own dialog inside the window, Escape closes it and the focus comes back; the page in dark. A viewer
// reads the same page without "Check now" (quarantine and traces included since #873). The owner of an empty tenant gets the Get started
// checklist. No page scrolls sideways and no browser dialog appears. Screenshots and a JSON report go to the out dir.
//
//   node dashboard-proof.mjs <base url> <seed.json> <out dir>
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
const shot = (page, name, fullPage = false) => page.screenshot({ path: `${outDir}/dashboard-${name}.png`, fullPage });
const settle = () => new Promise((resolve) => { setTimeout(resolve, 400); });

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
    path: () => new URL(page.url()).pathname,
    fits: () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
    texts: (selector) => page.$$eval(selector, (els) => els.map((e) => e.textContent.replace(/\s+/g, ' ').trim())),
    count: (selector) => page.$$eval(selector, (els) => els.length),
    click: (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]),
  };
};

try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    // 1. The owner of the busy tenant.
    const owner = await tab(viewport, seed.sessions.owner);
    await owner.go('/');
    check(`${vp}: the owner lands on the tenant dashboard`, owner.path() === `/tenants/${seed.tenant}`, { path: owner.path() });
    const tiles = await owner.page.$$eval('[data-dashboard="tenant"] > [data-tile], [data-tile-stack] > [data-tile]', (els) => els.map((e) => e.getAttribute('data-tile')));
    check(`${vp}: every tile is there, no Get started`, JSON.stringify(tiles) === JSON.stringify(['sending', 'health', 'mailboxes', 'quarantine', 'traces', 'audit']), { tiles });
    check(`${vp}: 14 bars`, (await owner.count('[data-sparkline] rect')) === 14, {});
    const bars = await owner.page.$$eval('[data-sparkline] rect', (els) => els.map((e) => e.getBoundingClientRect().height));
    check(`${vp}: the bars are drawn, the busiest the tallest`, Math.max(...bars) > 30 && bars.filter((h) => h > 0).length === 11, { bars });
    check(`${vp}: the shares`, (await owner.count('[data-share]')) === 4, {});
    check(`${vp}: health names what needs a look`, (await owner.texts('[data-health-summary]'))[0].includes('need'), { t: await owner.texts('[data-health-summary]') });
    check(`${vp}: four mailboxes, one paused, one paused for sending`, (await owner.texts('[data-mailbox-count]'))[0] === '4' && (await owner.count('[data-mailboxes-paused="1"]')) === 1 && (await owner.count('[data-mailboxes-sending-paused="1"]')) === 1, {});
    check(`${vp}: one message in quarantine`, (await owner.texts('[data-quarantine-count]'))[0] === '1', {});
    check(`${vp}: three recent traces with their outcome in words`, JSON.stringify(await owner.texts('[data-recent-traces] [data-outcome]')) === JSON.stringify(['Rejected', 'Quarantined', 'Accepted']), { t: await owner.texts('[data-recent-traces] [data-outcome]') });
    check(`${vp}: recent audit entries`, (await owner.count('[data-recent-audit] li')) > 0, {});
    check(`${vp}: the owner's dashboard fits`, await owner.fits(), {});
    await shot(owner.page, `01-owner-${vp}`, true);

    // Check now: the section's own dialog, inside the window; Escape closes it and the focus comes back.
    const checks = await owner.count('[data-check-now]');
    check(`${vp}: Check now is offered`, checks > 0, { checks });
    await owner.page.focus('[data-check-now]');
    await owner.page.keyboard.press('Enter');
    await owner.page.waitForSelector('#modal-root [data-modal]');
    await settle();
    const box = await owner.page.$eval('#modal-root .modal-panel', (m) => { const r = m.getBoundingClientRect(); return { top: r.top, bottom: r.bottom, left: r.left, right: r.right, w: innerWidth, h: innerHeight }; });
    check(`${vp}: the Check now dialog is inside the window`, box.top >= 0 && box.bottom <= box.h && box.left >= 0 && box.right <= box.w, box);
    await shot(owner.page, `02-check-now-${vp}`);
    await owner.page.keyboard.press('Escape');
    await settle();
    check(`${vp}: Escape closes the dialog`, (await owner.page.$('#modal-root [data-modal]')) === null, {});
    check(`${vp}: the focus is back on Check now`, await owner.page.evaluate(() => !!document.activeElement && document.activeElement.hasAttribute('data-check-now')), {});

    // Dark.
    await owner.page.click('[data-account-button]');
    await owner.page.waitForSelector('#account-menu:not([hidden])');
    await owner.click('#account-menu button[value="dark"]');
    check(`${vp}: the dashboard in dark`, (await owner.page.$eval('html', (h) => h.getAttribute('data-theme'))) === 'dark', {});
    await shot(owner.page, `03-owner-dark-${vp}`, true);
    await owner.page.click('[data-account-button]');
    await owner.page.waitForSelector('#account-menu:not([hidden])');
    await owner.click('#account-menu button[value="system"]');
    await owner.context.close();

    // 2. The viewer: the same page, read-only.
    const viewer = await tab(viewport, seed.sessions.viewer);
    await viewer.go('/');
    check(`${vp}: the viewer lands on the dashboard`, viewer.path() === `/tenants/${seed.tenant}`, { path: viewer.path() });
    check(`${vp}: the viewer has no Check now`, (await viewer.count('[data-check-now]')) === 0, {});
    check(`${vp}: the viewer reads quarantine and traces too (#873)`, (await viewer.count('[data-tile="quarantine"], [data-tile="traces"]')) === 2, {});
    check(`${vp}: the viewer's dashboard fits`, await viewer.fits(), {});
    await shot(viewer.page, `04-viewer-${vp}`, true);
    await viewer.context.close();

    // 3. The owner of the empty tenant: Get started.
    const empty = await tab(viewport, seed.sessions.empty_owner);
    await empty.go('/');
    check(`${vp}: the empty tenant's owner lands on its dashboard`, empty.path() === `/tenants/${seed.empty}`, { path: empty.path() });
    check(`${vp}: Get started with three steps to do`, JSON.stringify(await empty.page.$$eval('[data-start-step]', (els) => els.map((e) => e.getAttribute('data-done')))) === JSON.stringify(['no', 'no', 'no']), {});
    check(`${vp}: the empty dashboard fits`, await empty.fits(), {});
    await shot(empty.page, `05-empty-${vp}`, true);
    await empty.click('[data-start-step="mail_domain"] a');
    check(`${vp}: a step opens its section`, empty.path() === `/tenants/${seed.empty}/mail-domains`, { path: empty.path() });
    await empty.context.close();
  }
  check('no browser dialog appeared', dialogs.length === 0, { dialogs });
} catch (error) {
  check('the proof ran to the end', false, { error: String(error && error.stack ? error.stack : error) });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-dashboard.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
