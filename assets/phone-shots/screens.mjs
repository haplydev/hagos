// Pictures of the real phone app, phone/index.html, with a made-up hub
// (hub.mjs). shoot.mjs makes the site's pictures with it, and store.mjs the
// App Store's.
import { once } from 'node:events';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

import { startChrome, takeShot } from './chrome.mjs';
import { answer, checkoutPage, now, pages } from './hub.mjs';

export const root = fileURLToPath(new URL('../../', import.meta.url));

// How many tabs draw at the same time.
const tabs = 4;

// The screens there are pictures of: the page each one opens, and what to do
// there. scene is what the hub says (state in hub.mjs). ready is a selector
// that must be on the page before the picture is taken.
export const screens = {
  before: { scene: 'before', ready: '.agent' },
  home: { ready: '.agent' },
  new: {
    ready: '#taskPhotos img',
    act: `
      // An iPad shows the form beside the list already.
      if (!document.documentElement.classList.contains('wide')) await click('.composeShortcut');
      type('#task', 'ENG-123 Customers pay too little with a discount code. See the photo.');
      type('#repo', 'myapp');
      await click('#tuneBtn');
      type('#model', 'opus');
      await click('#ship');
      const photo = await (await fetch('checkout.png')).blob();
      const clip = new DataTransfer();
      clip.items.add(new File([photo], 'checkout.png', { type: 'image/png' }));
      find('#task').dispatchEvent(new ClipboardEvent('paste', { clipboardData: clip, bubbles: true, cancelable: true }));
      // The sheet opens at half height, over the options.
      find('[aria-label="Full height"]')?.click();`,
  },
  chat: { page: pages.chat, mode: 'chat', ready: '.bubble .shots img' },
  terminal: {
    page: pages.terminal,
    ready: '#screen',
    act: `await click('.keyboardToggle');`,
  },
  pr: { page: pages.pr, scene: 'shipped', ready: '.mergeBox .approved' },
  diff: {
    page: pages.diff,
    scene: 'shipped',
    ready: '#sendNotes',
    act: `
      const line = () => [...document.querySelectorAll('#diffView diffs-container')]
        .flatMap((c) => [...c.shadowRoot.querySelectorAll('[data-line]')])
        .find((l) => l.textContent.includes('{ off, total }'));
      while (!line()) await new Promise((r) => setTimeout(r, 25));
      line().click();
      await until('#diffView textarea');
      type('#diffView textarea', 'Hide the discount line when there is no code.');
      await click('.noteActions .link');`,
  },
  sentry: {
    page: pages.sentry,
    ready: '.mergeBox li',
  },
  // The three pictures of the workstream: the goal, the plan and the work.
  goal: {
    ready: '#streamLikely [aria-pressed="true"]',
    act: `
      await click('.composeShortcut');
      await click('#newStream');
      await until('#streamGoal');
      type('#streamGoal', 'Customers can pay with a gift card in myapp');`,
  },
  plan: {
    page: pages.workstream,
    scene: 'planning',
    ready: '#go',
    act: `
      await until('#go');
      find('#go').scrollIntoView({ block: 'end' });
      find('#workstreamView .scroll').scrollBy(0, 24);`,
  },
  pieces: {
    page: pages.workstream,
    scene: 'pieces',
    ready: '#pieces .piece',
    act: `
      await click('.workMode');
      await until('#pieces > :last-child');
      find('#pieces > :last-child').scrollIntoView({ block: 'end' });
      find('#workstreamView .scroll').scrollBy(0, 24);`,
  },
  loop: {
    ready: '#editForm',
    act: `
      await click('.filters .loopsFilter');
      await click('.repoHead .toggle');
      await click('[aria-label="Edit myapp/triage"]');`,
  },
  limits: {
    ready: '#mergedWrap',
    act: `await until('#mergedWrap'); find('#mergedWrap').scrollIntoView({ block: 'end' });`,
  },
};

// What runs before the app: the iPhone app's bridge, so the hub's name is at
// the bottom, and a clock that says what the status bar says.
const setup = ({ theme, mode }) => `
  const real = Date;
  const shift = ${now.getTime()} - real.now();
  window.Date = class extends real {
    constructor(...args) { args.length ? super(...args) : super(real.now() + shift); }
    static now() { return real.now() + shift; }
  };
  localStorage.setItem('theme', '${theme}');
  localStorage.setItem('agentMode', '${mode ?? 'terminal'}');
  const hello = { version: 1, features: ['switcher'], hub: { name: 'Work Mac' } };
  window.webkit = { messageHandlers: { hagos: { postMessage: async () => hello } } };`;

