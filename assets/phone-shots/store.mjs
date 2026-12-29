// Make the App Store screenshots (ios/fastlane/screenshots/en-US/*.png): the
// real phone app with a made-up hub, as on the site, in a frame under a
// caption. Run it with:
//   make store-shots
// It needs Node 22 or newer and Chrome, and a Mac for the iPhone's font.
import { cp, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';

import { takeShot } from './chrome.mjs';
import { each, root, screens, withPhone } from './screens.mjs';

// The two sizes App Store Connect needs: 6.9" iPhone (1320 × 2868 pixels) and
// 13" iPad (2064 × 2752). It scales them down for smaller screens. top and
// bottom are the safe area, which the app keeps free. touch hides what the app
// shows only with a keyboard and mouse, as on an iPad. frame is where the
// device is on the picture, in points.
const devices = {
  iphone: {
    width: 440,
    height: 956,
    scale: 3,
    touch: true,
    top: 62,
    bottom: 34,
    frame: { top: 196, width: 324, radius: 44, bezel: 9, caption: 40 },
  },
  ipad: {
    width: 1032,
    height: 1376,
    scale: 2,
    touch: true,
    top: 32,
    bottom: 20,
    frame: { top: 258, width: 786, radius: 25, bezel: 15, caption: 64 },
  },
};

// The list of loops, which the site has no picture of.
const loops = {
  ready: '.loop',
  act: `
    await click('.filters .loopsFilter');
    await click('.repoHead .toggle');`,
};

// In the order the store shows them. The first three show in search. They
// must stay true to the app: App Review compares them. An iPad shows the list
// beside each page, so some pictures use another page there, and it needs none
// of the limits alone (they are under the new-work form).
const pictures = [
  { screen: screens.home, ipad: screens.chat, caption: 'See which agent needs you' },
  { screen: screens.chat, ipad: screens.terminal, caption: 'Answer it from anywhere' },
  { screen: screens.pr, caption: 'Read the pull request, then merge' },
  { screen: screens.new, caption: 'Start work from a photo or a few words' },
  { screen: loops, ipad: screens.loop, caption: 'Let agents work on a schedule' },
  { screen: screens.limits, ipad: null, caption: 'Keep an eye on your plan limits' },
];

const jobs = pictures.flatMap((picture, i) =>
  Object.entries(devices)
    .filter(([name]) => picture[name] !== null)
    .map(([name, device]) => ({
      device,
      name,
      caption: picture.caption,
      screen: picture[name] ?? picture.screen,
      file: `0${i + 1}_${name}.png`,
    })),
);

const status = `<svg viewBox="0 0 74 20" fill="none" stroke="currentColor">
  <path stroke-width="4" d="M2 17v-5m6 5V9m6 8V6m6 11V3"/>
  <path stroke-width="2.6" d="M25 8.5a14 14 0 0 1 18 0m-14.6 4a8.5 8.5 0 0 1 11.2 0"/><circle cx="34" cy="16" r="1.6" fill="currentColor" stroke="none"/>
  <rect x="48" y="4" width="22" height="12" rx="3.5" stroke-width="1.3" opacity=".5"/><rect x="50" y="6" width="18" height="8" rx="1.8" fill="currentColor" stroke="none"/><path stroke-width="2" opacity=".5" d="M72.5 8v4"/>
</svg>`;

// The page that puts a screenshot in its device, in the site's colours.
function framed({ name, device, caption }) {
  const { frame } = device;
  const zoom = frame.width / device.width;

  return `<!doctype html><html lang="en"><meta charset="utf-8">
<meta name="viewport" content="width=device-width">
<link href="/fonts/fonts.css" rel="stylesheet">
<style>
* { box-sizing: border-box; }
html, body { margin: 0; height: 100%; overflow: hidden; background: #f3f0ea; color: #15181e; }
h1 { display: grid; place-items: center; height: ${frame.top - frame.bezel}px; margin: 0; padding: 14px 6% 0; font: 700 ${frame.caption}px/1.08 "Schibsted Grotesk", sans-serif; letter-spacing: -.04em; text-align: center; text-wrap: balance; }
h1 span::after { content: ""; display: block; width: 1.4em; height: 4px; margin: .4em auto 0; background: #c44910; }
.device { position: absolute; top: ${frame.top}px; left: 50%; width: ${device.width}px; height: ${device.height}px; transform: translateX(-50%) scale(${zoom}); transform-origin: top center; border-radius: ${frame.radius / zoom}px; box-shadow: 0 0 0 ${frame.bezel / zoom}px #13171d, 0 40px 90px #13171d59; }
.device img { display: block; width: 100%; height: 100%; border-radius: inherit; }
.bar { position: absolute; inset: 0 0 auto; display: flex; align-items: center; justify-content: space-between; height: ${device.top}px; color: #000; font: 600 17px -apple-system, sans-serif; }
.bar svg { width: 80px; height: 22px; }
.iphone .bar { padding: 4px 32px 0 52px; }
.iphone .bar::before { content: ""; position: absolute; top: 14px; left: 50%; width: 126px; height: 37px; margin-left: -63px; border-radius: 99px; background: #000; }
.ipad .bar { padding: 0 20px 0 24px; font-size: 14px; }
.ipad .bar svg { width: 66px; height: 18px; }
.home { position: absolute; bottom: 8px; left: 50%; width: 34%; height: 5px; border-radius: 9px; background: #000; transform: translateX(-50%); }
</style>
<body class="${name}">
<h1><span>${caption}</span></h1>
<div class="device">
  <img src="raw.png" alt="">
  <div class="bar"><span>9:41</span>${status}</div>
  <div class="home"></div>
</div>`;
}

// What the made-up hub's server also serves: the fonts, and for each picture
// its frame and the screenshot in it.
const served = new Map();
const extra = (path) => served.get(path);

await withPhone(async ({ tmp, url, chrome, shoot }) => {
  const fonts = 'schibsted-grotesk-latin-wght-normal.woff2';
  served.set('/fonts/fonts.css', {
    type: 'text/css',
    body: await readFile(join(root, 'site/fonts/fonts.css')),
  });
  served.set(`/fonts/${fonts}`, {
    type: 'font/woff2',
    body: await readFile(join(root, 'site/fonts', fonts)),
  });

  const made = join(tmp, 'en-US');
  await mkdir(made);
  await each(jobs, async (job) => {
    const raw = await shoot(job.screen, 'light', job.device, { format: 'png' });
    served.set(`/${job.file}/raw.png`, { type: 'image/png', body: raw });
    served.set(`/${job.file}/`, { type: 'text/html; charset=utf-8', body: framed(job) });

    const { width, height, scale } = job.device;
    const picture = await takeShot(chrome, {
      url: `${url}/${job.file}/`,
      width,
      height,
      scale,
      code: 'await document.fonts.ready;',
      format: { format: 'png' },
    });
    await writeFile(join(made, job.file), picture);
  });

  // Replace the old pictures only when all the new ones are made, and leave
  // none behind that is not made any more: fastlane uploads all it finds.
  const out = join(root, 'ios/fastlane/screenshots/en-US');
  await rm(out, { recursive: true, force: true });
  await cp(made, out, { recursive: true });
}, extra);
console.log(`${jobs.length} App Store screenshots in ios/fastlane/screenshots/en-US`);
