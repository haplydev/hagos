import {
  ActionSheetProvider,
  Badge,
  type BadgeProps,
  Modal,
  ScrollToEndButton,
  SearchInput,
  useActionSheet,
  useHaptic,
  useHotkeys,
  useToast,
  type ActionSheetAction,
  type ActionSheetOptions,
} from '@devmoods/ui';
import {
  createContext,
  useContext,
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ComponentProps,
  type ReactNode,
  type Ref,
} from 'react';
import {
  LuHourglass,
  LuRefreshCw,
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
import { calm } from './platform';

export type Action = ActionSheetAction;
type Choose = ReturnType<typeof useActionSheet>;

interface Actions {
  // The id of the action you tap, or null.
  choose: Choose;
  // missed is for a question that comes after a request: it says what did not
  // happen when a list is open and the question can not show.
  ask: (
    title: string,
    text: string,
    action: string,
    danger?: boolean,
    missed?: string,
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
    scrollToTopBehavior: eink ? 'instant' : 'smooth',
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

// Whether the sheet in a SheetSlot is open, or on its way out.
const SheetOpen = createContext(true);
export const useSheetOpen = () => useContext(SheetOpen);

// The sheet of the library slides for 500 ms.
const slideMs = 600;

// The place of a sheet that shows while there is a value. When the value goes,
// the sheet stays with the last one until it has slid away. Each time it opens
// it starts from new, also when the last one is still on its way out.
export function SheetSlot<T>({
  value,
  children,
}: {
  value: T | false | undefined;
  children: (value: T) => ReactNode;
}) {
  const [shown, setShown] = useState<{
    value: T;
    key: number;
    open: boolean;
  }>();

  if (value === undefined || value === false) {
    if (shown?.open) {
      setShown({ ...shown, open: false });
    }
  } else if (!shown?.open || shown.value !== value) {
    setShown({ value, key: (shown?.key ?? 0) + 1, open: true });
  }

  const leaving = shown?.open === false;
  useEffect(() => {
    if (!leaving) {
      return;
    }
    const timer = setTimeout(() => setShown(undefined), calm() ? 0 : slideMs);
    return () => clearTimeout(timer);
  }, [leaving]);

  return (
    shown && (
      <SheetOpen key={shown.key} value={shown.open}>
        {children(shown.value)}
      </SheetOpen>
    )
  );
}

// A sheet at the bottom, or a dialog in the middle of a wide window. It opens
// and closes with its SheetSlot. data-focus is on the field to start in.
export function Sheet({
  id,
  title,
  children,
  onClose,
  busy = false,
  description,
  sizes,
}: {
  id: string;
  title: string;
  children: ReactNode;
  onClose: () => void;
  busy?: boolean;
  description?: ReactNode;
  sizes?: ComponentProps<typeof Modal>['sizes'];
}) {
  const { wide } = useHub();
  const isOpen = useSheetOpen();
  const ref = useRef<HTMLDivElement>(null);
  const first = useMemo(
    () => ({
      get current() {
        return ref.current?.querySelector<HTMLElement>('[data-focus]') ?? null;
      },
    }),
    [],
  );

  return (
    <Modal
      id={id}
      className="sheet"
      ref={ref}
      title={title}
      description={description && <div className="about">{description}</div>}
      sheet={!wide}
      sizes={sizes}
      isOpen={isOpen}
      onDismiss={onClose}
      dismissDisabled={busy}
      initialFocusRef={first}
      // A second tap on its button must do nothing while it slides away.
      inert={!isOpen}
    >
      {children}
    </Modal>
  );
}

function Choices({ ref }: { ref: Ref<Choose> }) {
  const choose = useActionSheet();
  useImperativeHandle(ref, () => choose, [choose]);
  return null;
}

export function ActionsProvider({ children }: { children: ReactNode }) {
  const notify = useToast();
  const haptic = useHaptic();
  const sheet = useRef<Choose>(null);
  const choosing = useRef(false);
  // An open choice closes when the page changes. The library has no call for
  // that, but a provider that goes answers null.
  const [page, setPage] = useState(0);
  useLayoutEffect(() => pages.subscribe(() => setPage((n) => n + 1)), []);

  const actions = useMemo<Actions>(() => {
    async function choose<Id extends string>({
      message: text,
      missed,
      ...options
    }: ActionSheetOptions<Id> & { missed?: string }) {
      // Some questions come after a request, just as you tap in another one.
      // The library would swap them, so the new one gets a no here.
      if (choosing.current) {
        if (missed) {
          fail(missed);
        }
        return null;
      }
      choosing.current = true;

      const answer = sheet.current!({
        searchable: options.actions.length > 7,
        ...options,
        message: text && <div className="about">{text}</div>,
        actions: options.actions.map((a) => ({
          icon: a.intent === 'danger' && <LuTriangleAlert />,
          ...a,
        })),
      });
      return answer.finally(() => {
        choosing.current = false;
      });
    }

    async function ask(
      title: string,
      text: string,
      action: string,
      danger?: boolean,
      missed?: string,
    ) {
      const id = await choose({
        title,
        message: text,
        missed,
        actions: [
          { id: 'yes', label: action, intent: danger ? 'danger' : 'none' },
        ],
      });
      return id === 'yes';
    }

    function toast(title: string) {
      haptic('success');
      notify({
        title: typeof title === 'string' ? title : 'Done',
        duration: 2700,
        intent: 'success',
      });
    }

    function fail(e: unknown) {
      haptic('error');
      notify({ title: message(e), duration: 5500, intent: 'error' });
    }
    return { choose, ask, toast, fail };
  }, [notify, haptic]);

  return (
    <UI value={actions}>
      {children}
      <ActionSheetProvider key={page}>
        <Choices ref={sheet} />
      </ActionSheetProvider>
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
    <SearchInput
      className="search"
      startAdornment={<LuSearch />}
      autoFocus={focus}
      placeholder={placeholder}
      value={value}
      onChange={(e) => set(e.currentTarget.value)}
      aria-label={placeholder}
      autoCapitalize="none"
      autoComplete="off"
    />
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

// A small tag. className can be a state with a colour (style.css), like merged.
export function Tag({
  className = '',
  ...props
}: Omit<BadgeProps, 'variant'> & ComponentProps<'span'>) {
  return <Badge {...props} variant="tinted" className={`tag ${className}`} />;
}

// Goes to the end of a chat or a terminal, when you have scrolled up.
export function Latest({
  atEnd,
  onClick,
}: {
  atEnd: boolean;
  onClick: () => void;
}) {
  const haptic = useHaptic();
  return (
    <ScrollToEndButton
      className="latest"
      isVisible={!atEnd}
      onClick={() => {
        haptic('impact');
        onClick();
      }}
    />
  );
}
