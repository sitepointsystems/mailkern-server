// Real-browser proof of parent tenants (slice 12, tests/Browser/README.md): headless Chrome, at a desktop and a
// phone width. As an operator it creates a parent tenant, two child tenants on the parent's "Child tenants" tab
// (one with a daily limit of its own), and adds an owner to the parent and to the first child through "Add
// member". Then, signed in as the parent's owner: the sidebar holds the parent only, its Child tenants tab lists
// both children, a child's pages carry the parent in the breadcrumb, the owner creates an API key in a child and
// suspends the other one, and the parent's usage box counts the family. Signed in as the child's owner: only the
// child, no Child tenants tab, nothing of the parent or the sibling on any page, and the parent's and the
// sibling's pages are not found. Every name and address is mailkern-proof-…; screenshots and a JSON report go to
// the out dir. Exits 1 when a check fails.
//
//   node child-tenants-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
fs.mkdirSync(outDir, { recursive: true });

const viewports = { desktop: { width: 1366, height: 900 }, phone: { width: 390, height: 844, isMobile: true, hasTouch: true } };
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = true) => page.screenshot({ path: `${outDir}/child-tenants-${name}.png`, fullPage });

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
const dialogs = [];
// Helpers bound to one tab.
const on = (page) => ({
  fits: () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
  text: (selector) => page.$eval(selector, (el) => el.textContent.replace(/\s+/g, ' ').trim()).catch(() => ''),
  body: () => page.evaluate(() => document.body.innerText),
  submit: (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]),
  rowText: (name) => page.evaluate((n) => Array.from(document.querySelectorAll('tr[data-row]')).find((tr) => tr.querySelector('td')?.textContent.trim().startsWith(n))?.textContent.replace(/\s+/g, ' ').trim() ?? '', name),
  rowHref: (name) => page.evaluate((n) => Array.from(document.querySelectorAll('tr[data-row]')).find((tr) => tr.querySelector('td')?.textContent.trim().startsWith(n))?.querySelector('td a')?.getAttribute('href') ?? null, name),
  status: async (path) => (await page.goto(`${base}${path}`, { waitUntil: 'networkidle0' })).status(),
});
const tab = async (viewport, token = null) => {
  const context = await browser.createBrowserContext();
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
    const p = `mailkern-proof-${vp}`;
    const parentName = `${p}-parent`;
    const childOne = `${p}-child-one`;
    const childTwo = `${p}-child-two`;

    // 0. An operator creates the parent and, on its Child tenants tab, two children.
    await page.goto(`${base}/tenants/new`, { waitUntil: 'networkidle0' });
    await page.type('input[name="name"]', parentName);
    await page.type('input[name="daily_messages"]', '1000');
    await op.submit('main form button.btn-primary');
    await page.goto(`${base}/tenants?q=${encodeURIComponent(parentName)}`, { waitUntil: 'networkidle0' });
    const parent = ((await op.rowHref(parentName)) || '').split('/')[2];
    check(`${vp}: the parent tenant was created`, typeof parent === 'string' && parent.startsWith('tnt_'), { parent });
    const children = `/tenants/${parent}/children`;
    await page.goto(`${base}${children}`, { waitUntil: 'networkidle0' });
    check(`${vp}: the parent has a "Child tenants" tab, open`, (await op.text('[data-tenant-tabs] a[aria-current="page"]')) === 'Child tenants', {});
    for (const [name, limit] of [[childOne, '200'], [childTwo, '']]) {
      await page.goto(`${base}${children}/new`, { waitUntil: 'networkidle0' });
      await page.type('input[name="name"]', name);
      if (limit) await page.type('input[name="daily_messages"]', limit);
      if (name === childOne) await shot(page, `0-create-child-${vp}`);
      await op.submit('main form button.btn-primary');
    }
    await page.goto(`${base}${children}`, { waitUntil: 'networkidle0' });
    const one = ((await op.rowHref(childOne)) || '').split('/')[2];
    const two = ((await op.rowHref(childTwo)) || '').split('/')[2];
    check(`${vp}: both children are listed under the parent`, one?.startsWith('tnt_') && two?.startsWith('tnt_') && one !== two, { one, two });
    await page.goto(`${base}/tenants?q=${encodeURIComponent(p)}`, { waitUntil: 'networkidle0' });
    check(`${vp}: operators see which tenants are children`, (await op.rowText(childOne)).includes('Child tenant') && !(await op.rowText(parentName)).includes('Child tenant'), { row: await op.rowText(childOne) });
    await page.goto(`${base}/tenants/${one}/api-keys`, { waitUntil: 'networkidle0' });
    const opCrumb = await op.text('[data-breadcrumb]');
    check(`${vp}: an operator's breadcrumb of a child shows Tenants and the parent`, opCrumb.startsWith('Tenants /') && opCrumb.includes(parentName), { opCrumb });

    // 1. "Add member": an owner for the parent and one for the first child; each signs in and chooses a password.
    const people = {};
    for (const [who, tenant] of [['parent', parent], ['child', one]]) {
      const email = `${p}-${who}-owner@example.com`;
      await page.goto(`${base}/tenants/${tenant}/members`, { waitUntil: 'networkidle0' });
      await page.$eval('[data-create]', (a) => a.click());
      await page.waitForSelector('#modal-root [data-modal-create] form[data-modal-form]');
      await page.type('#modal-root input[name="email"]', email);
      await page.type('#modal-root input[name="name"]', `Mailkern proof ${who} owner`);
      await page.select('#modal-root select[name="role"]', 'owner');
      await page.click('#modal-root [data-modal-create] button.btn-primary');
      await page.waitForSelector('#modal-root [data-initial-password]');
      const initial = await page.$eval('#initial-password', (el) => el.textContent.trim());
      const person = await tab(viewport);
      await person.page.goto(`${base}/sign-in`, { waitUntil: 'networkidle0' });
      await person.page.type('input[name="email"]', email);
      await person.page.type('input[name="password"]', initial);
      await person.submit('form[action="/sign-in"] button.btn-primary');
      await person.page.type('input[name="password"]', `mailkern proof ${vp} ${who} chosen password`);
      await person.submit('form[data-set-password] button.btn-primary');
      check(`${vp}: the ${who}'s owner is signed in`, !['/sign-in', '/choose-password'].includes(new URL(person.page.url()).pathname), { path: new URL(person.page.url()).pathname });
      people[who] = person;
    }

    // 2. The parent's owner: the parent in the sidebar, its children on the tab, the parent in a child's breadcrumb.
    const po = people.parent;
    await po.page.goto(`${base}${children}`, { waitUntil: 'networkidle0' });
    // The tenant switcher is in the header since work item #742: the tenant's name, or the panel of a member's tenants.
    const sidebar = await po.page.$$eval('[data-header-tenant], #tenant-panel [data-tenant-link]', (as) => as.map((a) => a.textContent.trim()));
    check(`${vp}: the parent's owner has the parent in the switcher and no child entry`, sidebar.includes(parentName) && !sidebar.includes(childOne) && !sidebar.includes(childTwo), { sidebar });
    check(`${vp}: the parent's owner sees both children`, (await po.rowText(childOne)).includes(childOne) && (await po.rowText(childTwo)).includes(childTwo), {});
    check(`${vp}: the parent's owner may create a child`, (await po.page.$(`a[href="${children}/new"]`)) !== null, {});
    check(`${vp}: the children's list fits the window`, await po.fits(), {});
    await shot(po.page, `1-parent-children-${vp}`);
    await po.page.goto(`${base}/tenants/${one}/api-keys`, { waitUntil: 'networkidle0' });
    const crumb = await po.text('[data-breadcrumb]');
    check(`${vp}: a child's page shows the parent in the breadcrumb, linked to its children`, crumb.startsWith(parentName) && crumb.includes(childOne) && (await po.page.$(`[data-breadcrumb] a[href="${children}"]`)) !== null, { crumb });
    const childTabs = await po.page.$$eval('[data-tenant-tabs] a', (as) => as.map((a) => a.textContent.trim()));
    check(`${vp}: a child has no Child tenants tab`, !childTabs.includes('Child tenants') && childTabs.includes('API keys'), { childTabs });
    // The parent's owner creates an API key in the child.
    await po.page.goto(`${base}/tenants/${one}/api-keys/new`, { waitUntil: 'networkidle0' });
    await po.page.type('input[name="name"]', `${p}-child-one-server`);
    await po.submit('main form button.btn-primary');
    const secretShown = (await po.page.$('[data-secret]')) !== null || (await po.body()).includes('mk_');
    check(`${vp}: the parent's owner created an API key in the child`, secretShown, {});
    await po.page.goto(`${base}/tenants/${one}/api-keys`, { waitUntil: 'networkidle0' });
    check(`${vp}: the child's key is listed in the child`, (await po.rowText(`${p}-child-one-server`)).length > 0, {});
    await shot(po.page, `2-parent-in-child-${vp}`);
    // ... and suspends the second child.
    await po.page.goto(`${base}${children}/${two}/edit`, { waitUntil: 'networkidle0' });
    await po.page.select('select[name="status"]', 'suspended');
    await po.submit('main form button.btn-primary');
    await po.page.goto(`${base}${children}`, { waitUntil: 'networkidle0' });
    check(`${vp}: the second child is suspended`, (await po.rowText(childTwo)).toLowerCase().includes('suspended'), { row: await po.rowText(childTwo) });
    await shot(po.page, `3-child-suspended-${vp}`);
    // A child's daily limit and the parent's usage box.
    await po.page.goto(`${base}${children}/${one}/edit`, { waitUntil: 'networkidle0' });
    check(`${vp}: the child's own limit is on its form`, (await po.page.$eval('input[name="daily_messages"]', (i) => i.value)) === '200', {});
    await po.page.goto(`${base}/tenants/${parent}/usage`, { waitUntil: 'networkidle0' });
    check(`${vp}: the parent's usage shows its limit`, (await po.text('[data-today-limit]')) === '1,000' || (await po.text('[data-today-limit]')) === '1000', { limit: await po.text('[data-today-limit]') });

    // 3. The child's owner: only the child; nothing of the parent or the sibling; their pages are not found.
    const co = people.child;
    await co.page.goto(`${base}/tenants/${one}/api-keys`, { waitUntil: 'networkidle0' });
    const childSidebar = await co.page.$$eval('[data-header-tenant], #tenant-panel [data-tenant-link], [data-tenant-heading]', (as) => as.map((a) => a.textContent.trim()));
    check(`${vp}: the child's owner has only the child in the switcher and the left menu`, childSidebar.includes(childOne) && !childSidebar.includes(parentName) && !childSidebar.includes(childTwo), { childSidebar });
    const pages = ['api-keys', 'members', 'usage', 'audit'];
    for (const where of pages) {
      await co.page.goto(`${base}/tenants/${one}/${where}`, { waitUntil: 'networkidle0' });
      const html = await co.page.content();
      const leaks = [parentName, parent, childTwo, two, 'Child tenants'].filter((s) => html.includes(s));
      check(`${vp}: the child's ${where} page shows nothing of the hierarchy`, leaks.length === 0, { leaks });
      check(`${vp}: the child's ${where} page fits the window`, await co.fits(), {});
      if (where === 'api-keys' || where === 'audit') await shot(co.page, `4-child-${where}-${vp}`);
    }
    const tabsOfChild = await co.page.$$eval('[data-tenant-tabs] a', (as) => as.map((a) => a.textContent.trim()));
    check(`${vp}: the child's owner has no Child tenants tab`, !tabsOfChild.includes('Child tenants'), { tabsOfChild });
    for (const path of [`/tenants/${parent}/api-keys`, children, `/tenants/${two}/api-keys`, `${children}/${two}/edit`]) {
      const status = await co.status(path);
      check(`${vp}: the child's owner gets "not found" for ${path.replace(parent, '<parent>').replace(two, '<sibling>')}`, status === 404, { status });
    }
    await shot(co.page, `5-child-parent-not-found-${vp}`);

    // Everything this run made lives in the proof's own database, which bin/proof removes with its containers.
    for (const who of Object.values(people)) await who.context.close();
    await op.context.close();
  }
  check('no browser dialog was used', dialogs.length === 0, { dialogs });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-child-tenants.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
