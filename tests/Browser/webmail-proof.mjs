// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only
//
// Real-browser proof of the web client's route (work item #688, docs/OPERATIONS.md "Serve the web client"). Headless
// Chrome opens the local mail host of compose.local.yml (mail-host-live: the proxy block of the runbook in front of
// webmail-live and mk-mail-live) and checks that the placeholder and JMAP share one origin: a wrong password is
// refused on the page; the right one signs in through /jmap/auth/login and the page shows that mailbox's JMAP
// session, read with the session cookie; the cookie is __Host-, Secure, HttpOnly and SameSite=Strict and script
// cannot read it; a reload keeps the session; the content security policy blocks an injected inline script and
// nothing else on the page; sign-out ends the session. At 1280 and 390 wide. Screenshots and a JSON report go to
// the out dir.
//
// Chrome must reach the mail host at the origin mk-mail-live knows (MK_MAIL_JMAP_URL), so it runs in the network of
// the mail-host-live container:
//   docker run --rm --network container:<project>-mail-host-live-1 -v <repo>/tests/Browser:/home/pptruser/proof \
//     -v <repo>/var/demo:/demo:ro -v <out>:/out ghcr.io/puppeteer/puppeteer:latest \
//     node /home/pptruser/proof/webmail-proof.mjs https://localhost:8443 /demo/mailboxes.txt /out
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, mailboxesFile, outDir] = process.argv.slice(2);
fs.mkdirSync(outDir, { recursive: true });

// demo-seed appends each run's new passwords; the newest demo1 line is this stack's. It is never printed.
const lines = fs.readFileSync(mailboxesFile, 'utf8').split('\n').filter((l) => l.startsWith('Added mailbox demo1@'));
const match = /^Added mailbox (\S+) \(.*\)\. Password: (\S+)$/.exec(lines.at(-1) ?? '');
if (!match) {
  console.log('MAILKERN-PROOF: status=failed reason=no demo1 password in the seed file');
  process.exit(1);
}
const [, address, password] = match;

