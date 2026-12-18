// Real-browser proof of the mailbox screens (M5.2, work item #445; tests/Browser/README.md): headless Chrome, at a
// desktop and a phone width, adds a mail domain and a mailbox with two aliases, a quota and its protocols, sees them
// in the list, edits the mailbox (a refused alias is named on its field, then the quota, the protocols and the
// aliases change), opens "App passwords" from the row menu, makes an app password and sees it once in the modal,
// sees it listed without it, and revokes it through the in-app modal that says what happens. Screenshots and a JSON
// report go to the out dir. Exits 1 when a check fails.
//
//   node mailboxes-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/mailboxes-${name}.png`, fullPage });
const tenantBase = `${base}/tenants/${seed.tenant}`;
const shape = /^[A-HJ-NP-Za-km-z2-9]{4}(-[A-HJ-NP-Za-km-z2-9]{4}){4}$/;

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
    const rowText = async (name) => (await rowOf(name)).evaluate((tr) => tr?.textContent.replace(/\s+/g, ' ').trim() ?? '');
    const openMenu = async (name) => {
      const row = await rowOf(name);
      await row.evaluate((tr) => tr.scrollIntoView({ block: 'center', inline: 'nearest' }));
      await new Promise((r) => setTimeout(r, 300));
      await (await row.evaluateHandle((tr) => tr.querySelector('[data-kebab-toggle]'))).click();
      await page.waitForSelector('[data-kebab-menu]:not([hidden])');
      return page.$$eval('[data-kebab-menu]:not([hidden]) [role="menuitem"]', (els) => els.map((e) => e.textContent.trim()));
    };
    const clickMenuItem = (label) => page.evaluate((l) => Array.from(document.querySelectorAll('[data-kebab-menu]:not([hidden]) [role="menuitem"]')).find((e) => e.textContent.trim() === l)?.click(), label);
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    const modalFits = () => page.$eval('#modal-root .modal-panel, [data-secret-modal] .modal-panel', (el) => { const b = el.getBoundingClientRect(); return { left: b.left, right: b.right, vw: document.documentElement.clientWidth }; });
    const setValue = (selector, value) => page.$eval(selector, (el, v) => { el.value = v; }, value);
    const domain = `mailboxes-proof-${vp}.example`;
    const address = `one@${domain}`;

    // 1. A mail domain, then a mailbox with two aliases, a quota of 512 MiB and IMAP and SMTP only.
    await page.goto(`${tenantBase}/mail-domains/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="domain"]', domain);
    await submit('main form button.btn-primary');
    await page.goto(`${tenantBase}/mailboxes/new`, { waitUntil: 'networkidle0' });
    const help = await page.$eval('[data-field="aliases"]', (f) => f.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the form has an Aliases field that says they only receive`, help.includes('one per line') && help.includes('receive only'), { help });
    await page.type('input[name="address"]', address);
    await setValue('textarea[name="aliases"]', `hello@${domain}\nSales@${domain}`);
    await page.type('input[name="password"]', 'proof only, thrown away');
    await setValue('input[name="bytes"]', '536870912');
    for (const p of ['pop3', 'jmap']) {
      await page.$eval(`input[name="protocols[]"][value="${p}"]`, (el) => { el.checked = false; });
    }
    await shot(page, `1-form-${vp}`);
    await submit('main form button.btn-primary');
    let text = await rowText(address);
    check(`${vp}: the row shows the address, both aliases in lower case, the quota and the protocols`, text.includes(`hello@${domain}`) && text.includes(`sales@${domain}`) && text.includes('512 MiB') && text.includes('imap') && text.includes('smtp') && !text.includes('pop3'), { text });
    check(`${vp}: the list fits the window`, await fits(), {});
    const items = await openMenu(address);
    check(`${vp}: the row menu offers Edit, App passwords and Delete`, ['Edit', 'App passwords', 'Delete'].every((i) => items.includes(i)), { items });
    await shot(page, `2-list-menu-${vp}`, false);

    // 2. Edit: an alias in a domain that is not the tenant's is refused on its field; then quota, protocols and aliases change.
    await Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), clickMenuItem('Edit')]);
    const aliases = await page.$eval('textarea[name="aliases"]', (t) => t.value);
    check(`${vp}: the edit form holds the aliases, one a line`, aliases === `hello@${domain}\nsales@${domain}`, { aliases });
    await setValue('textarea[name="aliases"]', `hello@${domain}\nhello@elsewhere.example.org`);
    await submit('main form button.btn-primary');
    const error = await page.$eval('[data-error-for="aliases"]', (p) => p.textContent.trim()).catch(() => '');
    check(`${vp}: a refused alias is named on the Aliases field`, error.includes("not one of this tenant's mail domains"), { error });
    await shot(page, `3-alias-refused-${vp}`);
    await setValue('textarea[name="aliases"]', `hello@${domain}\ninfo@${domain}`);
    await setValue('input[name="bytes"]', '1073741824');
    await page.$eval('input[name="protocols[]"][value="pop3"]', (el) => { el.checked = true; });
    await submit('main form button.btn-primary');
    text = await rowText(address);
    check(`${vp}: the saved row shows the new aliases, 1 GiB and POP3`, text.includes(`info@${domain}`) && !text.includes(`sales@${domain}`) && text.includes('1024 MiB') && text.includes('pop3'), { text });
    await shot(page, `4-saved-${vp}`);

    // 3. App passwords: from the row menu; one made and shown once.
    await openMenu(address);
    await Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), clickMenuItem('App passwords')]);
    const heading = await page.$eval('h1', (h) => h.textContent.trim());
    const of = await page.$eval('[data-mailbox-address]', (s) => s.textContent.trim());
    check(`${vp}: the App passwords page of the mailbox opens, empty`, heading === 'App passwords' && of === address && (await page.$('[data-empty]')) !== null, { heading, of });
    check(`${vp}: the empty page fits the window`, await fits(), {});
    await shot(page, `5-empty-${vp}`);
    await page.type('[data-app-password-form] input[name="name"]', 'Phone');
    await submit('[data-app-password-form] button');
    await page.waitForSelector('[data-secret-modal]');
    const password = await page.$eval('#new-secret', (p) => p.textContent.trim());
    const modalText = await page.$eval('[data-secret-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the new app password is shown once, in five groups of four`, shape.test(password) && modalText.includes('only time the app password "Phone" is shown'), { modalText: modalText.slice(0, 200) });
    const panel = await modalFits();
    check(`${vp}: the password modal fits the window`, panel.left >= 0 && panel.right <= panel.vw, panel);
    await shot(page, `6-shown-once-${vp}`, false);
    await page.click('[data-secret-modal] [data-modal-close]');
    await page.goto(page.url(), { waitUntil: 'networkidle0' }); // a GET: reloading would send the form again
    const body = await page.content();
    check(`${vp}: reloaded, the page no longer has the password`, !body.includes(password), {});
    text = await rowText('Phone');
    check(`${vp}: the row names it and says it was never used`, text.startsWith('Phone') && text.includes('Never'), { text });
    await shot(page, `7-listed-${vp}`);

    // 4. Revoke through the modal.
    const revokeItems = await openMenu('Phone');
    check(`${vp}: its row menu offers Revoke`, revokeItems.length === 1 && revokeItems[0] === 'Revoke', { revokeItems });
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="revoke"]');
    await page.waitForSelector('#modal-root [data-modal] [data-confirm="revoke"]');
    const revokeText = await page.$eval('#modal-root [data-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the modal asks before revoking and says what happens`, revokeText.includes('Revoke the app password "Phone"?') && revokeText.includes('cannot be undone'), { revokeText: revokeText.slice(0, 200) });
    const revokePanel = await modalFits();
    check(`${vp}: the revoke modal fits the window`, revokePanel.left >= 0 && revokePanel.right <= revokePanel.vw, revokePanel);
    await shot(page, `8-revoke-modal-${vp}`, false);
    await submit('#modal-root [data-modal] form button.btn-danger');
    check(`${vp}: revoked: the toast says so and the list is empty again`, (await toast('ok')).some((t) => t.startsWith('App password revoked')) && (await page.$('[data-empty]')) !== null, { ok: await toast('ok') });
    await shot(page, `9-revoked-${vp}`);
    check(`${vp}: no browser dialog at any step`, dialogs.length === 0, { dialogs });
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-mailboxes.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
