// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only
//
// Real-browser proof of the architecture pictures (work item #1434, docs/ARCHITECTURE.md): headless Chrome opens
// docs/architecture.svg and docs/architecture-dark.svg as they are, checks that each parses, that every box's text
// lies inside its box and that the "coming" boxes are drawn dashed, and writes each as a PNG at twice the size
// (2560 x 1800), the images the website and the README use. A JSON report goes to the out dir.
//
//   node architecture-proof.mjs <docs dir> <out dir>
//
// It needs no app, only the files: from the repository root, with Docker running,
//
//   MSYS_NO_PATHCONV=1 docker run --rm -v "$PWD/docs:/docs:ro" -v "$PWD/tests/Browser:/home/pptruser/proof:ro" \
//     -v "$PWD/var/architecture:/out" ghcr.io/puppeteer/puppeteer:latest node /home/pptruser/proof/architecture-proof.mjs /docs /out
//
// then copy /out/architecture.png and /out/architecture-dark.png into docs/.
import fs from 'node:fs';
import puppeteer from 'puppeteer';

const [docsDir, outDir] = process.argv.slice(2);
fs.mkdirSync(outDir, { recursive: true });

const results = [];
let failed = 0;
const check = (name, ok, detail) => { results.push({ name, ok, detail }); if (!ok) { failed++; console.log(`FAIL ${name} ${JSON.stringify(detail)}`); } };

const browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox'] });
try {
  for (const name of ['architecture', 'architecture-dark']) {
    const page = await browser.newPage();
    await page.setViewport({ width: 1280, height: 900, deviceScaleFactor: 2 });
    await page.goto(`file://${docsDir}/${name}.svg`, { waitUntil: 'load' });
    const info = await page.evaluate(() => {
      const svg = document.documentElement;
      const parseError = document.getElementsByTagName('parsererror').length > 0;
      const overflow = [];
      const comingNotDashed = [];
      for (const g of svg.querySelectorAll('g[id]')) {
        const rect = g.querySelector('rect');
        if (!rect) continue;
        const r = rect.getBBox();
        for (const t of g.querySelectorAll('text')) {
          const b = t.getBBox();
          if (b.x < r.x + 4 || b.x + b.width > r.x + r.width - 4 || b.y < r.y || b.y + b.height > r.y + r.height) {
            overflow.push({ box: g.id, text: t.textContent, text_box: [b.x, b.y, b.width, b.height], rect: [r.x, r.y, r.width, r.height] });
          }
        }
        if (g.dataset.coming === 'true' && getComputedStyle(rect).strokeDasharray === 'none') comingNotDashed.push(g.id);
      }
      return {
        root: svg.nodeName, parseError, width: svg.getAttribute('width'), height: svg.getAttribute('height'),
        boxes: svg.querySelectorAll('g[id]').length, overflow, comingNotDashed,
        background: getComputedStyle(svg.querySelector('.bg')).fill,
      };
    });
    check(`${name}: parses as SVG`, info.root === 'svg' && !info.parseError, info);
    check(`${name}: 1280 x 900`, info.width === '1280' && info.height === '900', info);
    check(`${name}: has its boxes`, info.boxes >= 30, info.boxes);
    check(`${name}: every text inside its box`, info.overflow.length === 0, info.overflow);
    check(`${name}: coming boxes are dashed`, info.comingNotDashed.length === 0, info.comingNotDashed);
    check(`${name}: background`, info.background === (name === 'architecture' ? 'rgb(255, 255, 255)' : 'rgb(0, 0, 0)'), info.background);
    await page.screenshot({ path: `${outDir}/${name}.png`, clip: { x: 0, y: 0, width: 1280, height: 900 } });
    await page.close();
  }
} finally {
  await browser.close();
}
fs.writeFileSync(`${outDir}/architecture-report.json`, JSON.stringify({ failed, results }, null, 2));
console.log(failed === 0 ? `ok: ${results.length} checks` : `${failed} of ${results.length} checks failed`);
process.exit(failed === 0 ? 0 : 1);
