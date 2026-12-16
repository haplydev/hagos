import { useToast } from '@devmoods/ui';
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
  LuChevronRight,
  LuHourglass,
  LuRefreshCw,
  LuX,
  LuSearch,
  LuTriangleAlert,
} from 'react-icons/lu';

import { message, useAction } from './api';
import { type Start, type Repeat, type Hub, type Loop } from './model';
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
  refresh: () => Promise<void>;
  start: (s: Start) => void;
  newLoop: (r: Repeat) => void;
  viewPrompt: (target: Loop | string) => void;
} | null>(null);
export const useHub = () => useContext(HubContext)!;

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
  const drag = useRef<{ top: number; at: number } | undefined>(undefined);
  function release(event: React.PointerEvent) {
    const d = ref.current!;
    if (!drag.current) {
      return;
    }
    const distance = event.clientY - drag.current.top;
    const speed = distance / Math.max(1, event.timeStamp - drag.current.at);
    drag.current = undefined;
    d.style.transform = '';
    if (
      event.type === 'pointerup' &&
      !busy &&
      (distance > 100 || (distance > 35 && speed > 0.45))
    ) {
      onClose();
    } else if (distance > 0 && !calm()) {
      d.animate(
        [{ transform: `translateY(${distance}px)` }, { transform: 'none' }],
        {
          duration: 220,
          easing: 'ease-out',
        },
      );
    }
  }
  useLayoutEffect(() => {
    const d = ref.current!;
    d.showModal();
    const first = d.querySelector<HTMLElement>('[data-focus]');
    first?.focus({ preventScroll: true });
    return () => d.close();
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
            drag.current = { top: e.clientY, at: e.timeStamp };
          }}
          onPointerMove={(e) => {
            if (drag.current && e.isPrimary) {
              ref.current!.style.transform = `translateY(${Math.max(0, e.clientY - drag.current.top)}px)`;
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
        <div className="sheetBody">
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
    window.addEventListener('hashchange', cancel);
    return () => window.removeEventListener('hashchange', cancel);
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
        <button className="link" onClick={retry}>
          Retry
        </button>
      )}
    </div>
  ) : null;
}
