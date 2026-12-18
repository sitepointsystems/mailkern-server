// Real-browser proof of the spam policy and allow and block list screens (M5.5, work item #448; tests/Browser/README.md):
// headless Chrome, at a desktop and a phone width, opens the seed tenant's Spam tab (two mailboxes and one block rule,
// seeded by spam-proof.seed.php), sets the policy by typing (a decimal, one outcome off) and sees the score bands
// follow, sends an order the API refuses and sees the error on its field, goes back to the defaults, adds an allow rule
// for one mailbox and a sender the API refuses, shows one mailbox's rules, and deletes a rule from its row menu through
// the in-app modal. Screenshots and a JSON report go to the out dir. Exits 1 when a check fails.
//
//   node spam-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/spam-${name}.png`, fullPage });
const tab = `${base}/tenants/${seed.tenant}/spam`;
const one = seed.mailboxes.one;

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const context = await browser.createBrowserContext();
    const page = await context.newPage();
    await page.setViewport(viewport);
    await page.setCookie({ name: 'mk_session', value: seed.token, url: base });
    const dialogs = [];
    page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
    const errors = [];
    page.on('pageerror', (err) => errors.push(String(err)));
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth);
    const text = (selector) => page.$eval(selector, (el) => el.textContent.replace(/\s+/g, ' ').trim()).catch(() => '');
    const texts = (selector) => page.$$eval(selector, (els) => els.map((e) => e.textContent.replace(/\s+/g, ' ').trim()));
    const bands = () => page.$$eval('tr[data-band]', (els) => els.map((e) => e.getAttribute('data-band')));
    const senders = () => texts('tr[data-row] [data-sender]');
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    // Empties the field, then types as a person would (a triple click does not select a short number on every viewport).
    const retype = async (selector, value) => { await page.$eval(selector, (el) => { el.value = ''; }); await page.type(selector, value); };
    const setOff = async (key, on) => { if ((await page.$eval(`input[data-off="${key}"]`, (el) => el.checked)) !== on) await page.click(`input[data-off="${key}"]`); };

    // 1. the tab, the policy as bands, the seeded rule
    const first = await page.goto(tab, { waitUntil: 'networkidle0' });
    check(`${vp}: the Spam tab opens`, first.status() === 200, first.status());
    check(`${vp}: the tab is marked`, (await text('[data-tenant-tabs] a[aria-current="page"]')) === 'Spam', await text('[data-tenant-tabs] a[aria-current="page"]'));
    check(`${vp}: four score bands`, JSON.stringify(await bands()) === JSON.stringify(['inbox', 'tag', 'quarantine', 'reject']), await bands());
    check(`${vp}: the seeded block rule is listed for the whole tenant`, (await senders()).includes('bulk.example'), await senders());
    check(`${vp}: the page fits the window`, await fits(), null);
    await shot(page, `${vp}-page`);

    // 2. set the policy by typing: tag at 7,5, quarantine off, refuse at 20
    await retype('input[name="tag"]', '7,5');
    await setOff('quarantine', true);
    await retype('input[name="reject"]', '20');
    await submit('form[data-policy-form] button.btn-primary');
    check(`${vp}: saving says so`, (await texts('[data-toast]')).some((t) => t.includes('Spam policy saved')), await texts('[data-toast]'));
    check(`${vp}: three bands, quarantine skipped`, JSON.stringify(await bands()) === JSON.stringify(['inbox', 'tag', 'reject']), await bands());
    check(`${vp}: tag runs from 7.5 to below 20`, (await text('tr[data-band="tag"] td')) === '7.5 to below 20', await text('tr[data-band="tag"] td'));
    await shot(page, `${vp}-policy-saved`);

    // 3. an order the API refuses: the error on its field, what was typed kept
    await retype('input[name="tag"]', '30');
    await submit('form[data-policy-form] button.btn-primary');
    check(`${vp}: the refusal is on the refuse field`, (await text('[data-error-for="reject"]')).includes('higher than tag'), await text('[data-error-for="reject"]'));
    check(`${vp}: what was typed is kept`, (await page.$eval('input[name="tag"]', (el) => el.value)) === '30', null);
    check(`${vp}: the refused form fits the window`, await fits(), null);
    await shot(page, `${vp}-policy-error`);

    // 4. back to the defaults
    await page.goto(tab, { waitUntil: 'networkidle0' });
    await submit('[data-defaults]');
    check(`${vp}: the defaults again`, JSON.stringify(await bands()) === JSON.stringify(['inbox', 'tag', 'quarantine', 'reject']) && (await text('tr[data-band="reject"] td')) === '15 and above', await bands());

    // 5. allow a sender for one mailbox
    const sender = `friend-${vp}@partner.example`;
    await page.type('input[name="sender"]', sender);
    await page.select('form[data-rule-form] select[name="action"]', 'allow');
    await page.select('form[data-rule-form] select[name="mailbox"]', one);
    await submit('[data-add-rule]');
    check(`${vp}: adding says so`, (await texts('[data-toast]')).some((t) => t.includes(`${sender} is now allowed for this mailbox`)), await texts('[data-toast]'));
    const added = await page.$eval(`xpath/.//tr[.//*[@data-sender][normalize-space()="${sender}"]]`, (tr) => [tr.querySelector('[data-for]').textContent.trim(), tr.querySelector('[data-badge]').textContent.trim()]).catch(() => []);
    check(`${vp}: the rule names its mailbox and says Allow`, added[0] === 'one@spam-proof.example.com' && added[1] === 'Allow', added);

    // 6. a sender the API refuses
    await page.type('input[name="sender"]', 'not an address');
    await submit('[data-add-rule]');
    check(`${vp}: the refusal is on the sender field`, (await text('[data-error-for="sender"]')).includes('Sender is an address'), await text('[data-error-for="sender"]'));
    check(`${vp}: the refused rule form fits the window`, await fits(), null);
    await shot(page, `${vp}-rule-error`);

    // 7. one mailbox's rules
    await page.goto(tab, { waitUntil: 'networkidle0' });
    await page.select('#f-filter', one);
    await submit('form[data-filter] button');
    check(`${vp}: only the mailbox's rules`, (await senders()).every((s) => s.startsWith('friend-')) && (await senders()).includes(sender), await senders());
    check(`${vp}: a new rule is offered for that mailbox`, (await page.$eval('form[data-rule-form] select[name="mailbox"]', (el) => el.value)) === one, null);
    await shot(page, `${vp}-filtered`);

    // 8. delete it from its row menu, through the in-app modal
    const row = await page.$(`xpath/.//tr[.//*[@data-sender][normalize-space()="${sender}"]]`);
    await (await row.evaluateHandle((tr) => tr.querySelector('[data-kebab-toggle]'))).click();
    await page.waitForSelector('[data-kebab-menu]:not([hidden])');
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="delete"]');
    await page.waitForSelector('#modal-root [data-modal] [data-confirm="delete"]');
    const modal = await text('#modal-root [data-modal]');
    check(`${vp}: the modal names the sender and says what happens`, modal.includes(`Delete the rule for ${sender}?`) && modal.includes('no longer allowed for this mailbox'), modal.slice(0, 200));
    const panel = await page.$eval('#modal-root .modal-panel', (el) => { const b = el.getBoundingClientRect(); return { left: b.left, right: b.right, vw: document.documentElement.clientWidth }; });
    check(`${vp}: the modal fits the window`, panel.left >= 0 && panel.right <= panel.vw, panel);
    await shot(page, `${vp}-delete-modal`, false);
    await submit('#modal-root [data-modal] form button.btn-danger');
    check(`${vp}: the rule is gone`, !(await senders()).includes(sender), await senders());

    check(`${vp}: no browser dialog`, dialogs.length === 0, dialogs);
    check(`${vp}: no script error`, errors.length === 0, errors);
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-spam.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
