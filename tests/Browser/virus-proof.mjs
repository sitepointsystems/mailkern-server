// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only
// Real-browser proof of virus scanning in the admin UI (docs/VIRUS-SCANNING.md, slice V5; tests/Browser/README.md):
// headless Chrome, at a desktop and a phone width, opens the seed tenant's Spam tab and sees the Virus scanning card
// (a scanner that answers, signatures 3 days old, the warning), changes the settings in its modal; opens the
// Quarantine and sees the virus hold's red badge and the Virus tab, opens the held message (names, engine,
// signatures, no allow), releases it through the two-step modal; opens its trace (the scan's row and card) and the
// search's badge; the mailbox page's count of sent mail refused for a virus; and the platform dashboard's tile and
// warning. mk-mail is tests/Fakes/ProofMailServer.php. Screenshots and a JSON report go to the out dir.
//
//   node virus-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/virus-${name}.png`, fullPage });
const tenant = `${base}/tenants/${seed.tenant}`;
const NAME = 'Mailkern.Test.EICAR.UNOFFICIAL';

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
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    const modalFits = () => page.$eval('#modal-root .modal-panel', (el) => { const b = el.getBoundingClientRect(); return b.left >= 0 && b.right <= document.documentElement.clientWidth; }).catch(() => false);

    // 1. the Spam tab's Virus scanning card
    const spam = await page.goto(`${tenant}/spam`, { waitUntil: 'networkidle0' });
    check(`${vp}: the Spam tab opens`, spam.status() === 200, spam.status());
    check(`${vp}: the scanner works`, (await page.$eval('[data-virus-card]', (el) => el.getAttribute('data-scanner-state'))) === 'ok' && (await text('[data-scanner-engine]')) === 'ClamAV 1.5.5', await text('[data-scanner]'));
    check(`${vp}: the stale signatures are said`, (await page.$('[data-scanner-warning="scan_signatures_stale"]')) !== null, null);
    check(`${vp}: the counts of the last 7 days`, (await texts('[data-virus-count]')).length === 3, await texts('[data-virus-count]'));
    check(`${vp}: the page fits the window`, await fits(), null);
    await (await page.$('[data-virus-card]')).screenshot({ path: `${outDir}/virus-${vp}-card.png` });

    // 2. the settings' modal: hold in quarantine, deliver unscanned
    await page.click('[data-virus-change]');
    await page.waitForSelector('#modal-root [data-virus-modal]');
    check(`${vp}: the modal says what each choice does while the scanner is away`, (await text('#modal-root [data-virus-field="virus_unscanned"]')).includes('retry (451)'), await text('#modal-root [data-virus-field="virus_unscanned"]'));
    check(`${vp}: the modal fits the window`, await modalFits(), null);
    await new Promise((r) => setTimeout(r, 500)); // the dialog's motion
    await shot(page, `${vp}-settings-modal`, false);
    await page.click('#modal-root input[name="virus_action"][value="quarantine"]');
    await submit('#modal-root [data-virus-save]');
    check(`${vp}: saving says so`, (await texts('[data-toast]')).some((t) => t.includes('Virus scanning settings saved')), await texts('[data-toast]'));
    check(`${vp}: the card shows the new choice`, (await page.$eval('[data-virus-setting="virus_action"]', (el) => el.getAttribute('data-value'))) === 'quarantine', null);
    // back as it was, for the next viewport
    await page.click('[data-virus-change]');
    await page.waitForSelector('#modal-root [data-virus-modal]');
    await page.click('#modal-root input[name="virus_action"][value="reject"]');
    await submit('#modal-root [data-virus-save]');

    // 3. the quarantine: the red badge, the Virus tab, no allow on a virus hold
    if (vp === 'desktop') {
      await page.goto(`${tenant}/quarantine`, { waitUntil: 'networkidle0' });
      check(`${vp}: the virus hold says Virus and its name`, (await text(`tr[data-row="${seed.held_virus}"] [data-reason="virus"]`)) === `Virus: ${NAME}`, await text(`tr[data-row="${seed.held_virus}"] [data-reason="virus"]`));
      check(`${vp}: the badge is red`, (await page.$eval(`tr[data-row="${seed.held_virus}"] [data-badge="virus"]`, (el) => el.className)).includes('badge-red'), null);
      check(`${vp}: no "Release and allow sender" for it`, (await page.$(`tr[data-row="${seed.held_virus}"] form[data-release-allow]`)) === null && (await page.$(`tr[data-row="${seed.held_spam}"] form[data-release-allow]`)) !== null, null);
      check(`${vp}: the quarantine fits the window`, await fits(), null);
      await shot(page, `${vp}-quarantine`);
      await page.goto(`${tenant}/quarantine?state=virus`, { waitUntil: 'networkidle0' });
      check(`${vp}: the Virus tab lists it alone`, JSON.stringify(await page.$$eval('tr[data-row]', (els) => els.map((e) => e.getAttribute('data-row')))) === JSON.stringify([seed.held_virus]), null);

      // 4. its page: names, engine, signatures in place of the rules
      await page.goto(`${tenant}/quarantine/${seed.held_virus}`, { waitUntil: 'networkidle0' });
      check(`${vp}: the held page names the virus, engine and signatures`, (await text('[data-virus-held] [data-virus-names]')) === NAME && (await text('[data-virus-engine]')) === 'ClamAV 1.5.5' && (await text('[data-virus-signatures]')) === '28196', await text('[data-virus-held]'));
      check(`${vp}: no rules table for it`, (await page.$('[data-rules]')) === null, null);
      await shot(page, `${vp}-held-virus`);

      // 5. release asks twice: the modal names it, the box must be ticked
      await page.click('[data-release-virus-open]');
      await page.waitForSelector('#modal-root [data-confirm="release-virus"]');
      check(`${vp}: the release modal names the virus`, (await text('#modal-root [data-virus-names]')).includes(NAME), await text('#modal-root [data-virus-names]'));
      check(`${vp}: the box is required`, await page.$eval('#modal-root input[name="confirm_virus"]', (el) => el.required), null);
      await new Promise((r) => setTimeout(r, 500)); // the dialog's motion
      await shot(page, `${vp}-release-modal`, false);
      await page.click('#modal-root [data-release-virus-submit]');
      check(`${vp}: not sent without the box`, (await page.$('#modal-root [data-confirm="release-virus"]')) !== null, null);
      await page.click('#modal-root input[name="confirm_virus"]');
      await submit('#modal-root [data-release-virus-submit]');
      check(`${vp}: released, virus and all`, (await texts('[data-toast]')).some((t) => t.includes('virus and all')), await texts('[data-toast]'));
    }

    // 6. the trace: the scan's row and card; the search's badge
    await page.goto(`${tenant}/mail-traces/tr_VIRUSPROOFABCDEFGHIJKLMNOP.2`, { waitUntil: 'networkidle0' });
    check(`${vp}: the timeline has the scan`, (await text('[data-event="virus_verdict"] [data-says]')).startsWith(`infected, ${NAME} (ClamAV 1.5.5, signatures 28196), 23 ms`), await text('[data-event="virus_verdict"] [data-says]'));
    check(`${vp}: the Virus scan card`, (await text('[data-virus-scan] [data-virus-names]')) === NAME, await text('[data-virus-scan]'));
    check(`${vp}: the trace fits the window`, await fits(), null);
    await shot(page, `${vp}-trace`);
    await page.goto(`${tenant}/mail-traces?outcome=virus`, { waitUntil: 'networkidle0' });
    check(`${vp}: the search finds the virus hold with its badge`, (await texts('[data-virus-found]')).length >= 1, await texts('[data-virus-found]'));
    await shot(page, `${vp}-search`);

    // 7. the mailbox page: sent mail refused for a virus
    await page.goto(`${tenant}/mailboxes/${seed.mailbox}`, { waitUntil: 'networkidle0' });
    check(`${vp}: the mailbox counts one sent virus`, (await page.$eval('[data-virus-outbound]', (el) => el.getAttribute('data-virus-outbound')).catch(() => '')) === '1', await text('[data-virus-outbound]'));
    check(`${vp}: it links to its trace`, (await page.$eval('[data-virus-outbound-message] a', (el) => el.getAttribute('href')).catch(() => '')).endsWith('/mail-traces/tr_VIRUSPROOFSENTABCDEFGHIJKL.1'), null);
    check(`${vp}: the mailbox page fits the window`, await fits(), null);
    await (await page.$('[data-sending]')).screenshot({ path: `${outDir}/virus-${vp}-mailbox.png` });

    check(`${vp}: no browser dialog`, dialogs.length === 0, dialogs);
    check(`${vp}: no script error`, errors.length === 0, errors);
    await context.close();
  }

  // 8. the platform dashboard: the seed's session is the operator's, who owns the tenant too
  {
    const context = await browser.createBrowserContext();
    const page = await context.newPage();
    await page.setViewport(viewports.desktop);
    await page.setCookie({ name: 'mk_session', value: seed.token, url: base });
    await page.goto(`${base}/dashboard`, { waitUntil: 'networkidle0' });
    const tone = await page.$eval('[data-tile="scanner"]', (el) => el.getAttribute('data-tone')).catch(() => '');
    check('platform: the scanner tile warns', tone === 'bad', tone);
    check('platform: worth a look names the stale signatures', (await page.$('[data-attention-item="scan_signatures_stale"]')) !== null, null);
    await shot(page, 'platform-dashboard');
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-virus.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
