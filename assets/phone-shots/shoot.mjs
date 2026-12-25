// Take the site's phone screenshots (site/shots/*.webp) of the real phone
// app, phone/index.html, with a made-up hub (hub.mjs). Run it with:
//   make phone-shots
// It needs Node 22 or newer and Chrome, and a Mac for the iPhone's font.
import { copyFile, mkdir, writeFile } from 'node:fs/promises';
import { join } from 'node:path';

import { each, root, screens, withPhone } from './screens.mjs';

// An iPhone 16. The site draws the frame, island and status bar around it.
const phone = { width: 393, height: 852, top: 59, bottom: 34 };
const themes = ['light', 'dark', 'eink'];
// The site shows these only in light.
const lightOnly = ['before', 'sentry', 'goal', 'pieces'];

const jobs = Object.entries(screens).flatMap(([name, screen]) =>
  (lightOnly.includes(name) ? ['light'] : themes).map((theme) => ({
    screen,
    theme,
    file: `${name}-${theme}.webp`,
  })),
);

// Everything is made in a temp folder first, so a failure leaves the old
// pictures.
await withPhone(async ({ tmp, shoot }) => {
  await each(jobs, async ({ screen, theme, file }) => {
    const picture = await shoot(screen, theme, phone, { format: 'webp', quality: 80 });
    await writeFile(join(tmp, file), picture);
  });

  const site = join(root, 'site/shots');
  await mkdir(site, { recursive: true });
  for (const { file } of jobs) {
    await copyFile(join(tmp, file), join(site, file));
  }
});
console.log(`${jobs.length} pictures of the phone app in site/shots`);
