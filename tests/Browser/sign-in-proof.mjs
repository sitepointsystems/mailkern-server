// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only
//
// Real-browser proof of the control plane's sign-in in the webmail's look (work item #1447, tests/Browser/README.md):
// headless Chrome at a desktop (1440 x 900) and a phone (390 x 844), light and dark. It shoots each state the page has:
// empty, signed out, an expired form, signing in, a wrong password and too many attempts. It checks the split on the
// desktop and the 96 px band on the phone, and that nothing scrolls sideways. It checks the dark tokens, and that the
// picture is hidden from screen readers. It checks that the CSP reports nothing, and that a keyboard-only sign-in
// goes from the address to the password to Sign in, with a 2 px violet ring, and Enter signs in.
//
//   node sign-in-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const EMAIL = 'operator@example.com';
const PASSWORD = 'proof only, thrown away';
const viewports = {
  desktop: { width: 1440, height: 900 },
  phone: { width: 390, height: 844, isMobile: true, hasTouch: true },
};
const themes = { light: { bg: 'rgb(250, 250, 247)', ring: 'rgb(91, 69, 240)' }, dark: { bg: 'rgb(11, 12, 15)', ring: 'rgb(139, 123, 255)' } };
const results = [];
let failed = 0;
const check = (name, ok, detail = {}) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const settle = () => new Promise((resolve) => { setTimeout(resolve, 300); });

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
const violations = [];
const tab = async (vp, theme) => {
  const context = await browser.createBrowserContext();
  const page = await context.newPage();
  await page.setViewport(viewports[vp]);
  await page.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: theme }]);
  page.on('console', (m) => { if (/Content.Security.Policy/i.test(m.text())) violations.push(`${vp}/${theme}: ${m.text()}`); });
  const go = (p) => page.goto(`${base}${p}`, { waitUntil: 'networkidle0' });
  const submit = async (email, password) => {
    await page.$eval('input[name="email"]', (i, v) => { i.value = v; }, email);
    await page.$eval('input[name="password"]', (i, v) => { i.value = v; }, password);
    await Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click('[data-sign-in-button]')]);
  };
  const text = (selector) => page.$eval(selector, (e) => e.textContent.replace(/\s+/g, ' ').trim()).catch(() => null);
  const shot = async (state) => { await settle(); await page.screenshot({ path: `${outDir}/${state}-${theme}-${vp}.png` }); };
  return { context, page, go, submit, text, shot };
};

