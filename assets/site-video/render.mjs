// make site-video. Use the app and the frame clock from the social posts.
import { execFileSync } from 'node:child_process';
import { copyFile, mkdir, rename, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';

import { takeShot } from '../phone-shots/chrome.mjs';
import { each, root, screens, withPhone } from '../phone-shots/screens.mjs';
import { extra, scenePage, shots, video } from '../social/frames.mjs';
import { goal, jobs, orbitHub, repos } from './orbit.mjs';
import { recordTerminal } from './terminal.mjs';

const phone = { width: 393, height: 852, top: 59, bottom: 34, scale: 3, touch: true };
const pad = { width: 1133, height: 744, top: 24, bottom: 20, scale: 2, touch: true };
const plan = { ...screens.plan, scene: 'plan', page: '#w/orbit' };
const pr = { ...screens.pr, scene: 'review', page: '#a/w6%3Ap1/pr' };
const question = '[data-dmk-modal][data-open]:not(.sheet) section button';
const frames = [
  { file: 'plan', screen: plan, device: phone },
  { file: 'go', screen: { ...plan, act: `${plan.act} await click('#go');`, ready: question }, device: phone },
  { file: 'pr', screen: pr, device: pad },
  {
    file: 'diff', device: pad,
    screen: { ...pr, page: '#a/w6%3Ap1/diff', ready: '#diffView diffs-container' },
  },
  { file: 'ask', screen: { ...pr, act: `await click('#merge');`, ready: question }, device: pad },
  {
    file: 'merged', device: pad,
    screen: {
      ...pr, scene: 'confirm', ready: '#prView',
      act: `await click('#merge'); await click('${question}');
        while (find('.mergeBox')) await new Promise((r) => setTimeout(r, 25));`,
    },
  },
];

// The film carries its own score. Copy the AAC stream without re-encoding
// it, so we don't need a second copy of the music in the repo.
const site = join(root, 'site');
const score = process.env.SCORE || join(site, 'tour.mp4');
const audio = execFileSync('ffprobe', [
  '-v', 'error', '-select_streams', 'a:0', '-show_entries', 'stream=codec_name,duration', '-of', 'json', score,
], { timeout: 10_000 });
const [track] = JSON.parse(audio).streams;
if (track?.codec_name !== 'aac' || !Number.isFinite(Number(track.duration)) || Math.abs(track.duration - 48) >= 0.05) {
  throw new Error('Expected 48 seconds of AAC audio. Restore site/tour.mp4 or set SCORE to the soundtrack.');
}

// Stage on the site's volume so each rename is atomic even when TMPDIR
// is on another disk. Only one render can publish at a time.
async function publish(tmp) {
  const stage = join(site, '.tour-build');
  const poster = join(site, 'tour.webp');
  const backup = join(stage, 'previous.webp');
  await mkdir(stage);
  try {
    for (const file of ['tour.mp4', 'tour.webp']) {
      await copyFile(join(tmp, file), join(stage, file));
    }
    let hadPoster = true;
    try {
      await copyFile(poster, backup);
    } catch (error) {
      if (error.code !== 'ENOENT') throw error;
      hadPoster = false;
    }

    await rename(join(stage, 'tour.webp'), poster);
    try {
      await rename(join(stage, 'tour.mp4'), join(site, 'tour.mp4'));
    } catch (error) {
      if (hadPoster) await rename(backup, poster);
      else await rm(poster);
      throw error;
    }
  } finally {
    await rm(stage, { recursive: true });
  }
}

let hub;

await withPhone(async ({ chrome, url, tmp, shoot }) => {
  const terminal = recordTerminal(tmp);
  const page = scenePage(`${url}/site-video/scene.html`, { width: 1600, height: 900 }, { goal, repos, jobs, terminal });
  page.code = `await window.ready; ${page.code}`;
  const still = (code, suffix = '') => takeShot(chrome, {
    ...page, url: page.url + suffix, scale: 1, code: `${page.code} ${code}`, format: { format: 'webp', quality: 81 },
  });

  const preview = await still('await window.scene.seek(45);', '?preview');
  hub = orbitHub(preview.toString('base64'), terminal);
  await each(frames, async ({ file, screen, device }) => {
    const theme = device === pad ? 'light' : 'dark';
    shots.set(file, await shoot(screen, theme, device, { format: 'webp', quality: 95 }));
  });

  const poster = await still('await window.scene.seek(48);');
  await writeFile(join(tmp, 'tour.webp'), poster);
  await video(chrome, page, tmp, 'tour.mp4', { crf: 22, maxrate: '2600k', score });
  await publish(tmp);
}, (path, method) => hub?.(path, method) ?? extra(path, method));
