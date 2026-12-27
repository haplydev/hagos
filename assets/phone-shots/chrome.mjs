// Headless Chrome for the pictures of the phone app: start it, and take a
// picture of a page.
import { spawn } from 'node:child_process';
import { once } from 'node:events';

const chromePath =
  process.env.CHROME || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';

// Chrome, driven over a pipe: it reads JSON on fd 3 and writes on fd 4, each
// message ended by a NUL byte. No port is opened.
export async function startChrome(profile) {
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
      // All tabs but one are in the background, where timers wait.
      '--disable-background-timer-throttling',
      '--disable-renderer-backgrounding',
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

// openPage opens url in a new tab, runs code there and waits for its pictures.
// The tab has its own storage, so nothing typed in one shows in another. It
// draws scale pixels per point. tab sends a command to it, and close removes it.
export async function openPage(
  chrome,
  { url, width, height, scale = 2, touch, inset, before, code },
) {
  const { browserContextId } = await chrome.send('Target.createBrowserContext');
  const { targetId } = await chrome.send('Target.createTarget', {
    url: 'about:blank',
    browserContextId,
  });
  const { sessionId } = await chrome.send('Target.attachToTarget', { targetId, flatten: true });
  const tab = (method, params) => chrome.send(method, params, sessionId);

  await tab('Page.enable');
  // Else a tab can be hidden, and the app reads nothing while it is.
  await tab('Emulation.setFocusEmulationEnabled', { enabled: true });
  await tab('Emulation.setTimezoneOverride', { timezoneId: 'Europe/Oslo' });
  await tab('Emulation.setLocaleOverride', { locale: 'en-GB' });
  await tab('Emulation.setDeviceMetricsOverride', {
    width,
    height,
    deviceScaleFactor: scale,
    mobile: true,
  });
  if (touch) {
    await tab('Emulation.setTouchEmulationEnabled', { enabled: true });
  }
  if (inset) {
    await tab('Emulation.setSafeAreaInsetsOverride', { insets: inset });
  }
  if (before) {
    await tab('Page.addScriptToEvaluateOnNewDocument', { source: before });
  }
  await tab('Page.navigate', { url });
  await evaluate(
    tab,
    `(async () => {
      while (!location.href.startsWith('http') || document.readyState !== 'complete') {
        await new Promise((r) => setTimeout(r, 20));
      }
      ${code}
      document.activeElement?.blur();
      await Promise.all([...document.images].map((i) => i.decode().catch(() => {})));
      await new Promise((r) => setTimeout(r, 400));
    })()`,
  );

  const close = () => chrome.send('Target.disposeBrowserContext', { browserContextId });
  return { tab, close };
}

// evaluate runs an expression in a tab, waits for its promise, and gives the
// value. An error in the page is an error here.
export async function evaluate(tab, expression) {
  const { result, exceptionDetails } = await tab('Runtime.evaluate', {
    expression,
    awaitPromise: true,
    returnByValue: true,
  });
  if (exceptionDetails) {
    throw new Error(exceptionDetails.exception?.description ?? exceptionDetails.text);
  }
  return result.value;
}

// takeShot gives a picture of a page (see openPage).
export async function takeShot(chrome, { format, ...page }) {
  const { tab, close } = await openPage(chrome, page);

  const { data } = await tab('Page.captureScreenshot', format);
  await close();
  return Buffer.from(data, 'base64');
}
