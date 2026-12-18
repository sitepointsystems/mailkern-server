// Real-browser proof of the SMTP tab (slice 11; tests/Browser/README.md): headless Chrome, at a desktop and a
// phone width, opens the seed tenant's SMTP tab (the settings, no key yet), follows "Create an SMTP key" to the
// API keys form (named SMTP, only "Send by SMTP" ticked), creates the key, sees its secret once, and finds it on
// the SMTP tab as a key that can sign in. Signing in and sending over SMTP itself is the mail server suite's
// (tests/MailserverE2e/SmtpIntakeTest.php, since M2.8). Every name is mailkern-proof-…. Screenshots and a JSON report go to the out dir.
// Exits 1 when a check fails.
//
//   node smtp-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/smtp-${name}.png`, fullPage });

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const context = await browser.createBrowserContext();
    const page = await context.newPage();
    await page.setViewport(viewport);
    await page.setCookie({ name: 'mk_session', value: seed.token, url: base });
    const errors = [];
    page.on('pageerror', (e) => errors.push(e.message));
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth);
    const text = (selector) => page.$eval(selector, (el) => el.textContent.replace(/\s+/g, ' ').trim()).catch(() => '');
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    const smtpTab = `${base}/tenants/${seed.tenant}/smtp`;
    const keyName = `mailkern-proof-${vp}-smtp`;

    // 1. The tab: the settings a client needs, and the keys that may sign in.
    const first = await page.goto(smtpTab, { waitUntil: 'networkidle0' });
    check(`${vp}: the SMTP tab opens`, first.status() === 200, { status: first.status() });
    check(`${vp}: the SMTP tab is among the tenant's tabs and marked`, await page.$eval('[data-tenant-tabs] a[href$="/smtp"]', (a) => a.getAttribute('aria-current')).catch(() => null) === 'page', {});
    check(`${vp}: the port is 587`, (await text('[data-smtp-port]')) === '587', { port: await text('[data-smtp-port]') });
    check(`${vp}: STARTTLS is required`, (await text('[data-smtp-security]')).includes('STARTTLS'), {});
    check(`${vp}: the password is an API key with Send by SMTP`, (await text('[data-smtp-password]')).includes('Send by SMTP'), { password: await text('[data-smtp-password]') });
    const before = await page.$$eval('[data-resource="smtp_keys"] tr[data-row]', (rows) => rows.length).catch(() => 0);
    if (vp === 'desktop') {
      check(`${vp}: no key can sign in yet`, before === 0 && (await page.$('[data-smtp-keys] [data-empty]')) !== null, { before });
    }
    check(`${vp}: the page fits the width`, await fits(), {});
    await shot(page, `1-tab-${vp}`);

    // 2. "Create an SMTP key": the API keys form, named SMTP, with only smtp:send ticked.
    await submit('a[data-create]');
    check(`${vp}: the create link opens the API keys form for SMTP`, page.url().endsWith(`/tenants/${seed.tenant}/api-keys/new?for=smtp`), { url: page.url() });
    const name = await page.$eval('input[name="name"]', (i) => i.value).catch(() => '');
    const ticked = await page.$$eval('input[name="scopes[]"]:checked', (is) => is.map((i) => i.value));
    check(`${vp}: the form is named SMTP with only smtp:send ticked`, name === 'SMTP' && JSON.stringify(ticked) === JSON.stringify(['smtp:send']), { name, ticked });
    await page.$eval('input[name="name"]', (el) => { el.value = ''; });
    await page.type('input[name="name"]', keyName);
    await shot(page, `2-form-${vp}`);
    await submit('main form button.btn-primary');

    // 3. The secret, once: it is the SMTP password.
    const secret = await page.$eval('#new-secret', (el) => el.textContent.trim()).catch(() => '');
    check(`${vp}: the new key's secret is shown once`, /^mk_[0-9a-f]{48}$/.test(secret), { shown: secret !== '' });
    await shot(page, `3-secret-${vp}`, false);

    // 4. Back on the SMTP tab, the key is listed as one that can sign in.
    await page.goto(smtpTab, { waitUntil: 'networkidle0' });
    const listed = await page.$$eval('[data-resource="smtp_keys"] tr[data-row] td:first-child', (tds) => tds.map((td) => td.textContent.trim()));
    check(`${vp}: the new key is on the SMTP tab`, listed.includes(keyName), { listed });
    check(`${vp}: the page still fits the width`, await fits(), {});
    await shot(page, `4-tab-with-key-${vp}`);
    check(`${vp}: no script errors`, errors.length === 0, { errors });
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/smtp-report.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed}/${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