try {
  // A keyboard-only sign-in, first, while no attempt has failed.
  {
    const t = await tab('desktop', 'light');
    await t.go('/sign-in');
    const order = [];
    const rings = [];
    order.push(await t.page.evaluate(() => document.activeElement?.getAttribute('name')));
    await t.page.keyboard.type(EMAIL);
    for (let i = 0; i < 2; i++) {
      await t.page.keyboard.press('Tab');
      order.push(await t.page.evaluate(() => document.activeElement?.getAttribute('name') ?? document.activeElement?.tagName.toLowerCase()));
      rings.push(await t.page.evaluate(() => { const s = getComputedStyle(document.activeElement); return `${s.outlineStyle} ${s.outlineWidth} ${s.outlineColor}`; }));
    }
    check('keyboard: the focus starts in the address, then the password, then Sign in', JSON.stringify(order) === JSON.stringify(['email', 'password', 'button']), { order });
    check('keyboard: a 2 px violet ring on the password and on Sign in', rings.every((r) => r === `solid 2px ${themes.light.ring}`), { rings });
    await t.page.keyboard.down('Shift');
    await t.page.keyboard.press('Tab');
    await t.page.keyboard.up('Shift');
    await t.page.keyboard.type(PASSWORD);
    await Promise.all([t.page.waitForNavigation({ waitUntil: 'networkidle0' }), t.page.keyboard.press('Enter')]);
    check('keyboard: Enter signs in', new URL(t.page.url()).pathname === '/dashboard', { url: t.page.url() });
    await t.context.close();
  }

  for (const theme of Object.keys(themes)) {
    for (const vp of Object.keys(viewports)) {
      const t = await tab(vp, theme);
      await t.go('/sign-in');
      check(`${vp}/${theme}: the page is drawn in its theme`, (await t.page.$eval('.si-page', (e) => getComputedStyle(e).backgroundColor)) === themes[theme].bg);
      check(`${vp}/${theme}: nothing scrolls sideways`, await t.page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth));
      check(`${vp}/${theme}: the picture is hidden from screen readers`, (await t.page.$eval('[data-sign-in-picture]', (e) => e.getAttribute('aria-hidden'))) === 'true');
      const box = await t.page.$eval('[data-sign-in-picture]', (e) => { const r = e.getBoundingClientRect(); return { x: Math.round(r.x), y: Math.round(r.y), w: Math.round(r.width), h: Math.round(r.height) }; });
      const form = await t.page.$eval('form.si-form', (e) => { const r = e.getBoundingClientRect(); return { x: Math.round(r.x), y: Math.round(r.y) }; });
      if (vp === 'desktop') {
        check('desktop: the picture is on the right, beside the form, the full height', box.x > form.x && box.w > 600 && box.h === 900, { box, form });
      } else {
        check('phone: the picture is a 96 px band above the form', box.y === 0 && box.h === 96 && form.y > 96, { box, form });
      }
      await t.shot('empty');

      await t.go('/sign-in?signed_out=1');
      check(`${vp}/${theme}: signed out is a calm note`, (await t.text('[role="status"][data-signed-out]')) === 'You are signed out.');
      await t.shot('notice');

      await t.go('/sign-in');
      await t.page.$eval('input[name="_csrf"]', (i) => { i.value = 'stale'; });
      await t.submit(EMAIL, 'x');
      check(`${vp}/${theme}: an expired form says so`, ((await t.text('[role="alert"]')) || '').startsWith('The sign-in form expired'));
      await t.shot('expired');

      // Signing in: app.js's own submit listener (on the document) marks the form busy; a listener on the window,
      // which runs after it, keeps the form from being sent, so the busy button stays to be shot.
      await t.go('/sign-in');
      await t.page.evaluate(() => window.addEventListener('submit', (e) => e.preventDefault()));
      await t.page.$eval('input[name="email"]', (i, v) => { i.value = v; }, EMAIL);
      await t.page.$eval('input[name="password"]', (i) => { i.value = 'held back'; });
      await t.page.click('[data-sign-in-button]');
      await t.page.waitForSelector('form.si-form[data-busy] [data-sign-in-button]:disabled');
      check(`${vp}/${theme}: signing in shows "Signing in…" with a spinner`, (await t.page.$eval('[data-sign-in-button]', (b) => b.innerText.trim())) === 'Signing in…' && (await t.page.$eval('.si-spin', (e) => getComputedStyle(e).display)) === 'block');
      await t.shot('loading');

      await t.go('/sign-in');
      await t.submit(EMAIL, 'not the password');
      check(`${vp}/${theme}: a wrong password is an alert and marks the field`, (await t.text('[role="alert"]')) === 'The e-mail address or the password is not right.'
        && (await t.page.$eval('input[name="password"]', (i) => i.getAttribute('aria-invalid') === 'true' && i.value === '')));
      check(`${vp}/${theme}: the address is kept`, (await t.page.$eval('input[name="email"]', (i) => i.value)) === EMAIL);
      await t.shot('error');
      await t.context.close();
    }
  }

  // Too many attempts: the address is locked, so this comes last.
  let first = true;
  for (const theme of Object.keys(themes)) {
    for (const vp of Object.keys(viewports)) {
      const t = await tab(vp, theme);
      for (let i = 0; i < (first ? 12 : 1); i++) {
        await t.go('/sign-in');
        await t.submit(EMAIL, 'not the password');
        if ((await t.text('[role="alert"]')) !== 'The e-mail address or the password is not right.') break;
      }
      first = false;
      check(`${vp}/${theme}: too many attempts shows the server's words`, (await t.text('[role="alert"]')) === 'Too many failed sign-ins. Wait 15 minutes and try again.'
        && (await t.page.$('[aria-invalid]')) === null);
      await t.shot('locked');
      await t.context.close();
    }
  }
  check('the CSP reported nothing', violations.length === 0, { violations });
} catch (error) {
  check('the proof ran to the end', false, { error: String(error?.stack || error) });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-sign-in.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`sign-in proof: ${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
