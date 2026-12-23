// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only
//
// Real-browser proof of the violet-blue accent (work item #1444, tests/Browser/README.md): headless Chrome at 1440
// wide, light and dark from the system's setting. It shoots the dashboard, a table page, a form with a primary button
// and a validation message, a dialog, an info badge and the sign-in page, and checks the computed colours: the primary
// button is brand-600 (#5b45f0) in both themes, the info badge and the active nav link take the info tint of their
// theme, and the dashboard's bars take brand-400 and brand-600. Screenshots and a JSON report go to the out dir.
//
//   node accent-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const expected = {
  light: { primary: 'rgb(91, 69, 240)', infoBg: 'rgb(232, 228, 255)', infoFg: 'rgb(59, 42, 176)' },
  dark: { primary: 'rgb(91, 69, 240)', infoBg: 'rgb(28, 24, 64)', infoFg: 'rgb(179, 168, 255)' },
};

const results = [];
let failed = 0;
const check = (name, ok, detail = {}) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const settle = () => new Promise((resolve) => { setTimeout(resolve, 400); });

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
const tab = async (theme, token) => {
  const context = await browser.createBrowserContext();
  const page = await context.newPage();
  await page.setViewport({ width: 1440, height: 900 });
  await page.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: theme }]);
  if (token) await page.setCookie({ name: 'mk_session', value: token, url: base });
  return {
    context,
    page,
    go: (path) => page.goto(`${base}${path}`, { waitUntil: 'networkidle0' }),
    style: (selector, prop) => page.$eval(selector, (el, p) => getComputedStyle(el).getPropertyValue(p), prop).catch(() => null),
    shot: async (name, fullPage = true) => { await settle(); await page.screenshot({ path: `${outDir}/accent-${name}-${theme}.png`, fullPage }); },
  };
};
const acme = `/tenants/${seed.tenant}`;

try {
  for (const theme of ['light', 'dark']) {
    const want = expected[theme];
    const t = await tab(theme, seed.sessions.owner);

    // 1. The dashboard, with the active nav link in the info tint.
    await t.go(acme);
    const scheme = await t.page.evaluate(() => getComputedStyle(document.documentElement).colorScheme);
    check(`${theme}: the dashboard is drawn in its theme`, (scheme === 'dark') === (theme === 'dark'), { scheme });
    check(`${theme}: the active nav link takes the info tint`, (await t.style('.nav-link-active', 'background-color')) === want.infoBg && (await t.style('.nav-link-active', 'color')) === want.infoFg,
      { bg: await t.style('.nav-link-active', 'background-color'), fg: await t.style('.nav-link-active', 'color') });
    check(`${theme}: the 14-day bars are brand-400, today brand-600`, (await t.style('.spark-bar', 'fill')) === 'rgb(139, 123, 255)' && (await t.style('.spark-today', 'fill')) === want.primary,
      { bar: await t.style('.spark-bar', 'fill'), today: await t.style('.spark-today', 'fill') });
    await t.shot('01-dashboard');

    // 2. A table page.
    await t.go(`${acme}/mail-traces`);
    await t.shot('02-table');

    // 3. A form with a primary button and a validation message: the profile's name, emptied and saved.
    await t.go('/profile');
    check(`${theme}: the primary button is brand-600`, (await t.style('form[action="/profile"] .btn-primary', 'background-color')) === want.primary, { bg: await t.style('form[action="/profile"] .btn-primary', 'background-color') });
    await t.page.$eval('form[action="/profile"] input[name="name"]', (i) => { i.value = ''; });
    await t.page.click('form[action="/profile"] .btn-primary');
    await t.page.waitForSelector('form[action="/profile"] [data-error-for="name"]:not([hidden])');
    check(`${theme}: the empty name shows its validation message`, (await t.page.$eval('form[action="/profile"] [data-error-for="name"]', (e) => e.textContent.trim().length > 0)), {});
    await t.page.hover('form[action="/profile"] .btn-primary');
    await t.shot('03-form-validation');

    // 4. A dialog.
    await t.go(acme);
    await t.page.focus('[data-check-now]');
    await t.page.keyboard.press('Enter');
    await t.page.waitForSelector('#modal-root [data-modal]');
    await t.shot('04-dialog', false);
    await t.page.keyboard.press('Escape');

    // 5. An info badge: "This session" on the sessions page.
    await t.go('/profile/sessions');
    check(`${theme}: the info badge takes the info tint`, (await t.style('.badge-blue', 'background-color')) === want.infoBg && (await t.style('.badge-blue', 'color')) === want.infoFg,
      { bg: await t.style('.badge-blue', 'background-color'), fg: await t.style('.badge-blue', 'color') });
    await t.shot('05-info-badge');
    await t.context.close();

    // 6. The sign-in page, signed out.
    const out = await tab(theme, null);
    await out.go('/sign-in');
    check(`${theme}: the sign-in page shows its form`, (await out.page.$('[data-sign-in-button]')) !== null, {});
    await out.shot('06-sign-in');
    await out.context.close();
  }
} catch (error) {
  check('the proof ran to the end', false, { error: String(error && error.stack ? error.stack : error) });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-accent.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
