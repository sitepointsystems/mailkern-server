// Real-browser proof of the row menus (tests/Browser/README.md): headless Chrome opens each list page,
// opens the last row's menu at a desktop and a phone width, and checks that the menu is fully inside the
// window, is what the browser shows at its own centre (not clipped or covered), and that the table's card
// has no vertical scrollbar. Then it checks the keyboard and closing behaviour once. Screenshots and a
// JSON report go to /out/shots. Exits 1 when a check fails.
//
//   node kebab-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
const n = seed.rows;
fs.mkdirSync(outDir, { recursive: true });

const pages = [
  ['tenants', '/tenants'],
  ['users', '/users'],
  ['api-keys', `/tenants/${seed.tenant}/api-keys`],
  ['members', `/tenants/${seed.tenant}/members`],
  ['sessions', '/profile/sessions'],
  ['user-sessions', `/users/${seed.operator}/sessions`],
  ['audit-log', '/audit'],
];
const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
try {
  for (const [vpName, viewport] of Object.entries(viewports)) {
    const page = await browser.newPage();
    await page.setViewport(viewport);
    await page.setCookie({ name: 'mk_session', value: seed.token, url: base });
    for (const [key, path] of pages) {
      const label = `${key} ${n} rows ${vpName}`;
      const response = await page.goto(base + path, { waitUntil: 'networkidle0' });
      check(`${label}: page loads`, response.status() === 200, { status: response.status() });
      const rows = await page.$$eval('tr[data-row]', (r) => r.length);
      const buttons = await page.$$('tr[data-row] [data-kebab-toggle]');
      if (buttons.length === 0) {
        check(`${label}: read-only list has no row menu`, key === 'audit-log', { rows });
        const card = await page.$eval('.card', (c) => ({ scroll: c.scrollHeight, client: c.clientHeight }));
        check(`${label}: card has no vertical scrollbar`, card.scroll <= card.client, card);
        await page.screenshot({ path: `${outDir}/${key}-${n}-${vpName}.png` });
        continue;
      }
      // The last row: the one nearest the bottom of a short table, where the old menu was clipped. The click
      // scrolls it into view first (on a phone, the wide table scrolls sideways), as a person would.
      const button = buttons[buttons.length - 1];
      await button.evaluate((b) => b.scrollIntoView({ block: 'center', inline: 'nearest' }));
      await new Promise((r) => setTimeout(r, 300));
      try {
        await button.click();
      } catch (e) {
        check(`${label}: the last row's button can be clicked`, false, { error: e.message, box: await button.boundingBox() });
        await page.screenshot({ path: `${outDir}/${key}-${n}-${vpName}-not-clickable.png`, fullPage: true });
        continue;
      }
      try {
        await page.waitForSelector('[data-kebab-menu]:not([hidden])', { timeout: 3000 });
      } catch (e) {
        check(`${label}: the menu opens`, false, await page.evaluate(() => ({ scrollY: window.scrollY, expanded: document.querySelectorAll('[aria-expanded="true"]').length })));
        await page.screenshot({ path: `${outDir}/${key}-${n}-${vpName}-not-open.png` });
        continue;
      }
      const m = await page.evaluate(() => {
        const menu = document.querySelector('[data-kebab-menu]:not([hidden])');
        const r = menu.getBoundingClientRect();
        const card = document.querySelector('.card.overflow-x-auto');
        const hit = document.elementFromPoint(r.left + r.width / 2, r.top + Math.min(r.height / 2, 12));
        const clipping = [];
        for (let el = menu.parentElement; el && el !== document.body; el = el.parentElement) {
          const s = getComputedStyle(el);
          if (s.overflowX !== 'visible' || s.overflowY !== 'visible') clipping.push(el.id || el.className);
        }
        return {
          top: r.top, left: r.left, right: r.right, bottom: r.bottom,
          vw: document.documentElement.clientWidth, vh: document.documentElement.clientHeight,
          placement: menu.getAttribute('data-placement'),
          hitInside: menu.contains(hit),
          cardScroll: card ? card.scrollHeight : 0, cardClient: card ? card.clientHeight : 0,
          clipping, focused: menu.contains(document.activeElement), pageWidth: document.documentElement.scrollWidth,
        };
      });
      check(`${label}: menu fully inside the window`, m.top >= 0 && m.left >= 0 && m.right <= m.vw && m.bottom <= m.vh, m);
      check(`${label}: menu is what the browser shows (not clipped or covered)`, m.hitInside, m);
      check(`${label}: no clipping box around the menu`, m.clipping.length === 0, m.clipping);
      check(`${label}: card has no vertical scrollbar`, m.cardScroll <= m.cardClient, { scroll: m.cardScroll, client: m.cardClient });
      check(`${label}: the page is no wider than the window`, m.pageWidth <= m.vw, { pageWidth: m.pageWidth, vw: m.vw });
      check(`${label}: focus moved into the menu`, m.focused, {});
      await page.screenshot({ path: `${outDir}/${key}-${n}-${vpName}.png` });
      await page.keyboard.press('Escape');
    }

    // Behaviour, once per width, on the tenants list.
    await page.goto(`${base}/tenants`, { waitUntil: 'networkidle0' });
    const toggles = await page.$$('tr[data-row] [data-kebab-toggle]');
    const state = () => page.evaluate(() => ({
      open: Array.from(document.querySelectorAll('[data-kebab-menu]')).filter((m) => !m.hidden).map((m) => m.id),
      focus: document.activeElement ? (document.activeElement.id || document.activeElement.textContent.trim()) : null,
      expanded: Array.from(document.querySelectorAll('[data-kebab-toggle][aria-expanded="true"]')).map((b) => b.id),
    }));
    const firstId = await toggles[0].evaluate((b) => b.id);
    await toggles[0].click();
    let s = await state();
    check(`behaviour ${vpName}: click opens one menu, aria-expanded set`, s.open.length === 1 && s.expanded[0] === firstId, s);
    await page.keyboard.press('ArrowDown');
    s = await state();
    check(`behaviour ${vpName}: ArrowDown moves to the second item`, s.focus === 'API keys', s);
    await page.keyboard.press('End');
    s = await state();
    check(`behaviour ${vpName}: End moves to the last item`, s.focus === 'Delete', s);
    await page.keyboard.press('ArrowDown');
    s = await state();
    check(`behaviour ${vpName}: ArrowDown wraps to the first item`, s.focus === 'Edit', s);
    await page.keyboard.press('Escape');
    s = await state();
    check(`behaviour ${vpName}: Escape closes and gives the focus back to the button`, s.open.length === 0 && s.focus === firstId && s.expanded.length === 0, s);
    await toggles[0].click();
    await page.mouse.click(5, viewport.height - 5);
    s = await state();
    check(`behaviour ${vpName}: a click outside closes it`, s.open.length === 0, s);
    if (toggles.length > 1) {
      await toggles[0].click();
      // The open menu lies over the next rows, so a pointer click there would hit a menu item: activate
      // the second row's button directly, as a keyboard or screen-reader user would.
      await toggles[1].evaluate((b) => b.click());
      s = await state();
      check(`behaviour ${vpName}: opening another closes the first (one at a time)`, s.open.length === 1 && s.expanded.length === 1 && s.expanded[0] !== firstId, s);
      await page.keyboard.press('Escape');
    }
    await page.evaluate(() => { document.body.style.paddingBottom = '2000px'; });
    await toggles[0].click();
    await page.evaluate(() => window.scrollBy(0, 120));
    await new Promise((r) => setTimeout(r, 150));
    s = await state();
    check(`behaviour ${vpName}: scrolling the page closes it`, s.open.length === 0, s);
    await page.evaluate(() => { window.scrollTo(0, 0); document.body.style.paddingBottom = ''; });
    await new Promise((r) => setTimeout(r, 150));
    await toggles[0].click();
    await page.setViewport({ ...viewport, width: viewport.width - 20 });
    await new Promise((r) => setTimeout(r, 100));
    s = await state();
    check(`behaviour ${vpName}: resizing closes it`, s.open.length === 0, s);
    await page.setViewport(viewport);
    await toggles[0].click();
    await page.keyboard.press('Tab');
    s = await state();
    check(`behaviour ${vpName}: Tab closes it and gives the focus back`, s.open.length === 0 && s.focus === firstId, s);
    const dialogs = [];
    page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
    await toggles[0].click();
    const del = await page.$('[data-kebab-menu]:not([hidden]) [data-action="delete"]');
    await del.click();
    await page.waitForSelector('#modal-root [data-modal]');
    check(`behaviour ${vpName}: Delete opens the in-app modal, no browser dialog`, dialogs.length === 0, { dialogs });
    await page.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-${n}.json`, JSON.stringify({ rows: n, failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed for ${n} rows`);
process.exit(failed === 0 ? 0 : 1);
