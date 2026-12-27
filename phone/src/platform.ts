import { scrollPageToTop, useMedia } from '@devmoods/ui';
import { useLayoutEffect, useState, useSyncExternalStore } from 'react';

import { store } from './model';

interface Hello {
  version: number;
  features: string[];
  visible?: boolean;
  hub?: { name: string };
}
declare global {
  interface Window {
    webkit?: {
      messageHandlers?: {
        hagos?: { postMessage: (msg: object) => Promise<Hello> };
      };
    };
  }
}
export const bridge = window.webkit?.messageHandlers?.hagos;
// Not scroll-to-top yet: with it the app turns off WebKit's own scroll to the
// top, and nobody has tried the tap on an iPhone. The page is ready for it.
const features = ['visibility', 'switcher', 'haptic'];
let enabled: string[] = [];
let shown: boolean | undefined;
let hub = '';
const events = new EventTarget();
const emit = () => events.dispatchEvent(new Event('change'));

const subscribe = (cb: () => void) => {
  events.addEventListener('change', cb);
  return () => events.removeEventListener('change', cb);
};

export function useHubName() {
  return useSyncExternalStore(subscribe, () => hub);
}

export function useVisible() {
  return useSyncExternalStore(
    subscribe,
    () =>
      document.visibilityState === 'visible' &&
      (!enabled.includes('visibility') || shown !== false),
  );
}

// Room for the list beside a page: an iPad, or a desktop window that is not
// too narrow. A phone on its side is wide enough too, but too low. So look at
// the screen's size, which does not change when a keyboard opens.
const screenSize = '(min-device-width: 600px) and (min-device-height: 600px)';
const wideQuery = `(min-width: 740px) and ${screenSize}`;

// The list beside the pages, in px. You can drag its edge between these, and
// the page keeps at least pageMin. Below sideMin the filters' names are cut
// when the counts have two digits, and the header needs two rows.
const sideMin = 320;
const sideMax = 640;
const pageMin = 420;
const clamp = (min: number, value: number, max: number) =>
  Math.max(min, Math.min(value, max));

// The list's width in a window. Until you choose one it follows the window.
export function sideWidth(chosen: number | undefined, windowWidth: number) {
  const max = clamp(sideMin, windowWidth - pageMin, sideMax);
  const wanted = chosen ?? clamp(sideMin, windowWidth * 0.27, 400);
  return { min: sideMin, max, width: Math.round(clamp(sideMin, wanted, max)) };
}

function savedSide() {
  const saved = Number(store.get('side'));
  return saved ? clamp(sideMin, saved, sideMax) : undefined;
}

// Room for a pull request beside its agent as well. A wide list takes that
// room away, and a narrow one gives it.
const roomyFrom = (chosen?: number) =>
  chosen === undefined ? 1240 : chosen + 840;

// Also sets the class wide on the page, for the styles in wide.css. side is
// the list's width you chose, if you did.
export function useRoom() {
  const [side, setSide] = useState(savedSide);
  const [wide, roomy] = useMedia([
    wideQuery,
    `(min-width: ${roomyFrom(side)}px) and ${screenSize}`,
  ]);

  useLayoutEffect(() => {
    document.documentElement.classList.toggle('wide', wide);
  }, [wide]);

  function chooseSide(width?: number) {
    store.set('side', width ? String(width) : '');
    setSide(width);
  }

  return { wide, roomy, side, chooseSide };
}

export const calm = () =>
  document.documentElement.dataset.theme === 'eink' ||
  matchMedia('(prefers-reduced-motion: reduce)').matches;
document.addEventListener('visibilitychange', emit);

// What a tap on the status bar does. The front page is no MobilePage, so
// scroll it here when nothing is open over it.
function scrollToTop() {
  scrollPageToTop();
  if (!document.querySelector('.page, dialog[open]')) {
    for (const el of document.querySelectorAll('#home, #homePane .scroll')) {
      el.scrollTo({ top: 0, behavior: calm() ? 'instant' : 'smooth' });
    }
  }
}

window.addEventListener('hagos-shell', (e) => {
  const { visible: v, scrollToTop: tapped } = (e as CustomEvent).detail ?? {};
  if (tapped === true) {
    scrollToTop();
  }
  // A foreground change can overtake the reply to hello. Keep the newest
  // value, but only use it if the app agrees to control visibility.
  if (bridge && typeof v === 'boolean') {
    shown = v;
    if (enabled.includes('visibility')) {
      emit();
    }
  }
});
export function switchHub() {
  if (enabled.includes('switcher')) {
    void bridge?.postMessage({ type: 'switcher' }).catch(() => {});
  }
}

export async function hello() {
  if (!bridge) {
    return;
  }
  // Fall back to the browser controls if the app never answers. WebKit
  // can also deliver a valid answer late, e.g. on return from suspension.
  const timer = window.setTimeout(
    () => document.documentElement.classList.remove('app'),
    3000,
  );
  try {
    const r = await bridge.postMessage({ type: 'hello', version: 1, features });
    if (r?.version !== 1 || !Array.isArray(r.features)) {
      return;
    }
    enabled = features.filter((f) => r.features.includes(f));
    if (enabled.includes('switcher')) {
      hub = (typeof r.hub?.name === 'string' && r.hub.name.trim()) || 'Hubs';
    }
    if (enabled.includes('visibility') && typeof r.visible === 'boolean') {
      shown ??= r.visible;
    }
  } catch {
    /* Unknown bridge. Keep the browser UI. */
  } finally {
    clearTimeout(timer);
    document.documentElement.classList.toggle('app', !!hub);
    emit();
  }
}
let tick: HTMLLabelElement | undefined;
// Also the HapticsProvider handler, so Switch and PullToRefresh tick
// through the app too.
export function haptic() {
  if (enabled.includes('haptic')) {
    void bridge?.postMessage({ type: 'haptic' }).catch(() => {});
    return;
  }
  if (navigator.vibrate) {
    // Chrome blocks vibrate before the first tap and logs a warning, for
    // example on a pull to refresh right after the page opened.
    if (navigator.userActivation?.hasBeenActive ?? true) {
      navigator.vibrate(8);
    }
    return;
  }
  if (!tick) {
    tick = document.createElement('label');
    tick.hidden = true;
    const input = document.createElement('input');
    input.type = 'checkbox';
    input.setAttribute('switch', '');
    tick.append(input);
    document.body.append(tick);
  }
  tick.click();
}

// A WKWebView can move and shrink its visual viewport when the keyboard
// opens. Keep an open sheet, and the list beside the pages, inside that
// region. MobileNavigationStack does it for the pages.
export function useViewport() {
  useLayoutEffect(() => {
    const v = window.visualViewport;
    if (!v) {
      return;
    }
    function fit() {
      // A web view being attached to its window can report zero height.
      // Leave the CSS viewport in control until we have a real measurement.
      if (!v || v.scale !== 1 || v.height <= 0) {
        return;
      }
      const root = document.documentElement;
      root.style.setProperty('--height', `${v.height}px`);
      root.style.setProperty('--top', `${v.offsetTop}px`);
      root.style.setProperty(
        '--below',
        `${Math.max(0, innerHeight - v.height - v.offsetTop)}px`,
      );
      root.classList.toggle('keyboard', innerHeight - v.height > 120);
    }
    fit();
    v.addEventListener('resize', fit);
    v.addEventListener('scroll', fit);
    document.addEventListener('visibilitychange', fit);
    return () => {
      v.removeEventListener('resize', fit);
      v.removeEventListener('scroll', fit);
      document.removeEventListener('visibilitychange', fit);
    };
  }, []);
}
