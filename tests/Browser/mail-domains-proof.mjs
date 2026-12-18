// Real-browser proof of the mail domain screens (M5.1, work item #444; tests/Browser/README.md): headless Chrome, at
// a desktop and a phone width, adds a mail domain on the tenant's Mail domains tab, sees its DNS records "Not checked
// yet", checks it from its page and sees "Incomplete" with the records missing, turns inbound mail off from the page
// and on again from the row menu, each through the in-app modal that says what happens, and adds a domain whose
// records are published, which a check finds complete. DNS is the scripted fake (tests/Browser/router.php publishes
// the records of a mail domain whose name contains "published"). Screenshots and a JSON report go to the out dir.
// Exits 1 when a check fails.
//
//   node mail-domains-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/mail-domains-${name}.png`, fullPage });
const list = `${base}/tenants/${seed.tenant}/mail-domains`;

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const context = await browser.createBrowserContext();
    const page = await context.newPage();
    await page.setViewport(viewport);
    await page.setCookie({ name: 'mk_session', value: seed.token, url: base });
    const dialogs = [];
    page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth);
    const toast = (kind) => page.$$eval(`[data-toast="${kind}"] span`, (els) => els.map((e) => e.textContent.trim()));
    const status = () => page.evaluate(() => ({
      inbound: document.querySelector('[data-inbound]')?.getAttribute('data-inbound'),
      dns: document.querySelector('[data-dns-status]')?.getAttribute('data-dns-status'),
      badge: document.querySelector('[data-dns-status] [data-badge]')?.textContent.trim(),
      text: document.querySelector('[data-dns-status]')?.textContent.replace(/\s+/g, ' ').trim(),
    }));
    const rowOf = (name) => page.evaluateHandle((n) => Array.from(document.querySelectorAll('tr[data-row]')).find((tr) => tr.querySelector('td')?.textContent.trim() === n), name);
    const openMenu = async (name) => {
      const row = await rowOf(name);
      await row.evaluate((tr) => tr.scrollIntoView({ block: 'center', inline: 'nearest' }));
      await new Promise((r) => setTimeout(r, 300));
      await (await row.evaluateHandle((tr) => tr.querySelector('[data-kebab-toggle]'))).click();
      await page.waitForSelector('[data-kebab-menu]:not([hidden])');
      return page.$$eval('[data-kebab-menu]:not([hidden]) [role="menuitem"]', (els) => els.map((e) => e.textContent.trim()));
    };
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    const modalFits = () => page.$eval('#modal-root .modal-panel', (el) => { const b = el.getBoundingClientRect(); return { left: b.left, right: b.right, vw: document.documentElement.clientWidth }; });
    const pending = `mailkern-proof-${vp}.example`;
    const published = `mailkern-proof-${vp}-published.example`;
    const add = async (name) => {
      await page.goto(`${list}/new`, { waitUntil: 'networkidle0' });
      await page.type('input[name="domain"]', name);
      await submit('main form button.btn-primary');
      const href = await (await rowOf(name)).evaluate((tr) => tr.querySelector('a[href*="/mail-domains/"]')?.getAttribute('href'));
      return `${base}${href}`;
    };

    // 1. Added: the row says the records are not checked yet, and the row menu offers the switch.
    const at = await add(pending);
    const tab = await page.$eval('[data-tenant-tabs] a[aria-current="page"]', (a) => a.textContent.trim());
    check(`${vp}: the Mail domains tab is open`, tab === 'Mail domains', { tab });
    const rowText = await (await rowOf(pending)).evaluate((tr) => tr.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the row shows inbound mail on and the records not checked yet`, rowText.includes('On') && rowText.includes('Not checked yet'), { rowText });
    const items = await openMenu(pending);
    check(`${vp}: the row menu offers Check now, Turn inbound mail off and Rotate DKIM keys`, ['Check now', 'Turn inbound mail off', 'Rotate DKIM keys'].every((i) => items.includes(i)), { items });
    await shot(page, `1-row-menu-${vp}`, false);
    await page.keyboard.press('Escape');
    check(`${vp}: the list fits the window`, await fits(), {});

    // 2. The domain's page: inbound on, records not checked; Check now finds them missing.
    await page.goto(at, { waitUntil: 'networkidle0' });
    let s = await status();
    check(`${vp}: the page shows inbound on and the records not checked yet`, s.inbound === 'on' && s.dns === 'unchecked' && s.badge === 'Not checked yet', s);
    check(`${vp}: the page says Mailkern checks on its own`, s.text.includes('checks them on its own'), s);
    check(`${vp}: the domain's page fits the window`, await fits(), {});
    await shot(page, `2-page-${vp}`);
    await submit('form[data-check-form] button');
    s = await status();
    check(`${vp}: after a check nothing published is "Incomplete", with when it was checked`, s.dns === 'incomplete' && s.badge === 'Incomplete' && s.text.includes('Last checked'), s);
    const missing = await page.$$eval('tr[data-record], tr[data-dns-record]', (trs) => trs.map((tr) => tr.getAttribute('data-record-status')));
    check(`${vp}: every record is missing`, missing.length === 4 && missing.every((m) => m === 'missing'), { missing });
    await shot(page, `3-incomplete-${vp}`);

    // 3. Inbound mail off from the page, through the in-app modal.
    const hint = await page.$eval('[data-inbound-hint]', (p) => p.textContent.replace(/\s+/g, ' ').trim());
    check(`${vp}: the Inbound mail card points to the switch in the page's menu`, hint.includes('Turn inbound mail off'), { hint });
    await page.click('[data-kebab-toggle]');
    await page.waitForSelector('[data-kebab-menu]:not([hidden])');
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="inbound"]');
    await page.waitForSelector('#modal-root [data-modal] [data-confirm="inbound"]');
    const offText = await page.$eval('#modal-root [data-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the modal asks before turning inbound mail off and says what happens`, offText.includes(`Turn inbound mail off for "${pending}"?`) && offText.includes('still log in'), { offText: offText.slice(0, 200) });
    const panel = await modalFits();
    check(`${vp}: the modal fits the window`, panel.left >= 0 && panel.right <= panel.vw, panel);
    await shot(page, `4-off-modal-${vp}`, false);
    await submit('#modal-root [data-modal] form button.btn-danger');
    s = await status();
    check(`${vp}: inbound mail is off, and the toast says so`, s.inbound === 'off' && (await toast('ok')).some((t) => t.startsWith('Inbound mail is off')), { s, ok: await toast('ok') });
    await shot(page, `5-off-${vp}`);

    // 4. On again from the row menu.
    await page.goto(list, { waitUntil: 'networkidle0' });
    const offRow = await (await rowOf(pending)).evaluate((tr) => tr.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the row shows inbound mail off and the records incomplete`, offRow.includes('Off') && offRow.includes('Incomplete'), { offRow });
    const offItems = await openMenu(pending);
    check(`${vp}: the row menu now offers Turn inbound mail on`, offItems.includes('Turn inbound mail on'), { offItems });
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="inbound"]');
    await page.waitForSelector('#modal-root [data-modal] [data-confirm="inbound"]');
    const onText = await page.$eval('#modal-root [data-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the modal asks before turning inbound mail on`, onText.includes(`Turn inbound mail on for "${pending}"?`), { onText: onText.slice(0, 200) });
    await submit('#modal-root [data-modal] form button.btn-primary');
    check(`${vp}: inbound mail is on again`, (await toast('ok')).some((t) => t.startsWith('Inbound mail is on')), { ok: await toast('ok') });

    // 5. A domain whose records are published: a check finds it complete.
    const done = await add(published);
    await page.goto(done, { waitUntil: 'networkidle0' });
    await submit('form[data-check-form] button');
    s = await status();
    check(`${vp}: a published domain's records are "All found"`, s.dns === 'complete' && s.badge === 'All found', s);
    check(`${vp}: the toast says every record is in place`, (await toast('ok')).some((t) => t.includes('Every record is in place')), { ok: await toast('ok') });
    check(`${vp}: the complete page fits the window`, await fits(), {});
    await shot(page, `6-complete-${vp}`);
    await page.goto(list, { waitUntil: 'networkidle0' });
    const doneRow = await (await rowOf(published)).evaluate((tr) => tr.textContent.replace(/\s+/g, ' '));
    check(`${vp}: its row shows "All found"`, doneRow.includes('All found'), { doneRow });
    check(`${vp}: the list with both fits the window`, await fits(), {});
    await shot(page, `7-list-${vp}`);
    check(`${vp}: no browser dialog at any step`, dialogs.length === 0, { dialogs });
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-mail-domains.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
