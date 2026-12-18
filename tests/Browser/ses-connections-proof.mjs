// Real-browser proof of the SES connections pages (tests/Browser/README.md): headless Chrome, at a desktop
// and a phone width, connects SES on a tenant's new tab with the IAM policy beside the form, lands on the
// connection's page, checks it from the row menu through the in-app modal, gives it a production key
// through Edit, sees a refused key explained, and deletes a connection. AWS is the scripted fake of
// tests/Fakes/RecordingSesClient.php: the key ID decides what "AWS" answers. Screenshots and a JSON report
// go to the out dir. Exits 1 when a check fails.
//
//   node ses-connections-proof.mjs <base url> <seed.json> <out dir>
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
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/ses-${name}.png`, fullPage });
const list = `${base}/tenants/${seed.tenant}/ses-connections`;
const secret = 'wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY';

// The copy button uses the clipboard API, which browsers offer only on secure origins: the proof's
// server is plain HTTP inside Docker, so Chrome is told to treat it as secure, as HTTPS is in production.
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

    // 1. The tab, empty.
    await page.goto(list, { waitUntil: 'networkidle0' });
    const tab = await page.$eval('[data-tenant-tabs] a[aria-current="page"]', (a) => a.textContent.trim());
    check(`${vp}: the tenant has an "SES connections" tab, open`, tab === 'SES connections', { tab });
    check(`${vp}: the empty list fits the window`, await fits(), {});
    await shot(page, `1-empty-${vp}`);

    // 2. The form, with the IAM policy beside it and a working copy button.
    await page.goto(`${list}/new`, { waitUntil: 'networkidle0' });
    check(`${vp}: the secret field hides what is typed`, await page.$eval('input[name="secret_access_key"]', (i) => i.type === 'password'), {});
    check(`${vp}: the region defaults to eu-west-1`, await page.$eval('select[name="region"]', (s) => s.value === 'eu-west-1'), {});
    const policy = await page.$eval('#iam-policy', (p) => p.textContent);
    check(`${vp}: the IAM policy is shown and is valid JSON`, (() => { try { return JSON.parse(policy).Version === '2012-10-17'; } catch { return false; } })(), {});
    await page.click('[data-copy="#iam-policy"]');
    await new Promise((r) => setTimeout(r, 300));
    const copied = await page.evaluate(async () => ({ label: document.querySelector('[data-copy="#iam-policy"]').textContent.trim(), clip: await navigator.clipboard.readText().catch((e) => `unreadable: ${e.message}`) }));
    check(`${vp}: "Copy policy" puts the policy on the clipboard`, copied.label === 'Copied' && copied.clip === policy.trim(), { label: copied.label, clipStart: copied.clip.slice(0, 30) });
    check(`${vp}: the form page fits the window`, await fits(), {});
    await page.type('input[name="name"]', `Production ${vp}`);
    await page.type('input[name="access_key_id"]', 'AKIAIOSFODNN7EXAMPLE');
    await page.type('input[name="secret_access_key"]', secret);
    await shot(page, `2-form-${vp}`);

    // 3. Created, checked at once, and shown on its own page.
    await submit('main form button.btn-primary');
    check(`${vp}: creating lands on the connection's page`, /\/ses-connections\/conn_[0-9A-Z]{26}$/.test(new URL(page.url()).pathname), { path: new URL(page.url()).pathname });
    check(`${vp}: the toast says it was created`, (await toast('ok')).includes('SES connection created.'), { ok: await toast('ok') });
    let s = await state();
    check(`${vp}: a sandbox account shows "Sandbox" and what to do next`, s.state === 'sandbox' && s.badge === 'Sandbox' && s.reason.includes('production access'), s);
    const facts = await page.$eval('[data-facts]', (el) => el.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the facts show the account, the quota and the feedback topic`, facts.includes('444455556666') && facts.includes('3 of 200') && facts.includes('mailkern-feedback-'), { facts: facts.slice(0, 200) });
    check(`${vp}: the secret is nowhere on the page`, !(await page.content()).includes(secret), {});
    check(`${vp}: the connection's page fits the window`, await fits(), {});
    await shot(page, `3-created-${vp}`);

    // 4. The list: state and quota in the row, "Check now" from the row menu through the in-app modal.
    await page.goto(list, { waitUntil: 'networkidle0' });
    const rowText = await (await rowOf(`Production ${vp}`)).evaluate((tr) => tr.textContent.replace(/\s+/g, ' '));
    check(`${vp}: the row shows the state and the quota`, rowText.includes('Sandbox') && rowText.includes('3 of 200'), { rowText });
    const items = await openMenu(`Production ${vp}`);
    check(`${vp}: the row menu offers Edit, Check now and Delete`, JSON.stringify(items) === JSON.stringify(['Edit', 'Check now', 'Delete']), { items });
    await shot(page, `4-row-menu-${vp}`, false);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="check"]');
    await page.waitForSelector('#modal-root [data-modal] [data-confirm="check"]');
    const modalText = await page.$eval('#modal-root [data-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    check(`${vp}: "Check now" opens the in-app modal that says what it does`, modalText.includes(`Check "Production ${vp}" now?`) && modalText.includes('Nothing is sent'), { modalText: modalText.slice(0, 120) });
    const panel = await page.$eval('#modal-root .modal-panel', (el) => { const r = el.getBoundingClientRect(); return { left: r.left, right: r.right, vw: document.documentElement.clientWidth }; });
    check(`${vp}: the modal fits the window`, panel.left >= 0 && panel.right <= panel.vw, panel);
    await shot(page, `5-check-modal-${vp}`, false);
    await submit('#modal-root [data-modal] form button.btn-primary');
    check(`${vp}: checking says the state found`, (await toast('ok')).includes('Checked. State: Sandbox.'), { ok: await toast('ok') });
    await shot(page, `6-checked-${vp}`);

    // 5. A production key through Edit: the key fields start empty, the new key is checked at once.
    const connectionPath = new URL(page.url()).pathname;
    await page.goto(`${base}${connectionPath}/edit`, { waitUntil: 'networkidle0' });
    check(`${vp}: the edit form's key fields start empty`, await page.$eval('input[name="access_key_id"]', (i) => i.value === '') && await page.$eval('input[name="secret_access_key"]', (i) => i.value === ''), {});
    await page.type('input[name="access_key_id"]', 'AKIAPRODKEY000000001');
    await page.type('input[name="secret_access_key"]', secret);
    await shot(page, `7-edit-${vp}`);
    await submit('main form button.btn-primary');
    await page.goto(`${base}${connectionPath}`, { waitUntil: 'networkidle0' });
    s = await state();
    check(`${vp}: a production account is "Ready"`, s.state === 'ready' && s.badge === 'Ready' && s.reason === 'Ready to send.', s);
    await shot(page, `8-ready-${vp}`);

    // 6. A key AWS refuses: the state and the reason say so.
    await page.goto(`${list}/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="name"]', `Wrong key ${vp}`);
    await page.type('input[name="access_key_id"]', 'AKIAREFUSED000000001');
    await page.type('input[name="secret_access_key"]', secret);
    await submit('main form button.btn-primary');
    s = await state();
    check(`${vp}: a refused key shows "Key refused" and why`, s.state === 'credentials_invalid' && s.badge === 'Key refused' && s.reason.includes('does not recognise that access key ID'), s);
    check(`${vp}: the toast says the check found a problem`, (await toast('error')).some((t) => t.includes('The check found a problem')), { error: await toast('error') });
    await shot(page, `9-refused-${vp}`);

    // 7. Delete from the row menu, through the in-app modal.
    await page.goto(list, { waitUntil: 'networkidle0' });
    await openMenu(`Wrong key ${vp}`);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="delete"]');
    await page.waitForSelector('#modal-root [data-modal]');
    await shot(page, `10-delete-modal-${vp}`, false);
    await submit('#modal-root [data-modal] form button.btn-danger, #modal-root [data-modal] form button.btn-primary');
    const names = await page.$$eval('tr[data-row] td:first-child', (tds) => tds.map((td) => td.textContent.trim()));
    check(`${vp}: the deleted connection left the list`, !names.includes(`Wrong key ${vp}`) && names.includes(`Production ${vp}`), { names });
    check(`${vp}: the list fits the window`, await fits(), {});
    await shot(page, `11-list-${vp}`);
    check(`${vp}: no browser dialog at any step`, dialogs.length === 0, { dialogs });
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-ses-connections.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
