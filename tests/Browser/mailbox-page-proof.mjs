// Real-browser proof of the mailbox's page and its switches (M5.3, work item #446; tests/Browser/README.md): headless
// Chrome, at a desktop and a phone width, adds a mail domain and a mailbox with send limits, opens the mailbox's page
// from its address in the list (logins, what it receives, its sending with meters, nothing sent yet), makes two app
// passwords, then from the page's menu pauses the mailbox and revokes its app passwords in the same modal, resumes it,
// pauses and resumes its sending from the row menu (the list is where it comes back to), and revokes all app
// passwords through their own modal. Each switch goes through an in-app modal that says what happens. Screenshots and
// a JSON report go to the out dir. Exits 1 when a check fails.
//
//   node mailbox-page-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/mailbox-page-${name}.png`, fullPage });
const tenantBase = `${base}/tenants/${seed.tenant}`;
const list = `${tenantBase}/mailboxes`;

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
    const text = (selector) => page.$eval(selector, (el) => el.textContent.replace(/\s+/g, ' ').trim()).catch(() => '');
    const rowOf = (name) => page.evaluateHandle((n) => Array.from(document.querySelectorAll('tr[data-row]')).find((tr) => tr.querySelector('td')?.textContent.trim() === n), name);
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    const modalFits = () => page.$eval('#modal-root .modal-panel', (el) => { const b = el.getBoundingClientRect(); return { left: b.left, right: b.right, vw: document.documentElement.clientWidth }; });
    const openPageMenu = async () => {
      await page.evaluate(() => window.scrollTo(0, 0));
      await page.click('[data-kebab-toggle]');
      await page.waitForSelector('[data-kebab-menu]:not([hidden])');
      return page.$$eval('[data-kebab-menu]:not([hidden]) [role="menuitem"]', (els) => els.map((e) => e.textContent.trim()));
    };
    const openRowMenu = async (name) => {
      const row = await rowOf(name);
      await row.evaluate((tr) => tr.scrollIntoView({ block: 'center', inline: 'nearest' }));
      await new Promise((r) => setTimeout(r, 300));
      await (await row.evaluateHandle((tr) => tr.querySelector('[data-kebab-toggle]'))).click();
      await page.waitForSelector('[data-kebab-menu]:not([hidden])');
      return page.$$eval('[data-kebab-menu]:not([hidden]) [role="menuitem"]', (els) => els.map((e) => e.textContent.trim()));
    };
    const openModal = async (action, kind) => {
      await page.click(`[data-kebab-menu]:not([hidden]) [data-action="${action}"]`);
      await page.waitForSelector(`#modal-root [data-modal] [data-confirm="${kind}"]`);
      return page.$eval('#modal-root [data-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    };
    const domain = `mailbox-page-proof-${vp}.example`;
    const address = `one@${domain}`;

    // 1. A domain and a mailbox with send limits of 40 an hour and 300 a day.
    await page.goto(`${tenantBase}/mail-domains/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="domain"]', domain);
    await submit('main form button.btn-primary');
    await page.goto(`${list}/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="address"]', address);
    await page.type('input[name="password"]', 'proof only, thrown away');
    await page.type('input[name="per_hour"]', '40');
    await page.type('input[name="per_day"]', '300');
    await submit('main form button.btn-primary');

    // 2. Its page, from the address in the list.
    const href = await (await rowOf(address)).evaluate((tr) => tr.querySelector('a')?.getAttribute('href'));
    check(`${vp}: the address in the list links to the mailbox's page`, typeof href === 'string' && href.startsWith(`/tenants/${seed.tenant}/mailboxes/mbx_`), { href });
    const at = `${base}${href}`;
    await page.goto(at, { waitUntil: 'networkidle0' });
    const meters = await page.$$eval('[data-meter] meter', (ms) => ms.map((m) => [m.closest('[data-meter]').getAttribute('data-meter'), m.getAttribute('value'), m.getAttribute('max')]));
    check(`${vp}: the page shows the three meters at zero against the limits`, JSON.stringify(meters) === JSON.stringify([['hour', '0', '40'], ['day', '0', '300'], ['new', '0', '200']]), { meters });
    check(`${vp}: nothing sent in the last 24 hours`, (await page.$('[data-no-hours]')) !== null, {});
    check(`${vp}: logins: active, every protocol, no app passwords`, (await text('[data-logins]')).includes('Active') && (await text('[data-logins]')).includes('IMAP, POP3, SMTP, JMAP') && (await text('[data-app-password-count]')) === 'No app passwords', { logins: await text('[data-logins]') });
    check(`${vp}: the page fits the window`, await fits(), {});
    await shot(page, `1-page-${vp}`);

    // 3. Two app passwords, then pause the mailbox from the page's menu, revoking them in the same modal.
    for (const name of ['Phone', 'Laptop']) {
      await page.goto(`${at}/app-passwords`, { waitUntil: 'networkidle0' });
      await page.type('[data-app-password-form] input[name="name"]', name);
      await submit('[data-app-password-form] button');
    }
    await page.goto(at, { waitUntil: 'networkidle0' });
    check(`${vp}: the page counts 2 app passwords`, (await text('[data-app-password-count]')) === '2 app passwords', { count: await text('[data-app-password-count]') });
    const items = await openPageMenu();
    check(`${vp}: the page's menu offers Edit, App passwords and the three switches`, JSON.stringify(items) === JSON.stringify(['Edit', 'App passwords', 'Pause mailbox', 'Pause sending', 'Revoke all app passwords']), { items });
    await shot(page, `2-menu-${vp}`, false);
    const pauseText = await openModal('state', 'state');
    check(`${vp}: the pause modal says what happens and offers to revoke the 2 app passwords`, pauseText.includes(`Pause the mailbox "${address}"?`) && pauseText.includes('Mail for it still arrives') && pauseText.includes('Also revoke its 2 app passwords'), { pauseText: pauseText.slice(0, 260) });
    const panel = await modalFits();
    check(`${vp}: the modal fits the window`, panel.left >= 0 && panel.right <= panel.vw, panel);
    await page.click('#modal-root [data-modal] input[name="revoke_app_passwords"]');
    await shot(page, `3-pause-modal-${vp}`, false);
    await submit('#modal-root [data-modal] form button.btn-danger');
    const ok = await toast('ok');
    check(`${vp}: paused, and the toast says its 2 app passwords are revoked`, ok.some((t) => t.startsWith('Mailbox paused') && t.includes('All 2 of its app passwords are revoked')), { ok });
    check(`${vp}: back on the page, the banner says it cannot log in and no app password is left`, (await text('[data-paused-banner]')).includes('cannot log in') && (await text('[data-app-password-count]')) === 'No app passwords', { banner: await text('[data-paused-banner]') });
    await shot(page, `4-paused-${vp}`);

    // 4. Resume it from the page's menu.
    await openPageMenu();
    const resumeText = await openModal('state', 'state');
    check(`${vp}: the resume modal asks first`, resumeText.includes(`Resume the mailbox "${address}"?`), { resumeText: resumeText.slice(0, 200) });
    await submit('#modal-root [data-modal] form button.btn-primary');
    check(`${vp}: resumed: no banner`, (await page.$('[data-paused-banner]')) === null && (await toast('ok')).some((t) => t.startsWith('Mailbox resumed')), { ok: await toast('ok') });

    // 5. Pause sending from the row menu: back to the list, where the row says so; resume it there.
    await page.goto(list, { waitUntil: 'networkidle0' });
    await openRowMenu(address);
    const sendText = await openModal('sending', 'sending');
    check(`${vp}: the pause-sending modal says it still logs in and receives`, sendText.includes(`Pause sending for "${address}"?`) && sendText.includes('still logs in'), { sendText: sendText.slice(0, 220) });
    await shot(page, `5-sending-modal-${vp}`, false);
    await submit('#modal-root [data-modal] form button.btn-danger');
    check(`${vp}: back on the list, the row shows it paused for sending`, page.url().split('?')[0] === list && (await (await rowOf(address)).evaluate((tr) => tr.textContent)).includes('Paused for sending'), { url: page.url() });
    await shot(page, `6-list-paused-${vp}`);
    await openRowMenu(address);
    const again = await openModal('sending', 'sending');
    check(`${vp}: the resume modal names why it was paused`, again.includes('It was paused because paused by'), { again: again.slice(0, 220) });
    await submit('#modal-root [data-modal] form button.btn-primary');
    check(`${vp}: sending resumed`, (await toast('ok')).some((t) => t.startsWith('Sending resumed')), { ok: await toast('ok') });

    // 6. Revoke all app passwords through their own modal.
    await page.goto(`${at}/app-passwords`, { waitUntil: 'networkidle0' });
    await page.type('[data-app-password-form] input[name="name"]', 'Tablet');
    await submit('[data-app-password-form] button');
    await page.goto(at, { waitUntil: 'networkidle0' });
    await openPageMenu();
    const revokeText = await openModal('revoke-all', 'revoke-all');
    check(`${vp}: the revoke-all modal counts them and says the own password stays`, revokeText.includes('Revoke all 1 app password of') && revokeText.includes("own password keeps working"), { revokeText: revokeText.slice(0, 220) });
    await shot(page, `7-revoke-all-modal-${vp}`, false);
    await submit('#modal-root [data-modal] form button.btn-danger');
    check(`${vp}: revoked, back on the page`, (await toast('ok')).some((t) => t.startsWith('Its app password is revoked')) && (await text('[data-app-password-count]')) === 'No app passwords', { ok: await toast('ok') });
    check(`${vp}: the page still fits the window`, await fits(), {});
    await shot(page, `8-done-${vp}`);
    check(`${vp}: no browser dialog at any step`, dialogs.length === 0, { dialogs });
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-mailbox-page.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
