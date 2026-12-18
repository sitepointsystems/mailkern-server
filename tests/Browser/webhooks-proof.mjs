// Real-browser proof of the webhook pages (tests/Browser/README.md): headless Chrome, at a desktop and a phone
// width, opens the tenant's Webhooks tab, adds an endpoint (after the SSRF guard refuses a private address under
// the field), reads the signing secret in the modal that shows it once, sends a test event and opens its
// delivery, redelivers it, rotates the secret, adds an endpoint that fails and reads its failure streak, pauses
// and resumes it, and deletes, restores and erases it with the typed-name confirmation. Endpoints are the fake
// webhook client of the router (no request leaves); every endpoint is named mailkern-proof-…. Screenshots and a
// JSON report go to the out dir. Exits 1 when a check fails.
//
//   node webhooks-proof.mjs <base url> <seed.json> <out dir>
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
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/webhooks-${name}.png`, fullPage });
const list = `${base}/tenants/${seed.tenant}/webhooks`;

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
    const rowText = async (name) => (await rowOf(name)).evaluate((tr) => (tr ? tr.textContent.replace(/\s+/g, ' ').trim() : ''));
    const names = () => page.$$eval('tr[data-row] td:first-child', (tds) => tds.map((td) => td.textContent.trim()));
    const menuItems = () => page.$$eval('[data-kebab-menu]:not([hidden]) [role="menuitem"]', (els) => els.map((e) => e.textContent.trim()));
    const openRowMenu = async (name) => {
      const row = await rowOf(name);
      await row.evaluate((tr) => tr.scrollIntoView({ block: 'center', inline: 'nearest' }));
      await new Promise((r) => setTimeout(r, 300));
      await (await row.evaluateHandle((tr) => tr.querySelector('[data-kebab-toggle]'))).click();
      await page.waitForSelector('[data-kebab-menu]:not([hidden])');
      return menuItems();
    };
    const openPageMenu = async (key) => {
      await page.click(`#kb-${key}`);
      await page.waitForSelector('[data-kebab-menu]:not([hidden])');
      return menuItems();
    };
    const openModal = async (action) => {
      await page.click(`[data-kebab-menu]:not([hidden]) [data-action="${action}"]`);
      await page.waitForSelector('#modal-root [data-modal] [data-confirm]');
      return text('#modal-root [data-modal]');
    };
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    const submitModal = () => submit('#modal-root [data-modal] form button.btn-danger, #modal-root [data-modal] form button.btn-primary');
    const modalFits = (selector = '#modal-root .modal-panel') => page.$eval(selector, (el) => { const b = el.getBoundingClientRect(); return b.left >= 0 && b.right <= document.documentElement.clientWidth; });
    const secretShown = async () => {
      await page.waitForSelector('[data-secret-modal]', { visible: true });
      return page.$eval('#new-secret', (pre) => pre.textContent.trim());
    };
    const closeSecret = async () => { await page.click('[data-secret-modal] [data-modal-close]'); await page.waitForSelector('[data-secret-modal]', { hidden: true }); };
    const addEndpoint = async (url, description, events) => {
      await page.goto(`${list}/new`, { waitUntil: 'networkidle0' });
      await page.type('input[name="url"]', url);
      await page.type('input[name="description"]', description);
      if (events) {
        await page.click('input[name="event_types[]"][value="*"]');
        for (const e of events) await page.click(`input[name="event_types[]"][value="${e}"]`);
      }
      await submit('main form button.btn-primary');
    };
    const orders = `mailkern-proof-${vp} orders`;
    const flaky = `mailkern-proof-${vp} flaky`;
    const host = `https://hooks.mailkern-proof.example/${vp}`;

    // 1. The tab, with Add endpoint beside the title.
    await page.goto(list, { waitUntil: 'networkidle0' });
    const tab = await page.$eval('[data-tenant-tabs] a[aria-current="page"]', (a) => a.textContent.trim());
    check(`${vp}: the tenant has a "Webhooks" tab, open`, tab === 'Webhooks', { tab });
    const create = await page.$$eval('[data-header-actions] a', (as) => as.map((a) => a.textContent.trim()));
    check(`${vp}: the header offers Add endpoint`, JSON.stringify(create) === JSON.stringify(['Add endpoint']), { create });
    check(`${vp}: the list fits the window`, await fits(), {});
    await shot(page, `1-list-${vp}`);

    // 2. Add: a private address is refused under the URL field by the SSRF guard; what was typed stays.
    await addEndpoint('https://10.0.0.5/hook', orders, null);
    const urlError = await text('[data-error-for="url"]');
    check(`${vp}: a private address is refused under the URL field`, urlError.includes('not allowed') || urlError.includes('private') || urlError.includes('public'), { urlError });
    check(`${vp}: the form keeps the description`, (await page.$eval('input[name="description"]', (i) => i.value)) === orders, {});
    const ticked = await page.$$eval('input[name="event_types[]"]:checked', (is) => is.map((i) => i.value));
    check(`${vp}: the form keeps the ticked events`, JSON.stringify(ticked) === JSON.stringify(['*']), { ticked });
    check(`${vp}: the form fits the window`, await fits(), {});
    await shot(page, `2-form-error-${vp}`);

    // 3. Created: the signing secret once, in a modal over the list.
    await addEndpoint(`${host}/orders/ok`, orders, ['message.delivered', 'message.hard_bounced']);
    const secret = await secretShown();
    check(`${vp}: the signing secret is shown once, in a modal`, /^whsec_[0-9a-f]{48}$/.test(secret) && (await text('[data-secret-modal] h2')) === 'Copy the signing secret', { heading: await text('[data-secret-modal] h2') });
    check(`${vp}: the secret modal fits the window`, await modalFits('[data-secret-modal] .modal-panel'), {});
    await shot(page, `3-secret-${vp}`, false);
    await closeSecret();
    await page.goto(list, { waitUntil: 'networkidle0' });
    check(`${vp}: the list opened again does not show the secret`, !(await page.content()).includes(secret), {});
    check(`${vp}: one endpoint was created`, (await names()).filter((n) => n === orders).length === 1, { names: await names() });
    const row = await rowText(orders);
    check(`${vp}: the row shows the URL, the events and the state`, row.includes(`${host}/orders/ok`) && row.includes('message.delivered') && row.includes('Active'), { row });
    const items = await openRowMenu(orders);
    check(`${vp}: the row menu offers Edit, Send test event, Rotate secret, Pause and Delete`, JSON.stringify(items) === JSON.stringify(['Edit', 'Send test event', 'Rotate secret', 'Pause', 'Delete']), { items });
    await shot(page, `4-row-menu-${vp}`, false);
    await page.keyboard.press('Escape');

    // 4. The endpoint's page, and Send test event from its menu: the delivery's page with the endpoint's answer.
    const endpointHref = await (await rowOf(orders)).evaluate((tr) => tr.querySelector('a').getAttribute('href'));
    await page.goto(`${base}${endpointHref}`, { waitUntil: 'networkidle0' });
    check(`${vp}: the endpoint's page names it and says no deliveries yet`, (await text('h1')) === orders && (await page.$('[data-empty]')) !== null, { h1: await text('h1') });
    await openPageMenu('webhook');
    const testText = await openModal('test');
    check(`${vp}: Send test event says what it does`, testText.includes('webhook.test'), { testText: testText.slice(0, 200) });
    check(`${vp}: the test modal fits the window`, await modalFits(), {});
    await shot(page, `5-test-modal-${vp}`, false);
    await submitModal();
    check(`${vp}: the test event was delivered`, (await toast('ok')).includes('Test event delivered: the endpoint answered 200.'), { ok: await toast('ok') });
    check(`${vp}: the delivery succeeded on its first attempt`, (await page.$eval('[data-state]', (d) => d.getAttribute('data-state'))) === 'succeeded' && (await text('[data-attempt="1"]')).includes('Answered 200'), { attempt: await text('[data-attempt="1"]') });
    const body = await text('[data-request-body]');
    check(`${vp}: the body sent is shown`, body.includes('"type": "webhook.test"') && body.includes(seed.tenant), { body: body.slice(0, 200) });
    check(`${vp}: the delivery's page fits the window`, await fits(), {});
    await shot(page, `6-delivery-${vp}`);

    // 5. Redeliver: a new delivery of the same event, which names the original.
    const items2 = await openPageMenu('delivery');
    check(`${vp}: a finished delivery offers Redeliver`, JSON.stringify(items2) === JSON.stringify(['Redeliver']), { items2 });
    await openModal('redeliver');
    await submitModal();
    check(`${vp}: the redelivery is queued and shown`, (await toast('ok')).some((t) => t.startsWith('Queued again')) && (await page.$('a[data-original]')) !== null, { ok: await toast('ok') });
    await page.reload({ waitUntil: 'networkidle0' });
    check(`${vp}: the redelivery succeeded`, (await page.$eval('[data-state]', (d) => d.getAttribute('data-state'))) === 'succeeded', {});
    await page.goto(`${base}${endpointHref}`, { waitUntil: 'networkidle0' });
    const deliveries = await page.$$eval('table[data-resource="webhook_deliveries"] tr[data-row]', (trs) => trs.map((tr) => tr.textContent.replace(/\s+/g, ' ').trim()));
    check(`${vp}: the endpoint's page lists both deliveries, the redelivery first`, deliveries.length === 2 && deliveries[0].includes('Redelivery') && deliveries.every((d) => d.includes('Succeeded')), { deliveries });
    check(`${vp}: the endpoint's page fits the window`, await fits(), {});
    await shot(page, `7-endpoint-${vp}`);

    // 6. Rotate secret: the new one once, with the note that the old one signs for a day.
    await openPageMenu('webhook');
    const rotateText = await openModal('rotate-secret');
    check(`${vp}: Rotate secret says the old one signs for 24 hours`, rotateText.includes('24 hours'), { rotateText: rotateText.slice(0, 200) });
    await submitModal();
    const rotated = await secretShown();
    check(`${vp}: the new secret is shown once and differs`, /^whsec_[0-9a-f]{48}$/.test(rotated) && rotated !== secret && (await page.$('[data-secret-modal] [data-rotated]')) !== null, {});
    await shot(page, `8-rotated-${vp}`, false);
    await closeSecret();

    // 7. An endpoint that fails: the test is not delivered, the delivery waits for its next attempt, the streak shows.
    await addEndpoint(`${host}/flaky/fail`, flaky, null);
    await secretShown();
    await closeSecret();
    await openRowMenu(flaky);
    await openModal('test');
    await submitModal();
    check(`${vp}: a failing endpoint's test says it was not delivered`, (await toast('error')).some((t) => t.startsWith('The test event was not delivered')), { error: await toast('error') });
    check(`${vp}: the failed delivery is pending with the 500 answer`, (await page.$eval('[data-state]', (d) => d.getAttribute('data-state'))) === 'pending' && (await text('[data-attempt="1"]')).includes('Answered 500'), { attempt: await text('[data-attempt="1"]') });
    check(`${vp}: the endpoint's answer is shown`, (await text('[data-response]')).includes('receiver exploded'), {});
    await shot(page, `9-failed-delivery-${vp}`);
    const flakyHref = await page.$eval("a[data-endpoint-link]", (a) => a.getAttribute("href"));
    await page.goto(`${base}${flakyHref}`, { waitUntil: 'networkidle0' });
    check(`${vp}: the endpoint's page shows the failure streak`, (await text('[data-failure-streak]')).includes('1 failed attempt in a row'), { streak: await text('[data-failure-streak]') });

    // 8. Pause and resume it from its page.
    await openPageMenu('webhook');
    await openModal('pause');
    await submitModal();
    check(`${vp}: the endpoint is paused`, (await page.$eval('[data-state]', (d) => d.getAttribute('data-state'))) === 'paused' && (await toast('ok')).some((t) => t.startsWith('Endpoint paused')), {});
    const pausedItems = await openPageMenu('webhook');
    check(`${vp}: a paused endpoint offers Resume`, pausedItems.includes('Resume') && !pausedItems.includes('Pause'), { pausedItems });
    await page.keyboard.press('Escape');
    await page.goto(list, { waitUntil: 'networkidle0' });
    check(`${vp}: the list shows it paused`, (await rowText(flaky)).includes('Paused'), { row: await rowText(flaky) });
    await shot(page, `10-list-paused-${vp}`);
    await page.goto(`${base}${flakyHref}`, { waitUntil: 'networkidle0' });
    await openPageMenu('webhook');
    await openModal('resume');
    await submitModal();
    check(`${vp}: the endpoint is resumed`, (await page.$eval('[data-state]', (d) => d.getAttribute('data-state'))) === 'active', {});

    // 9. Delete, restore, delete again and erase it with its deliveries, typing its name.
    await page.goto(list, { waitUntil: 'networkidle0' });
    await openRowMenu(flaky);
    const deleteText = await openModal('delete');
    check(`${vp}: Delete says pending deliveries wait`, deleteText.includes('pending deliveries wait'), { deleteText: deleteText.slice(0, 200) });
    await submitModal();
    check(`${vp}: the deleted endpoint left the Active tab`, !(await names()).includes(flaky), { names: await names() });
    await page.goto(`${list}?state=deleted`, { waitUntil: 'networkidle0' });
    const deletedItems = await openRowMenu(flaky);
    check(`${vp}: a deleted endpoint offers Restore and Delete permanently`, JSON.stringify(deletedItems) === JSON.stringify(['Restore', 'Delete permanently']), { deletedItems });
    await openModal('restore');
    await submitModal();
    await page.goto(list, { waitUntil: 'networkidle0' });
    check(`${vp}: restore brings it back`, (await names()).includes(flaky), { names: await names() });
    await openRowMenu(flaky);
    await openModal('delete');
    await submitModal();
    await page.goto(`${list}?state=deleted`, { waitUntil: 'networkidle0' });
    await openRowMenu(flaky);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="delete-permanently"]');
    await page.waitForSelector('#modal-root [data-modal] [data-confirm="delete-permanently"]');
    const preview = await text('#modal-root [data-modal]');
    check(`${vp}: the permanent delete counts the deliveries that go with it`, /Every delivery to this endpoint/.test(preview), { preview: preview.slice(0, 300) });
    await page.type('#modal-root #confirm-name', flaky);
    check(`${vp}: the permanent delete modal fits the window`, await modalFits(), {});
    await shot(page, `11-delete-permanently-${vp}`, false);
    await submit('#modal-root [data-confirm-submit]');
    check(`${vp}: the endpoint is erased`, !(await names()).includes(flaky), { names: await names() });
    check(`${vp}: no browser dialog at any step`, dialogs.length === 0, { dialogs });
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-webhooks.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
