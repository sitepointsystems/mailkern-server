// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only
//
// Real-browser proof of the shell (work items #719 and #742, tests/Browser/README.md): headless Chrome at 1440, 768
// and 390 wide. "/" leads each role to a dashboard (the operator to the platform's, a member to their tenant's); a
// click on a tenant's name opens its dashboard; the left menu holds one primary menu (the platform's on a platform
// page, the tenant's sections on a tenant page); an operator inside a tenant finds the platform menu as a section
// of the account menu; the header's tenant switcher (an operator's search and recent tenants, a member's tenants)
// opens and closes by mouse and keyboard and keeps the header on one line on a phone; the account menu under the name opens and
// closes by mouse and keyboard with aria-expanded following it and the focus coming back; the theme is switched
// from it; on a phone the menu sheet closes with Escape and its button says so (QA report 18). A child's own owner
// sees nothing of its parent; an operator viewing as the owner sees the owner's shell and the way back. No page
// scrolls sideways and no browser dialog appears. Screenshots and a JSON report go to the out dir.
//
//   node shell-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = {
  w1440: { width: 1440, height: 900 },
  w768: { width: 768, height: 1024 },
  w390: { width: 390, height: 844, isMobile: true, hasTouch: true },
};
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = false) => page.screenshot({ path: `${outDir}/shell-${name}.png`, fullPage });

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
const dialogs = [];
const tab = async (viewport, token) => {
  const context = await browser.createBrowserContext();
  const page = await context.newPage();
  await page.setViewport(viewport);
  await page.setCookie({ name: 'mk_session', value: token, url: base });
  page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
  return {
    context,
    page,
    go: (path) => page.goto(`${base}${path}`, { waitUntil: 'networkidle0' }),
    path: () => new URL(page.url()).pathname,
    fits: () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
    texts: (selector) => page.$$eval(selector, (els) => els.map((e) => e.textContent.replace(/\s+/g, ' ').trim())),
    attr: (selector, name) => page.$eval(selector, (el, n) => el.getAttribute(n), name).catch(() => null),
    focused: () => page.evaluate(() => (document.activeElement ? (document.activeElement.id || document.activeElement.textContent.trim()) : '')),
    click: (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]),
  };
};
// On a phone the sidebar is a sheet: open it to read or use it.
// Menus and the sheet move in for a moment (none with "reduce motion"): screenshots wait until they have settled.
const settle = () => new Promise((resolve) => { setTimeout(resolve, 400); });
const openNav = async (t, phone) => {
  if (!phone) return;
  await t.page.click('[data-nav-toggle]');
  await t.page.waitForSelector('body.nav-open');
  await settle();
  const r = await t.page.$eval('#main-nav', (n) => { const b = n.getBoundingClientRect(); return { left: b.left, right: b.right, w: innerWidth }; });
  check(`phone: the open sheet is fully in view`, r.left === 0 && r.right <= r.w, r);
};

