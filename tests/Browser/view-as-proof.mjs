// Real-browser proof of "password as text" and "view as" (work item #334, tests/Browser/README.md): headless
// Chrome, at a desktop and a phone width. As the seed's operator it creates a user on the Users page and checks
// the one-time password modal (title, password, copy buttons, invitation, "Check sign-in"). "Check sign-in" opens
// the view-as at "Choose your password" with the form off and the banner on top; the operator continues as the
// user, a change of the user's profile is refused, and "Return to my account" brings the operator back. Then the
// operator adds the user to the seed's tenant, starts "View as" from the row menu, works in the tenant as the user
// (a suppression is made, recorded as "operator as user"), cannot make an API key, and returns. The audit log
// shows the start and the end. Last, the user signs in with the password from the modal and chooses their own.
// Every address is mailkern-proof-…; screenshots and a JSON report go to the out dir. Exits 1 when a check fails.
//
//   node view-as-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/view-as-${name}.png`, fullPage });
const pattern = /^[A-HJ-NP-Za-km-z2-9]{4}(-[A-HJ-NP-Za-km-z2-9]{4}){4}$/;

// The copy buttons use the clipboard API, offered only on secure origins: the proof's server is plain HTTP inside
// Docker, so Chrome is told to treat it as secure, as HTTPS is in production (as in add-member-proof.mjs).
const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox', `--unsafely-treat-insecure-origin-as-secure=${base}`] });
const dialogs = [];
const on = (page) => ({
  fits: () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
  text: (selector) => page.$eval(selector, (el) => el.textContent.replace(/\s+/g, ' ').trim()).catch(() => ''),
  path: () => new URL(page.url()).pathname,
  submit: (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]),
  toast: (kind) => page.$$eval(`[data-toast="${kind}"] span`, (els) => els.map((e) => e.textContent.trim())),
  banner: () => page.$eval('[data-view-as-banner]', (el) => el.textContent.replace(/\s+/g, ' ').trim()).catch(() => null),
  rowMenu: async (text) => {
    const row = await page.evaluateHandle((t) => Array.from(document.querySelectorAll('tr[data-row]')).find((tr) => tr.textContent.includes(t)), text);
    await (await row.evaluateHandle((tr) => tr.querySelector('[data-kebab-toggle]'))).click();
    await page.waitForSelector('[data-kebab-menu]:not([hidden])');
    return page.$$eval('[data-kebab-menu]:not([hidden]) [role="menuitem"]', (els) => els.map((e) => e.textContent.trim()));
  },
});
const tab = async (viewport, token = null) => {
  const context = await browser.createBrowserContext();
  await context.overridePermissions(base, ['clipboard-read', 'clipboard-write', 'clipboard-sanitized-write']);
  const page = await context.newPage();
  await page.setViewport(viewport);
  if (token) await page.setCookie({ name: 'mk_session', value: token, url: base });
  page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
  return { context, page, ...on(page) };
};

