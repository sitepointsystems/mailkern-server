// Real-browser proof of the messages pages (tests/Browser/README.md): headless Chrome, at a desktop and a phone
// width, connects SES and adds a sending domain through their forms (the scripted fakes accept a key containing
// PROD and verify a domain named …published…), then opens the tenant's Messages tab, sends a message to two
// recipients from the form (after an inline error), reads each outcome (the scripted SES accepts one and refuses
// the address with "rejected" in it) and the timeline of the refused one, filters the list by state, schedules a
// message, edits its tags, cancels it from the row menu, hides and restores it, and erases it with the typed
// address. Every name and address is mailkern-proof-…; the domains are …example. Screenshots and a JSON report go
// to the out dir. Exits 1 when a check fails.
//
//   node messages-proof.mjs <base url> <seed.json> <out dir>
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
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/messages-${name}.png`, fullPage });
const tenantBase = `${base}/tenants/${seed.tenant}`;
const list = `${tenantBase}/messages`;
// An access key ID of the shape AWS issues, built here so no key-shaped literal sits in the file.
const keyId = (vp) => ['AK', 'IA', 'PROD', vp === 'desktop' ? 'PROOFDESKTOP' : 'PROOFPHONE00'].join('');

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
    const openMenuOf = async (toggle) => {
      await toggle.evaluate((b) => b.scrollIntoView({ block: 'center', inline: 'nearest' }));
      await new Promise((r) => setTimeout(r, 300));
      await toggle.click();
      await page.waitForSelector('[data-kebab-menu]:not([hidden])');
      return page.$$eval('[data-kebab-menu]:not([hidden]) [role="menuitem"]', (els) => els.map((e) => e.textContent.trim()));
    };
    const openMenu = async (name) => openMenuOf(await (await rowOf(name)).evaluateHandle((tr) => tr.querySelector('[data-kebab-toggle]')));
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    const modalFits = () => page.$eval('#modal-root .modal-panel', (el) => { const b = el.getBoundingClientRect(); return b.left >= 0 && b.right <= document.documentElement.clientWidth; });
    const fill = async (selector, value) => { await page.$eval(selector, (el) => { el.value = ''; }); await page.type(selector, value); };
    const domain = `mailkern-proof-${vp}-published.example`;
    const reader = `mailkern-proof-${vp}-reader@example.com`;
    const refused = `mailkern-proof-${vp}-rejected@example.com`;
    const later = `mailkern-proof-${vp}-later@example.com`;

    // 0. A working SES connection and a verified domain, through their own forms.
    await page.goto(`${tenantBase}/ses-connections/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="name"]', `mailkern-proof-${vp}`);
    await page.type('input[name="access_key_id"]', keyId(vp));
    await page.type('input[name="secret_access_key"]', `mailkern-proof-${vp}-secret-access-key`);
    await submit('main form button.btn-primary');
    await page.goto(`${tenantBase}/domains/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="domain"]', domain);
    await page.select('select[name="ses_connection_id"]', await page.$$eval('select[name="ses_connection_id"] option', (os, n) => os.find((o) => o.textContent.startsWith(n)).value, `mailkern-proof-${vp} `));
    await submit('main form button.btn-primary');
    const domainState = await page.$eval('[data-state]', (el) => el.getAttribute('data-state'));
    check(`${vp}: the sending domain is verified`, domainState === 'verified', { domainState });

    // 1. The tab, with Send message beside the title and the state filter beside the search.
    await page.goto(list, { waitUntil: 'networkidle0' });
    const tab = await page.$eval('[data-tenant-tabs] a[aria-current="page"]', (a) => a.textContent.trim());
    check(`${vp}: the tenant has a "Messages" tab, open`, tab === 'Messages', { tab });
    const actions = await page.$$eval('[data-header-actions] a', (as) => as.map((a) => a.textContent.trim()));
    check(`${vp}: the header offers Send message`, JSON.stringify(actions) === JSON.stringify(['Send message']), { actions });
    check(`${vp}: the list has a state filter`, (await page.$('select[data-filter="message_state"]')) !== null, {});
    check(`${vp}: the list fits the window`, await fits(), {});
    await shot(page, `1-list-${vp}`);

    // 2. Send: a from address on no domain of the tenant is refused under the field, and what was typed stays.
    await page.goto(`${list}/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="from"]', `news@mailkern-proof-${vp}-unknown.example`);
    await page.type('textarea[name="to"]', `${reader}\n${refused}`);
    await page.type('input[name="subject"]', 'Mailkern proof: winter news');
    await page.type('textarea[name="text"]', 'Hello from the proof.\nSecond line.');
    await page.type('textarea[name="tags"]', 'campaign=proof');
    await submit('main form button.btn-primary');
    const fromError = await page.$eval('[data-error-for="from"]', (p) => p.textContent.trim());
    check(`${vp}: a from address on no sending domain is refused under the field`, fromError.includes('not one of this tenant'), { fromError });
    const keptTo = await page.$eval('textarea[name="to"]', (t) => t.value);
    check(`${vp}: the form keeps what was typed`, keptTo.includes(reader) && keptTo.includes(refused), { keptTo });
    await fill('input[name="from"]', `news@${domain}`);
    await page.type('input[name="from_name"]', 'Mailkern proof');
    check(`${vp}: the form fits the window`, await fits(), {});
    await shot(page, `2-form-${vp}`);
    await submit('main form button.btn-primary');
    check(`${vp}: sending says one message per recipient`, (await toast('ok')).includes('2 messages queued, one per recipient.'), { ok: await toast('ok') });
    check(`${vp}: the list shows the submission only`, (await page.$('[data-filter-note="submission_id"]')) !== null, {});
    const accepted = await rowText(reader);
    const rejected = await rowText(refused);
    check(`${vp}: SES accepted one recipient`, accepted.includes('Accepted') && accepted.includes('Mailkern proof: winter news'), { accepted });
    check(`${vp}: SES refused the other`, rejected.includes('Rejected'), { rejected });
    check(`${vp}: the submission's list fits the window`, await fits(), {});
    await shot(page, `3-submission-${vp}`);

    // 3. The refused message: its page, the reason, the timeline with the SES call, and its menu.
    const refusedHref = await (await rowOf(refused)).evaluate((tr) => tr.querySelector('td a').getAttribute('href'));
    await page.goto(`${base}${refusedHref}`, { waitUntil: 'networkidle0' });
    const timeline = await page.$$eval('[data-timeline-item]', (lis) => lis.map((li) => li.getAttribute('data-timeline-item')));
    check(`${vp}: the timeline shows queued, the SES call and the outcome`, JSON.stringify(timeline) === JSON.stringify(['queued', 'attempt_rejected', 'rejected']), { timeline });
    const reason = await page.$eval('[data-reason]', (el) => el.textContent.trim());
    check(`${vp}: the reason is shown`, reason === 'invalid_recipient', { reason });
    const pageMenu = await openMenuOf(await page.$('[data-kebab-toggle]'));
    check(`${vp}: a refused message offers its submission and Delete`, JSON.stringify(pageMenu) === JSON.stringify(['All recipients of this submission', 'Delete']), { pageMenu });
    await page.keyboard.press('Escape');
    check(`${vp}: the message page fits the window`, await fits(), {});
    await shot(page, `4-message-${vp}`);

    // 4. The state filter.
    await page.goto(list, { waitUntil: 'networkidle0' });
    await page.select('select[data-filter="message_state"]', 'accepted');
    await submit('form[role="search"] button');
    const acceptedOnly = await names();
    check(`${vp}: filtering by Accepted lists only accepted messages`, acceptedOnly.includes(reader) && !acceptedOnly.includes(refused), { acceptedOnly });

    // 5. A scheduled message: edit its tags, then cancel it from the row menu through the in-app modal.
    await page.goto(`${list}/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="from"]', `news@${domain}`);
    await page.type('textarea[name="to"]', later);
    await page.type('input[name="subject"]', 'Mailkern proof: next week');
    await page.type('textarea[name="html"]', '<p>See you <strong>next week</strong>.</p>');
    const tomorrow = new Date(Date.now() + 2 * 86400000).toISOString().slice(0, 16);
    await page.$eval('input[name="scheduled_at"]', (i, v) => { i.value = v; }, tomorrow);
    await submit('main form button.btn-primary');
    check(`${vp}: one recipient goes to the message's page, queued`, (await page.$eval('[data-state]', (el) => el.getAttribute('data-state'))) === 'queued', {});
    const queuedMenu = await openMenuOf(await page.$('[data-kebab-toggle]'));
    check(`${vp}: a queued message offers Edit and Cancel sending`, JSON.stringify(queuedMenu) === JSON.stringify(['Edit', 'All recipients of this submission', 'Cancel sending']), { queuedMenu });
    await page.keyboard.press('Escape');
    await page.goto(`${page.url()}/edit`, { waitUntil: 'networkidle0' });
    await fill('textarea[name="tags"]', 'campaign=proof\nweek=next');
    await submit('main form button.btn-primary');
    check(`${vp}: the edit is saved`, (await toast('ok')).includes('Changes saved.'), { ok: await toast('ok') });
    const laterItems = await openMenu(later);
    check(`${vp}: the queued row offers Edit and Cancel sending, not Delete`, JSON.stringify(laterItems) === JSON.stringify(['Edit', 'Cancel sending']), { laterItems });
    await shot(page, `5-row-menu-${vp}`, false);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="cancel"]');
    await page.waitForSelector('#modal-root [data-modal] [data-confirm="cancel"]');
    const cancelText = await page.$eval('#modal-root [data-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    check(`${vp}: Cancel sending opens the in-app modal that says it will not be sent`, cancelText.includes(`will not be sent to ${later}`), { cancelText: cancelText.slice(0, 200) });
    check(`${vp}: the modal fits the window`, await modalFits(), {});
    await shot(page, `6-cancel-modal-${vp}`, false);
    await submit('#modal-root [data-modal] form button.btn-danger');
    check(`${vp}: cancelling says so`, (await toast('ok')).includes('Message cancelled. It will not be sent.'), { ok: await toast('ok') });
    check(`${vp}: the message is cancelled`, (await page.$eval('[data-state]', (el) => el.getAttribute('data-state'))) === 'cancelled', {});
    const tags = await page.$eval('[data-tags]', (el) => el.textContent.replace(/\s+/g, ' ').trim());
    check(`${vp}: the edited tags are kept`, tags.includes('week=next'), { tags });

    // 6. Hide it from the row menu, restore it, hide it again and erase it with the typed address.
    await page.goto(list, { waitUntil: 'networkidle0' });
    await openMenu(later);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="delete"]');
    await page.waitForSelector('#modal-root [data-modal]');
    await submit('#modal-root [data-modal] form button.btn-danger');
    check(`${vp}: the hidden message left the Active tab`, !(await names()).includes(later), { names: await names() });
    await page.goto(`${list}?state=deleted`, { waitUntil: 'networkidle0' });
    const deletedItems = await openMenu(later);
    check(`${vp}: a hidden message offers Restore and Delete permanently`, JSON.stringify(deletedItems) === JSON.stringify(['Restore', 'Delete permanently']), { deletedItems });
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="restore"]');
    await page.waitForSelector('#modal-root [data-modal]');
    await submit('#modal-root [data-modal] form button.btn-primary');
    await page.goto(list, { waitUntil: 'networkidle0' });
    check(`${vp}: restore shows it again`, (await names()).includes(later), { names: await names() });
    await openMenu(later);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="delete"]');
    await page.waitForSelector('#modal-root [data-modal]');
    await submit('#modal-root [data-modal] form button.btn-danger');
    await page.goto(`${list}?state=deleted`, { waitUntil: 'networkidle0' });
    await openMenu(later);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="delete-permanently"]');
    await page.waitForSelector('#modal-root [data-modal] [data-confirm="delete-permanently"]');
    const preview = await page.$eval('#modal-root [data-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the permanent delete says the MIME goes`, preview.includes('The message itself (its MIME)'), { preview: preview.slice(0, 300) });
    const disabledBefore = await page.$eval('#modal-root [data-confirm-submit]', (b) => b.disabled);
    await page.type('#modal-root #confirm-name', later);
    const disabledAfter = await page.$eval('#modal-root [data-confirm-submit]', (b) => b.disabled);
    check(`${vp}: the button works only once the address is typed`, disabledBefore === true && disabledAfter === false, { disabledBefore, disabledAfter });
    check(`${vp}: the permanent delete modal fits the window`, await modalFits(), {});
    await shot(page, `7-delete-permanently-${vp}`, false);
    await submit('#modal-root [data-confirm-submit]');
    check(`${vp}: the message is erased`, !(await names()).includes(later), { names: await names() });
    check(`${vp}: no browser dialog at any step`, dialogs.length === 0, { dialogs });
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-messages.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
