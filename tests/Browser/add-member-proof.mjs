// Real-browser proof of "Add member" for someone without an account (tests/Browser/README.md): headless
// Chrome, at a desktop and a phone width, adds a new e-mail address from the Members page in an in-app
// modal and MEASURES that the list behind does not move (scroll position and a row's position before,
// while the form is open, after the answer and after closing). It checks the initial-password modal (both
// boxes, the invitation text with this page's origin, the three copy actions on the clipboard), the
// row's "New initial password", then, in a second browser context, the sign-in with the initial password,
// the forced "Choose your password" page, the new password, and that the initial password is refused.
// Screenshots and a JSON report go to the out dir. Exits 1 when a check fails.
//
//   node add-member-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
const measurements = {};
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name) => page.screenshot({ path: `${outDir}/add-member-${name}.png` });
const settle = (ms = 300) => new Promise((r) => setTimeout(r, ms));
const members = `${base}/tenants/${seed.tenant}/members`;
const pattern = /^[A-HJ-NP-Za-km-z2-9]{4}(-[A-HJ-NP-Za-km-z2-9]{4}){4}$/;
// Signed in and in the app: "/" sends a member on to their tenant's first page.
const inApp = (tab) => !['/sign-in', '/choose-password'].includes(new URL(tab.url()).pathname);

