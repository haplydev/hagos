// Take the site's phone screenshots (site/shots/*.webp) of the real phone
// app, phone/index.html, with a made-up hub (hub.mjs). Run it with:
//   make phone-shots
// It needs Node 22 or newer and Chrome, and a Mac for the iPhone's font.
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { copyFile, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

import { answer, checkoutPage, now, pages } from './hub.mjs';

const root = fileURLToPath(new URL('../../', import.meta.url));
const chromePath =
  process.env.CHROME || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';

// An iPhone 16. The site draws the frame, island and status bar around it.
const phone = { width: 393, height: 852, top: 59, bottom: 34 };
const themes = ['light', 'dark', 'eink'];
// How many tabs draw at the same time.
const tabs = 4;

// Each picture: the page it opens, and what to do there. scene is what the
// hub says (state in hub.mjs). ready is a selector that must be on the page
// before the picture is taken.
const shots = [
  { name: 'before', scene: 'before', themes: ['light'], ready: '.agent' },
  { name: 'home', ready: '.agent' },
  {
    name: 'new',
    ready: '#taskPhotos img',
    act: `
      await click('.composeShortcut');
      type('#task', 'ENG-123 Customers pay too little with a discount code. See the photo.');
      type('#repo', 'myapp');
      await click('#tuneBtn');
      type('#model', 'opus');
      await click('#ship');
      const photo = await (await fetch('checkout.png')).blob();
      const clip = new DataTransfer();
      clip.items.add(new File([photo], 'checkout.png', { type: 'image/png' }));
      find('#task').dispatchEvent(new ClipboardEvent('paste', { clipboardData: clip, bubbles: true, cancelable: true }));`,
  },
  { name: 'chat', page: pages.chat, mode: 'chat', ready: '.bubble .shots img' },
  {
    name: 'terminal',
    page: pages.terminal,
    ready: '#screen',
    act: `await click('.keyboardToggle');`,
  },
  { name: 'pr', page: pages.pr, scene: 'shipped', ready: '.mergeBox .approved' },
  {
    name: 'sentry',
    page: pages.sentry,
    themes: ['light'],
    ready: '.mergeBox li',
  },
  {
    name: 'loop',
    ready: '#editForm',
    act: `
      await click('.filters .loopsFilter');
      await click('[aria-label="Edit myapp/triage"]');`,
  },
  {
    name: 'limits',
    ready: '#mergedWrap',
    act: `await until('#mergedWrap'); find('#mergedWrap').scrollIntoView({ block: 'end' });`,
  },
];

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
    for (let i = 0; i < 200; i++) {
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

// Chrome, driven over a pipe: it reads JSON on fd 3 and writes on fd 4, each
// message ended by a NUL byte. No port is opened.
async function startChrome(profile) {
  const chrome = spawn(
    chromePath,
    [
      '--headless=new',
      '--remote-debugging-pipe',
      `--user-data-dir=${profile}`,
      '--no-first-run',
      '--no-default-browser-check',
      '--hide-scrollbars',
      '--force-prefers-reduced-motion',
      'about:blank',
    ],
    { stdio: ['ignore', 'ignore', 'ignore', 'pipe', 'pipe'] },
  );
  const [, , , input, output] = chrome.stdio;
  const waiting = new Map();
  let nextId = 0;
  let buffer = '';

  const failAll = (error) => {
    for (const { reject } of waiting.values()) {
      reject(error);
    }
    waiting.clear();
  };
  chrome.on('error', failAll);
  chrome.on('exit', () => failAll(new Error('Chrome stopped')));
  input.on('error', failAll);
  output.setEncoding('utf8').on('data', (data) => {
    const parts = (buffer + data).split('\0');
    buffer = parts.pop();

    for (const part of parts) {
      const message = JSON.parse(part);
      const call = waiting.get(message.id);
      waiting.delete(message.id);
      if (message.error) {
        call?.reject(new Error(message.error.message));
      } else {
        call?.resolve(message.result);
      }
    }
  });

  function send(method, params = {}, sessionId = undefined) {
    const id = ++nextId;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(
        () => reject(new Error(`Chrome did not answer ${method} in 30 seconds`)),
        30_000,
      );
      const done = (settle) => (value) => {
        clearTimeout(timer);
        settle(value);
      };
      waiting.set(id, { resolve: done(resolve), reject: done(reject) });
      input.write(`${JSON.stringify({ id, method, params, sessionId })}\0`);
    });
  }

  async function stop() {
    if (chrome.exitCode === null && chrome.signalCode === null && chrome.pid) {
      chrome.kill('SIGKILL');
      await once(chrome, 'exit');
    }
  }
  return { send, stop };
}

