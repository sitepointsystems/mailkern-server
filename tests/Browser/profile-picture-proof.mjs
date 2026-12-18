// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only
//
// Real-browser proof of the profile picture (work item #737, tests/Browser/README.md): headless Chrome at 1440, 768
// and 390 wide. The profile shows the initials and the upload card; choosing a PNG shows a preview before anything is
// sent; Save stores it and the picture shows in the header, in the account menu and on the profile, loaded at 256 by
// 256 from its versioned URL with a long private cache; a tenant page shows it too; a GIF is refused in the page; the
// picture URL is not served without a session; Remove brings the initials back. No page scrolls sideways and no
// browser dialog appears. Screenshots (light and dark) and a JSON report go to the out dir.
//
//   node profile-picture-proof.mjs <base url> <seed.json> <out dir>
import fs from 'node:fs';
import path from 'node:path';
import puppeteer from 'puppeteer';

const [base, seedFile, outDir] = process.argv.slice(2);
const seed = JSON.parse(fs.readFileSync(seedFile, 'utf8'));
const files = path.dirname(seedFile);
fs.mkdirSync(outDir, { recursive: true });

const viewports = {
  w1440: { width: 1440, height: 900 },
  w768: { width: 768, height: 1024 },
  w390: { width: 390, height: 844, isMobile: true, hasTouch: true },
};
const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };
const shot = (page, name, fullPage = false) => page.screenshot({ path: `${outDir}/picture-${name}.png`, fullPage });
const settle = () => new Promise((resolve) => { setTimeout(resolve, 400); });

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
const dialogs = [];
const tab = async (viewport, token) => {
  const context = await browser.createBrowserContext();
  const page = await context.newPage();
  await page.setViewport(viewport);
  if (token) await page.setCookie({ name: 'mk_session', value: token, url: base });
  page.on('dialog', (d) => { dialogs.push(d.type()); d.dismiss(); });
  return {
    context,
    page,
    go: (p) => page.goto(`${base}${p}`, { waitUntil: 'networkidle0' }),
    path: () => new URL(page.url()).pathname,
    fits: () => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
    click: (selector) => Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0' }), page.click(selector)]),
    // A shown picture: its src and the size it was loaded at (0 when it did not load).
    img: (selector) => page.$eval(selector, (i) => ({ src: i.getAttribute('src'), w: i.naturalWidth, h: i.naturalHeight, shown: i.getBoundingClientRect().width })).catch(() => null),
    text: (selector) => page.$eval(selector, (e) => e.textContent.replace(/\s+/g, ' ').trim()).catch(() => null),
  };
};