const results = [];
let failed = 0;
const check = (name, ok, detail = '') => {
  results.push({ name, ok, detail });
  if (!ok) failed++;
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${detail ? ` ${JSON.stringify(detail)}` : ''}`);
};

const browser = await puppeteer.launch({ headless: true, acceptInsecureCerts: true, args: ['--no-sandbox'] });
const visible = (page, id) => page.$eval(`#${id}`, (el) => !el.hidden && el.offsetParent !== null).catch(() => false);
const text = (page, selector) => page.$eval(selector, (el) => el.textContent.trim()).catch(() => '');
const settle = (page, id) => page.waitForFunction((i) => !document.getElementById(i).hidden, { timeout: 10000 }, id);

for (const [label, viewport] of Object.entries({ w1280: { width: 1280, height: 900 }, w390: { width: 390, height: 844, isMobile: true, hasTouch: true } })) {
  const context = await browser.createBrowserContext();
  const page = await context.newPage();
  await page.setViewport(viewport);
  const violations = [];
  const consoleErrors = [];
  page.on('console', (m) => { if (m.type() === 'error') consoleErrors.push(m.text()); });
  await page.evaluateOnNewDocument(() => {
    window.__violations = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__violations.push(`${e.violatedDirective} ${e.blockedURI}`));
  });

  const first = await page.goto(`${base}/`, { waitUntil: 'load' });
  check(`${label}: the page loads from the mail host`, first.status() === 200, first.status());
  await settle(page, 'signin');
  check(`${label}: signed out, the sign-in form shows`, await visible(page, 'signin'));
  await page.screenshot({ path: `${outDir}/webmail-${label}-signin.png` });

  await page.type('#address', address);
  await page.type('#password', 'not-the-password-0');
  await page.click('#signin-button');
  await page.waitForFunction(() => document.getElementById('signin-error').textContent !== '', { timeout: 15000 });
  check(`${label}: a wrong password is refused on the page`, (await text(page, '#signin-error')).includes('wrong'), await text(page, '#signin-error'));

  await page.$eval('#address', (el) => { el.value = ''; });
  await page.type('#address', address);
  await page.type('#password', password);
  await page.click('#signin-button');
  await settle(page, 'session');
  check(`${label}: signed in, the JMAP session shows`, await visible(page, 'session'));
  check(`${label}: it is the signed-in mailbox's`, (await text(page, '#who')) === address && (await text(page, '#username')) === address, await text(page, '#username'));
  check(`${label}: the route is one origin`, (await visible(page, 'route-ok')) && !(await visible(page, 'warnings')), await text(page, '#warnings'));
  const capabilities = await page.$$eval('#capabilities li', (els) => els.map((e) => e.textContent));
  check(`${label}: core and mail capabilities`, capabilities.includes('urn:ietf:params:jmap:core') && capabilities.includes('urn:ietf:params:jmap:mail'), capabilities);
  check(`${label}: one account at least`, (await page.$$('#accounts li')).length >= 1);
  check(`${label}: the JMAP API is on this origin`, (await text(page, '#api')).startsWith(`${base}/jmap/`), await text(page, '#api'));
  await page.screenshot({ path: `${outDir}/webmail-${label}-session.png`, fullPage: true });

  const cookies = await context.cookies(base);
  const session = cookies.find((c) => c.name === '__Host-mkjmap');
  check(`${label}: the session cookie is __Host-, Secure, HttpOnly, SameSite=Strict, path /`,
    Boolean(session && session.secure && session.httpOnly && session.sameSite === 'Strict' && session.path === '/'),
    session ? { secure: session.secure, httpOnly: session.httpOnly, sameSite: session.sameSite, path: session.path } : 'none');
  check(`${label}: script cannot read the cookie`, !(await page.evaluate(() => document.cookie)).includes('mkjmap'));

  await page.reload({ waitUntil: 'load' });
  await settle(page, 'session');
  check(`${label}: a reload keeps the session`, (await text(page, '#who')) === address);

  const before = await page.evaluate(() => window.__violations.length);
  check(`${label}: the page itself breaks no policy`, before === 0, await page.evaluate(() => window.__violations));
  const ran = await page.evaluate(async () => {
    const s = document.createElement('script');
    s.textContent = 'window.__inlineRan = true;';
    document.body.append(s);
    const frame = document.createElement('iframe');
    frame.setAttribute('sandbox', '');
    frame.srcdoc = '<p style="color: rgb(1, 2, 3)">A message body</p>';
    document.body.append(frame);
    await new Promise((r) => { setTimeout(r, 300); });
    return window.__inlineRan === true;
  });
  const after = await page.evaluate(() => window.__violations);
  check(`${label}: an injected inline script is blocked`, !ran && after.some((v) => v.startsWith('script-src')), after);
  check(`${label}: a sandboxed message frame is allowed`, !after.some((v) => v.startsWith('frame-src') || v.startsWith('style-src')), after);

  await page.click('#signout');
  await settle(page, 'signin');
  check(`${label}: sign-out shows the sign-in form`, await visible(page, 'signin'));
  const status = await page.evaluate(async () => (await fetch('/jmap/auth/session', { cache: 'no-store' })).status);
  check(`${label}: the session has ended`, status === 401, status);
  check(`${label}: the cookie is gone`, !(await context.cookies(base)).some((c) => c.name === '__Host-mkjmap'));
  check(`${label}: no unexpected console error`, consoleErrors.every((e) => /401|Unauthorized|Content Security Policy|inline script/i.test(e)), consoleErrors);
  await context.close();
}

await browser.close();
fs.writeFileSync(`${outDir}/report-webmail.json`, JSON.stringify({ base, results }, null, 2));
console.log(`MAILKERN-PROOF: status=${failed === 0 ? 'passed' : 'failed'} checks=${results.length} failed=${failed}`);
process.exit(failed === 0 ? 0 : 1);