// The copy buttons use the clipboard API, which browsers offer only on secure origins: the proof's server is
// plain HTTP inside Docker, so Chrome is told to treat it as secure, as HTTPS is in production.
const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox', `--unsafely-treat-insecure-origin-as-secure=${base}`] });
try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const email = `mailkern-proof-${vp}@example.com`;
    const chosen = `mailkern proof ${vp} chosen password`;
    const context = await browser.createBrowserContext();
    await context.overridePermissions(base, ['clipboard-read', 'clipboard-write', 'clipboard-sanitized-write']);
    const page = await context.newPage();
    await page.setViewport(viewport);
    await page.setCookie({ name: 'mk_session', value: seed.token, url: base });
    const dialogs = [];
    page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
    await page.goto(members, { waitUntil: 'networkidle0' });
    let navigations = 0;
    page.on('framenavigated', (f) => { if (f === page.mainFrame()) navigations++; });

    // The position of the list: the window's scroll and one row (the one nearest the window's middle).
    const scrolled = await page.evaluate(() => { const max = document.documentElement.scrollHeight - window.innerHeight; window.scrollTo(0, Math.min(240, Math.max(0, max))); return window.scrollY; });
    const reference = await page.evaluate(() => {
      const rows = Array.from(document.querySelectorAll('tr[data-row]'));
      const mid = window.innerHeight / 2;
      const tr = rows.reduce((best, r) => (Math.abs(r.getBoundingClientRect().top - mid) < Math.abs(best.getBoundingClientRect().top - mid) ? r : best), rows[0]);
      tr.setAttribute('data-proof-reference', '');
      return tr.querySelector('td')?.textContent.trim().split('\n')[0].trim() ?? '';
    });
    const position = () => page.evaluate(() => {
      const tr = document.querySelector('tr[data-proof-reference]') || Array.from(document.querySelectorAll('tr[data-row]')).find((r) => r.textContent.includes(window.mkProofRow));
      const r = tr ? tr.getBoundingClientRect() : null;
      return { scrollY: window.scrollY, rowTop: r ? Math.round(r.top * 10) / 10 : null, rowLeft: r ? Math.round(r.left * 10) / 10 : null };
    });
    await page.evaluate((t) => { window.mkProofRow = t; }, reference);
    const m = { scrolledTo: scrolled, referenceRow: reference, before: await position() };
    check(`${vp}: the list is scrolled before the modal opens`, m.before.scrollY > 0 && m.before.rowTop !== null, m.before);

    // 1. "Add member" opens the form in the in-app modal; the page stays where it is.
    await page.$eval('[data-create]', (a) => a.click());
    await page.waitForSelector('#modal-root [data-modal-create] form[data-modal-form]');
    await settle();
    m.formOpen = await position();
    check(`${vp}: the form has an optional name field`, await page.$eval('#modal-root input[name="name"]', (i) => !i.required), {});
    await page.type('#modal-root input[name="email"]', email);
    await page.type('#modal-root input[name="name"]', `Mailkern proof ${vp}`);
    await shot(page, `1-form-modal-${vp}`);

    // 2. Submit: the answer replaces the form in the same modal.
    await page.click('#modal-root [data-modal-create] button.btn-primary');
    await page.waitForSelector('#modal-root [data-initial-password]');
    await settle();
    m.answer = await position();
    const shown = await page.evaluate(() => ({
      title: document.querySelector('#initial-title').textContent.trim(),
      email: document.querySelector('#initial-email').textContent.trim(),
      password: document.querySelector('#initial-password').textContent.trim(),
      invitation: document.querySelector('#initial-invitation').textContent.replace(/\s+/g, ' ').trim(),
      text: document.querySelector('[data-initial-password]').textContent,
    }));
    const initial = shown.password;
    check(`${vp}: the modal's title`, shown.title === 'Member added: give them this', { title: shown.title });
    check(`${vp}: the e-mail box holds the address`, shown.email === email, { email: shown.email });
    check(`${vp}: the password box holds a generated password (20 characters, no look-alikes)`, pattern.test(initial), { length: initial.length });
    const invitation = `Sign in at ${base}/sign-in with ${email} and ${initial}. You will choose your own password the first time.`;
    check(`${vp}: the invitation text has the full sign-in address of this page`, shown.invitation === invitation, { invitation: shown.invitation.replace(initial, '…') });
    check(`${vp}: the modal says the password is shown once`, shown.text.includes('only time this password is shown'), {});
    const box = await page.$eval('#modal-root .modal-panel', (el) => { const r = el.getBoundingClientRect(); return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, vw: document.documentElement.clientWidth, vh: window.innerHeight }; });
    check(`${vp}: the modal fits the window`, box.left >= 0 && box.right <= box.vw, box);
    await shot(page, `2-initial-password-${vp}`);

    // 3. The copy actions put exactly the shown values on the clipboard.
    for (const [what, expected] of [['email', email], ['password', initial], ['invitation', invitation]]) {
      await page.click(`#modal-root [data-copy-what="${what}"]`);
      await settle(200);
      const copied = await page.evaluate(async (w) => ({ label: document.querySelector(`#modal-root [data-copy-what="${w}"]`).textContent.trim(), clip: await navigator.clipboard.readText().catch((e) => `unreadable: ${e.message}`) }), what);
      check(`${vp}: copying the ${what} puts it on the clipboard`, copied.clip === expected && copied.label === 'Copied', { label: copied.label, same: copied.clip === expected });
    }
    await shot(page, `3-copied-${vp}`);

    // 4. "I have copied it": the modal closes, the list region refreshes with the new row, nothing jumps.
    await page.click('#modal-root [data-modal-close].btn-primary');
    await page.waitForFunction((e) => !document.querySelector('#modal-root [data-initial-password]') && Array.from(document.querySelectorAll('tr[data-row]')).some((tr) => tr.textContent.includes(e)), { timeout: 10000 }, email);
    await settle();
    m.closed = await position();
    m.navigations = navigations;
    // The refreshed list has one row more, in its sorted place: rows below it move down by exactly its height.
    m.newRow = await page.evaluate((e) => {
      const tr = Array.from(document.querySelectorAll('tr[data-row]')).find((r) => r.textContent.includes(e));
      const ref = document.querySelector('tr[data-proof-reference]') || Array.from(document.querySelectorAll('tr[data-row]')).find((r) => r.textContent.includes(window.mkProofRow));
      const r = tr.getBoundingClientRect();
      return { height: Math.round(r.height * 10) / 10, aboveReference: r.top < ref.getBoundingClientRect().top };
    }, email);
    measurements[vp] = m;
    const same = (a, b) => a.scrollY === b.scrollY && Math.abs(a.rowTop - b.rowTop) < 1;
    check(`${vp}: the list did not move while the form was open`, same(m.before, m.formOpen), { before: m.before, formOpen: m.formOpen });
    check(`${vp}: the list did not move with the answer`, same(m.before, m.answer), { before: m.before, answer: m.answer });
    check(`${vp}: the window kept its scroll position after closing`, m.closed.scrollY === m.before.scrollY, { before: m.before, closed: m.closed });
    const shift = Math.round((m.closed.rowTop - m.before.rowTop) * 10) / 10;
    check(`${vp}: after closing, the reference row moved only by the inserted row`, Math.abs(shift - (m.newRow.aboveReference ? m.newRow.height : 0)) < 1.5, { shift, newRow: m.newRow });
    check(`${vp}: no page load from opening to closing`, navigations === 0, { navigations });
    const note = await page.evaluate((e) => { const tr = Array.from(document.querySelectorAll('tr[data-row]')).find((r) => r.textContent.includes(e)); return (tr?.querySelector('[data-note]') || {}).textContent?.trim() ?? ''; }, email);
    check(`${vp}: the new row says "Invited, has not chosen a password"`, note === 'Invited, has not chosen a password', { note });
    check(`${vp}: the page is no wider than the window`, await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), {});
    await shot(page, `4-list-after-${vp}`);

    // 5. The row's "New initial password": a confirmation, then a new password; the first one is dead.
    const openMenu = async () => {
      const row = await page.evaluateHandle((e) => Array.from(document.querySelectorAll('tr[data-row]')).find((tr) => tr.textContent.includes(e)), email);
      await row.evaluate((tr) => tr.scrollIntoView({ block: 'center', inline: 'nearest' }));
      await settle();
      await (await row.evaluateHandle((tr) => tr.querySelector('[data-kebab-toggle]'))).click();
      await page.waitForSelector('[data-kebab-menu]:not([hidden])');
      return page.$$eval('[data-kebab-menu]:not([hidden]) [role="menuitem"]', (els) => els.map((e) => e.textContent.trim()));
    };
    const items = await openMenu();
    check(`${vp}: the row offers "New initial password"`, items.includes('New initial password') && !items.some((i) => i.includes('link')), { items });
    await shot(page, `5-row-menu-${vp}`);
    await page.click('[data-kebab-menu]:not([hidden]) [data-action="initial-password"]');
    await page.waitForSelector('#modal-root [data-confirm="initial-password"] form[data-modal-form]');
    await shot(page, `6-new-password-confirm-${vp}`);
    await page.click('#modal-root [data-confirm="initial-password"] button.btn-primary');
    await page.waitForSelector('#modal-root [data-initial-password]');
    const renewed = await page.evaluate(() => ({ title: document.querySelector('#initial-title').textContent.trim(), password: document.querySelector('#initial-password').textContent.trim() }));
    check(`${vp}: "New initial password" shows a new password once`, renewed.title === 'New initial password: give them this' && pattern.test(renewed.password) && renewed.password !== initial, { title: renewed.title });
    await shot(page, `7-new-password-${vp}`);
    await page.click('#modal-root [data-modal-close].btn-primary');
    await page.waitForFunction(() => !document.querySelector('#modal-root [data-initial-password]'));

    // 6. The person, in a second browser context without a session.
    const person = await browser.createBrowserContext();
    const tab = await person.newPage();
    await tab.setViewport(viewport);
    tab.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
    const signIn = async (password) => {
      await tab.goto(`${base}/sign-in`, { waitUntil: 'networkidle0' });
      await tab.type('input[name="email"]', email);
      await tab.type('input[name="password"]', password);
      await Promise.all([tab.waitForNavigation({ waitUntil: 'networkidle0' }), tab.click('form[action="/sign-in"] button.btn-primary')]);
      return new URL(tab.url()).pathname;
    };
    const replaced = await signIn(initial);
    check(`${vp}: the replaced initial password is refused`, replaced === '/sign-in' && (await tab.$('[data-form-error]')) !== null, { path: replaced });
    const landed = await signIn(renewed.password);
    check(`${vp}: signing in with the initial password lands on "Choose your password"`, landed === '/choose-password' && (await tab.$('form[data-set-password]')) !== null, { path: landed });
    await shot(tab, `8-choose-password-${vp}`);
    await tab.goto(members, { waitUntil: 'networkidle0' });
    check(`${vp}: nothing else is reachable before the change`, new URL(tab.url()).pathname === '/choose-password', { path: new URL(tab.url()).pathname });
    await tab.type('input[name="password"]', renewed.password);
    await Promise.all([tab.waitForNavigation({ waitUntil: 'networkidle0' }), tab.click('form[data-set-password] button.btn-primary')]);
    const error = await tab.$eval('[data-error-for="password"]', (el) => el.textContent.trim());
    check(`${vp}: the initial password cannot be chosen again`, error.includes('not the one you were given'), { error });
    await shot(tab, `9-choose-password-error-${vp}`);
    await tab.$eval('input[name="password"]', (i) => { i.value = ''; });
    await tab.type('input[name="password"]', chosen);
    await Promise.all([tab.waitForNavigation({ waitUntil: 'networkidle0' }), tab.click('form[data-set-password] button.btn-primary')]);
    const welcome = await tab.$eval('[data-toast]', (el) => el.textContent.trim()).catch(() => '');
    check(`${vp}: the chosen password is saved and the person is in`, inApp(tab) && welcome.includes('Your password is saved'), { path: new URL(tab.url()).pathname, welcome });
    await shot(tab, `10-signed-in-${vp}`);
    await person.close();

    // 7. A third context: the initial password is dead, the chosen one works.
    const later = await browser.createBrowserContext();
    const again = await later.newPage();
    await again.setViewport(viewport);
    again.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
    const tryPassword = async (password) => {
      await again.goto(`${base}/sign-in`, { waitUntil: 'networkidle0' });
      await again.type('input[name="email"]', email);
      await again.type('input[name="password"]', password);
      await Promise.all([again.waitForNavigation({ waitUntil: 'networkidle0' }), again.click('form[action="/sign-in"] button.btn-primary')]);
      return new URL(again.url()).pathname;
    };
    const dead = await tryPassword(renewed.password);
    check(`${vp}: the initial password is refused after the change`, dead === '/sign-in' && (await again.$('[data-form-error]')) !== null, { path: dead });
    await shot(again, `11-initial-refused-${vp}`);
    const works = await tryPassword(chosen);
    check(`${vp}: the chosen password signs in, straight to the app`, !['/sign-in', '/choose-password'].includes(works), { path: works });
    await later.close();

    // 8. Back in the list: no longer invited, no "New initial password".
    await page.goto(members, { waitUntil: 'networkidle0' });
    const after = await page.evaluate((e) => { const tr = Array.from(document.querySelectorAll('tr[data-row]')).find((r) => r.textContent.includes(e)); return tr ? !!tr.querySelector('[data-note]') : null; }, email);
    check(`${vp}: after choosing a password the person is no longer invited`, after === false, { after });
    const itemsAfter = await openMenu();
    check(`${vp}: the row no longer offers "New initial password"`, !itemsAfter.includes('New initial password'), { items: itemsAfter });
    await page.keyboard.press('Escape');
    check(`${vp}: no browser dialog at any step`, dialogs.length === 0, { dialogs });
    await context.close();
  }
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-add-member.json`, JSON.stringify({ failed, measurements, results }, null, 2));
console.log(JSON.stringify(measurements));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
