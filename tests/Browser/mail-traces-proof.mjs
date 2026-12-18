// Real-browser proof of the mail trace screens (M5.4, work item #447; tests/Browser/README.md): headless Chrome, at a
// desktop and a phone width, opens the seed tenant's Mail traces tab (three messages of one connection, seeded by
// mail-traces-proof.seed.php), searches by sender and by outcome, shows a search the API refuses with its error on the
// form, opens a trace from its row (envelope, checks, the verdict's rules highest first, the timeline) and unfolds one
// event's raw data, and opens a trace by its id. Screenshots and a JSON report go to the out dir. Exits 1 when a check
// fails.
//
//   node mail-traces-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/mail-traces-${name}.png`, fullPage });
const list = `${base}/tenants/${seed.tenant}/mail-traces`;
const { tagged, quarantined, refused } = seed.traces;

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
    const rows = () => page.$$eval('tr[data-row]', (els) => els.map((e) => e.getAttribute('data-row')));
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);

    // 1. the tab and the list
    const first = await page.goto(list, { waitUntil: 'networkidle0' });
    check(`${vp}: the Mail traces tab opens`, first.status() === 200, first.status());
    check(`${vp}: the tab is marked`, (await text('[data-tenant-tabs] a[aria-current="page"]')) === 'Mail traces', await text('[data-tenant-tabs] a[aria-current="page"]'));
    check(`${vp}: three messages, newest first`, JSON.stringify(await rows()) === JSON.stringify([refused, quarantined, tagged]), await rows());
    const taggedRow = await texts(`tr[data-row="${tagged}"] td`);
    check(`${vp}: a row names sender, this tenant's recipient, outcome and score`, taggedRow[1] === 'newsletter@example.net' && taggedRow[2] === 'one@trace-proof.example.com' && taggedRow[3] === 'Tagged as spam' && taggedRow[4] === '7.2', taggedRow);
    check(`${vp}: the outcomes are badges`, JSON.stringify(await page.$$eval('tr[data-row] [data-badge]', (els) => els.map((e) => e.getAttribute('data-badge')))) === JSON.stringify(['rejected', 'quarantine', 'tag']), null);
    check(`${vp}: the list fits the window`, await fits(), null);
    await shot(page, `${vp}-list`);

    // 2. search by sender (typed, as a person would) and by outcome
    await page.type('input[name="sender"]', 'Offers@Example.org');
    await submit('form[data-search] button.btn-primary');
    check(`${vp}: search by sender finds one`, JSON.stringify(await rows()) === JSON.stringify([quarantined]), await rows());
    check(`${vp}: the search keeps what was typed`, (await page.$eval('input[name="sender"]', (el) => el.value)) === 'Offers@Example.org', null);
    check(`${vp}: Clear is offered`, (await page.$('[data-clear]')) !== null, null);
    await submit('[data-clear]');
    await page.select('select[name="outcome"]', 'rejected');
    await submit('form[data-search] button.btn-primary');
    check(`${vp}: search by outcome finds the refused one`, JSON.stringify(await rows()) === JSON.stringify([refused]), await rows());
    await shot(page, `${vp}-search`);

    // 3. a search the API refuses (the browser's own checks would stop it, so it comes as a link would)
    const bad = await page.goto(`${list}?message_id=${encodeURIComponent('two words')}&since=yesterday`, { waitUntil: 'networkidle0' });
    check(`${vp}: a refused search answers 422`, bad.status() === 422, bad.status());
    check(`${vp}: the error is on its field`, (await text('[data-error-for="message_id"]')).includes('without spaces') && (await text('[data-error-for="since"]')).includes('date and time'), [await text('[data-error-for="message_id"]'), await text('[data-error-for="since"]')]);
    check(`${vp}: no list under a refused search`, (await page.$('table[data-resource="mail_traces"]')) === null, null);
    check(`${vp}: the refused search fits the window`, await fits(), null);
    await shot(page, `${vp}-search-error`);

    // 4. a trace from its row
    await page.goto(list, { waitUntil: 'networkidle0' });
    await submit(`tr[data-row="${tagged}"] a`);
    check(`${vp}: the row opens its trace`, page.url().endsWith(`/mail-traces/${tagged}`), page.url());
    check(`${vp}: the trace names its sender`, (await text('h1')) === 'newsletter@example.net', await text('h1'));
    check(`${vp}: the refused recipient is shown as refused`, (await texts('[data-envelope-recipients] li'))[1]?.startsWith('old@trace-proof.example.com Refused 550'), await texts('[data-envelope-recipients] li'));
    check(`${vp}: where it went links the mailbox`, (await text('[data-delivered]')).includes('in Junk') && (await page.$('[data-delivered] a[href*="/mailboxes/"]')) !== null, await text('[data-delivered]'));
    check(`${vp}: SPF, DKIM and DMARC pass`, (await page.$$('[data-checks] [data-badge="pass"]')).length === 3, null);
    check(`${vp}: the rules, highest first`, JSON.stringify(await texts('table[data-rules] tbody tr td:first-child')) === JSON.stringify(['BAYES_HIGH', 'HTML_ONLY', 'MISSING_DATE']), await texts('table[data-rules] tbody tr td:first-child'));
    check(`${vp}: the thresholds`, (await text('[data-thresholds]')) === 'Tagged from 5, quarantined from 10, refused from 15.', await text('[data-thresholds]'));
    const timeline = await page.$$eval('[data-timeline] > li', (els) => els.map((e) => e.getAttribute('data-event')));
    check(`${vp}: the timeline has the connection's events and the message's`, timeline.length === 13 && timeline[0] === 'connected' && timeline[12] === 'stored', timeline);
    check(`${vp}: the raw data is folded`, !(await page.$eval('[data-timeline] li[data-event="spf"] details', (el) => el.open)), null);
    await page.click('[data-timeline] li[data-event="spf"] summary');
    const raw = await page.$eval('[data-timeline] li[data-event="spf"] details', (el) => (el.open ? el.querySelector('[data-raw]').textContent : ''));
    check(`${vp}: unfolding an event shows its raw data`, raw.includes('"mechanism": "ip4:192.0.2.0/24"'), raw.slice(0, 80));
    check(`${vp}: the trace fits the window`, await fits(), null);
    await shot(page, `${vp}-trace`);

    // 5. a trace by its id, from the box above the search
    await page.goto(list, { waitUntil: 'networkidle0' });
    await page.type('input[name="trace"]', quarantined);
    await submit('form[data-open-trace] button');
    check(`${vp}: the id box opens the trace`, page.url().endsWith(`/mail-traces/${quarantined}`), page.url());
    check(`${vp}: a quarantined message says so`, (await page.$eval('[data-outcome]', (el) => el.getAttribute('data-outcome'))) === 'quarantine' && (await text('[data-delivered]')).includes('Held in quarantine'), await text('[data-delivered]'));
    await shot(page, `${vp}-quarantined`);

    check(`${vp}: no browser dialog`, dialogs.length === 0, dialogs);
    check(`${vp}: no script error`, errors.length === 0, errors);
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-mail-traces.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
