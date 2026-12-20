// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only
//
// Real-browser proof of the logo and the favicon (work item #1440, tests/Browser/README.md): headless Chrome at 1440
// wide. In the sidebar header and on the sign-in page the mark's bands take the light colours (#111318, #5b45f0) in the
// light theme and the dark ones (#ffffff, #8b7bff) in the dark theme, for the system's theme and for an explicit
// data-theme alike; the mark sits on the wordmark's baseline and the sidebar header is no taller than with the old
// text logo (61 px). /favicon.svg answers 200 as image/svg+xml and the page links it. Headless Chrome has no tab strip,
// so the tab screenshot is a drawn strip that loads the real /favicon.svg at a tab's 16 px. Screenshots and a JSON
// report go to the out dir.
//
//   node logo-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const colours = {
  light: { neutral: 'rgb(17, 19, 24)', accent: 'rgb(91, 69, 240)' },
  dark: { neutral: 'rgb(255, 255, 255)', accent: 'rgb(139, 123, 255)' },
};

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
try {
  const context = await browser.createBrowserContext();
  const page = await context.newPage();
  await page.setViewport({ width: 1440, height: 900 });
  await page.setCookie({ name: 'mk_session', value: seed.token, url: base });
  const fills = () => page.$$eval('aside [data-logo-mark] polygon, header [data-logo-mark] polygon', (ps) => ps.map((p) => getComputedStyle(p).fill));
  const want = (theme) => [...Array(3).fill(colours[theme].neutral), ...Array(2).fill(colours[theme].accent)];

  await page.goto(`${base}/dashboard`, { waitUntil: 'networkidle0' });
  for (const theme of ['light', 'dark']) {
    // The system's theme (the saved choice is "Same as the system", so no data-theme on <html>).
    await page.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: theme }]);
    check(`sidebar, system ${theme}: the five bands in the ${theme} colours`, JSON.stringify(await fills()) === JSON.stringify(want(theme)), { fills: await fills() });
    const header = await page.$('aside > div:first-child');
    const box = await header.boundingBox();
    check(`sidebar, system ${theme}: the header is no taller than with the text logo`, box.height <= 61, { height: box.height });
    const align = await page.$eval('[data-logo]', (logo) => {
      const mark = logo.querySelector('[data-logo-mark]').getBoundingClientRect();
      const word = logo.querySelector('[data-logo-wordmark]');
      const text = word.getBoundingClientRect();
      const size = parseFloat(getComputedStyle(word).fontSize);
      return { markBottom: mark.bottom, markHeight: mark.height, textBottom: text.bottom, fontSize: size, word: word.textContent };
    });
    check(`sidebar, system ${theme}: the wordmark reads "mailkern"`, align.word === 'mailkern', align);
    check(`sidebar, system ${theme}: the mark is about 1.4 times the cap height`, align.markHeight > align.fontSize * 0.9 && align.markHeight < align.fontSize * 1.15, align);
    await header.screenshot({ path: `${outDir}/logo-sidebar-${theme}.png` });
  }
  // An explicit choice wins over the system: dark chosen on a light system, light chosen on a dark one.
  for (const [chosen, system] of [['dark', 'light'], ['light', 'dark']]) {
    await page.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: system }]);
    await page.evaluate((t) => document.documentElement.setAttribute('data-theme', t), chosen);
    check(`sidebar, ${chosen} chosen on a ${system} system: the ${chosen} colours`, JSON.stringify(await fills()) === JSON.stringify(want(chosen)), { fills: await fills() });
  }

  // Signed out: the sign-in page's header.
  const guest = await (await browser.createBrowserContext()).newPage();
  await guest.setViewport({ width: 1440, height: 900 });
  for (const theme of ['light', 'dark']) {
    await guest.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: theme }]);
    await guest.goto(`${base}/sign-in`, { waitUntil: 'networkidle0' });
    const f = await guest.$$eval('header [data-logo-mark] polygon', (ps) => ps.map((p) => getComputedStyle(p).fill));
    check(`sign-in, system ${theme}: the ${theme} colours`, JSON.stringify(f) === JSON.stringify(want(theme)), { f });
    check(`sign-in: the page links the favicon`, (await guest.$eval('head link[rel="icon"]', (l) => l.getAttribute('href'))) === '/favicon.svg', {});
    await (await guest.$('header')).screenshot({ path: `${outDir}/logo-sign-in-${theme}.png` });
  }

  // The favicon itself, and a tab strip drawn around it at a tab's size.
  const icon = await guest.goto(`${base}/favicon.svg`);
  check('/favicon.svg answers 200 as image/svg+xml', icon.status() === 200 && icon.headers()['content-type'] === 'image/svg+xml', { status: icon.status(), type: icon.headers()['content-type'] });
  await guest.goto(`${base}/sign-in`, { waitUntil: 'networkidle0' });
  for (const theme of ['light', 'dark']) {
    await guest.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: theme }]);
    await guest.evaluate((t) => {
      const strip = document.createElement('div');
      strip.id = 'proof-tab-strip';
      const dark = t === 'dark';
      strip.style.cssText = `position:fixed;inset:0 0 auto 0;z-index:9999;height:42px;display:flex;align-items:flex-end;gap:2px;padding:0 8px;background:${dark ? '#202124' : '#dee1e6'};font:12px system-ui,sans-serif`;
      // Built through the DOM and CSSOM: the page's policy refuses style attributes in markup.
      const tab = (title, active) => {
        const el = document.createElement('div');
        el.style.cssText = `display:flex;align-items:center;gap:8px;width:220px;height:34px;padding:0 12px;border-radius:8px 8px 0 0;background:${active ? (dark ? '#35363a' : '#ffffff') : 'transparent'};color:${dark ? '#e8eaed' : '#202124'};white-space:nowrap;overflow:hidden`;
        const img = document.createElement('img');
        img.src = '/favicon.svg';
        img.width = 16;
        img.height = 16;
        img.alt = '';
        img.style.cssText = 'display:block;flex:none';
        el.append(img, document.createTextNode(title));
        return el;
      };
      strip.append(tab(document.title, true), tab('Mailkern · second tab', false));
      document.body.append(strip);
    }, theme);
    await guest.waitForFunction(() => [...document.querySelectorAll('#proof-tab-strip img')].every((i) => i.complete && i.naturalWidth > 0));
    await guest.screenshot({ path: `${outDir}/logo-favicon-tab-${theme}.png`, clip: { x: 0, y: 0, width: 520, height: 42 } });
    await guest.evaluate(() => document.getElementById('proof-tab-strip').remove());
  }
} finally {
  await browser.close();
}
fs.writeFileSync(`${outDir}/logo-report.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed}/${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
