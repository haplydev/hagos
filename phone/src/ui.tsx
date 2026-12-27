import { useHotkeys, useToast } from '@devmoods/ui';
import {
  createContext,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from 'react';
import { type IconType } from 'react-icons';
import {
  LuArrowDown,
  LuChevronRight,
  LuHourglass,
  LuRefreshCw,
  LuX,
  LuSearch,
  LuTriangleAlert,
} from 'react-icons/lu';

import { message, useAction } from './api';
import {
  type Start,
  type Repeat,
  type Hub,
  type Loop,
  type Once,
} from './model';
import { pages } from './navigation';
import { calm, haptic } from './platform';

export type Option = [
  label: string,
  danger?: boolean,
  note?: string,
  icon?: IconType,
];
interface Choice {
  title: string;
  text: string;
  options: Option[];
  resolve: (value: number) => void;
}
interface Actions {
  choose: (title: string, text: string, options: Option[]) => Promise<number>;
  ask: (
    title: string,
    text: string,
    action: string,
    danger?: boolean,
  ) => Promise<boolean>;
  toast: (text: string) => void;
  fail: (error: unknown) => void;
}
const UI = createContext<Actions | null>(null);
export const useUI = () => useContext(UI)!;
export const HubContext = createContext<{
  state: Hub;
  eink: boolean;
  // The list stays beside the pages, and pane is the agent open there.
  wide: boolean;
  pane?: string;
  // The workstream open there.
  workstream?: string;
  refresh: () => Promise<void>;
  start: (s: Start) => void;
  newLoop: (r: Repeat) => void;
  viewPrompt: (target: Loop | string) => void;
  // editLoop opens the loop editor for a repo's loop, or a template by name.
  editLoop: (target: Loop | string) => void;
  runOnce: (o: Once) => void;
} | null>(null);
export const useHub = () => useContext(HubContext)!;

// The button that leaves a page: back to the one before, or close for a
// page beside another. None for a page opened from the list on a wide
// screen: the list is still there.
export type Leave = 'back' | 'close' | 'none';
export const LeaveContext = createContext<Leave>('back');

// What each page gives its MobilePage.
export function usePage() {
  const { eink } = useHub();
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
        void pages.back();
      }
    },
    { ignoreInputs: false },
  );

  return {
    className: 'page',
    onBack: leave === 'none' ? undefined : pages.back,
    backIcon: leave === 'close' ? 'close' : 'back',
    barAppearance: eink ? 'solid' : 'blur',
  } as const;
}

export function RefreshButton({
  label,
  refresh,
}: {
  label: string;
  refresh: () => Promise<void>;
}) {
  // Only change the icon for a tap. Background polls should leave it still.
  const action = useAction();
  return (
    <button
      className="icon refresh"
      aria-label={label}
      disabled={action.busy}
      onClick={() => action.run(refresh)}
    >
      {action.busy ? <LuHourglass /> : <LuRefreshCw />}
      <span>Refresh</span>
    </button>
  );
}

