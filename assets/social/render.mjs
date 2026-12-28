// Make the pictures and videos for social media (assets/social/out) from the
// scenes here, and a page with all of them and their texts. Run it with:
//   make social                 all of them
//   make social ONLY="review"   only these, by name (posts.mjs)
// It needs Node 22 or newer, Chrome, ffmpeg for the videos, and a Mac for the
// iPhone's font.
import { execFile, spawnSync } from 'node:child_process';
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs';
import { stat, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { promisify } from 'node:util';

import { takeShot } from '../phone-shots/chrome.mjs';
import { each, root, withPhone } from '../phone-shots/screens.mjs';
import { gallery } from './gallery.mjs';
import { extra, scenePage, shots, video } from './frames.mjs';
import { stills } from './phones.mjs';
import { fileOf, posts, textOf } from './posts.mjs';

const run = promisify(execFile);
const out = join(root, 'assets/social/out');

// 4:5 takes the most room in a feed, and all of the big sites show it whole.
const size = { width: 1080, height: 1350 };
const font = 'schibsted-grotesk-latin-wght-normal.woff2';
// What X takes: pictures up to 5 MB, and texts this long. Details can be a
// thread, so there it is the length of a paragraph.
const maxPicture = 5 * 1024 * 1024;
const maxText = { text: 280, details: 280, reply: 280, alt: 1000 };

const only = process.argv.slice(2);
const chosen = only.length ? posts.filter((p) => only.includes(p.name)) : posts;
const scenes = join(root, 'assets/social/scenes');
const unknown = only.filter((name) => !posts.some((p) => p.name === name));
if (unknown.length) {
  fail(`No post is called ${unknown.join(', ')}. There are: ${posts.map((p) => p.name).join(', ')}`);
}
for (const post of chosen) {
  if (!existsSync(join(scenes, `${post.name}.html`))) {
    fail(`${post.name} has no scene: assets/social/scenes/${post.name}.html`);
  }
  const missing = (post.stills ?? []).filter((still) => !stills[still]);
  if (missing.length) {
    fail(`${post.name} needs pictures of the phone app that phones.mjs does not have: ${missing.join(', ')}`);
  }
}
if (chosen.some((p) => p.video) && spawnSync('ffmpeg', ['-version'], { timeout: 10_000 }).status !== 0) {
  fail('ffmpeg is needed for the videos: brew install ffmpeg');
}

function fail(text) {
  console.error(text);
  process.exit(1);
}

// How many pull requests are merged, and in how many days: each one is a commit
// on main that ends with its number. The history is the only source, so the
// picture says what is true on the day you make it.
async function countMerged() {
  const git = (...args) => run('git', ['-C', root, ...args], { timeout: 10_000 });
  const { stdout: shallow } = await git('rev-parse', '--is-shallow-repository');
  if (shallow.trim() === 'true') {
    fail('This clone has only the last commits, so the pull requests cannot be counted. Run git fetch --unshallow first');
  }

  const main = await git('rev-parse', '--verify', '--quiet', 'origin/main').then(
    () => 'origin/main',
    () => 'main',
  );
  const { stdout } = await git('log', '--reverse', '--format=%ad\t%s', '--date=short', main);
  const commits = stdout.trim().split('\n').map((line) => line.split('\t'));
  const [first, last] = [commits[0][0], commits.at(-1)[0]];

  return {
    merged: commits.filter(([, subject]) => /\(#\d+\)$/.test(subject)).length,
    days: Math.round((new Date(last) - new Date(first)) / 86_400_000) + 1,
  };
}

// The prompt to build your own Hagos, as it is on the site. It is plain text
// there: a tag or an &amp; in it does not match.
function buildPrompt() {
  const site = readFileSync(join(root, 'site/index.html'), 'utf8');
  const [, prompt] = site.match(/id="buildPrompt"><button[^>]*>Copy<\/button>([^<&]+)</) ?? [];
  if (!prompt) {
    throw new Error('site/index.html has no #buildPrompt with only text in it any more');
  }
  return prompt.trim();
}

const facts = { ...(await countMerged()), prompt: buildPrompt() };

for (const post of posts) {
  for (const [part, max] of Object.entries(maxText)) {
    const text = textOf(post, facts, part) ?? '';
    for (const { length } of part === 'details' ? text.split('\n\n') : [text]) {
      if (length > max) {
        fail(`The ${part} of ${post.name} is ${length} characters, and X takes ${max}`);
      }
    }
  }
}

await withPhone(async ({ tmp, url, chrome, shoot }) => {
  const scene = ({ name }) => scenePage(`${url}/social/scenes/${name}.html`, size, facts);
  const needed = new Set(chosen.flatMap((p) => p.stills ?? []));
  await each(
    [...needed].map((file) => ({ file, still: stills[file] })),
    async ({ file, still }) => {
      const device = { width: 393, height: still.height ?? 852, top: 59, bottom: 34, scale: 3, touch: true };
      const picture = await shoot(still, still.theme ?? 'light', device, { format: 'webp', quality: 95 });
      shots.set(file, picture);
    },
  );

  async function picture(post) {
    const png = await takeShot(chrome, { ...scene(post), scale: 2, format: { format: 'png' } });
    if (png.length > maxPicture) {
      throw new Error(`${fileOf(post)} is over the 5 MB that X takes`);
    }
    await writeFile(join(tmp, fileOf(post)), png);
  }

  await each(
    chosen.filter((p) => !p.video).map((post) => ({ file: fileOf(post), post })),
    ({ post }) => picture(post),
  );
  for (const post of chosen.filter((p) => p.video)) {
    await video(chrome, scene(post), tmp, fileOf(post)).catch((error) => {
      throw new Error(`${fileOf(post)}: ${error.message}`, { cause: error });
    });
    const { size: bytes } = await stat(join(tmp, fileOf(post)));
    console.log(`${fileOf(post)}  ${(bytes / 1024 / 1024).toFixed(1)} MB`);
  }

  // Everything is made in a temp folder first, so a failure leaves the old
  // files.
  mkdirSync(out, { recursive: true });
  for (const post of chosen) {
    copyFileSync(join(tmp, fileOf(post)), join(out, fileOf(post)));
  }
  copyFileSync(join(root, 'site/fonts', font), join(out, font));

  // A post that is gone, or has another name now, leaves no file behind.
  const files = posts.map(fileOf);
  for (const file of readdirSync(out)) {
    if (file.startsWith('hagos-') && !files.includes(file)) {
      rmSync(join(out, file));
    }
  }
  const made = posts.filter((post) => existsSync(join(out, fileOf(post))));
  writeFileSync(join(out, 'index.html'), gallery(made, facts));
}, extra);

console.log(`${chosen.length} made. See them all, with their texts: open assets/social/out/index.html`);