const helpers = `
  const find = (s) => document.querySelector(s);
  const until = async (s) => {
    for (let i = 0; i < 600; i++) {
      if (find(s) && !find(s).disabled) return;
      await new Promise((r) => setTimeout(r, 25));
    }
    throw new Error('not on the page: ' + s);
  };
  const click = async (s) => { await until(s); find(s).click(); await new Promise((r) => setTimeout(r, 60)); };
  const type = (s, value) => {
    const el = find(s);
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), 'value').set.call(el, value);
    el.dispatchEvent(new Event(el.tagName === 'SELECT' ? 'change' : 'input', { bubbles: true }));
  };`;

// serve is the made-up hub. The first part of a path is the scene, so tabs
// with different scenes can load at the same time. extra gives the type and
// body of other paths, for pages that are not the hub's.
async function serve(pictures, extra) {
  const app = await readFile(join(root, 'phone/index.html'));
  const diffLibrary = await readFile(join(root, 'phone/diff.js'));
  const icon = await readFile(join(root, 'phone/icon-180.png'));
  const server = createServer((req, res) => {
    const [, scene, ...rest] = decodeURIComponent(
      new URL(req.url, 'http://hub').pathname,
    ).split('/');
    const path = `/${rest.join('/')}`;
    const send = (type, body) => res.writeHead(200, { 'Content-Type': type }).end(body);

    const other = extra?.(`/${scene}${path}`, req.method);
    if (other) {
      return send(other.type, other.body);
    }
    if (scene === 'checkout') {
      return send('text/html; charset=utf-8', checkoutPage(path === '/fixed'));
    }
    if (path === '/') {
      return send('text/html; charset=utf-8', app);
    }
    if (path === '/diff.js') {
      return send('text/javascript; charset=utf-8', diffLibrary);
    }
    if (path === '/icon-180.png') {
      return send('image/png', icon);
    }
    if (path.endsWith('/checkout.png')) {
      return send('image/png', pictures.bug);
    }
    const body = answer(path, scene, pictures);
    if (body) {
      return send('application/json', JSON.stringify(body));
    }
    return res.writeHead(404).end('404 page not found');
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return { server, url: `http://127.0.0.1:${server.address().port}` };
}

// withPhone starts the made-up hub and Chrome, and gives draw a temp folder,
// the hub's url, Chrome, and shoot, which takes a picture of one screen on
// device. All of it is gone after, also when draw fails.
export async function withPhone(draw, extra) {
  const tmp = await mkdtemp(join(tmpdir(), 'hagos-shots-'));
  // Chrome helpers can finish writing the profile just after the browser exits.
  const clean = [() => rm(tmp, { recursive: true, force: true, maxRetries: 3 })];

  try {
    const pictures = {};
    const { server, url } = await serve(pictures, extra);
    clean.push(() => server.close());
    const chrome = await startChrome(join(tmp, 'profile'));
    clean.push(chrome.stop);

    const checkout = { width: 393, height: 336, code: '', format: { format: 'png' } };
    [pictures.bug, pictures.fixed] = await Promise.all([
      takeShot(chrome, { ...checkout, url: `${url}/checkout/` }),
      takeShot(chrome, { ...checkout, url: `${url}/checkout/fixed` }),
    ]);

    const shoot = (screen, theme, device, format) =>
      takeShot(chrome, {
        url: `${url}/${screen.scene ?? 'started'}/${screen.page ?? ''}`,
        width: device.width,
        height: device.height,
        scale: device.scale,
        touch: device.touch,
        inset: { top: device.top, bottom: device.bottom },
        before: setup({ theme, mode: screen.mode }),
        code: `${helpers}
          await until('#home .agent, #home .stream');
          ${screen.act ?? ''}
          await until('${screen.ready}');`,
        format,
      });
    return await draw({ tmp, url, chrome, shoot });
  } finally {
    for (const step of clean.reverse()) {
      await step();
    }
  }
}

// each runs work for every job, a few at a time. An error says which file it
// was for.
export async function each(jobs, work) {
  const left = [...jobs];

  async function next() {
    for (let job = left.shift(); job; job = left.shift()) {
      await work(job).catch((error) => {
        throw new Error(`${job.file}: ${error.message}`, { cause: error });
      });
    }
  }
  await Promise.all(Array.from({ length: tabs }, next));
}
