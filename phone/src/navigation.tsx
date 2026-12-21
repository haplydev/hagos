import { useHotkeys } from '@devmoods/ui';
import { useSyncExternalStore, type ReactNode } from 'react';
import { LuChevronLeft } from 'react-icons/lu';

import { agentLink } from './model';

function subscribe(cb: () => void) {
  window.addEventListener('hashchange', cb);
  window.addEventListener('popstate', cb);
  return () => {
    window.removeEventListener('hashchange', cb);
    window.removeEventListener('popstate', cb);
  };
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

// The same project can open from the dashboard or from Issues. Keep
// the actual trail in each history entry, including across reloads and
// Forward. Older entries have only the immediate parent.
function parents(): string[] {
  const { parent, ancestors } = history.state ?? {};
  if (typeof parent !== 'string') {
    return [];
  }
  return Array.isArray(ancestors) &&
    ancestors.every((s) => typeof s === 'string')
    ? [...ancestors, parent]
    : [parent];
}

export function useNavigation() {
  const hash = useSyncExternalStore(subscribe, () => location.hash);
  const current = route(hash);
  const trail = parents();
  // A PR deep link has no history entry for its terminal. Back replaces
  // the link with the terminal, so show that same terminal during a drag.
  if (!trail.length && current.pane && current.pr) {
    trail.push(agentLink(current.pane));
  }
  const routes = [...trail, hash]
    .map((key) => ({ key, ...route(key) }))
    .filter((page) => page.pane || page.merged || page.repo !== undefined);
  return { hash, routes, repeat: current.repeat, merged: current.merged };
}

export function navigate(hash: string, replace = false) {
  const url = location.pathname + location.search + hash;
  if (replace) {
    history.replaceState(null, '', url);
  } else if (hash !== location.hash) {
    history.pushState({ parent: location.hash, ancestors: parents() }, '', url);
  }
  window.dispatchEvent(new HashChangeEvent('hashchange'));
}
// A swipe has already slid the page away. Keep it there until the
// browser reports the pop, and coalesce Back requests while we wait.
let pendingBack: Promise<void> | undefined;
export function back() {
  if (pendingBack) {
    return pendingBack;
  }
  if (!parents().length) {
    const { pane, pr } = route(location.hash);
    navigate(pane && pr ? agentLink(pane) : '', true);
    return;
  }
  pendingBack = new Promise<void>((resolve) => {
    // A blocked traversal may never fire popstate. Let the stack recover.
    const timer = window.setTimeout(finish, 1500);
    const unsubscribe = subscribe(finish);
    function finish() {
      clearTimeout(timer);
      unsubscribe();
      resolve();
    }
    try {
      history.back();
    } catch {
      finish();
    }
  }).finally(() => {
    pendingBack = undefined;
  });
  return pendingBack;
}

// Handle in-app links only.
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

export function Page({
  id,
  title,
  sub,
  actions,
  children,
}: {
  id: string;
  title: ReactNode;
  sub?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
}) {
  // Escape leaves a text field first, then the page. The hook waits in
  // covered views, while a sheet is open and during IME composition.
  useHotkeys(
    'escape',
    (e) => {
      if (
        e.target instanceof HTMLTextAreaElement ||
        e.target instanceof HTMLInputElement
      ) {
        e.target.blur();
      } else {
        void back();
      }
    },
    { ignoreInputs: false },
  );
  return (
    <section id={id} className="page">
      <header className="topbar">
        <button
          className="icon back"
          aria-label="Back"
          id={id === 'agentView' ? 'back' : id.replace('View', 'Back')}
          onClick={back}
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