// takeShot opens url in a new tab, runs code there and gives the picture. The
// tab has its own storage, so nothing typed in one picture shows in another.
async function takeShot(chrome, { url, width, height, inset, before, code, format }) {
  const { browserContextId } = await chrome.send('Target.createBrowserContext');
  const { targetId } = await chrome.send('Target.createTarget', {
    url: 'about:blank',
    browserContextId,
  });
  const { sessionId } = await chrome.send('Target.attachToTarget', { targetId, flatten: true });
  const tab = (method, params) => chrome.send(method, params, sessionId);

  await tab('Page.enable');
  await tab('Emulation.setTimezoneOverride', { timezoneId: 'Europe/Oslo' });
  await tab('Emulation.setLocaleOverride', { locale: 'en-GB' });
  await tab('Emulation.setDeviceMetricsOverride', {
    width,
    height,
    deviceScaleFactor: 2,
    mobile: true,
  });
  if (inset) {
    await tab('Emulation.setSafeAreaInsetsOverride', { insets: inset });
  }
  if (before) {
    await tab('Page.addScriptToEvaluateOnNewDocument', { source: before });
  }
  await tab('Page.navigate', { url });
  const { exceptionDetails } = await tab('Runtime.evaluate', {
    expression: `(async () => {
      while (!location.href.startsWith('http') || document.readyState !== 'complete') {
        await new Promise((r) => setTimeout(r, 20));
      }
      ${code}
      document.activeElement?.blur();
      await Promise.all([...document.images].map((i) => i.decode().catch(() => {})));
      await new Promise((r) => setTimeout(r, 400));
    })()`,
    awaitPromise: true,
  });
  if (exceptionDetails) {
    throw new Error(exceptionDetails.exception?.description ?? exceptionDetails.text);
  }

  const { data } = await tab('Page.captureScreenshot', format);
  await chrome.send('Target.disposeBrowserContext', { browserContextId });
  return Buffer.from(data, 'base64');
}

// serve is the made-up hub. The first part of a path is the scene, so tabs
// with different scenes can load at the same time.
async function serve(pictures) {
  const app = await readFile(join(root, 'phone/index.html'));
  const icon = await readFile(join(root, 'phone/icon-180.png'));
  const server = createServer((req, res) => {
    const [, scene, ...rest] = decodeURIComponent(
      new URL(req.url, 'http://hub').pathname,
    ).split('/');
    const path = `/${rest.join('/')}`;
    const send = (type, body) => res.writeHead(200, { 'Content-Type': type }).end(body);

    if (scene === 'checkout') {
      return send('text/html; charset=utf-8', checkoutPage(path === '/fixed'));
    }
    if (path === '/') {
      return send('text/html; charset=utf-8', app);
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

// draw makes all pictures in the folder tmp and gives their file names. What
// must be stopped after goes in clean.
async function draw(tmp, clean) {
  const pictures = {};
  const { server, url } = await serve(pictures);
  clean.push(() => server.close());
  const chrome = await startChrome(join(tmp, 'profile'));
  clean.push(chrome.stop);

  const checkout = { width: 393, height: 336, code: '', format: { format: 'png' } };
  [pictures.bug, pictures.fixed] = await Promise.all([
    takeShot(chrome, { ...checkout, url: `${url}/checkout/` }),
    takeShot(chrome, { ...checkout, url: `${url}/checkout/fixed` }),
  ]);

  const jobs = shots.flatMap((shot) =>
    (shot.themes ?? themes).map((theme) => ({
      ...shot,
      theme,
      file: `${shot.name}-${theme}.webp`,
    })),
  );
  const files = jobs.map((job) => job.file);

  async function work() {
    for (let job = jobs.shift(); job; job = jobs.shift()) {
      const picture = await takeShot(chrome, {
        url: `${url}/${job.scene ?? 'started'}/${job.page ?? ''}`,
        width: phone.width,
        height: phone.height,
        inset: { top: phone.top, bottom: phone.bottom },
        before: setup(job),
        code: `${helpers}
          await until('#home .agent');
          ${job.act ?? ''}
          await until('${job.ready}');`,
        format: { format: 'webp', quality: 80 },
      }).catch((error) => {
        throw new Error(`${job.file}: ${error.message}`, { cause: error });
      });
      await writeFile(join(tmp, job.file), picture);
    }
  }
  await Promise.all(Array.from({ length: tabs }, work));
  return files;
}

// Everything is made in a temp folder first, so a failure leaves the old
// pictures.
const tmp = await mkdtemp(join(tmpdir(), 'hagos-shots-'));
const clean = [() => rm(tmp, { recursive: true, force: true })];
try {
  const files = await draw(tmp, clean);
  const site = join(root, 'site/shots');
  await mkdir(site, { recursive: true });

  for (const file of files) {
    await copyFile(join(tmp, file), join(site, file));
  }
  console.log(`${files.length} pictures of the phone app in site/shots`);
} finally {
  for (const step of clean.reverse()) {
    await step();
  }
}
