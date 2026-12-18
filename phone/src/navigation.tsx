import { useHotkeys, useIsStandalone } from '@devmoods/ui';
import {
  useLayoutEffect,
  useRef,
  useSyncExternalStore,
  type ReactNode,
} from 'react';
import { LuChevronLeft } from 'react-icons/lu';

import { agentLink } from './model';
import { bridge, calm } from './platform';

function subscribe(cb: () => void) {
  window.addEventListener('hashchange', cb);
  window.addEventListener('popstate', cb);
  return () => {
    window.removeEventListener('hashchange', cb);
    window.removeEventListener('popstate', cb);
  };
}
export function useHash() {
  return useSyncExternalStore(subscribe, () => location.hash);
}
export function route(hash: string) {
  try {
    const agent = hash.match(/^#a\/([^/]+)(\/pr)?$/);
    if (agent) {
      return { pane: decodeURIComponent(agent[1]), pr: !!agent[2] };
    }
    if (hash === '#merged') {
      return { merged: true };
    }
    const issues = hash.match(/^#issues(?:\/(.+))?$/);
    if (issues) {
      return { repo: decodeURIComponent(issues[1] || '') };
    }
    if (hash.startsWith('#repeat/')) {
      return { repeat: decodeURIComponent(hash.slice(8)) };
    }
  } catch {
    /* A malformed deep link goes home. */
  }
  return {};
}
export function navigate(hash: string, replace = false) {
  const url = location.pathname + location.search + hash;
  if (replace) {
    history.replaceState(null, '', url);
  } else if (hash !== location.hash) {
    history.pushState({ parent: location.hash }, '', url);
  }
  window.dispatchEvent(new HashChangeEvent('hashchange'));
}
export function back() {
  const { pane, pr } = route(location.hash);
  if (typeof history.state?.parent === 'string') {
    history.back();
  } else {
    navigate(pane && pr ? agentLink(pane) : '', true);
  }
}

// Handle in-app links only. Record the actual parent so back from an
// agent can return to an issue, even after visiting the agent's PR.
export function follow(event: React.MouseEvent) {
  if (
    event.defaultPrevented ||
    event.metaKey ||
    event.ctrlKey ||
    event.shiftKey ||
    event.altKey ||
    event.button
  ) {
    return;
  }
  const link = (event.target as Element).closest('a');
  const hash = link?.getAttribute('href');
  if (!hash?.startsWith('#') || link?.target) {
    return;
  }
  event.preventDefault();
  navigate(hash);
}

const ease = 'cubic-bezier(0.32, 0.72, 0, 1)';
let closing = false;
export async function closePage(el: HTMLElement) {
  if (closing) {
    return;
  }
  closing = true;
  const from = location.hash;
  if (!calm()) {
    await el
      .animate(
        [
          { transform: getComputedStyle(el).transform },
          { transform: 'translateX(100%)' },
        ],
        {
          duration: 245,
          easing: ease,
          fill: 'forwards',
        },
      )
      .finished.catch(() => {});
  }
  if (from === location.hash) {
    back();
  }
  closing = false;
}

export function Page({
  id,
  title,
  sub,
  actions,
  children,
  under = false,
}: {
  id: string;
  title: ReactNode;
  sub?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  under?: boolean;
}) {
  const ref = useRef<HTMLElement>(null);
  // The iOS app and a Home Screen app have no back gesture of their own.
  const swipeBack = useIsStandalone() || !!bridge;
  useLayoutEffect(() => {
    const el = ref.current!;
    if (!calm() && !el.inert) {
      el.animate([{ transform: 'translateX(100%)' }, { transform: 'none' }], {
        duration: 315,
        easing: ease,
      });
    }
  }, []);
  // Escape leaves a text field first, then the page. The hook waits while
  // a sheet or the PR reader is open, and during IME composition.
  useHotkeys(
    'escape',
    (e) => {
      if (
        e.target instanceof HTMLTextAreaElement ||
        e.target instanceof HTMLInputElement
      ) {
        e.target.blur();
      } else {
        void closePage(ref.current!);
      }
    },
    { enabled: !under, ignoreInputs: false },
  );
  useLayoutEffect(() => {
    if (!swipeBack) {
      return;
    }
    const el = ref.current!;
    const controller = new AbortController();
    const { signal } = controller;
    let drag:
      | { x: number; y: number; dx: number; at: number; velocity: number }
      | undefined;
    function release(cancel: boolean) {
      if (!drag) {
        return;
      }
      const { dx, velocity } = drag;
      drag = undefined;
      if (!dx) {
        return;
      }
      if (
        !cancel &&
        velocity >= -0.25 &&
        (dx > innerWidth * 0.33 || (dx > 24 && velocity > 0.45))
      ) {
        void closePage(el);
        return;
      }
      el.style.transform = '';
      if (!calm()) {
        el.animate(
          [{ transform: `translateX(${dx}px)` }, { transform: 'none' }],
          {
            duration: 220,
            easing: ease,
          },
        );
      }
    }
    el.addEventListener(
      'touchstart',
      (e) => {
        release(true);
        const t = e.touches[0];
        if (
          !(e.target as Element).closest('dialog') &&
          e.touches.length === 1 &&
          t.clientX < 28 &&
          !document.documentElement.classList.contains('keyboard')
        ) {
          drag = {
            x: t.clientX,
            y: t.clientY,
            at: e.timeStamp,
            dx: 0,
            velocity: 0,
          };
        }
      },
      { passive: true, signal },
    );
    el.addEventListener(
      'touchmove',
      (e) => {
        if (!drag) {
          return;
        }
        const dx = Math.max(0, e.touches[0].clientX - drag.x),
          dy = e.touches[0].clientY - drag.y;
        if (!drag.dx && Math.hypot(dx, dy) < 8) {
          return;
        }
        if (!drag.dx && Math.abs(dy) > dx) {
          drag = undefined;
          return;
        }
        if (e.cancelable) {
          e.preventDefault();
        }
        const dt = e.timeStamp - drag.at;
        if (dt > 0) {
          const instant = (dx - drag.dx) / dt;
          drag.velocity = drag.dx
            ? drag.velocity * 0.4 + instant * 0.6
            : instant;
        }
        drag.at = e.timeStamp;
        drag.dx = dx;
        el.style.transform = `translateX(${dx}px)`;
      },
      { passive: false, signal },
    );
    el.addEventListener('touchend', () => release(false), { signal });
    el.addEventListener('touchcancel', () => release(true), { signal });
    return () => controller.abort();
  }, [swipeBack]);
  return (
    <section ref={ref} id={id} className="page" inert={under}>
      <header className="topbar">
        <button
          className="icon back"
          aria-label="Back"
          id={id === 'agentView' ? 'back' : id.replace('View', 'Back')}
          onClick={() => closePage(ref.current!)}
        >
          <LuChevronLeft />
        </button>
        <div className="fill">
          <h1>{title}</h1>
          {sub && <div className="sub">{sub}</div>}
        </div>
        {actions}
      </header>
      {children}
    </section>
  );
}