try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const op = await tab(viewport, seed.token);
    const page = op.page;
    const email = `mailkern-proof-${vp}@example.com`;

    // 1. Create user: no password field; the answer shows the password once, as text.
    await page.goto(`${base}/users/new`, { waitUntil: 'networkidle0' });
    check(`${vp}: the create form has no password field`, (await page.$('input[name="password"]')) === null, {});
    await page.type('input[name="email"]', email);
    await page.type('input[name="name"]', `Mailkern proof ${vp}`);
    await op.submit('main form button.btn-primary');
    await page.waitForSelector('[data-initial-password]');
    const title = await op.text('#initial-title');
    const password = await page.$eval('#initial-password', (el) => el.textContent.trim());
    const invitation = await op.text('[data-invitation]');
    check(`${vp}: the modal's title`, title === 'User created: give them this', { title });
    check(`${vp}: the password is shown as text`, pattern.test(password), { length: password.length });
    check(`${vp}: the invitation holds the sign-in address, the address and the password`, invitation.includes(`${base}/sign-in`) && invitation.includes(email) && invitation.includes(password), {});
    for (const [what, expected] of [['email', email], ['password', password]]) {
      await page.click(`[data-initial-password] [data-copy-what="${what}"]`);
      const clip = await page.evaluate(() => navigator.clipboard.readText().catch((e) => `unreadable: ${e.message}`));
      check(`${vp}: "Copy" puts the ${what} on the clipboard`, clip === expected, { same: clip === expected });
    }
    check(`${vp}: the modal has "Check sign-in"`, (await page.$('form[data-check-sign-in] button')) !== null, {});
    check(`${vp}: the modal fits the window`, await op.fits(), {});
    await shot(page, `1-password-as-text-${vp}`, false);

    // 2. "Check sign-in": the view-as starts where the user starts.
    await op.submit('form[data-check-sign-in] button');
    check(`${vp}: Check sign-in opens "Choose your password"`, op.path() === '/choose-password', { path: op.path() });
    const banner = await op.banner();
    check(`${vp}: the banner names the user and the operator`, banner !== null && banner.includes(`You are signed in as ${email}, by operator@example.com`) && banner.includes('UTC'), { banner });
    check(`${vp}: the banner names no tenant`, banner !== null && !banner.includes('Acme'), { banner });
    check(`${vp}: the password form is off`, await page.$eval('form[data-set-password] fieldset', (f) => f.disabled).catch(() => false), {});
    check(`${vp}: "Choose your password" with the banner fits the window`, await op.fits(), {});
    await shot(page, `2-check-sign-in-${vp}`);
    await op.submit('a[data-view-as-continue]');
    check(`${vp}: "Continue as them" goes on as the user`, (await op.banner()) !== null && op.path() !== '/choose-password', { path: op.path() });
    // The left menu and the account menu, where an operator's platform menu would be (work item #742).
    const nav = await page.$$eval('#main-nav a, #account-menu a', (as) => as.map((a) => a.textContent.trim()));
    check(`${vp}: as the user there is no Tenants or Users entry`, !nav.includes('Tenants') && !nav.includes('Users'), { nav });
    await page.goto(`${base}/profile`, { waitUntil: 'networkidle0' });
    await page.$eval('input[name="name"]', (i) => { i.value = 'Changed by the operator'; });
    await op.submit('form[action="/profile"] button.btn-primary');
    const profileText = await page.evaluate(() => document.body.innerText);
    check(`${vp}: the user's profile cannot be changed while viewing as`, profileText.includes('Not while viewing as this user'), {});
    await shot(page, `3-profile-refused-${vp}`);
    await op.submit('button[data-view-as-return]');
    check(`${vp}: "Return to my account" brings the operator back to Users`, op.path() === '/users' && (await op.banner()) === null, { path: op.path() });
    check(`${vp}: the operator is told the view-as ended`, (await op.toast('ok')).some((t) => t.includes('back in your own account')), { ok: await op.toast('ok') });

    // 3. The operator adds the user to the seed's tenant, then "View as" from the row menu.
    await page.goto(`${base}/tenants/${seed.tenant}/members`, { waitUntil: 'networkidle0' });
    await page.$eval('[data-create]', (a) => a.click());
    await page.waitForSelector('#modal-root [data-modal-create] form[data-modal-form]');
    await page.type('#modal-root input[name="email"]', email);
    await page.select('#modal-root select[name="role"]', 'member');
    await page.click('#modal-root [data-modal-create] button.btn-primary');
    await page.waitForFunction(() => !document.querySelector('#modal-root [data-modal-create] form[data-modal-form]'), { timeout: 10000 });
    await page.goto(`${base}/users?q=${encodeURIComponent(email)}`, { waitUntil: 'networkidle0' });
    const items = await op.rowMenu(email);
    check(`${vp}: the user's row menu has "New initial password" and "View as"`, items.includes('New initial password') && items.includes('View as'), { items });
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="view-as"]');
    await page.waitForSelector('#modal-root [data-confirm="view-as"] button[data-view-as-start]');
    const confirmText = await op.text('#modal-root [data-confirm="view-as"]');
    check(`${vp}: the modal says what stays off`, confirmText.includes('no message can be sent') && confirmText.includes('30 minutes'), {});
    await shot(page, `4-view-as-confirm-${vp}`, false);
    await op.submit('#modal-root button[data-view-as-start]');
    if (op.path() === '/choose-password') await op.submit('a[data-view-as-continue]');
    check(`${vp}: as the user, home is the tenant`, op.path() === `/tenants/${seed.tenant}`, { path: op.path() });

    // 4. Full impersonation: a suppression is made as the user; an API key is refused.
    await page.goto(`${base}/tenants/${seed.tenant}/suppressions/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="email"]', `mailkern-proof-${vp}-blocked@example.org`);
    await op.submit('main form button.btn-primary');
    check(`${vp}: the operator acts as the user (a suppression is made)`, (await page.evaluate(() => document.body.innerText)).includes(`mailkern-proof-${vp}-blocked@example.org`), { path: op.path() });
    await page.goto(`${base}/tenants/${seed.tenant}/api-keys/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="name"]', `mailkern-proof-${vp}-key`);
    await op.submit('main form button.btn-primary');
    check(`${vp}: no API key is made while viewing as`, (await page.evaluate(() => document.body.innerText)).includes('Not while viewing as this user'), {});
    check(`${vp}: the banner is on this page too`, (await op.banner()) !== null, {});
    check(`${vp}: the refused page fits the window`, await op.fits(), {});
    await shot(page, `5-api-key-refused-${vp}`);
    await op.submit('button[data-view-as-return]');

    // 5. The audit log: the start, the end, and the change recorded as "operator as user".
    await page.goto(`${base}/audit?q=${encodeURIComponent('operator@example.com')}`, { waitUntil: 'networkidle0' });
    const audit = await page.evaluate(() => document.body.innerText);
    check(`${vp}: the audit log has the start and the end`, audit.includes('user.view_as_started') && audit.includes('user.view_as_ended'), {});
    check(`${vp}: the change is recorded as the operator acting as the user`, audit.includes(`operator@example.com as ${email}`), {});
    check(`${vp}: the password is in no audit entry`, !audit.includes(password), {});
    await shot(page, `6-audit-${vp}`);

    // 6. The user signs in with the password from the modal and must choose their own.
    const person = await tab(viewport);
    await person.page.goto(`${base}/sign-in`, { waitUntil: 'networkidle0' });
    await person.page.type('input[name="email"]', email);
    await person.page.type('input[name="password"]', password);
    await person.submit('form[action="/sign-in"] button.btn-primary');
    check(`${vp}: the user's first sign-in asks for their own password`, person.path() === '/choose-password' && (await person.banner()) === null, { path: person.path() });
    await person.page.type('input[name="password"]', `mailkern proof ${vp} chosen password`);
    await person.submit('form[data-set-password] button.btn-primary');
    check(`${vp}: the user is in, with no banner`, person.path() === `/tenants/${seed.tenant}` && (await person.banner()) === null, { path: person.path() });

    // Everything this run made lives in the proof's own database, which bin/proof removes with its containers.
    await person.context.close();
    await op.context.close();
  }
  check('no browser dialog was used', dialogs.length === 0, { dialogs });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-view-as.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
