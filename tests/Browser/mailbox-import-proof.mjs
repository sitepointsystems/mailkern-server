// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Real-browser proof of "Import mail" on a mailbox (M8.5 slice I4, work item #898; tests/Browser/README.md): headless
// Chrome at 1440 and 375 px wide, on the imports mailbox-import-proof.seed.php made. From the mailbox's page it opens
// "Import mail": the two ways to start; an IMAP server given as an address is refused under its field and the
// password is not put back; a start on this server (it has no mail server) is refused with the reason on top. A
// Microsoft 365 import waiting for its sign-in shows the code, where to enter it and a copy button, and the page reloads
// itself. A running import shows its progress; Pause, Resume and Cancel (through its in-app modal) work, each with
// its toast. A paused one says the mailbox is full. A finished one shows its report with the errors, Catch up with
// the account filled in, and every import of the mailbox. Every page fits its width, and no browser dialog is used.
// Screenshots and a JSON report go to the out dir. Exits 1 when a check fails.
//
//   node mailbox-import-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { w1440: { width: 1440, height: 900 }, w375: { width: 375, height: 812, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/import-${name}.png`, fullPage });
const mailboxes = `${base}/tenants/${seed.tenant}/mailboxes`;

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
const dialogs = [];
try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const ids = seed.imports[vp];
    const context = await browser.createBrowserContext();
    const page = await context.newPage();
    await page.setViewport(viewport);
    await page.setCookie({ name: 'mk_session', value: seed.token, url: base });
    page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth);
    const text = (selector) => page.$eval(selector, (el) => el.textContent.replace(/\s+/g, ' ').trim()).catch(() => '');
    const texts = (selector) => page.$$eval(selector, (els) => els.map((e) => e.textContent.replace(/\s+/g, ' ').trim()));
    const attr = (selector, name) => page.$eval(selector, (el, n) => el.getAttribute(n), name).catch(() => null);
    const toast = (kind) => texts(`[data-toast="${kind}"] span`);
    const go = (url) => page.goto(url, { waitUntil: 'networkidle0' });
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    const importOf = (id) => `${mailboxes}/${id}/import`;

    // 1. From the mailbox's page to Import mail: the two ways to start.
    await go(`${mailboxes}/${ids.fresh}`);
    check(`${vp}: the mailbox's page links to Import mail`, (await attr('[data-import-link] a', 'href')) === `/tenants/${seed.tenant}/mailboxes/${ids.fresh}/import`, {});
    await submit('[data-import-link] a');
    check(`${vp}: Import mail opens`, new URL(page.url()).pathname.endsWith('/import') && (await text('h1')) === 'Import mail', { url: page.url() });
    check(`${vp}: two ways to start`, JSON.stringify(await page.$$eval('[data-start]', (els) => els.map((e) => e.getAttribute('data-start')))) === '["microsoft_365","imap"]', {});
    check(`${vp}: says nothing is filtered, sent or deleted`, (await text('[data-import-intro]')).includes('nothing is sent') && (await text('[data-import-intro]')).includes('Nothing is deleted'), {});
    check(`${vp}: the start page fits`, await fits(), {});
    await shot(page, `1-start-${vp}`);

    // 2. An IMAP server given as an address: refused under the field, the password not put back.
    await page.type('input[name="host"]', '192.0.2.1');
    await page.type('input[name="username"]', `person-${vp}@example.com`);
    await page.type('input[name="password"]', 'proof only, thrown away');
    await submit('[data-imap-form] button.btn-primary');
    const hostError = await text('[data-error-for="host"]');
    check(`${vp}: an address is refused under the host`, hostError.includes('must be a domain name'), { hostError });
    check(`${vp}: what was typed stays, but the password`, (await attr('input[name="host"]', 'value')) === '192.0.2.1' && (await attr('input[name="username"]', 'value')) === `person-${vp}@example.com` && (await page.$eval('input[name="password"]', (i) => i.value)) === '', {});
    check(`${vp}: the refused form fits`, await fits(), {});
    await shot(page, `2-refused-${vp}`);

    // 3. A good-looking start on a server with no mail server: refused with the reason on top, no import made.
    await page.$eval('input[name="host"]', (i) => { i.value = 'imap.example.com'; });
    await page.type('input[name="password"]', 'proof only, thrown away');
    await submit('[data-imap-form] button.btn-primary');
    const formError = await text('[data-form-error]');
    check(`${vp}: a source not available here is said on top`, formError.includes('not available on this installation'), { formError });
    check(`${vp}: no import was made`, (await page.$('[data-current-import]')) === null, {});

    // 4. Waiting for the sign-in: the code, where to enter it, a copy button, and the page reloads itself.
    await go(importOf(ids.code));
    const code = await text('[data-user-code]');
    check(`${vp}: the code is shown`, /^FAKE-\d{4}$/.test(code), { code });
    check(`${vp}: where to enter it, in a new tab`, (await attr('[data-sign-in-uri]', 'href')) === 'https://login.example.com/device' && (await attr('[data-sign-in-uri]', 'target')) === '_blank', {});
    check(`${vp}: a copy button for the code`, (await page.$('button[data-copy="#import-code"]')) !== null, {});
    check(`${vp}: until when it works`, (await text('[data-sign-in-expires]')).includes('The code works until'), {});
    check(`${vp}: no form while it waits`, (await page.$('[data-start]')) === null, {});
    check(`${vp}: the code page fits`, await fits(), {});
    await shot(page, `3-code-${vp}`);
    if (vp === 'w1440') {
      await page.evaluate(() => { window.mkProofMarker = true; });
      await page.waitForFunction(() => window.mkProofMarker !== true, { timeout: 25000 }).catch(() => {});
      check('the waiting page reloads itself', await page.evaluate(() => window.mkProofMarker !== true), {});
    }

    // 5. Running: the progress, then Pause, Resume and Cancel.
    await go(importOf(ids.running));
    const counts = await page.$$eval('[data-progress] [data-count] p:nth-child(2)', (els) => els.map((e) => e.textContent.replace(/\s+/g, ' ').trim()));
    check(`${vp}: the progress in numbers`, JSON.stringify(counts) === JSON.stringify(['5 of 12', '1,234', '5 MiB', '2']), { counts });
    check(`${vp}: a meter for the folders`, (await attr('[data-count="folders"] meter', 'value')) === '5' && (await attr('[data-count="folders"] meter', 'max')) === '12', {});
    check(`${vp}: the last error, without content`, (await text('[data-last-error]')) === 'Last error: the source could not give a message', {});
    check(`${vp}: the account signed in`, (await text('[data-current-import] h2')).includes(`person-${vp}@example.com`), {});
    check(`${vp}: the running page fits`, await fits(), {});
    await shot(page, `4-running-${vp}`);
    await submit('[data-action="pause"]');
    check(`${vp}: paused, with its toast`, (await attr('[data-current-import]', 'data-state')) === 'paused' && (await toast('ok')).some((t) => t.startsWith('Import paused')), { toasts: await toast('ok') });
    check(`${vp}: a paused import offers Resume`, (await page.$('[data-action="resume"]')) !== null && (await page.$('[data-action="pause"]')) === null, {});
    await shot(page, `5-paused-${vp}`);
    await submit('[data-action="resume"]');
    check(`${vp}: resumed: queued again`, (await attr('[data-current-import]', 'data-state')) === 'queued' && (await toast('ok')).some((t) => t.startsWith('Import resumed')), {});
    await page.click('[data-import-actions] [data-kebab-toggle]');
    await page.waitForSelector('[data-kebab-menu]:not([hidden])');
    check(`${vp}: Cancel import is in the ⋮ menu`, JSON.stringify(await texts('[data-kebab-menu]:not([hidden]) [role="menuitem"]')) === '["Cancel import"]', {});
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="cancel"]');
    await page.waitForSelector('#modal-root [data-confirm="cancel-import"]');
    const modal = await text('#modal-root [data-confirm="cancel-import"]');
    check(`${vp}: the cancel modal says what stays`, modal.includes('1,234 messages that came over stay in the mailbox') && modal.includes('nothing is deleted at the source'), { modal });
    check(`${vp}: the modal fits`, await page.$eval('#modal-root .modal-panel', (el) => { const b = el.getBoundingClientRect(); return b.left >= 0 && b.right <= document.documentElement.clientWidth; }), {});
    await new Promise((r) => setTimeout(r, 400)); // the modal's fade-in
    await shot(page, `6-cancel-modal-${vp}`, false);
    await submit('#modal-root [data-confirm="cancel-import"] button.btn-danger');
    check(`${vp}: cancelled: the report`, (await attr('[data-report]', 'data-state')) === 'cancelled' && (await toast('ok')).some((t) => t.startsWith('Import cancelled')), {});
    check(`${vp}: after a cancel, Start again`, (await text('[data-catch-up] button')) === 'Start again', {});
    check(`${vp}: and the form again`, (await page.$$('[data-start]')).length === 2, {});
    await shot(page, `7-cancelled-${vp}`);

    // 6. Paused because the mailbox is full.
    await go(importOf(ids.full));
    check(`${vp}: a full mailbox is said, with what to do`, (await text('[data-state-text]')).includes('The mailbox is full. Raise its quota'), { text: await text('[data-state-text]') });
    check(`${vp}: the full page fits`, await fits(), {});
    await shot(page, `8-quota-full-${vp}`);

    // 7. Finished: the report, every import, Catch up with the account filled in.
    await go(importOf(ids.done));
    check(`${vp}: the report`, (await attr('[data-report]', 'data-state')) === 'finished' && (await text('[data-report-messages]')) === '2,480 (310 MiB)' && (await text('[data-report-folders]')) === '6 of 6', {});
    check(`${vp}: the errors, without content`, (await text('[data-report-errors]')) === '3 messages could not be brought over and were left out' && (await text('[data-report] [data-last-error]')) === 'a message too large for the mailbox', {});
    check(`${vp}: every import of the mailbox`, (await page.$$('table[data-resource="mailbox_imports"] tr[data-row]')).length === 2, {});
    check(`${vp}: the report page fits`, await fits(), {});
    await shot(page, `9-report-${vp}`);
    await submit('[data-catch-up] a');
    check(`${vp}: Catch up fills in the account`, (await attr('input[name="host"]', 'value')) === 'imap.example.com' && (await attr('input[name="username"]', 'value')) === `done-${vp}@example.com` && (await page.$eval('input[name="password"]', (i) => i.value)) === '', {});
    check(`${vp}: and asks for the password`, (await text('[data-imap-form] button.btn-primary')) === 'Catch up' && (await text('#imap h2')).startsWith('Catch up from'), {});
    await shot(page, `10-catch-up-${vp}`);

    await context.close();
  }
  check('no browser dialog was used', dialogs.length === 0, { dialogs });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-import.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
