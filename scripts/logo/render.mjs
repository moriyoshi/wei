// Makes every picture of the logo that is not the web UI's inline component, from assets/logo.svg:
//   assets/logo-badge.svg              the white circle with the mark as drawn, 14% padding (README, docs)
//   docs/public/logo-light.svg, -dark.svg  the docs site's, in the web UI's colours of each theme
//   web/public/favicon.svg             the same (the tab icon), and favicon-32.png, favicon-48.png (no 16 px: see design-system.md)
//   packaging/wsl/msix/Assets/*.png    MSIX logos
//   packaging/wsl/rootfs/usr/lib/wei/wei.ico   the distribution's icon: 24, 32, 48, 64 and 256 px, PNG inside
// Run it through scripts/logo/render.sh (a headless browser in the Playwright container, 1.66.0 as in web/).
import { createRequire } from "node:module";
import fs from "node:fs";
import path from "node:path";

const root = process.argv[2];
const { chromium } = createRequire(path.join(root, "web/package.json"))("@playwright/test");
const src = fs.readFileSync(path.join(root, "assets/logo.svg"), "utf8");
const inner = src
  .replace(/<\?xml[^>]*\?>\s*/, "")
  .replace(/<svg[^>]*>/, "")
  .replace(/<\/svg>\s*$/, "");
const [vw, vh] = [69.41, 70.94];
const pad = 14; // percent of the circle's side, on every side: the mark is 72 units high in 100
const h = 100 - 2 * pad;
const s = h / vh;
const w = vw * s;
const badge = (disc = "#fff") =>
  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><title>wei</title><circle cx="50" cy="50" r="50" fill="${disc}"/><g transform="translate(${((100 - w) / 2).toFixed(3)} ${pad}) scale(${s.toFixed(5)})">${inner}</g></svg>\n`;
const svg = badge();
fs.writeFileSync(path.join(root, "assets/logo-badge.svg"), svg);
// The docs site, in the web UI's colours: light, a circle in the main content's colour (#f4f3ef); dark, a white circle and the
// letter's face in the dark accent (#55c7bb). The edge stays #231815.
fs.writeFileSync(path.join(root, "docs/public/logo-light.svg"), badge("#f4f3ef"));
fs.writeFileSync(
  path.join(root, "docs/public/logo-dark.svg"),
  badge().replace(/(\.cls-2\s*\{\s*fill:\s*)#fff/, "$1#55c7bb"),
);
fs.writeFileSync(path.join(root, "web/public/favicon.svg"), svg);

const browser = await chromium.launch();
async function png(size) {
  const page = await browser.newPage({ viewport: { width: size, height: size } });
  await page.setContent(
    `<body style="margin:0;background:transparent">${svg.replace("<svg ", `<svg width="${size}" height="${size}" style="display:block" `)}`,
  );
  const b = await page.screenshot({ omitBackground: true, type: "png" });
  await page.close();
  return b;
}
const out = (p, b) => {
  fs.mkdirSync(path.dirname(path.join(root, p)), { recursive: true });
  fs.writeFileSync(path.join(root, p), b);
};
out("web/public/favicon-32.png", await png(32));
out("web/public/favicon-48.png", await png(48));
out("packaging/wsl/msix/Assets/StoreLogo.png", await png(50));
out("packaging/wsl/msix/Assets/Square44x44Logo.png", await png(44));
out("packaging/wsl/msix/Assets/Square150x150Logo.png", await png(150));

// ICO with PNG images (Windows reads them since Vista); 256 is stored as 0 in the directory.
const sizes = [24, 32, 48, 64, 256];
const imgs = [];
for (const n of sizes) imgs.push(await png(n));
const head = Buffer.alloc(6 + 16 * sizes.length);
head.writeUInt16LE(0, 0);
head.writeUInt16LE(1, 2);
head.writeUInt16LE(sizes.length, 4);
let off = head.length;
sizes.forEach((n, i) => {
  const e = 6 + 16 * i;
  head[e] = n === 256 ? 0 : n;
  head[e + 1] = n === 256 ? 0 : n;
  head[e + 2] = 0;
  head[e + 3] = 0;
  head.writeUInt16LE(1, e + 4);
  head.writeUInt16LE(32, e + 6);
  head.writeUInt32LE(imgs[i].length, e + 8);
  head.writeUInt32LE(off, e + 12);
  off += imgs[i].length;
});
out("packaging/wsl/rootfs/usr/lib/wei/wei.ico", Buffer.concat([head, ...imgs]));
await browser.close();
