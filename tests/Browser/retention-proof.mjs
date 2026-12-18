// Real-browser proof of the retention settings (slice 13, work item #27, tests/Browser/README.md): headless Chrome,
// at a desktop and a phone width. As the seed's operator it opens the seed tenant's form, finds the two retention
// fields empty and the Tenants list's "Kept" column at Mailkern's defaults (bodies 3 days, ledger 30). Keeping bodies
// longer than the ledger is refused with the message under the field and what was typed kept; a valid setting is
// saved and shown in the list and on the form again. Then, as the parent's owner, it makes a child tenant
// (mailkern-proof-…), which shows its parent's setting until it has its own, and gives it a ledger of its own.
// Last, the tenant's fields are emptied: back to the defaults. Screenshots and a JSON report go to the out dir.
// Exits 1 when a check fails.
//
//   node retention-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/retention-${name}.png`, fullPage });

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
const dialogs = [];

try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const context = await browser.createBrowserContext();
    const page = await context.newPage();
    await page.setViewport(viewport);
    await page.setCookie({ name: 'mk_session', value: seed.token, url: base });
    page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth);
    const submit = () => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click('main form button.btn-primary')]);
    const value = (name) => page.$eval(`input[name="${name}"]`, (i) => i.value).catch(() => null);
    const fill = (fields) => page.evaluate((f) => { for (const [n, v] of Object.entries(f)) document.querySelector(`input[name="${n}"]`).value = v; }, fields);
    const kept = (text) => page.evaluate((t) => {
      const row = Array.from(document.querySelectorAll('tr[data-row]')).find((tr) => tr.textContent.includes(t));
      return row?.querySelector('[data-retention]')?.textContent.replace(/\s+/g, ' ').trim() ?? null;
    }, text);
    const tenantForm = `${base}/tenants/${seed.tenant}/edit`;
    const [bodies, ledger] = vp === 'desktop' ? ['7', '90'] : ['5', '60'];

    // 1. The tenant's form: two number fields, empty; the list shows the defaults.
    await page.goto(`${base}/tenants`, { waitUntil: 'networkidle0' });
    check(`${vp}: the Tenants list has a "Kept" column`, (await page.$$eval('th', (ths) => ths.map((t) => t.textContent.trim()))).includes('Kept'), {});
    check(`${vp}: Acme is kept for the defaults`, (await kept('Acme')) === 'Bodies 3 d · ledger 30 d', { kept: await kept('Acme') });
    check(`${vp}: the list fits the window`, await fits(), {});
    await shot(page, `1-defaults-${vp}`);
    await page.goto(tenantForm, { waitUntil: 'networkidle0' });
    check(`${vp}: the form has both retention fields, empty`, (await value('message_bodies_days')) === '' && (await value('ledger_days')) === '', {});
    check(`${vp}: they are number fields`, await page.$$eval('input[name="message_bodies_days"], input[name="ledger_days"]', (is) => is.every((i) => i.type === 'number')), {});
    const labels = await page.$$eval('label', (ls) => ls.map((l) => l.textContent.replace(/\s+/g, ' ').trim()));
    check(`${vp}: the fields are labelled`, labels.some((l) => l.includes('Keep message bodies (days)')) && labels.some((l) => l.includes('Keep the ledger (days)')), { labels });

    // 2. Bodies longer than the ledger: refused under the field, what was typed kept.
    await fill({ message_bodies_days: '40', ledger_days: '20' });
    await submit();
    const error = await page.$eval('[data-error-for="message_bodies_days"]', (e) => e.textContent.trim()).catch(() => '');
    check(`${vp}: bodies longer than the ledger are refused`, error.includes('cannot be kept longer than the ledger'), { error });
    check(`${vp}: what was typed stays`, (await value('message_bodies_days')) === '40' && (await value('ledger_days')) === '20', {});
    check(`${vp}: the refused form fits the window`, await fits(), {});
    await shot(page, `2-refused-${vp}`);

    // 3. A valid setting is saved, shown in the list and on the form again.
    await fill({ message_bodies_days: bodies, ledger_days: ledger });
    await submit();
    check(`${vp}: saved, back on the list`, new URL(page.url()).pathname === '/tenants', { path: new URL(page.url()).pathname });
    check(`${vp}: the list shows the new setting`, (await kept('Acme')) === `Bodies ${bodies} d · ledger ${ledger} d`, { kept: await kept('Acme') });
    await shot(page, `3-saved-${vp}`);
    await page.goto(tenantForm, { waitUntil: 'networkidle0' });
    check(`${vp}: the form shows it again`, (await value('message_bodies_days')) === bodies && (await value('ledger_days')) === ledger, {});

    // 4. A child tenant: its parent's setting until it has its own.
    const child = `mailkern-proof-${vp}-child`;
    await page.goto(`${base}/tenants/${seed.tenant}/children/new`, { waitUntil: 'networkidle0' });
    const blankHint = await page.evaluate(() => document.body.innerText.includes("keep this tenant's setting"));
    check(`${vp}: the child's form says an empty field keeps the parent's setting`, blankHint, {});
    await page.type('input[name="name"]', child);
    await submit();
    check(`${vp}: a new child keeps its parent's setting`, (await kept(child)) === `Bodies ${bodies} d · ledger ${ledger} d`, { kept: await kept(child) });
    const childUrl = await page.evaluate((t) => Array.from(document.querySelectorAll('tr[data-row]')).find((tr) => tr.textContent.includes(t))?.getAttribute('data-row'), child);
    await page.goto(`${base}/tenants/${seed.tenant}/children/${childUrl}/edit`, { waitUntil: 'networkidle0' });
    await fill({ ledger_days: '14' });
    await submit();
    check(`${vp}: a child's own ledger, its parent's bodies`, (await kept(child)) === `Bodies ${bodies} d · ledger 14 d`, { kept: await kept(child) });
    check(`${vp}: the children list fits the window`, await fits(), {});
    await shot(page, `4-child-${vp}`);

    // 5. Emptied: back to the defaults, for the next width.
    await page.goto(tenantForm, { waitUntil: 'networkidle0' });
    await fill({ message_bodies_days: '', ledger_days: '' });
    await submit();
    check(`${vp}: emptied fields bring back the defaults`, (await kept('Acme')) === 'Bodies 3 d · ledger 30 d', { kept: await kept('Acme') });

    // Everything this run made lives in the proof's own database, which bin/proof removes with its containers.
    await context.close();
  }
  check('no browser dialog was used', dialogs.length === 0, { dialogs });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-retention.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
