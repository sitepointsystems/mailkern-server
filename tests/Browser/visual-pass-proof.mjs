// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only
//
// Real-browser proof of the visual pass (work item #740, tests/Browser/README.md): headless Chrome at 1440, 768 and
// 390 wide over the shared components and the page templates. The type scale, the cards, the table rows and the
// badges' status dots are drawn as the stylesheet says; empty lists carry their next action; no page scrolls
// sideways; a dialog moves in, and does not for "reduce motion"; dark keeps the same pages readable; on a wide screen
// the sidebar folds away from the header's button, says so in aria-expanded and its name, and stays folded across
// pages from the mk_nav cookie, while a phone keeps its sheet. No browser dialog appears. Screenshots and a JSON
// report go to the out dir.
//
//   node visual-pass-proof.mjs <base url> <seed.json> <out dir>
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
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/visual-${name}.png`, fullPage });
const settle = () => new Promise((resolve) => { setTimeout(resolve, 400); });

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
const dialogs = [];
const tab = async (viewport, token, dark = false) => {
  const context = await browser.createBrowserContext();
  const page = await context.newPage();
  await page.setViewport(viewport);
  await page.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: dark ? 'dark' : 'light' }]);
  await page.setCookie({ name: 'mk_session', value: token, url: base });
  page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
  return {
    context,
    page,
    go: (path) => page.goto(`${base}${path}`, { waitUntil: 'networkidle0' }),
    fits: () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
    texts: (selector) => page.$$eval(selector, (els) => els.map((e) => e.textContent.replace(/\s+/g, ' ').trim())),
    count: (selector) => page.$$eval(selector, (els) => els.length),
    style: (selector, prop, pseudo = null) => page.$eval(selector, (el, p, ps) => getComputedStyle(el, ps).getPropertyValue(p), prop, pseudo).catch(() => null),
  };
};
const acme = `/tenants/${seed.tenant}`;
const initech = `/tenants/${seed.empty}`;

try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const phone = viewport.width < 768;

    // 1. The operator: the platform pages, a full list and an empty search with its way back.
    const op = await tab(viewport, seed.token);
    await op.go('/tenants');
    check(`${vp}: the page title is on the type scale`, (await op.style('main h1', 'font-size')) === (phone ? '22px' : '26px'), { size: await op.style('main h1', 'font-size') });
    check(`${vp}: a card has the rounder corner`, (await op.style('main .card', 'border-top-left-radius')) === '12px', { r: await op.style('main .card', 'border-top-left-radius') });
    const cell = await op.style('main .table td', 'padding-top');
    check(`${vp}: table rows breathe`, parseFloat(cell) >= 14, { cell });
    check(`${vp}: a status badge carries its dot`, (await op.style('main [data-badge]', 'content', '::before')) === '""', {});
    check(`${vp}: the tenants list fits`, await op.fits(), {});
    await shot(op.page, `01-tenants-${vp}`);
    await op.go('/tenants?q=nothing-is-called-this');
    check(`${vp}: an empty search offers to clear it`, JSON.stringify(await op.texts('[data-empty] [data-empty-action]')) === JSON.stringify(['Clear the search']), { t: await op.texts('[data-empty] a') });
    await shot(op.page, `02-tenants-no-match-${vp}`);
    await op.go('/dashboard');
    check(`${vp}: the platform dashboard fits`, await op.fits(), {});
    await shot(op.page, `03-platform-dashboard-${vp}`);
    await op.context.close();

    // 2. The busy tenant's owner: tables with status badges, a dialog with and without motion, the account menu.
    const owner = await tab(viewport, seed.sessions.owner);
    for (const [name, path] of [['dashboard', acme], ['mail-traces', `${acme}/mail-traces`], ['mailboxes', `${acme}/mailboxes`], ['members', `${acme}/members`], ['sessions', '/profile/sessions'], ['profile', '/profile']]) {
      await owner.go(path);
      check(`${vp}: ${name} fits`, await owner.fits(), {});
      await shot(owner.page, `10-owner-${name}-${vp}`);
    }
    await owner.go(acme);
    await owner.page.focus('[data-check-now]');
    await owner.page.keyboard.press('Enter');
    await owner.page.waitForSelector('#modal-root [data-modal]');
    check(`${vp}: a dialog moves in`, (await owner.style('#modal-root .modal-panel', 'animation-name')) === 'dialog-in', { a: await owner.style('#modal-root .modal-panel', 'animation-name') });
    await settle();
    await shot(owner.page, `11-owner-dialog-${vp}`, false);
    await owner.page.keyboard.press('Escape');
    await settle();
    await owner.page.emulateMediaFeatures([{ name: 'prefers-reduced-motion', value: 'reduce' }, { name: 'prefers-color-scheme', value: 'light' }]);
    await owner.page.focus('[data-check-now]');
    await owner.page.keyboard.press('Enter');
    await owner.page.waitForSelector('#modal-root [data-modal]');
    const still = await owner.style('#modal-root .modal-panel', 'animation-duration');
    check(`${vp}: with reduce motion the dialog does not move`, parseFloat(still) <= 0.0001, { still });
    await owner.page.keyboard.press('Escape');
    await settle();
    await owner.page.click('[data-account-button]');
    await owner.page.waitForSelector('#account-menu:not([hidden])');
    await settle();
    await shot(owner.page, `12-owner-account-menu-${vp}`, false);
    await owner.page.keyboard.press('Escape');
    await owner.context.close();

    // 3. The empty tenant: each empty list says what will show and offers the next step.
    const empty = await tab(viewport, seed.sessions.empty_owner);
    await empty.go(`${initech}/api-keys`);
    check(`${vp}: no API keys yet: create one`, (await empty.count('[data-empty] a[data-create]')) === 1, { t: await empty.texts('[data-empty]') });
    await shot(empty.page, `20-empty-api-keys-${vp}`);
    await empty.go(`${initech}/mail-traces`);
    check(`${vp}: no traces yet: open mail domains`, JSON.stringify(await empty.texts('[data-empty] [data-empty-action]')) === JSON.stringify(['Open mail domains']), { t: await empty.texts('[data-empty]') });
    await shot(empty.page, `21-empty-mail-traces-${vp}`);
    await empty.go(`${initech}/quarantine`);
    check(`${vp}: nothing held: open the spam policy`, JSON.stringify(await empty.texts('[data-empty] [data-empty-action]')) === JSON.stringify(['Open the spam policy']), { t: await empty.texts('[data-empty]') });
    check(`${vp}: the empty quarantine fits`, await empty.fits(), {});
    await empty.context.close();

    // 4. Dark, from the system's setting: the same pages.
    const dark = await tab(viewport, seed.sessions.owner, true);
    await dark.go(`${acme}/mail-traces`);
    check(`${vp}: dark is drawn`, (await dark.page.evaluate(() => getComputedStyle(document.documentElement).colorScheme)) === 'dark', {});
    await shot(dark.page, `30-dark-mail-traces-${vp}`);
    await dark.go(acme);
    await shot(dark.page, `31-dark-dashboard-${vp}`);
    await dark.context.close();
    const darkEmpty = await tab(viewport, seed.sessions.empty_owner, true);
    await darkEmpty.go(`${initech}/api-keys`);
    await shot(darkEmpty.page, `32-dark-empty-${vp}`);
    await darkEmpty.context.close();

    // 5. The sidebar that folds away and remembers it (wide screens); a phone keeps its sheet.
    const fold = await tab(viewport, seed.sessions.owner);
    await fold.go(`${acme}/members`);
    const shown = () => fold.page.$eval('#main-nav', (n) => getComputedStyle(n).display !== 'none');
    if (phone) {
      check(`${vp}: no fold button on a phone`, (await fold.page.$eval('[data-nav-collapse]', (b) => b.offsetParent === null)), {});
      await fold.page.setCookie({ name: 'mk_nav', value: 'collapsed', url: base });
      await fold.go(`${acme}/members`);
      await fold.page.click('[data-nav-toggle]');
      await fold.page.waitForSelector('body.nav-open');
      await settle();
      check(`${vp}: a folded sidebar still opens as the phone's sheet`, await shown(), {});
    } else {
      check(`${vp}: the sidebar shows, its button says it hides it`, (await shown()) && (await fold.page.$eval('[data-nav-collapse]', (b) => b.getAttribute('aria-expanded'))) === 'true', {});
      await fold.page.click('[data-nav-collapse]');
      const button = await fold.page.$eval('[data-nav-collapse]', (b) => ({ expanded: b.getAttribute('aria-expanded'), name: b.getAttribute('aria-label'), focused: document.activeElement === b }));
      check(`${vp}: folded: hidden, aria-expanded false, named Show the menu, focus kept`, !(await shown()) && button.expanded === 'false' && button.name === 'Show the menu' && button.focused, button);
      check(`${vp}: the choice is kept in the mk_nav cookie`, (await fold.page.cookies()).some((c) => c.name === 'mk_nav' && c.value === 'collapsed'), {});
      await fold.go(`${acme}/mail-traces`);
      check(`${vp}: the next page is drawn folded`, !(await shown()) && (await fold.page.$eval('html', (h) => h.hasAttribute('data-nav-collapsed'))) && (await fold.page.$eval('[data-nav-collapse]', (b) => b.getAttribute('aria-expanded'))) === 'false', {});
      check(`${vp}: the tenant's name is still in view while folded`, (await fold.texts('[data-header-tenant]')).some((t) => t.length > 0), {});
      check(`${vp}: the folded page fits`, await fold.fits(), {});
      await shot(fold.page, `40-folded-${vp}`);
      await fold.page.click('[data-nav-collapse]');
      check(`${vp}: unfolded again, the cookie is gone`, (await shown()) && !(await fold.page.cookies()).some((c) => c.name === 'mk_nav'), {});
    }
    await fold.context.close();
  }
  check('no browser dialog appeared', dialogs.length === 0, { dialogs });
} catch (error) {
  check('the proof ran to the end', false, { error: String(error && error.stack ? error.stack : error) });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-visual-pass.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
