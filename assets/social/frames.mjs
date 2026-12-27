// Shared by the social posts and the film on hagos.dev.
import { execFile } from 'node:child_process';
import { existsSync, readFileSync } from 'node:fs';
import { mkdir, rm, writeFile } from 'node:fs/promises';
import { extname, join } from 'node:path';
import { promisify } from 'node:util';

import { evaluate, openPage } from '../phone-shots/chrome.mjs';
import { root } from '../phone-shots/screens.mjs';
import { hubAnswer } from './phones.mjs';

const run = promisify(execFile);
const fps = 30;
const tabs = 6;

const types = {
  '.html': 'text/html; charset=utf-8',
  '.css': 'text/css',
  '.js': 'text/javascript',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.webp': 'image/webp',
  '.woff2': 'font/woff2',
};

// What the made-up hub's server also serves: the scenes, the site's fonts and
// logos, the pictures of the phone app, and more answers of the hub.
export const shots = new Map();

export function extra(path, method) {
  if (path.startsWith('/shot/')) {
    const body = shots.get(path.slice(6));
    return body && { type: 'image/webp', body };
  }
  const [, folder] = path.split('/');
  const file = join(root, folder === 'site' ? '' : 'assets', path);
  const type = types[extname(file)];
  if (['social', 'site', 'site-video'].includes(folder) && !path.includes('..') && type && existsSync(file)) {
    return { type, body: readFileSync(file) };
  }
  const answer = hubAnswer(path, method);
  return answer && { type: 'application/json', body: JSON.stringify(answer) };
}

export const scenePage = (url, size, facts = {}) => ({
  url,
  ...size,
  // An error in a scene, or a picture that is not there, stops it all: else
  // you post a half empty picture.
  before: `
    window.facts = ${JSON.stringify(facts)};
    addEventListener('error', (e) => {
      window.failed ??= e.message || 'could not load ' + (e.target.src || e.target.href);
    }, true);
    addEventListener('unhandledrejection', (e) => { window.failed ??= String(e.reason); });`,
  code: `
    await document.fonts.ready;
    if (window.failed) throw new Error(window.failed);`,
});

// Each tab draws every nth frame, and ffmpeg makes them into one video.
export async function video(chrome, page, tmp, file, { crf = 16, maxrate, score } = {}) {
  const frames = join(tmp, 'frames');
  await mkdir(frames);

  await Promise.all(
    Array.from({ length: tabs }, async (_, first) => {
      const { tab, close } = await openPage(chrome, { ...page, scale: 1 });
      const count = Math.round((await evaluate(tab, 'window.scene.seconds')) * fps);
      for (let i = first; i < count; i += tabs) {
        await evaluate(tab, `window.scene.seek(${i / fps})`);
        const { data } = await tab('Page.captureScreenshot', { format: 'png', optimizeForSpeed: true });
        await writeFile(join(frames, `${String(i).padStart(5, '0')}.png`), data, 'base64');
      }
      await close();
    }),
  );
  await run(
    'ffmpeg',
    [
      ...['-v', 'error', '-framerate', String(fps), '-i', join(frames, '%05d.png')],
      ...(score ? ['-i', score, '-map', '0:v:0', '-map', '1:a:0', '-c:a', 'copy'] : []),
      ...['-vf', 'scale=out_color_matrix=bt709:out_range=tv,format=yuv420p'],
      ...['-c:v', 'libx264', '-profile:v', 'high', '-preset', 'slow', '-crf', String(crf)],
      ...(maxrate ? ['-maxrate', maxrate, '-bufsize', maxrate] : []),
      ...['-colorspace', 'bt709', '-color_primaries', 'bt709', '-color_trc', 'bt709'],
      ...['-movflags', '+faststart', join(tmp, file)],
    ],
    { timeout: 300_000 },
  );
  await rm(frames, { recursive: true });
}
