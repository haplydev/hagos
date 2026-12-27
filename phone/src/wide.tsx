import { Skeleton, useHotkeys } from '@devmoods/ui';
import {
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type RefObject,
} from 'react';

import { Composer, Drafts } from './composer';
import { Recent, type History } from './github';
import { pages } from './navigation';
import { sideWidth } from './platform';
import { UsageSection, type Usage } from './usage';

// The page beside the list when nothing is open: new work, and what the
// phone shows above and below its list.
export function HomePane({
  ready,
  composerKey,
  onDraft,
  onNewRepo,
  onNewStream,
  usage,
  archive,
}: {
  ready: boolean;
  // A new key makes the task box read the draft you picked.
  composerKey: number;
  onDraft: () => void;
  onNewRepo: () => void;
  onNewStream: () => void;
  usage?: Usage;
  archive: History;
}) {
  // The task box and the drafts share the text, so the one waits while the
  // other sends or saves it. The box with the draft in it has a new key, and
  // is ready at once.
  const [sending, setSending] = useState(false);
  const [savingKey, setSavingKey] = useState<number>();

  return (
    <section id="homePane">
      <div className="scroll">
        <div className="wrap">
          <h1>New work</h1>
          {ready ? (
            <>
              <div className="card">
                <Composer
                  key={composerKey}
                  inline
                  disabled={savingKey === composerKey}
                  onBusy={setSending}
                  close={() => {}}
                  onNewRepo={onNewRepo}
                  onNewStream={onNewStream}
                />
              </div>
              <Drafts
                open={onDraft}
                disabled={sending}
                onBusy={(busy) => setSavingKey(busy ? composerKey : undefined)}
              />
              <div className="columns">
                <Recent archive={archive} />
                <UsageSection usage={usage} />
              </div>
              <p className="shortcuts">
                <kbd>N</kbd> New work <kbd>/</kbd> Search <kbd>J</kbd>{' '}
                <kbd>K</kbd> Next and previous agent <kbd>Enter</kbd> Reply{' '}
                <kbd>Esc</kbd> Back
              </p>
            </>
          ) : (
            <Skeleton height={230} />
          )}
        </div>
      </div>
    </section>
  );
}

function onResize(cb: () => void) {
  window.addEventListener('resize', cb);
  return () => window.removeEventListener('resize', cb);
}

const windowWidth = () => document.documentElement.clientWidth;

// The edge between the list and the page. Drag it, or use the arrow keys, to
// make the list wider or narrower. A double-click goes back to the default.
// It sets --side for wide.css itself, so a drag does not render the whole app.
export function SideEdge({
  chosen,
  choose,
}: {
  chosen?: number;
  choose: (width?: number) => void;
}) {
  const room = useSyncExternalStore(onResize, windowWidth);
  const [dragged, setDragged] = useState<number>();
  // from is where the pointer would be with a list of no width.
  const drag = useRef<{ pointer: number; from: number; width?: number }>(
    undefined,
  );
  const { min, max, width } = sideWidth(dragged ?? chosen, room);

  useLayoutEffect(() => {
    document.documentElement.style.setProperty('--side', `${width}px`);
  }, [width]);

  function grab(e: React.PointerEvent) {
    // On a Mac, Control and a click open the menu.
    if (!e.isPrimary || e.button || e.ctrlKey) {
      return;
    }
    e.currentTarget.setPointerCapture(e.pointerId);
    drag.current = { pointer: e.pointerId, from: e.clientX - width };
  }

  function move(e: React.PointerEvent) {
    const d = drag.current;
    if (d?.pointer !== e.pointerId) {
      return;
    }
    const to = sideWidth(e.clientX - d.from, windowWidth()).width;
    // A click is not a choice: the list still follows the window.
    if (d.width !== undefined || to !== width) {
      d.width = to;
      setDragged(to);
    }
  }

  function release(e: React.PointerEvent) {
    const d = drag.current;
    if (d?.pointer !== e.pointerId) {
      return;
    }
    drag.current = undefined;
    setDragged(undefined);
    if (d.width !== undefined) {
      choose(d.width);
    }
  }

  function press(e: React.KeyboardEvent) {
    // Alt and an arrow is Back in the browser.
    if (e.altKey || e.ctrlKey || e.metaKey) {
      return;
    }
    const to = {
      ArrowLeft: width - 16,
      ArrowRight: width + 16,
      Home: min,
      End: max,
    }[e.key];
    if (to !== undefined) {
      e.preventDefault();
      choose(sideWidth(to, room).width);
    }
  }

  return (
    <div
      className={`sideEdge${dragged === undefined ? '' : ' dragging'}`}
      role="separator"
      aria-label="Width of the list"
      aria-orientation="vertical"
      aria-valuemin={min}
      aria-valuemax={max}
      aria-valuenow={width}
      aria-valuetext={`${width} pixels`}
      title="Drag to resize, double-click to reset"
      tabIndex={0}
      // Keeps the focus where you type, and selects no text.
      onMouseDown={(e) => e.preventDefault()}
      onPointerDown={grab}
      onPointerMove={move}
      onPointerUp={release}
      // Also when the browser cancels the drag.
      onLostPointerCapture={release}
      onDoubleClick={() => choose()}
      onKeyDown={press}
    />
  );
}

// Opens the agent after (1) or before (-1) the open one, in the order the
// list shows them: filtered, and without collapsed repos.
function step(list: HTMLElement | null, by: 1 | -1) {
  const rows = [
    ...(list?.querySelectorAll<HTMLAnchorElement>('a.agent') ?? []),
  ].filter((a) => a.checkVisibility());
  const at = rows.findIndex((a) => a.ariaCurrent === 'page');
  const next = at < 0 ? rows.at(by > 0 ? 0 : -1) : rows[at + by];
  if (next) {
    pages.open(next.getAttribute('href')!, { reset: true });
    next.focus();
  }
}

// The keys for a wide screen, listed at the bottom of HomePane. The list
// has / itself (agents.tsx), and Escape is in usePage (ui.tsx).
export function useShortcuts(
  enabled: boolean,
  list: RefObject<HTMLElement | null>,
  compose: () => void,
) {
  useHotkeys('n', compose, { enabled });
  useHotkeys(['j', 'k'], (_, key) => step(list.current, key === 'j' ? 1 : -1), {
    enabled,
  });
  useHotkeys(
    ['down', 'up'],
    (_, key) => step(list.current, key === 'down' ? 1 : -1),
    { enabled, target: list },
  );
}
