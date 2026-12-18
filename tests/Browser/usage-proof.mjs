// Real-browser proof of usage and the daily limit (tests/Browser/README.md): headless Chrome, at a desktop and a
// phone width, creates a tenant with a daily message limit of 2 on the tenant form, connects SES and adds a
// sending domain through their forms (the scripted fakes accept a key containing PROD and verify a domain named
// …published…), sends one message to three recipients, and reads what the limit did: two accepted, the third
// held and queued with the reason on the Messages list, on its page and in its timeline. Then the tenant's Usage
// tab (today against the limit, the totals, a row per day), the sidebar usage box, the limit raised through
// "Change the limit", a range refused and explained, and the operators' Usage page. Every name and address is
// mailkern-proof-…; the domains are …example. Screenshots and a JSON report go to the out dir. Exits 1 when a
// check fails.
//
//   node usage-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/usage-${name}.png`, fullPage });
// An access key ID of the shape AWS issues, built here so no key-shaped literal sits in the file.
const keyId = (vp) => ['AK', 'IA', 'PROD', vp === 'desktop' ? 'PROOFUSAGEDK' : 'PROOFUSAGEPH'].join('');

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
    const rowOf = (name) => page.evaluateHandle((n) => Array.from(document.querySelectorAll('tr[data-row]')).find((tr) => tr.querySelector('td')?.textContent.trim().startsWith(n)), name);
    const rowText = async (name) => (await rowOf(name)).evaluate((tr) => (tr ? tr.textContent.replace(/\s+/g, ' ').trim() : ''));
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    const fill = async (selector, value) => { await page.$eval(selector, (el) => { el.value = ''; }); await page.type(selector, value); };
    const name = `mailkern-proof-${vp}-usage`;
    const domain = `mailkern-proof-${vp}-usage-published.example`;
    const readers = [1, 2, 3].map((n) => `mailkern-proof-${vp}-reader${n}@example.com`);

    // 0. A tenant with a daily limit of 2, made on the tenant form; then SES and a domain through their forms.
    await page.goto(`${base}/tenants/new`, { waitUntil: 'networkidle0' });
    const limitType = await page.$eval('input[name="daily_messages"]', (i) => i.type).catch(() => '');
    check(`${vp}: the tenant form has a number field for the daily limit`, limitType === 'number', { limitType });
    await page.type('input[name="name"]', name);
    await page.type('input[name="daily_messages"]', '2');
    await shot(page, `0-tenant-form-${vp}`);
    await submit('main form button.btn-primary');
    await page.goto(`${base}/tenants?q=${encodeURIComponent(name)}`, { waitUntil: 'networkidle0' });
    const tenantHref = await (await rowOf(name)).evaluate((tr) => (tr ? tr.querySelector('td a')?.getAttribute('href') : null));
    const tenant = (tenantHref || '').split('/')[2];
    check(`${vp}: the tenant was created`, typeof tenant === 'string' && tenant.startsWith('tnt_'), { tenantHref });
    const tenantBase = `${base}/tenants/${tenant}`;
    await page.goto(`${tenantBase}/ses-connections/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="name"]', name);
    await page.type('input[name="access_key_id"]', keyId(vp));
    await page.type('input[name="secret_access_key"]', `${name}-secret-access-key`);
    await submit('main form button.btn-primary');
    await page.goto(`${tenantBase}/domains/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="domain"]', domain);
    await page.select('select[name="ses_connection_id"]', await page.$$eval('select[name="ses_connection_id"] option', (os, n) => os.find((o) => o.textContent.startsWith(n)).value, `${name} `));
    await submit('main form button.btn-primary');
    const domainState = await page.$eval('[data-state]', (el) => el.getAttribute('data-state'));
    check(`${vp}: the sending domain is verified`, domainState === 'verified', { domainState });

    // 1. Send one message to three recipients: the limit takes two, the third is held, not dropped.
    await page.goto(`${tenantBase}/messages/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="from"]', `news@${domain}`);
    await page.type('textarea[name="to"]', readers.join('\n'));
    await page.type('input[name="subject"]', 'Mailkern proof: the daily limit');
    await page.type('textarea[name="text"]', 'Hello from the usage proof.');
    await submit('main form button.btn-primary');
    check(`${vp}: sending says three messages were queued`, (await toast('ok')).includes('3 messages queued, one per recipient.'), { ok: await toast('ok') });
    await page.goto(`${tenantBase}/messages`, { waitUntil: 'networkidle0' });
    const rows = await Promise.all(readers.map((r) => rowText(r)));
    const accepted = rows.filter((r) => r.includes('Accepted')).length;
    const heldRows = rows.filter((r) => r.includes('Queued') && r.includes('Waiting for the daily limit'));
    check(`${vp}: two messages were accepted`, accepted === 2, { rows });
    check(`${vp}: the third waits, said on its row`, heldRows.length === 1, { rows });
    check(`${vp}: the list fits the window`, await fits(), {});
    await shot(page, `1-messages-${vp}`);

    // 2. The held message's page: the reason in words and the held step in its timeline.
    const heldReader = readers[rows.findIndex((r) => r.includes('Waiting for the daily limit'))];
    const heldHref = await (await rowOf(heldReader)).evaluate((tr) => tr.querySelector('td a').getAttribute('href'));
    await page.goto(`${base}${heldHref}`, { waitUntil: 'networkidle0' });
    const reason = await text('[data-last-error]');
    check(`${vp}: the message page gives the reason`, reason.startsWith("Held: the tenant's daily limit is reached (2 of 2 messages today, UTC).") && reason.includes('00:00 UTC'), { reason });
    const timeline = await page.$$eval('[data-timeline-item]', (lis) => lis.map((li) => li.getAttribute('data-timeline-item')));
    check(`${vp}: the timeline shows queued, then held`, JSON.stringify(timeline) === JSON.stringify(['queued', 'held']), { timeline });
    check(`${vp}: the message page fits the window`, await fits(), {});
    await shot(page, `2-held-message-${vp}`);

    // 3. The Usage tab: today against the limit, the waiting message, the totals and a row per day.
    await page.goto(`${tenantBase}/usage`, { waitUntil: 'networkidle0' });
    const tab = await text('[data-tenant-tabs] a[aria-current="page"]');
    check(`${vp}: the tenant has a "Usage" tab, open`, tab === 'Usage', { tab });
    const today = { sent: await text('[data-today-sent]'), limit: await text('[data-today-limit]'), left: await text('[data-today-remaining]'), held: await text('[data-today-held]') };
    check(`${vp}: today reads 2 sent of 2, none left, 1 waiting`, JSON.stringify(today) === JSON.stringify({ sent: '2', limit: '2', left: '0', held: '1' }), today);
    const heldNote = await text('[data-held-reason]');
    check(`${vp}: the page says the limit is reached and nothing is dropped`, heldNote.includes('The daily limit is reached') && heldNote.includes('Nothing is dropped.'), { heldNote });
    const totals = await page.$$eval('[data-total]', (els) => Object.fromEntries(els.map((e) => [e.getAttribute('data-total'), e.querySelector('p:nth-child(2)').textContent.trim()])));
    check(`${vp}: the totals count 2 accepted and every metric is there`, totals.messages_accepted === '2' && totals.smtp_messages === '0' && Object.keys(totals).length === 9, totals);
    const dayRows = await page.$$eval('tr[data-day]', (trs) => trs.length);
    check(`${vp}: one row per day of the last 30`, dayRows === 30, { dayRows });
    check(`${vp}: the usage page fits the window`, await fits(), {});
    await shot(page, `3-usage-${vp}`);

    // 4. The sidebar usage box (on a phone, inside the menu).
    if (vp === 'phone') {
      await page.click('[data-nav-toggle]');
      const opened = await page.waitForSelector('body.nav-open [data-nav] [data-usage-box]', { visible: true, timeout: 5000 }).then(() => true).catch(() => false);
      check(`${vp}: the Menu button opens the sidebar`, opened, {});
    }
    const box = { sent: await text('[data-usage-sent]'), held: await text('[data-usage-held]'), bar: await page.$eval('[data-usage-box] [role="progressbar"]', (b) => b.getAttribute('aria-valuenow')).catch(() => '') };
    check(`${vp}: the sidebar box shows 2 of 2, a full bar and 1 waiting`, box.sent === '2 of 2' && box.bar === '100' && box.held === '1 waiting for the limit', box);
    const boxVisible = await page.$eval('[data-usage-box]', (el) => { const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0; }).catch(() => false);
    check(`${vp}: the sidebar box is visible`, boxVisible, {});
    await shot(page, `4-sidebar-box-${vp}`, false);

    // 5. Raise the limit through "Change the limit": the tab and the box follow.
    await page.goto(`${tenantBase}/usage`, { waitUntil: 'networkidle0' });
    const editHref = await page.$eval('[data-edit-limit]', (a) => a.getAttribute('href')).catch(() => '');
    check(`${vp}: operators are offered "Change the limit"`, editHref === `/tenants/${tenant}/edit`, { editHref });
    await page.goto(`${base}${editHref}`, { waitUntil: 'networkidle0' });
    const current = await page.$eval('input[name="daily_messages"]', (i) => i.value);
    check(`${vp}: the edit form shows the limit`, current === '2', { current });
    await fill('input[name="daily_messages"]', '3');
    await submit('main form button.btn-primary');
    await page.goto(`${tenantBase}/usage`, { waitUntil: 'networkidle0' });
    const raised = { limit: await text('[data-today-limit]'), left: await text('[data-today-remaining]'), box: await text('[data-usage-sent]') };
    check(`${vp}: the raised limit shows on the tab and in the box`, raised.limit === '3' && raised.left === '1' && raised.box === '2 of 3', raised);

    // 6. A range the API refuses is explained, and the default range shown.
    await page.goto(`${tenantBase}/usage?from=2026-12-09&to=2026-12-01`, { waitUntil: 'networkidle0' });
    const rangeError = await text('[data-range-error]');
    check(`${vp}: a backwards range is explained`, rangeError.includes('The first day (From) must be on or before the last day (To).'), { rangeError });

    // 7. Operators: every tenant's usage by day.
    await page.goto(`${base}/usage`, { waitUntil: 'networkidle0' });
    const mine = await page.$$eval(`tr[data-tenant="${tenant}"] td[data-metric="messages_accepted"]`, (tds) => tds.map((td) => td.textContent.trim()));
    check(`${vp}: the operators' page lists the tenant's day`, JSON.stringify(mine) === JSON.stringify(['2']), { mine });
    check(`${vp}: the operators' page fits the window`, await fits(), {});
    await shot(page, `5-operators-${vp}`);

    check(`${vp}: no browser dialog was used`, dialogs.length === 0, { dialogs });
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-usage.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