try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const phone = viewport.width < 768;

    // 1. The operator: "/" is the platform dashboard; the account menu; the theme; a tenant from the list.
    const op = await tab(viewport, seed.token);
    await op.go('/');
    check(`${vp}: the operator lands on the platform dashboard`, op.path() === '/dashboard', { path: op.path() });
    check(`${vp}: the platform dashboard has its tiles`, (await op.texts('[data-dashboard="platform"] > [data-tile]')).length === 7, {});
    check(`${vp}: the platform dashboard fits`, await op.fits(), {});
    check(`${vp}: on a platform page the left menu is the platform menu`, JSON.stringify(await op.texts('#main-nav [data-nav-platform] a')) === JSON.stringify(['Dashboard', 'Tenants', 'Users', 'Usage', 'Audit log', 'Feedback events']), {});
    check(`${vp}: the search and recent tenants left the sidebar`, (await op.page.$('#main-nav form, #main-nav [data-tenant-switcher]')) === null, {});
    check(`${vp}: the header's switcher stands in for a tenant's name`, (await op.texts('[data-tenant-button]'))[0].startsWith('Choose a tenant'), { t: await op.texts('[data-tenant-button]') });
    const header = await op.page.$eval('.app-header', (h) => { const kids = [...h.querySelectorAll('[data-nav-toggle], [data-tenant-button], [data-account-button]')].filter((k) => k.offsetParent !== null).map((k) => k.getBoundingClientRect()); return { tops: kids.map((r) => Math.round(r.top)), rights: kids.map((r) => Math.round(r.right)), w: innerWidth, h: h.getBoundingClientRect().height }; });
    check(`${vp}: the header keeps its controls on one line`, Math.max(...header.tops) - Math.min(...header.tops) <= 6 && Math.max(...header.rights) <= header.w && header.h < 70, header);
    await shot(op.page, `01-platform-dashboard-${vp}`, true);

    await op.page.focus('[data-account-button]');
    await op.page.keyboard.press('Enter');
    await op.page.waitForSelector('#account-menu:not([hidden])');
    check(`${vp}: Enter opens the account menu and aria-expanded follows`, (await op.attr('[data-account-button]', 'aria-expanded')) === 'true', {});
    check(`${vp}: the focus is on the menu's first item`, (await op.focused()) === 'Your profile', { focused: await op.focused() });
    const box = await op.page.$eval('#account-menu', (m) => { const r = m.getBoundingClientRect(); return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, w: innerWidth, h: innerHeight }; });
    check(`${vp}: the account menu is inside the window`, box.left >= 0 && box.right <= box.w && box.top >= 0 && box.bottom <= box.h, box);
    const items = await op.texts('#account-menu [role="menuitem"], #account-menu [role="menuitemradio"]');
    check(`${vp}: the account menu holds profile, sessions, theme and sign out`, JSON.stringify(items) === JSON.stringify(['Your profile', 'Sessions', 'Light', 'Dark', 'Same as the system', 'Sign out']), { items });
    await op.page.keyboard.press('ArrowDown');
    check(`${vp}: ArrowDown moves to Sessions`, (await op.focused()) === 'Sessions', { focused: await op.focused() });
    await settle();
    check(`${vp}: the open account menu is opaque`, (await op.page.$eval('#account-menu', (m) => getComputedStyle(m).opacity)) === '1', {});
    await shot(op.page, `02-account-menu-open-${vp}`);
    await op.page.keyboard.press('Escape');
    check(`${vp}: Escape closes the account menu`, await op.page.$eval('#account-menu', (m) => m.hidden), {});
    check(`${vp}: aria-expanded is false again`, (await op.attr('[data-account-button]', 'aria-expanded')) === 'false', {});
    check(`${vp}: the focus is back on the account button`, (await op.focused()) === 'account-button', { focused: await op.focused() });
    await op.page.click('[data-account-button]');
    await op.page.waitForSelector('#account-menu:not([hidden])');
    await op.page.mouse.click(5, viewport.height - 5);
    check(`${vp}: a click outside closes the account menu`, await op.page.$eval('#account-menu', (m) => m.hidden), {});

    await op.page.click('[data-account-button]');
    await op.page.waitForSelector('#account-menu:not([hidden])');
    await op.click('#account-menu button[value="dark"]');
    check(`${vp}: Dark from the menu turns the page dark and stays on it`, (await op.attr('html', 'data-theme')) === 'dark' && op.path() === '/dashboard', { theme: await op.attr('html', 'data-theme'), path: op.path() });
    await shot(op.page, `03-platform-dashboard-dark-${vp}`, true);
    await op.page.click('[data-account-button]');
    await op.page.waitForSelector('#account-menu:not([hidden])');
    await op.click('#account-menu button[value="system"]');
    check(`${vp}: back to the system's theme`, (await op.attr('html', 'data-theme')) === null, {});

    await op.go('/tenants');
    await op.click(`table a[href="/tenants/${seed.tenant}"]`);
    check(`${vp}: the tenant's name opens its dashboard`, op.path() === `/tenants/${seed.tenant}`, { path: op.path() });
    const sections = await op.texts('[data-tenant-tabs] a');
    check(`${vp}: the tenant's sections are in the sidebar, the dashboard first`, sections[0] === 'Dashboard' && sections.includes('API keys') && sections.includes('Child tenants'), { sections });
    check(`${vp}: the tab bar across the page is gone`, (await op.page.$('main [data-tenant-tabs]')) === null, {});
    check(`${vp}: the header's switcher names the tenant`, (await op.texts('[data-header-tenant]'))[0].startsWith('Acme'), { t: await op.texts('[data-header-tenant]') });
    check(`${vp}: inside a tenant the left menu has no platform menu`, (await op.page.$('#main-nav [data-nav-platform]')) === null, {});
    check(`${vp}: the tenant dashboard fits`, await op.fits(), {});

    // The platform menu as a section of the account menu.
    await op.page.click('[data-account-button]');
    await op.page.waitForSelector('#account-menu:not([hidden])');
    const inTenant = await op.texts('#account-menu [role="menuitem"], #account-menu [role="menuitemradio"]');
    check(`${vp}: inside a tenant the account menu has the Platform section first`, JSON.stringify(inTenant) === JSON.stringify(['Dashboard', 'Tenants', 'Users', 'Usage', 'Audit log', 'Feedback events', 'Your profile', 'Sessions', 'Light', 'Dark', 'Same as the system', 'Sign out']), { inTenant });
    check(`${vp}: under its heading`, (await op.texts('#account-platform'))[0] === 'Platform', {});
    const accountBox = await op.page.$eval('#account-menu', (m) => { const r = m.getBoundingClientRect(); return { top: r.top, bottom: r.bottom, left: r.left, right: r.right, w: innerWidth, h: innerHeight }; });
    check(`${vp}: the longer account menu is inside the window`, accountBox.left >= 0 && accountBox.right <= accountBox.w && accountBox.top >= 0 && accountBox.bottom <= accountBox.h, accountBox);
    await settle();
    await shot(op.page, `04a-operator-tenant-account-menu-${vp}`);
    await op.page.keyboard.press('Escape');

    // The header's tenant switcher: keyboard, focus, the recent list, the open tenant marked, Escape.
    await op.page.focus('[data-tenant-button]');
    await op.page.keyboard.press('Enter');
    await op.page.waitForSelector('#tenant-panel:not([hidden])');
    check(`${vp}: Enter opens the switcher and aria-expanded follows`, (await op.attr('[data-tenant-button]', 'aria-expanded')) === 'true', {});
    check(`${vp}: the search field has the focus`, (await op.focused()) === 'tenant-search', { focused: await op.focused() });
    check(`${vp}: Acme is among the recent tenants, marked as open`, JSON.stringify(await op.texts('#tenant-panel [data-tenant-link][aria-current="true"]')) === JSON.stringify(['Acme']), {});
    await op.page.keyboard.press('ArrowDown');
    check(`${vp}: ArrowDown moves to the first tenant`, (await op.focused()) === 'Acme', { focused: await op.focused() });
    const panelBox = await op.page.$eval('#tenant-panel', (m) => { const r = m.getBoundingClientRect(); return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, w: innerWidth, h: innerHeight }; });
    check(`${vp}: the switcher's panel is inside the window`, panelBox.left >= 0 && panelBox.right <= panelBox.w && panelBox.bottom <= panelBox.h, panelBox);
    if (phone) check(`${vp}: on a phone the panel is the full width`, panelBox.right - panelBox.left >= panelBox.w - 20, panelBox);
    await settle();
    await shot(op.page, `04b-operator-tenant-switcher-${vp}`);
    await op.page.keyboard.press('Escape');
    check(`${vp}: Escape closes the switcher`, await op.page.$eval('#tenant-panel', (m) => m.hidden), {});
    check(`${vp}: the focus is back on the switcher`, (await op.focused()) === 'tenant-button', { focused: await op.focused() });
    await op.page.click('[data-tenant-button]');
    await op.page.waitForSelector('#tenant-panel:not([hidden])');
    await op.page.type('#tenant-search', 'Glob');
    check(`${vp}: typing narrows the recent list`, (await op.page.$$eval('#tenant-panel [data-tenant-link]', (els) => els.filter((e) => !e.hidden).length)) === 0 && !(await op.page.$eval('[data-tenant-empty]', (e) => e.hidden)), {});
    await Promise.all([op.page.waitForNavigation({ waitUntil: 'networkidle0' }), op.page.keyboard.press('Enter')]);
    check(`${vp}: Enter searches all tenants`, op.path() === '/tenants' && (await op.texts('tr[data-row] td:first-child')).some((t) => t.includes('Globex')), { path: op.path() });
    await op.go(`/tenants/${seed.tenant}`);
    await openNav(op, phone);
    await shot(op.page, `04-operator-tenant-dashboard-${vp}`);
    if (phone) {
      check(`${vp}: the Menu button says the sheet is open`, (await op.attr('[data-nav-toggle]', 'aria-expanded')) === 'true', {});
      await op.page.keyboard.press('Escape');
      check(`${vp}: Escape closes the sheet`, !(await op.page.evaluate(() => document.body.classList.contains('nav-open'))), {});
      check(`${vp}: and the Menu button says so (QA report 18)`, (await op.attr('[data-nav-toggle]', 'aria-expanded')) === 'false', {});
      check(`${vp}: the focus is back on the Menu button`, (await op.page.evaluate(() => document.activeElement && document.activeElement.hasAttribute('data-nav-toggle'))), {});
    }
    await op.context.close();

    // The member of two tenants: the switcher lists both; their profile keeps the last tenant's sections.
    const member = await tab(viewport, seed.sessions.member);
    await member.go(`/tenants/${seed.globex}`);
    await member.go('/');
    check(`${vp}: the member has no platform menu anywhere`, (await member.page.$('[data-nav-platform], [data-account-platform]')) === null, {});
    await member.page.click('[data-tenant-button]');
    await member.page.waitForSelector('#tenant-panel:not([hidden])');
    const theirs = await member.texts('#tenant-panel [data-tenant-link]');
    check(`${vp}: the member's switcher lists their two tenants`, theirs.length === 2 && theirs.includes('Acme') && theirs.includes('Globex'), { theirs });
    check(`${vp}: with no search`, (await member.page.$('#tenant-panel form')) === null, {});
    check(`${vp}: the focus is on the first tenant`, theirs.includes(await member.focused()), { focused: await member.focused() });
    await settle();
    await shot(member.page, `11-member-switcher-${vp}`);
    await member.click(`#tenant-panel a[href="/tenants/${seed.globex}"]`);
    check(`${vp}: a tenant in the switcher opens its dashboard`, member.path() === `/tenants/${seed.globex}`, { path: member.path() });
    await member.go('/profile');
    await openNav(member, phone);
    check(`${vp}: the member's profile shows the last tenant's sections`, (await member.texts('#main-nav [data-tenant-heading]'))[0] === 'Globex', {});
    await shot(member.page, `12-member-profile-${vp}`);
    await member.context.close();

    // 2. The owner: "/" is Acme's dashboard; a dialog from a row menu.
    const owner = await tab(viewport, seed.sessions.owner);
    await owner.go('/');
    check(`${vp}: the owner lands on the tenant dashboard`, owner.path() === `/tenants/${seed.tenant}`, { path: owner.path() });
    check(`${vp}: the owner's sidebar has no platform pages`, (await owner.page.$('[data-nav-platform]')) === null, {});
    check(`${vp}: the owner's dashboard fits`, await owner.fits(), {});
    await shot(owner.page, `05-owner-tenant-dashboard-${vp}`, true);
    await openNav(owner, phone);
    await shot(owner.page, `06-owner-sidebar-${vp}`);
    await owner.go(`/tenants/${seed.tenant}/api-keys`);
    await owner.page.click('tr[data-row] [data-kebab-toggle]');
    await owner.page.waitForSelector('[data-kebab-menu]:not([hidden])');
    await owner.page.click('[data-kebab-menu]:not([hidden]) [data-action="delete"]');
    await owner.page.waitForSelector('#modal-root [data-modal]');
    const dialogBox = await owner.page.$eval('#modal-root .modal-panel', (m) => { const r = m.getBoundingClientRect(); return { top: r.top, bottom: r.bottom, h: innerHeight }; });
    check(`${vp}: the delete dialog is inside the window`, dialogBox.top >= 0 && dialogBox.bottom <= dialogBox.h, dialogBox);
    await settle();
    await shot(owner.page, `07-delete-dialog-${vp}`);
    await owner.page.keyboard.press('Escape');
    await owner.go('/profile');
    check(`${vp}: the profile page fits`, await owner.fits(), {});
    await shot(owner.page, `08-profile-${vp}`, true);
    await owner.go(`/tenants/${seed.child}`);
    check(`${vp}: the owner reaches the child through the parent`, owner.path() === `/tenants/${seed.child}` && (await owner.texts('[data-breadcrumb] a')).includes('Acme'), {});
    await owner.context.close();

    // 3. The viewer reads the same dashboard; 4. the child's own owner sees nothing of its parent.
    const viewer = await tab(viewport, seed.sessions.viewer);
    await viewer.go('/');
    check(`${vp}: the viewer lands on the tenant dashboard too`, viewer.path() === `/tenants/${seed.tenant}`, { path: viewer.path() });
    await viewer.context.close();
    const childOwner = await tab(viewport, seed.sessions.child_owner);
    await childOwner.go('/');
    const childBody = await childOwner.page.evaluate(() => document.body.innerText);
    check(`${vp}: the child's owner lands on the child`, childOwner.path() === `/tenants/${seed.child}`, { path: childOwner.path() });
    check(`${vp}: and sees nothing of the parent`, !childBody.includes('Acme'), {});
    await shot(childOwner.page, `09-child-owner-dashboard-${vp}`);
    await childOwner.context.close();

    // 5. View as the owner: the owner's shell, the way back in the account menu.
    const viewAs = await tab(viewport, seed.token);
    await viewAs.go(`/users?q=${encodeURIComponent('mailkern-proof-owner@example.com')}`);
    await viewAs.page.click('tr[data-row] [data-kebab-toggle]');
    await viewAs.page.waitForSelector('[data-kebab-menu]:not([hidden])');
    await viewAs.page.click('[data-kebab-menu]:not([hidden]) [data-action="view-as"]');
    await viewAs.page.waitForSelector('#modal-root button[data-view-as-start]');
    await viewAs.click('#modal-root button[data-view-as-start]');
    await viewAs.go('/');
    check(`${vp}: viewing as the owner lands on their dashboard`, viewAs.path() === `/tenants/${seed.tenant}`, { path: viewAs.path() });
    await viewAs.page.click('[data-account-button]');
    await viewAs.page.waitForSelector('#account-menu:not([hidden])');
    const asItems = await viewAs.texts('#account-menu [role="menuitem"], #account-menu [role="menuitemradio"]');
    check(`${vp}: the menu has the way back and no theme`, JSON.stringify(asItems) === JSON.stringify(['Your profile', 'Sessions', 'Return to my account']), { asItems });
    await settle();
    await shot(viewAs.page, `10-view-as-account-menu-${vp}`);
    await viewAs.click('#account-menu [data-account-item="return"]');
    check(`${vp}: Return brings the operator back`, (await viewAs.page.$('[data-view-as-banner]')) === null, { path: viewAs.path() });
    await viewAs.context.close();
  }
  check('no browser dialog appeared', dialogs.length === 0, { dialogs });
} catch (error) {
  check('the proof ran to the end', false, { error: String(error && error.stack ? error.stack : error) });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-shell.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
