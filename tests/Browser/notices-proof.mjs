// Real-browser proof of the notices (work item #304, tests/Browser/README.md): headless Chrome, at a desktop and a
// phone width. Its own seed (notices-proof.seed.php) gives the seed tenant (Acme, whose owner is the seed's operator)
// two webhook endpoints, "Orders" and "Billing", disabled by Mailkern after their failure streak, each with an open
// notice; their URLs carry a token. On every tab of the tenant the owner sees both notices as a banner above the
// tabs, naming the endpoint and saying what to do, never the URL. "Open endpoint" opens the endpoint's page, which
// shows it disabled. The desktop run dismisses "Orders" from the Messages tab and comes back to that tab with a toast
// and only "Billing" left; the phone run dismisses "Billing", after which no banner is left. No browser dialog.
// Screenshots and a JSON report go to the out dir. Exits 1 when a check fails.
//
//   node notices-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/notices-${name}.png`, fullPage });

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
const dialogs = [];
const tenant = `${base}/tenants/${seed.tenant}`;

try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const context = await browser.createBrowserContext();
    const page = await context.newPage();
    await page.setViewport(viewport);
    await page.setCookie({ name: 'mk_session', value: seed.token, url: base });
    page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth);
    const notices = () => page.$$eval('[data-notice]', (ns) => ns.map((n) => ({
      title: n.querySelector('[data-notice-title]')?.textContent.trim() ?? '',
      body: n.querySelector('[data-notice-body]')?.textContent.replace(/\s+/g, ' ').trim() ?? '',
      open: n.querySelector('[data-notice-open]')?.getAttribute('href') ?? '',
    })));
    const titleOf = (name) => `Webhook endpoint "${name}" was disabled`;
    const before = vp === 'desktop' ? ['Billing', 'Orders'] : ['Billing'];
    const dismiss = vp === 'desktop' ? 'Orders' : 'Billing';
    const after = vp === 'desktop' ? ['Billing'] : [];

    // 1. The Messages tab: the open notices above the tabs, newest first, without the URL.
    await page.goto(`${tenant}/messages`, { waitUntil: 'networkidle0' });
    const shown = await notices();
    check(`${vp}: the owner sees the open notices`, JSON.stringify(shown.map((n) => n.title)) === JSON.stringify(before.map(titleOf)), { shown: shown.map((n) => n.title) });
    check(`${vp}: each says why and what to do`, shown.every((n) => n.body.includes('consecutive failed deliveries') && n.body.includes('resume it')), { bodies: shown.map((n) => n.body) });
    const text = await page.evaluate(() => document.body.innerText);
    check(`${vp}: no URL and no token on the page`, !text.includes('mailkern-proof-secret') && !text.includes('hooks.mailkern-proof.example'), {});
    check(`${vp}: the banner sits above the tabs`, await page.evaluate(() => {
      const banner = document.querySelector('[data-notices]');
      const tabs = document.querySelector('[data-tenant-tabs]');
      return !!banner && !!tabs && (banner.compareDocumentPosition(tabs) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
    }), {});
    check(`${vp}: the page fits the window`, await fits(), {});
    await shot(page, `1-messages-${vp}`);

    // 2. "Open endpoint": the endpoint's page, disabled, with the banner still there.
    const target = shown.find((n) => n.title === titleOf(dismiss));
    check(`${vp}: the notice links to its endpoint`, target?.open === `/tenants/${seed.tenant}/webhooks/${seed.endpoints[dismiss]}`, { open: target?.open });
    await Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.evaluate((t) => {
      Array.from(document.querySelectorAll('[data-notice]')).find((n) => n.querySelector('[data-notice-title]').textContent.trim() === t).querySelector('[data-notice-open]').click();
    }, titleOf(dismiss))]);
    check(`${vp}: on the endpoint's page`, new URL(page.url()).pathname === `/tenants/${seed.tenant}/webhooks/${seed.endpoints[dismiss]}`, { path: new URL(page.url()).pathname });
    check(`${vp}: the endpoint shows disabled`, (await page.$eval('[data-state]', (e) => e.getAttribute('data-state')).catch(() => null)) === 'disabled', {});
    check(`${vp}: the banner is on this page too`, (await notices()).length === before.length, {});
    check(`${vp}: the endpoint's page fits the window`, await fits(), {});
    await shot(page, `2-endpoint-${vp}`);

    // 3. Dismissed from the Messages tab: back on that tab, a toast, the other notice left.
    await page.goto(`${tenant}/messages`, { waitUntil: 'networkidle0' });
    await Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.evaluate((t) => {
      Array.from(document.querySelectorAll('[data-notice]')).find((n) => n.querySelector('[data-notice-title]').textContent.trim() === t).querySelector('[data-notice-dismiss]').click();
    }, titleOf(dismiss))]);
    check(`${vp}: back on the Messages tab`, new URL(page.url()).pathname === `/tenants/${seed.tenant}/messages`, { path: new URL(page.url()).pathname });
    const toast = await page.$eval('[data-toast]', (e) => e.textContent.trim()).catch(() => '');
    check(`${vp}: a toast says it was dismissed`, toast.includes('Notice dismissed.'), { toast });
    const left = await notices();
    check(`${vp}: only the other notice is left`, JSON.stringify(left.map((n) => n.title)) === JSON.stringify(after.map(titleOf)), { left: left.map((n) => n.title) });
    check(`${vp}: no banner at all when none is left`, after.length > 0 || (await page.$('[data-notices]')) === null, {});
    check(`${vp}: the page fits the window after dismissing`, await fits(), {});
    await shot(page, `3-dismissed-${vp}`);

    // Everything this run made lives in the proof's own database, which bin/proof removes with its containers.
    await context.close();
  }
  check('no browser dialog was used', dialogs.length === 0, { dialogs });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-notices.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
