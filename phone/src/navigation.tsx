import { useHotkeys } from '@devmoods/ui';
import {
  createContext,
  useContext,
  useSyncExternalStore,
  type ReactNode,
} from 'react';
import { LuChevronLeft, LuX } from 'react-icons/lu';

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
    const agent = hash.match(/^#a\/([^/]+)(?:\/(pr|diff))?$/);
    if (agent) {
      // of: a page about the agent, over its own.
      return { pane: decodeURIComponent(agent[1]), of: agent[2] };
    }
    const stream = hash.match(/^#w\/([^/]+)$/);
    if (stream) {
      return { workstream: decodeURIComponent(stream[1]) };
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
  // A PR or diff deep link has no history entry for its terminal. Back
  // replaces the link with the terminal, so show that same terminal during a
  // drag.
  if (!trail.length && current.pane && current.of) {
    trail.push(agentLink(current.pane));
  }
  const routes = [...trail, hash]
    // first: nothing in the app opened this page, so nothing to go back to.
    .map((key, i) => ({ key, first: i === 0, ...route(key) }))
    .filter(
      (page) =>
        page.pane || page.workstream || page.merged || page.repo !== undefined,
    );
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

// Opens a page from the list that stays beside the pages on a wide screen.
// It starts a new trail, so the pages you looked at before do not pile up
// under it. The browser's own Back still goes to them.
export function show(hash: string) {
  if (hash !== location.hash) {
    history.pushState(null, '', location.pathname + location.search + hash);
    window.dispatchEvent(new HashChangeEvent('hashchange'));
  }
}

// Shows another page in place of this one: the diff for the PR, when the
// agent stays beside them. Back goes where it did.
function swap(hash: string) {
  history.replaceState(
    history.state,
    '',
    location.pathname + location.search + hash,
  );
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
    const { pane, of } = route(location.hash);
    navigate(pane && of ? agentLink(pane) : '', true);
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

// Handle in-app links only. Returns the page it went to. With wide, links
// outside the pages (the list, a sheet) start a new trail. With beside, a page
// about the agent is open beside it, and a link to another one replaces it.
export function follow(event: React.MouseEvent, wide: boolean, beside = false) {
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
  const to = route(hash);
  if (wide && !link?.closest('.navigation')) {
    show(hash);
  } else if (beside && to.of && to.pane === route(location.hash).pane) {
    swap(hash);
  } else {
    navigate(hash);
  }
  return hash;
}

// The button that leaves a page: back to the one before, or close for a
// page beside another. None for a page opened from the list on a wide
// screen: the list is still there.
export type Leave = 'back' | 'close' | 'none';
export const LeaveContext = createContext<Leave>('back');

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
  const leave = useContext(LeaveContext);
  // Escape leaves a text field first, then the page. The hook waits in
  // covered views, while a sheet is open and during IME composition. With
  // two pages side by side only one of the hooks runs, and Back closes the
  // last page.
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
        {leave !== 'none' && (
          <button
            className={`icon ${leave}`}
            aria-label={leave === 'close' ? 'Close' : 'Back'}
            id={id === 'agentView' ? 'back' : id.replace('View', 'Back')}
            onClick={back}
          >
            {leave === 'close' ? <LuX /> : <LuChevronLeft />}
          </button>
        )}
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