export function Sheet({
  id,
  title,
  children,
  onClose,
  busy = false,
  description,
}: {
  id: string;
  title: string;
  children: ReactNode;
  onClose: () => void;
  busy?: boolean;
  description?: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const bodyRef = useRef<HTMLDivElement>(null);
  const busyRef = useRef(busy);
  busyRef.current = busy;
  const closeRef = useRef(onClose);
  closeRef.current = onClose;
  const drag = useRef<
    { top: number; at: number; dy: number; velocity: number } | undefined
  >(undefined);
  function trackDrag(
    state: { at: number; dy: number; velocity: number },
    dy: number,
    at: number,
  ) {
    const dt = at - state.at;
    if (dt > 0) {
      const instant = (dy - state.dy) / dt;
      state.velocity = state.dy
        ? state.velocity * 0.4 + instant * 0.6
        : instant;
    }
    state.at = at;
    state.dy = dy;
    ref.current!.style.transform = `translateY(${dy}px)`;
  }

  function finishDrag(dy: number, velocity: number, dismissable: boolean) {
    const d = ref.current!;
    if (
      dismissable &&
      !busyRef.current &&
      velocity >= -0.25 &&
      (dy > 100 || (dy > 35 && velocity > 0.45))
    ) {
      closeRef.current();
      return;
    }
    d.style.transform = '';
    if (dy !== 0 && !calm()) {
      d.animate([{ transform: `translateY(${dy}px)` }, { transform: 'none' }], {
        duration: 240,
        easing: 'cubic-bezier(0.32, 0.72, 0, 1)',
      });
    }
  }

  function release(event: React.PointerEvent) {
    if (!drag.current) {
      return;
    }
    const { dy, velocity } = drag.current;
    drag.current = undefined;
    finishDrag(dy, velocity, event.type === 'pointerup');
  }
  useLayoutEffect(() => {
    const d = ref.current!;
    const body = bodyRef.current!;
    d.showModal();
    const first = d.querySelector<HTMLElement>('[data-focus]');
    first?.focus({ preventScroll: true });
    const controller = new AbortController();
    const { signal } = controller;
    let touch:
      | {
          x: number;
          y: number;
          at: number;
          dy: number;
          velocity: number;
          active: boolean;
        }
      | undefined;
    function endTouch(cancel: boolean) {
      if (!touch) {
        return;
      }
      const { dy, velocity, active } = touch;
      touch = undefined;
      if (active) {
        finishDrag(dy, velocity, !cancel);
      }
    }
    body.addEventListener(
      'touchstart',
      (e) => {
        endTouch(true);
        const t = e.touches[0];
        const target =
          e.target instanceof Element
            ? e.target
            : (e.target as Node | null)?.parentElement;
        if (
          busyRef.current ||
          e.touches.length !== 1 ||
          body.scrollTop > 0 ||
          target?.closest('input, textarea, select')
        ) {
          return;
        }
        for (let el = target; el && el !== body; el = el.parentElement) {
          if (el.scrollTop > 0) {
            return;
          }
        }
        touch = {
          x: t.clientX,
          y: t.clientY,
          at: e.timeStamp,
          dy: 0,
          velocity: 0,
          active: false,
        };
      },
      { passive: true, signal },
    );
    body.addEventListener(
      'touchmove',
      (e) => {
        if (!touch) {
          return;
        }
        if (busyRef.current || e.touches.length !== 1) {
          endTouch(true);
          return;
        }
        const t = e.touches[0];
        const dy = t.clientY - touch.y;
        const dx = t.clientX - touch.x;
        if (!touch.active) {
          if (Math.hypot(dx, dy) < 8) {
            return;
          }
          if (dy <= 0 || Math.abs(dx) > dy || body.scrollTop > 0) {
            touch = undefined;
            return;
          }
          touch.active = true;
        }
        if (e.cancelable) {
          e.preventDefault();
        }
        trackDrag(touch, Math.max(0, dy), e.timeStamp);
      },
      { passive: false, signal },
    );
    body.addEventListener('touchend', () => endTouch(false), { signal });
    body.addEventListener('touchcancel', () => endTouch(true), { signal });
    return () => {
      controller.abort();
      d.close();
    };
  }, []);
  return (
    // oxlint-disable-next-line jsx-a11y/click-events-have-key-events -- Backdrop taps complement Escape (onCancel) and the Close button.
    <dialog
      id={id}
      className="sheet"
      ref={ref}
      aria-label={title || 'Actions'}
      onCancel={(e) => {
        e.preventDefault();
        if (!busy) {
          onClose();
        }
      }}
      onClick={(e) => {
        if (!busy && e.target === ref.current) {
          onClose();
        }
      }}
    >
      <div className="panel">
        <div
          className="sheetHead"
          onPointerDown={(e) => {
            if (
              busy ||
              !e.isPrimary ||
              e.button !== 0 ||
              (e.target as Element).closest('button')
            ) {
              return;
            }
            e.currentTarget.setPointerCapture(e.pointerId);
            drag.current = {
              top: e.clientY,
              at: e.timeStamp,
              dy: 0,
              velocity: 0,
            };
          }}
          onPointerMove={(e) => {
            if (drag.current && e.isPrimary) {
              if (busyRef.current) {
                const { dy, velocity } = drag.current;
                drag.current = undefined;
                finishDrag(dy, velocity, false);
                return;
              }
              const raw = e.clientY - drag.current.top;
              const dy = raw < 0 ? -Math.pow(-raw, 0.5) : raw;
              trackDrag(drag.current, dy, e.timeStamp);
            }
          }}
          onPointerUp={release}
          onPointerCancel={release}
        >
          <h2 id={id === 'sheet' ? 'sheetTitle' : id.replace('Sheet', 'Title')}>
            {title || 'More'}
          </h2>
          <button
            id={id === 'sheet' ? 'sheetNo' : undefined}
            className="icon close"
            aria-label="Close"
            disabled={busy}
            onClick={onClose}
          >
            <LuX />
          </button>
        </div>
        <div className="sheetBody" ref={bodyRef}>
          {description && <div className="explain">{description}</div>}
          {children}
        </div>
      </div>
    </dialog>
  );
}

function ActionSheet({
  choice,
  done,
}: {
  choice: Choice;
  done: (i: number) => void;
}) {
  const [filter, setFilter] = useState('');
  const matches = choice.options
    .map(([label, danger, note, Icon], i) => ({ label, danger, note, Icon, i }))
    .filter((o) =>
      `${o.label} ${o.note || ''}`
        .toLowerCase()
        .includes(filter.trim().toLowerCase()),
    );
  return (
    <Sheet
      id="sheet"
      title={choice.title}
      description={choice.text}
      onClose={() => done(-1)}
    >
      {choice.options.length > 7 && (
        <Search value={filter} set={setFilter} placeholder="Filter choices" />
      )}
      <div id="sheetBox" className="list">
        {matches.map(({ i, label, danger, note, Icon }) => (
          <button
            key={i}
            className={`row option${danger ? ' danger' : ''}`}
            onClick={() => done(i)}
          >
            {Icon ? <Icon /> : danger && <LuTriangleAlert />}
            <span className="fill">
              {label}
              {note && <small>{note}</small>}
            </span>
            <LuChevronRight className="chevron" />
          </button>
        ))}
        {!matches.length && <p className="empty">No matching choices</p>}
      </div>
    </Sheet>
  );
}

export function ActionsProvider({ children }: { children: ReactNode }) {
  const notify = useToast();
  const [choice, setChoice] = useState<Choice>();
  const current = useRef<Choice | undefined>(undefined);
  function done(i: number) {
    current.current?.resolve(i);
    current.current = undefined;
    setChoice(undefined);
  }
  useLayoutEffect(() => {
    const cancel = () => done(-1);
    return pages.subscribe(cancel);
  }, []);
  const actions = useMemo<Actions>(() => {
    const choose: Actions['choose'] = (title, text, options) =>
      new Promise((resolve) => {
        if (current.current) {
          resolve(-1);
          return;
        }
        current.current = { title, text, options, resolve };
        setChoice(current.current);
      });

    function toast(title: string) {
      haptic();
      notify({
        title: typeof title === 'string' ? title : 'Done',
        duration: 2700,
        intent: 'success',
      });
    }

    function fail(e: unknown) {
      notify({ title: message(e), duration: 5500, intent: 'error' });
    }
    return {
      choose,
      ask: async (t, d, a, b) => (await choose(t, d, [[a, b]])) === 0,
      toast,
      fail,
    };
  }, [notify]);
  return (
    <UI value={actions}>
      {children}
      {choice && <ActionSheet key={choice.title} choice={choice} done={done} />}
    </UI>
  );
}

export function Search({
  value,
  set,
  placeholder,
  focus,
}: {
  value: string;
  set: (s: string) => void;
  placeholder: string;
  focus?: boolean;
}) {
  return (
    <label className="search">
      <LuSearch />
      <input
        type="search"
        autoFocus={focus}
        placeholder={placeholder}
        value={value}
        onChange={(e) => set(e.target.value)}
        aria-label={placeholder}
        autoCapitalize="none"
        autoComplete="off"
      />
    </label>
  );
}

export function Failure({
  text,
  retry,
}: {
  text?: string;
  retry?: () => void;
}) {
  return text ? (
    <div role="alert" className="failure">
      <LuTriangleAlert />
      <span className="fill">{text}</span>
      {retry && (
        <button type="button" className="link" onClick={retry}>
          Retry
        </button>
      )}
    </div>
  ) : null;
}

// Goes to the end of a chat or a terminal, when you have scrolled up.
export function Latest({ onClick }: { onClick: () => void }) {
  return (
    <button
      className="latest"
      onClick={() => {
        haptic();
        onClick();
      }}
    >
      <LuArrowDown /> Latest
    </button>
  );
}
