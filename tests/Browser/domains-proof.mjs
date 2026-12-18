// Real-browser proof of the sending domains pages (tests/Browser/README.md): headless Chrome, at a desktop
// and a phone width, connects SES, adds a sending domain on the tenant's new Domains tab, lands on the
// domain's page with the DNS records to publish and copies one, checks the domain from the row menu through
// the in-app modal, sees a domain whose records are published become verified, edits the MAIL FROM domain,
// restricts an API key to a domain, and deletes and permanently deletes a domain. AWS and DNS are the
// scripted fakes of tests/Fakes (RecordingSesClient, FakeDnsResolver): a domain whose name contains
// "published" has its records in "DNS" and SES sees them. Screenshots and a JSON report go to the out dir.
// Exits 1 when a check fails.
//
//   node domains-proof.mjs <base url> <seed.json> <out dir>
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
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/domains-${name}.png`, fullPage });
const tenantBase = `${base}/tenants/${seed.tenant}`;
const list = `${tenantBase}/domains`;
const secret = 'wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY';

// The copy buttons use the clipboard API, which browsers offer only on secure origins: the proof's server is
// plain HTTP inside Docker, so Chrome is told to treat it as secure, as HTTPS is in production.
const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox', `--unsafely-treat-insecure-origin-as-secure=${base}`] });
try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const context = await browser.createBrowserContext();
    await context.overridePermissions(base, ['clipboard-read', 'clipboard-write', 'clipboard-sanitized-write']);
    const page = await context.newPage();
    await page.setViewport(viewport);
    await page.setCookie({ name: 'mk_session', value: seed.token, url: base });
    const dialogs = [];
    page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth);
    const toast = (kind) => page.$$eval(`[data-toast="${kind}"] span`, (els) => els.map((e) => e.textContent.trim()));
    const state = () => page.$eval('[data-state]', (el) => ({ state: el.getAttribute('data-state'), badge: el.querySelector('[data-badge]')?.textContent.trim(), reason: el.querySelector('[data-state-reason]')?.textContent.trim() }));
    const records = () => page.$$eval('[data-records] tr[data-record]', (trs) => trs.map((tr) => ({ purpose: tr.getAttribute('data-record'), status: tr.getAttribute('data-record-status') })));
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
    const pending = `mailkern-proof-${vp}.example`;
    const published = `mailkern-proof-${vp}-published.example`;

    // 0. An SES connection to send through (the SES connections proof covers its pages).
    await page.goto(`${tenantBase}/ses-connections/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="name"]', `Production ${vp}`);
    await page.type('input[name="access_key_id"]', 'AKIAIOSFODNN7EXAMPLE');
    await page.type('input[name="secret_access_key"]', secret);
    await submit('main form button.btn-primary');

    // 1. The tab.
    await page.goto(list, { waitUntil: 'networkidle0' });
    const tab = await page.$eval('[data-tenant-tabs] a[aria-current="page"]', (a) => a.textContent.trim());
    check(`${vp}: the tenant has a "Domains" tab, open`, tab === 'Domains', { tab });
    check(`${vp}: the list fits the window`, await fits(), {});
    await shot(page, `1-list-${vp}`);

    // 2. The form: the connection picker offers the tenant's connections.
    await page.goto(`${list}/new`, { waitUntil: 'networkidle0' });
    const options = await page.$$eval('select[name="ses_connection_id"] option', (os) => os.map((o) => o.textContent.trim()));
    check(`${vp}: the form offers the tenant's SES connections with their region`, options.includes(`Production ${vp} (eu-west-1)`), { options });
    await page.select('select[name="ses_connection_id"]', await page.$$eval('select[name="ses_connection_id"] option', (os, n) => os.find((o) => o.textContent.trim() === n).value, `Production ${vp} (eu-west-1)`));
    await page.type('input[name="domain"]', `news@${pending}`);
    await submit('main form button.btn-primary');
    const fieldError = await page.$eval('[data-error-for="domain"]', (p) => p.textContent.trim());
    check(`${vp}: an e-mail address instead of a domain is refused under the field`, fieldError.includes('without the part before the @'), { fieldError });
    await page.$eval('input[name="domain"]', (i) => { i.value = ''; });
    await page.type('input[name="domain"]', pending);
    check(`${vp}: the form page fits the window`, await fits(), {});
    await shot(page, `2-form-${vp}`);

    // 3. Created and checked at once: the domain's page with the records to publish.
    await submit('main form button.btn-primary');
    check(`${vp}: adding lands on the domain's page`, /\/domains\/dom_[0-9A-Z]{26}$/.test(new URL(page.url()).pathname), { path: new URL(page.url()).pathname });
    check(`${vp}: the toast says to publish the records`, (await toast('ok')).some((t) => t.includes('Publish the DNS records below')), { ok: await toast('ok') });
    let s = await state();
    check(`${vp}: an unpublished domain is "Verifying" with what to do next`, s.state === 'verifying' && s.badge === 'Verifying' && s.reason.includes('3 DKIM records are not found'), s);
    let r = await records();
    check(`${vp}: six records: three DKIM, MAIL FROM MX and SPF, DMARC`, JSON.stringify(r.map((x) => x.purpose)) === JSON.stringify(['dkim', 'dkim', 'dkim', 'mail_from_mx', 'mail_from_spf', 'dmarc']), { r });
    check(`${vp}: each record was looked up and is missing`, r.every((x) => x.status === 'missing'), { r });
    const value = await page.$eval('[data-records] tr[data-record="dkim"] td:nth-child(3) code', (c) => c.textContent.trim());
    const copyValue = await page.$eval('[data-records] tr[data-record="dkim"] td:nth-child(3) button[data-copy]', (b) => b.getAttribute('data-copy'));
    await page.click(`[data-copy="${copyValue}"]`);
    await new Promise((res) => setTimeout(res, 300));
    const copied = await page.evaluate(async (sel) => ({ label: document.querySelector(`[data-copy="${sel}"]`).textContent.trim(), clip: await navigator.clipboard.readText().catch((e) => `unreadable: ${e.message}`) }), copyValue);
    check(`${vp}: "Copy" puts the DKIM record's value on the clipboard`, copied.label === 'Copied' && copied.clip === value && /\.dkim\.amazonses\.com$/.test(value), { copied, value });
    check(`${vp}: the domain's page fits the window`, await fits(), {});
    // Fitting the page is not enough: a table that scrolls inside its card would hide the names and values.
    const outside = await page.$$eval('[data-records] tr[data-record] code, [data-records] tr[data-record] button[data-copy]', (els) => {
      const vw = document.documentElement.clientWidth;
      return els.map((e) => ({ text: e.textContent.trim().slice(0, 40), right: Math.round(e.getBoundingClientRect().right), vw })).filter((x) => x.right > x.vw);
    });
    check(`${vp}: every record's name, value and Copy button are inside the window`, outside.length === 0, { outside });
    await shot(page, `3-records-${vp}`);
    const pendingPath = new URL(page.url()).pathname;

    // 4. The list: state and DKIM count in the row, "Check now" from the row menu through the in-app modal.
    await page.goto(list, { waitUntil: 'networkidle0' });
    const rowText = await (await rowOf(pending)).evaluate((tr) => tr.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the row shows the connection, the state and the DKIM count`, rowText.includes(`Production ${vp}`) && rowText.includes('Verifying') && rowText.includes('0 of 3 found'), { rowText });
    const items = await openMenu(pending);
    check(`${vp}: the row menu offers Edit, Check now and Delete`, JSON.stringify(items) === JSON.stringify(['Edit', 'Check now', 'Delete']), { items });
    await shot(page, `4-row-menu-${vp}`, false);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="check"]');
    await page.waitForSelector('#modal-root [data-modal] [data-confirm="check"]');
    const modalText = await page.$eval('#modal-root [data-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    check(`${vp}: "Check now" opens the in-app modal that says what it does`, modalText.includes(`Check "${pending}" now?`) && modalText.includes('Nothing is sent'), { modalText: modalText.slice(0, 160) });
    const panel = await page.$eval('#modal-root .modal-panel', (el) => { const b = el.getBoundingClientRect(); return { left: b.left, right: b.right, vw: document.documentElement.clientWidth }; });
    check(`${vp}: the modal fits the window`, panel.left >= 0 && panel.right <= panel.vw, panel);
    await shot(page, `5-check-modal-${vp}`, false);
    await submit('#modal-root [data-modal] form button.btn-primary');
    check(`${vp}: checking says the state found`, (await toast('ok')).includes('Checked. State: Verifying.'), { ok: await toast('ok') });

    // 5. A domain whose records are published: verified at once, every record found.
    await page.goto(`${list}/new`, { waitUntil: 'networkidle0' });
    await page.select('select[name="ses_connection_id"]', await page.$$eval('select[name="ses_connection_id"] option', (os, n) => os.find((o) => o.textContent.trim() === n).value, `Production ${vp} (eu-west-1)`));
    await page.type('input[name="domain"]', published);
    await submit('main form button.btn-primary');
    s = await state();
    check(`${vp}: a published domain is "Verified"`, s.state === 'verified' && s.badge === 'Verified' && s.reason.startsWith('Verified'), s);
    r = await records();
    check(`${vp}: every record of the published domain is found`, r.length === 6 && r.every((x) => x.status === 'found'), { r });
    await shot(page, `6-verified-${vp}`);
    await page.goto(list, { waitUntil: 'networkidle0' });
    const verifiedRow = await (await rowOf(published)).evaluate((tr) => tr.textContent.replace(/\s+/g, ' '));
    check(`${vp}: its row shows "Verified" and 3 of 3 DKIM records`, verifiedRow.includes('Verified') && verifiedRow.includes('3 of 3 found'), { verifiedRow });
    check(`${vp}: the list with both fits the window`, await fits(), {});
    await shot(page, `7-list-${vp}`);

    // 6. Edit: another MAIL FROM domain, and its records follow.
    await page.goto(`${base}${pendingPath}/edit`, { waitUntil: 'networkidle0' });
    check(`${vp}: the edit form keeps the domain name out of reach`, (await page.$('input[name="domain"]')) === null, {});
    await page.$eval('input[name="mail_from_domain"]', (i) => { i.value = ''; });
    await page.type('input[name="mail_from_domain"]', `bounce.${pending}`);
    await shot(page, `8-edit-${vp}`);
    await submit('main form button.btn-primary');
    await page.goto(`${base}${pendingPath}`, { waitUntil: 'networkidle0' });
    const mx = await page.$eval('[data-records] tr[data-record="mail_from_mx"] td:nth-child(2) code', (c) => c.textContent.trim());
    check(`${vp}: the MAIL FROM records follow the new domain`, mx === `bounce.${pending}`, { mx });

    // 7. An API key restricted to the verified domain.
    await page.goto(`${tenantBase}/api-keys/new`, { waitUntil: 'networkidle0' });
    const domainChoices = await page.$$eval('[data-field="domains"] label', (ls) => ls.map((l) => l.textContent.trim()));
    check(`${vp}: the API key form offers the tenant's domains`, domainChoices.includes(published) && domainChoices.includes(pending), { domainChoices });
    await page.type('input[name="name"]', `Newsletter ${vp}`);
    await page.click('input[name="domains_restricted"]');
    await page.evaluate((d) => { Array.from(document.querySelectorAll('[data-field="domains"] label')).find((l) => l.textContent.trim() === d).querySelector('input').click(); }, published);
    await shot(page, `9-key-domains-${vp}`);
    await Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click('main form button.btn-primary')]);
    await page.click('[data-secret-modal] [data-modal-close]').catch(() => {});

    // 8. Delete the unverified domain from the row menu, then delete it permanently from the Deleted tab.
    await page.goto(list, { waitUntil: 'networkidle0' });
    await openMenu(pending);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="delete"]');
    await page.waitForSelector('#modal-root [data-modal]');
    await submit('#modal-root [data-modal] form button.btn-danger, #modal-root [data-modal] form button.btn-primary');
    let names = await page.$$eval('tr[data-row] td:first-child', (tds) => tds.map((td) => td.textContent.trim()));
    check(`${vp}: the deleted domain left the list`, !names.includes(pending) && names.includes(published), { names });
    await page.goto(`${list}?state=deleted`, { waitUntil: 'networkidle0' });
    await openMenu(pending);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="delete-permanently"]');
    await page.waitForSelector('#modal-root [data-modal] [data-confirm="delete-permanently"]');
    const preview = await page.$eval('#modal-root [data-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the permanent delete says the records go and the SES identity stays`, preview.includes('DNS records Mailkern generated') && preview.includes('SES identity'), { preview: preview.slice(0, 300) });
    await page.type('#modal-root #confirm-name', pending);
    await shot(page, `10-delete-permanently-${vp}`, false);
    await submit('#modal-root [data-confirm-submit]');
    names = await page.$$eval('tr[data-row] td:first-child', (tds) => tds.map((td) => td.textContent.trim()));
    check(`${vp}: the domain is gone for good`, !names.includes(pending), { names });
    check(`${vp}: no browser dialog at any step`, dialogs.length === 0, { dialogs });
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-domains.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
