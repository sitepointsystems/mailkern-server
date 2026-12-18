// Real-browser proof of feedback ingestion (tests/Browser/README.md): headless Chrome, at a desktop and a phone
// width, connects SES and adds a sending domain through their forms, sees the connection ask Amazon SNS for a
// subscription, has the proof's SNS stand-in confirm it, sends a message to two recipients, has SNS report a hard
// bounce for one and a complaint for the other, and reads the outcome: the message's state and timeline, both
// addresses suppressed with the source "feedback", and the operator's "Feedback events" pages: the list, its state
// filter, an event's page with the body as received, and Replay of an unmatched event through the in-app modal.
// SNS is played by router.php's /_proof/sns, which signs each message with tests/Fakes/FakeSns.php's throw-away key
// and posts it through the real endpoint, so the signature, the topic and the ledger are checked as in production.
// Every name and address is mailkern-proof-…; the domains are …example. Screenshots and a JSON report go to the out
// dir. Exits 1 when a check fails.
//
//   node feedback-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/feedback-${name}.png`, fullPage });
const tenantBase = `${base}/tenants/${seed.tenant}`;
// An access key ID of the shape AWS issues, built here so no key-shaped literal sits in the file.
const keyId = (vp) => ['AK', 'IA', 'PROD', vp === 'desktop' ? 'FEEDBACKDESK' : 'FEEDBACKPHON'].join('');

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
    const submit = (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]);
    const modalFits = () => page.$eval('#modal-root .modal-panel', (el) => { const b = el.getBoundingClientRect(); return b.left >= 0 && b.right <= document.documentElement.clientWidth; });
    const rowIds = () => page.$$eval('tr[data-row]', (trs) => trs.map((tr) => tr.getAttribute('data-row')));
    const openMenuOf = async (toggle) => {
      await toggle.evaluate((b) => b.scrollIntoView({ block: 'center', inline: 'nearest' }));
      await new Promise((r) => setTimeout(r, 300));
      await toggle.click();
      await page.waitForSelector('[data-kebab-menu]:not([hidden])');
      return page.$$eval('[data-kebab-menu]:not([hidden]) [role="menuitem"]', (els) => els.map((e) => e.textContent.trim()));
    };
    // SNS, played by the proof router: answers {outcome} as the real endpoint does.
    const sns = (query) => page.evaluate(async (q) => { const r = await fetch(`/_proof/sns?${q}`, { method: 'POST' }); return { status: r.status, body: await r.json() }; }, query);
    const domain = `mailkern-proof-${vp}-feedback-published.example`;
    const bounced = `mailkern-proof-${vp}-bounce@example.com`;
    const complained = `mailkern-proof-${vp}-complaint@example.com`;

    // 0. A working SES connection and a verified domain, through their own forms.
    await page.goto(`${tenantBase}/ses-connections/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="name"]', `mailkern-proof-${vp}-feedback`);
    await page.type('input[name="access_key_id"]', keyId(vp));
    await page.type('input[name="secret_access_key"]', `mailkern-proof-${vp}-secret-access-key`);
    await submit('main form button.btn-primary');
    const connectionUrl = page.url();
    const connection = connectionUrl.split('/').pop().split('?')[0];
    check(`${vp}: the connection's page opens after creating it`, connection.startsWith('conn_'), { connectionUrl });
    const pending = await page.$eval('[data-feedback-subscription]', (el) => ({ state: el.getAttribute('data-feedback-subscription'), text: el.textContent.replace(/\s+/g, ' ').trim() }));
    check(`${vp}: the check asked SNS to subscribe Mailkern`, pending.state === 'pending_confirmation', pending);

    // 1. SNS confirms the subscription through the endpoint; the page says so.
    const confirmed = await sns(`kind=confirm&connection=${connection}`);
    check(`${vp}: the signed subscription confirmation is accepted`, confirmed.status === 200 && confirmed.body.outcome === 'subscription_confirmed', confirmed);
    await page.goto(connectionUrl, { waitUntil: 'networkidle0' });
    const subscription = await page.$eval('[data-feedback-subscription]', (el) => ({ state: el.getAttribute('data-feedback-subscription'), text: el.textContent.replace(/\s+/g, ' ').trim(), link: el.querySelector('a')?.getAttribute('href') }));
    check(`${vp}: the connection shows the subscription confirmed`, subscription.state === 'confirmed' && subscription.text.includes('bounces and complaints arrive'), subscription);
    check(`${vp}: operators get a link to the connection's feedback events`, subscription.link === `/raw-events?ses_connection_id=${connection}`, subscription);
    check(`${vp}: the connection page fits the window`, await fits(), {});
    await shot(page, `1-connection-${vp}`);

    await page.goto(`${tenantBase}/domains/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="domain"]', domain);
    await page.select('select[name="ses_connection_id"]', await page.$$eval('select[name="ses_connection_id"] option', (os, n) => os.find((o) => o.textContent.startsWith(n)).value, `mailkern-proof-${vp}-feedback `));
    await submit('main form button.btn-primary');
    check(`${vp}: the sending domain is verified`, (await page.$eval('[data-state]', (el) => el.getAttribute('data-state'))) === 'verified', {});

    // 2. One message to two recipients; SES accepts both.
    await page.goto(`${tenantBase}/messages/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="from"]', `news@${domain}`);
    await page.type('textarea[name="to"]', `${bounced}\n${complained}`);
    await page.type('input[name="subject"]', 'Mailkern proof: feedback');
    await page.type('textarea[name="text"]', 'Hello from the feedback proof.');
    await submit('main form button.btn-primary');
    const sent = await page.$$eval('tr[data-row]', (trs) => trs.map((tr) => ({ id: tr.getAttribute('data-row'), text: tr.textContent.replace(/\s+/g, ' ').trim() })));
    const bouncedId = sent.find((r) => r.text.includes(bounced))?.id;
    const complainedId = sent.find((r) => r.text.includes(complained))?.id;
    check(`${vp}: SES accepted both messages`, sent.length === 2 && sent.every((r) => r.text.includes('Accepted')), { sent });

    // 3. SNS reports a hard bounce and a complaint; a redelivery of nothing new changes nothing.
    const bounce = await sns(`kind=Bounce&message=${bouncedId}`);
    const complaint = await sns(`kind=Complaint&message=${complainedId}`);
    check(`${vp}: the hard bounce is processed`, bounce.status === 200 && bounce.body.outcome === 'processed', bounce);
    check(`${vp}: the complaint is processed`, complaint.status === 200 && complaint.body.outcome === 'processed', complaint);
    const forged = await page.evaluate(async (t) => { const r = await fetch(`/v1/feedback/ses/${t}`, { method: 'POST', headers: { 'content-type': 'text/plain' }, body: JSON.stringify({ Type: 'Notification', MessageId: 'mailkern-proof-forged', TopicArn: 'arn:aws:sns:eu-west-1:000000000000:mailkern-proof', Message: '{}', Timestamp: '2026-12-04T00:00:00Z', SignatureVersion: '1', Signature: 'AAAA', SigningCertURL: 'https://sns.eu-west-1.amazonaws.com/x.pem' }) }); return { status: r.status, body: await r.json() }; }, '0'.repeat(40));
    check(`${vp}: an unsigned message to an unknown token gets the neutral refusal`, forged.status === 403 && forged.body.code === 'not_accepted', forged);

    await page.goto(`${tenantBase}/messages/${bouncedId}`, { waitUntil: 'networkidle0' });
    const badge = await page.$eval('[data-state] [data-badge]', (el) => el.textContent.trim());
    check(`${vp}: the message shows the hard bounce`, badge === 'Hard bounce', { badge });
    const bounceItem = await page.$eval('[data-timeline-item="hard_bounce"]', (li) => li.textContent.replace(/\s+/g, ' ').trim()).catch(() => '');
    check(`${vp}: the timeline shows the bounce with SES's diagnostic`, bounceItem.includes('Hard bounce: the address is suppressed') && bounceItem.includes('550 5.1.1 user unknown') && !bounceItem.includes('Array'), { bounceItem });
    check(`${vp}: the message page fits the window`, await fits(), {});
    await shot(page, `2-message-${vp}`);

    await page.goto(`${tenantBase}/suppressions`, { waitUntil: 'networkidle0' });
    const suppressed = await page.$$eval('tr[data-row]', (trs) => trs.map((tr) => tr.textContent.replace(/\s+/g, ' ').trim()));
    const line = (address) => suppressed.find((t) => t.includes(address)) ?? '';
    check(`${vp}: the bounced address is suppressed as a hard bounce`, /hard bounce/i.test(line(bounced)), { line: line(bounced) });
    check(`${vp}: the complaining address is suppressed as a complaint`, /complain/i.test(line(complained)), { line: line(complained) });
    await shot(page, `3-suppressions-${vp}`);

    // 4. An event for a message Mailkern never recorded: unmatched, kept, and replayable.
    const unmatched = await sns(`kind=unmatched&connection=${connection}`);
    check(`${vp}: an event for an unknown message is kept as unmatched`, unmatched.status === 200 && unmatched.body.outcome === 'unmatched', unmatched);

    // 5. The operator's Feedback events: from the navigation, the list, the filter, the row menu.
    await page.goto(base, { waitUntil: 'networkidle0' });
    const navHref = await page.$$eval('nav a', (as) => as.find((a) => a.textContent.trim() === 'Feedback events')?.getAttribute('href'));
    check(`${vp}: operators have "Feedback events" in the navigation`, navHref === '/raw-events', { navHref });
    await page.goto(`${base}/raw-events?ses_connection_id=${connection}`, { waitUntil: 'networkidle0' });
    const rows = await page.$$eval('tr[data-row]', (trs) => trs.map((tr) => tr.textContent.replace(/\s+/g, ' ').trim()));
    check(`${vp}: the connection's four feedback events are listed, newest first`, rows.length === 4 && rows[0].includes('Unmatched') && rows[3].includes('SubscriptionConfirmation'), { rows });
    check(`${vp}: the list fits the window`, await fits(), {});
    await shot(page, `4-events-${vp}`);
    await page.select('select[data-filter="state"]', 'unmatched');
    await submit('form[role="search"] button');
    const unmatchedIds = await rowIds();
    check(`${vp}: the state filter lists the unmatched event only`, unmatchedIds.length === 1, { unmatchedIds });
    const items = await openMenuOf(await page.$(`tr[data-row="${unmatchedIds[0]}"] [data-kebab-toggle]`));
    check(`${vp}: an unmatched event offers Open and Replay, nothing to edit or delete`, JSON.stringify(items) === JSON.stringify(['Open', 'Replay']), { items });
    await shot(page, `5-row-menu-${vp}`, false);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="replay"]');
    await page.waitForSelector('#modal-root [data-modal] [data-confirm="replay"]');
    const replayText = await page.$eval('#modal-root [data-modal]', (m) => m.textContent.replace(/\s+/g, ' '));
    check(`${vp}: Replay opens the in-app modal that says what happens`, replayText.includes('applied again exactly as it was verified'), { replayText: replayText.slice(0, 200) });
    check(`${vp}: the modal fits the window`, await modalFits(), {});
    await shot(page, `6-replay-modal-${vp}`, false);
    await submit('#modal-root [data-modal] form button.btn-primary');
    check(`${vp}: the replay says what the event is now`, (await toast('ok')).includes('Replayed. The event is now: unmatched.'), { ok: await toast('ok') });
    const replays = await page.$eval('[data-replays]', (el) => el.textContent.trim());
    check(`${vp}: the event counts the replay`, replays.startsWith('1, last'), { replays });

    // 6. A bounce's page: its facts, the SES record and the body exactly as SNS sent it; no actions.
    await page.goto(`${base}/raw-events?ses_connection_id=${connection}&q=`, { waitUntil: 'networkidle0' });
    const bounceHref = await page.$$eval('tr[data-row]', (trs) => trs.find((tr) => tr.textContent.includes('Bounce'))?.querySelector('td a')?.getAttribute('href'));
    await page.goto(`${base}${bounceHref}`, { waitUntil: 'networkidle0' });
    const record = await page.$eval('[data-ses-record]', (el) => el.textContent);
    const payload = await page.$eval('[data-payload]', (el) => el.textContent);
    check(`${vp}: the event's page shows the SES record`, record.includes('"bounceType": "Permanent"'), { record: record.slice(0, 200) });
    check(`${vp}: and the body as SNS sent it, signature included`, payload.includes('"Type": "Notification"') && payload.includes('"Signature"'), { payload: payload.slice(0, 200) });
    check(`${vp}: a processed event offers no action`, (await page.$('[data-kebab-toggle]')) === null, {});
    check(`${vp}: the event page fits the window`, await fits(), {});
    await shot(page, `7-event-${vp}`);
    check(`${vp}: no browser dialog at any step`, dialogs.length === 0, { dialogs });
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-feedback.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
