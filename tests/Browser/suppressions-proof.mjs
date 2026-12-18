// Real-browser proof of the suppressions pages (tests/Browser/README.md): headless Chrome, at a desktop and a
// phone width, opens the tenant's Suppressions tab, suppresses an address (after an inline error), edits it,
// releases and restores it from the row menu through the in-app modals, imports a CSV file chosen in the file
// picker and reads the report, downloads the CSV export, and erases a released address with the typed-address
// confirmation. Every address is mailkern-proof-…@example.com. Screenshots and a JSON report go to the out dir.
// Exits 1 when a check fails.
//
//   node suppressions-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
// Full-page shots resize the window, which closes an open row menu: menus and modals are shot as seen.
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/suppressions-${name}.png`, fullPage });
const list = `${base}/tenants/${seed.tenant}/suppressions`;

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
    const rowOf = (name) => page.evaluateHandle((n) => Array.from(document.querySelectorAll('tr[data-row]')).find((tr) => tr.querySelector('td')?.textContent.trim() === n), name);
    const rowText = async (name) => (await rowOf(name)).evaluate((tr) => (tr ? tr.textContent.replace(/\s+/g, ' ').trim() : ''));
    const names = () => page.$$eval('tr[data-row] td:first-child', (tds) => tds.map((td) => td.textContent.trim()));
    const openMenu = async (name) => {
      const row = await rowOf(name);
      await row.evaluate((tr) => tr.scrollIntoView({ block: 'center', inline: 'nearest' }));
      await new Promise((r) => setTimeout(r, 300));
      await (await row.evaluateHandle((tr) => tr.querySelector('[data-kebab-toggle]'))).click();
      await page.waitForSelector('[data-kebab-menu]:not([hidden])');
      return page.$$eval('[data-kebab-menu]:not([hidden]) [role="menuitem"]', (els) => els.map((e) => e.textContent.trim()));
    };
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    const modalFits = () => page.$eval('#modal-root .modal-panel', (el) => { const b = el.getBoundingClientRect(); return b.left >= 0 && b.right <= document.documentElement.clientWidth; });
    const address = `mailkern-proof-${vp}@example.com`;
    const imported = [`mailkern-proof-${vp}-import-1@example.com`, `mailkern-proof-${vp}-import-2@example.com`];

    // 1. The tab, with Import, Export and Create beside the title.
    await page.goto(list, { waitUntil: 'networkidle0' });
    const tab = await page.$eval('[data-tenant-tabs] a[aria-current="page"]', (a) => a.textContent.trim());
    check(`${vp}: the tenant has a "Suppressions" tab, open`, tab === 'Suppressions', { tab });
    const actions = await page.$$eval('[data-header-actions] a', (as) => as.map((a) => a.textContent.trim()));
    check(`${vp}: the header offers Import CSV, Export CSV and Create suppression`, JSON.stringify(actions) === JSON.stringify(['Import CSV', 'Export CSV', 'Create suppression']), { actions });
    check(`${vp}: the list fits the window`, await fits(), {});
    await shot(page, `1-list-${vp}`);

    // 2. Create: an address that is not one is refused under the field, and what was typed stays.
    await page.goto(`${list}/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="email"]', `mailkern-proof-${vp}@localhost`);
    await page.type('input[name="note"]', 'Asked by phone');
    await submit('main form button.btn-primary');
    const fieldError = await page.$eval('[data-error-for="email"]', (p) => p.textContent.trim());
    const keptNote = await page.$eval('input[name="note"]', (i) => i.value);
    check(`${vp}: an address that is not one is refused under the field`, fieldError.includes('valid address'), { fieldError });
    check(`${vp}: the form keeps what was typed`, keptNote === 'Asked by phone', { keptNote });
    await page.$eval('input[name="email"]', (i) => { i.value = ''; });
    await page.type('input[name="email"]', address.toUpperCase());
    await page.select('select[name="reason"]', 'unsubscribed');
    check(`${vp}: the form fits the window`, await fits(), {});
    await shot(page, `2-form-${vp}`);
    await submit('main form button.btn-primary');
    check(`${vp}: creating says so`, (await toast('ok')).includes('Suppression created.'), { ok: await toast('ok') });
    const created = await rowText(address);
    check(`${vp}: the row shows the address in lower case, the reason and the source`, created.includes('Unsubscribed') && created.includes('Added by hand') && created.includes('Asked by phone'), { created });

    // 3. The row menu, and Edit.
    const items = await openMenu(address);
    check(`${vp}: the row menu offers Edit and Delete`, JSON.stringify(items) === JSON.stringify(['Edit', 'Delete']), { items });
    await shot(page, `3-row-menu-${vp}`, false);
    await page.keyboard.press('Escape');
    const id = await (await rowOf(address)).evaluate((tr) => tr.getAttribute('data-row'));
    await page.goto(`${list}/${id}/edit`, { waitUntil: 'networkidle0' });
    check(`${vp}: the edit form keeps the address out of reach`, (await page.$('input[name="email"]')) === null, {});
    await page.select('select[name="reason"]', 'complained');
    await page.$eval('input[name="note"]', (i) => { i.value = ''; });
    await page.type('input[name="note"]', 'Complained after the newsletter');
    await submit('main form button.btn-primary');
    check(`${vp}: the edit is saved`, (await rowText(address)).includes('Complained after the newsletter') && (await rowText(address)).includes('Complained'), { row: await rowText(address) });

    // 4. Release from the row menu, through the in-app modal that says what it does; then restore.
    await openMenu(address);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="delete"]');
    await page.waitForSelector('#modal-root [data-modal]');
    const releaseText = await page.$eval('#modal-root [data-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    check(`${vp}: Delete opens the in-app modal that says the address is released`, releaseText.includes('released'), { releaseText: releaseText.slice(0, 200) });
    check(`${vp}: the modal fits the window`, await modalFits(), {});
    await shot(page, `4-release-modal-${vp}`, false);
    await submit('#modal-root [data-modal] form button.btn-danger, #modal-root [data-modal] form button.btn-primary');
    check(`${vp}: the released address left the Active tab`, !(await names()).includes(address), { names: await names() });
    await page.goto(`${list}?state=deleted`, { waitUntil: 'networkidle0' });
    const deletedItems = await openMenu(address);
    check(`${vp}: a released row offers Restore and Delete permanently`, JSON.stringify(deletedItems) === JSON.stringify(['Restore', 'Delete permanently']), { deletedItems });
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="restore"]');
    await page.waitForSelector('#modal-root [data-modal]');
    await submit('#modal-root [data-modal] form button.btn-primary');
    await page.goto(list, { waitUntil: 'networkidle0' });
    check(`${vp}: restore suppresses the address again, with its reason`, (await rowText(address)).includes('Complained'), { row: await rowText(address) });

    // 5. Import: a CSV file chosen in the picker is read into the text box; the report lists the skipped row.
    const csvPath = `${outDir}/mailkern-proof-${vp}-import.csv`;
    fs.writeFileSync(csvPath, `email,reason,note\n${imported[0]},hard bounce,Old provider\nnot-an-address,manual,\n${imported[1]},,\n${address},manual,\n`);
    await page.goto(`${list}/import`, { waitUntil: 'networkidle0' });
    const picker = await page.$('input[type="file"][data-file-into]');
    await picker.uploadFile(csvPath);
    await page.waitForFunction(() => document.querySelector('#f-csv').value.includes('not-an-address'));
    check(`${vp}: the chosen file's text is in the box`, (await page.$eval('#f-csv', (t) => t.value)).startsWith('email,reason,note'), {});
    await page.select('select[name="reason"]', 'unsubscribed');
    check(`${vp}: the import page fits the window`, await fits(), {});
    await shot(page, `5-import-${vp}`);
    await submit('[data-import-form] button.btn-primary');
    const report = await page.$$eval('[data-report]', (dds) => Object.fromEntries(dds.map((d) => [d.getAttribute('data-report'), d.textContent.trim()])));
    check(`${vp}: the report counts rows, added, already suppressed and skipped`, JSON.stringify(report) === JSON.stringify({ rows: '4', added: '2', already_suppressed: '1', skipped: '1' }), { report });
    const skipped = await page.$$eval('[data-skipped] tbody tr', (trs) => trs.map((tr) => tr.textContent.replace(/\s+/g, ' ').trim()));
    check(`${vp}: the skipped row is listed with its line and why`, skipped.length === 1 && skipped[0].includes('3') && skipped[0].includes('not-an-address') && skipped[0].includes('Not a valid'), { skipped });
    check(`${vp}: the report page fits the window`, await fits(), {});
    await shot(page, `6-import-report-${vp}`);
    await page.goto(list, { waitUntil: 'networkidle0' });
    check(`${vp}: the imported addresses are listed with source and reason`, (await rowText(imported[0])).includes('Hard bounce') && (await rowText(imported[0])).includes('Imported') && (await rowText(imported[1])).includes('Unsubscribed'), { one: await rowText(imported[0]), two: await rowText(imported[1]) });
    check(`${vp}: the list with the imports fits the window`, await fits(), {});
    await shot(page, `7-list-${vp}`);

    // 6. Export: the link downloads a CSV file of the tenant's active suppressions.
    const exportHref = await page.$eval('[data-header-link="export"]', (a) => a.getAttribute('href'));
    const download = await page.evaluate(async (href) => { const r = await fetch(href); return { status: r.status, type: r.headers.get('content-type'), disposition: r.headers.get('content-disposition'), text: await r.text() }; }, exportHref);
    check(`${vp}: Export CSV downloads a CSV file`, download.status === 200 && download.type === 'text/csv; charset=utf-8' && /^attachment; filename="suppressions-.*\.csv"$/.test(download.disposition || ''), { status: download.status, type: download.type, disposition: download.disposition });
    check(`${vp}: the file has the header and every active address`, download.text.startsWith('email,reason,source,note,created_at,deleted_at') && [address, ...imported].every((a) => download.text.includes(`\n${a},`)), { head: download.text.slice(0, 300) });

    // 7. Erase: release one imported address, then delete it permanently with the typed address.
    await openMenu(imported[1]);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="delete"]');
    await page.waitForSelector('#modal-root [data-modal]');
    await submit('#modal-root [data-modal] form button.btn-danger, #modal-root [data-modal] form button.btn-primary');
    await page.goto(`${list}?state=deleted`, { waitUntil: 'networkidle0' });
    await openMenu(imported[1]);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="delete-permanently"]');
    await page.waitForSelector('#modal-root [data-modal] [data-confirm="delete-permanently"]');
    const preview = await page.$eval('#modal-root [data-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the permanent delete says the address itself goes`, preview.includes('The address itself'), { preview: preview.slice(0, 300) });
    const disabledBefore = await page.$eval('#modal-root [data-confirm-submit]', (b) => b.disabled);
    await page.type('#modal-root #confirm-name', imported[1]);
    const disabledAfter = await page.$eval('#modal-root [data-confirm-submit]', (b) => b.disabled);
    check(`${vp}: the button works only once the address is typed`, disabledBefore === true && disabledAfter === false, { disabledBefore, disabledAfter });
    check(`${vp}: the permanent delete modal fits the window`, await modalFits(), {});
    await shot(page, `8-delete-permanently-${vp}`, false);
    await submit('#modal-root [data-confirm-submit]');
    check(`${vp}: the address is erased`, !(await names()).includes(imported[1]), { names: await names() });
    check(`${vp}: no browser dialog at any step`, dialogs.length === 0, { dialogs });
    fs.rmSync(csvPath, { force: true });
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-suppressions.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