try {
  for (const [vp, viewport] of Object.entries(viewports)) {
    const t = await tab(viewport, seed.sessions.owner);
    await t.go('/profile');
    check(`${vp}: without a picture the header shows the initials`, (await t.text('[data-avatar]')) === 'OO', { text: await t.text('[data-avatar]') });
    check(`${vp}: the profile has the picture card with its upload`, (await t.page.$('[data-profile-picture] input[type="file"][data-picture-input]')) !== null, {});
    check(`${vp}: nothing to remove yet`, (await t.page.$('[data-picture-remove]')) === null, {});
    check(`${vp}: the profile fits`, await t.fits(), {});
    await shot(t.page, `01-profile-initials-${vp}`, true);

    // A GIF: refused in the page, before anything is sent.
    const input = await t.page.$('input[data-picture-input]');
    await input.uploadFile(`${files}/picture.gif`);
    await t.page.waitForSelector('#e-picture:not([hidden])');
    check(`${vp}: a GIF is refused in the page`, (await t.text('#e-picture')) === 'Only PNG, JPEG and WebP pictures can be used.', { text: await t.text('#e-picture') });
    check(`${vp}: the refused file is taken out of the field`, await t.page.$eval('input[data-picture-input]', (i) => i.files.length === 0), {});
    await shot(t.page, `02-wrong-type-${vp}`);

    // A PNG: the preview shows before saving.
    await input.uploadFile(`${files}/picture.png`);
    await t.page.waitForSelector('[data-picture-preview] img[data-picture-chosen]');
    check(`${vp}: choosing a PNG shows its preview and clears the error`, (await t.page.$eval('#e-picture', (e) => e.hidden)), {});
    const preview = await t.img('[data-picture-preview] img');
    check(`${vp}: the preview is a round 96 px disc`, preview && Math.round(preview.shown) === 96, preview);
    await shot(t.page, `03-preview-${vp}`);

    await t.click('[data-picture-save]');
    check(`${vp}: Save goes back to the profile with a toast`, t.path() === '/profile' && ((await t.text('[data-toast="ok"]')) || '').includes('Profile picture saved.'), { path: t.path() });
    const header = await t.img('[data-avatar] img');
    check(`${vp}: the header shows the picture, loaded at 256 by 256`, header && /^\/profile\/picture\/[0-9a-f]{16}$/.test(header.src) && header.w === 256 && header.h === 256, header);
    const big = await t.img('[data-picture-preview] img');
    check(`${vp}: the profile shows the saved picture`, big && big.src === header.src && big.w === 256, big);
    check(`${vp}: Remove is offered now`, (await t.page.$('[data-picture-remove] button')) !== null, {});
    check(`${vp}: the profile with a picture fits`, await t.fits(), {});
    await shot(t.page, `04-profile-with-picture-${vp}`, true);

    const response = await t.page.goto(`${base}${header.src}`);
    const headers = response.headers();
    check(`${vp}: the picture is WebP, cached privately for a year`, response.status() === 200 && headers['content-type'] === 'image/webp' && headers['cache-control'] === 'private, max-age=31536000, immutable' && headers['x-content-type-options'] === 'nosniff', { status: response.status(), headers });
    await t.go('/profile');

    await t.page.click('[data-account-button]');
    await t.page.waitForSelector('#account-menu:not([hidden])');
    await settle();
    const menu = await t.img('#account-menu [data-account-avatar] img');
    check(`${vp}: the account menu shows the picture`, menu && menu.src === header.src && menu.w === 256, menu);
    await shot(t.page, `05-account-menu-${vp}`);
    await t.page.keyboard.press('Escape');

    await t.go(`/tenants/${seed.tenant}`);
    const onTenant = await t.img('[data-avatar] img');
    check(`${vp}: a tenant page shows the picture in the header`, onTenant && onTenant.src === header.src && onTenant.w === 256, onTenant);
    check(`${vp}: the tenant page fits`, await t.fits(), {});
    await shot(t.page, `06-tenant-page-${vp}`);

    // Dark theme: the disc and the card read in it too.
    await t.go('/profile');
    await t.page.click('[data-account-button]');
    await t.page.waitForSelector('#account-menu:not([hidden])');
    await t.click('#account-menu button[value="dark"]');
    await shot(t.page, `07-profile-dark-${vp}`, true);
    await t.page.click('[data-account-button]');
    await t.page.waitForSelector('#account-menu:not([hidden])');
    await t.click('#account-menu button[value="system"]');

    // Without a session the picture URL leads to sign-in, never to the image.
    const stranger = await tab(viewport, null);
    await stranger.go(header.src);
    check(`${vp}: without a session the picture URL leads to sign-in`, stranger.path() === '/sign-in', { path: stranger.path() });
    await stranger.context.close();

    await t.click('[data-picture-remove] button');
    check(`${vp}: Remove brings the initials back`, (await t.text('[data-avatar]')) === 'OO' && (await t.page.$('[data-avatar] img')) === null, { text: await t.text('[data-avatar]') });
    // This browser may keep its copy (immutable, private to it); the server no longer has it.
    const gone = await t.page.evaluate((src) => fetch(src, { cache: 'no-store' }).then((r) => r.status), header.src);
    check(`${vp}: the old picture URL is gone on the server`, gone === 404, { gone });
    await t.context.close();
  }
  check('no browser dialog appeared', dialogs.length === 0, { dialogs });
} catch (error) {
  check('the proof ran to the end', false, { error: String(error && error.stack ? error.stack : error) });
} finally {
  await browser.close();
}

fs.writeFileSync(`${outDir}/report-profile-picture.json`, JSON.stringify({ failed, results }, null, 2));
console.log(`${results.length - failed} of ${results.length} checks passed`);
process.exit(failed === 0 ? 0 : 1);
