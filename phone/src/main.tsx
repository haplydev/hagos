import '@devmoods/ui/global.css';
import '@devmoods/ui/styles.css';
import './style.css';
import './markdown.css';
import './diff.css';
import './wide.css';
import './eink.css';
import {
  createTheme,
  HapticsProvider,
  LocaleProvider,
  MobileNavigationStack,
  PullToRefresh,
  Skeleton,
  ThemeProvider,
  ToastProvider,
  useIsStandalone,
  useKeyboard,
  useMedia,
} from '@devmoods/ui';
import {
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from 'react';
import { flushSync } from 'react-dom';
import { createRoot } from 'react-dom/client';
import {
  LuBookOpen,
  LuCheck,
  LuChevronsUpDown,
  LuEllipsis,
  LuFileText,
  LuMonitor,
  LuMoon,
  LuPenLine,
  LuRefreshCw,
  LuSparkles,
  LuSun,
} from 'react-icons/lu';

import { Agents } from './agents';
import { api, einkPollMs, usePoll, type RequestError } from './api';
import { CleanSheet } from './clean';
import { Composer, Drafts, RepoSheet } from './composer';
import { DiffPage } from './diff';
import { ArchivePage, IssueList, Overview, Recent, useArchive } from './github';
import { keepAnswer, lastAnswer, readAnswer, type Answer } from './laststate';
import { LoopEditSheet } from './loopedit';
import { Jobs, LoopSheet, LoopPromptSheet, Queue, RunOnceSheet } from './loops';
import {
  ago,
  needsYou,
  store,
  type Hub,
  type Loop,
  type Once,
  type Repeat,
  type Start,
} from './model';
import { follow, pages, route, useNavigation } from './navigation';
import { NewStreamSheet } from './newstream';
import { Bell } from './notifications';
import { hasRetainedPhotos } from './photos';
import {
  bridge,
  haptic,
  hello,
  switchHub,
  useHubName,
  useRoom,
  useVisible,
  useViewport,
} from './platform';
import { Reader } from './reader';
import { Terminal } from './terminal';
import {
  ActionsProvider,
  Failure,
  HubContext,
  LeaveContext,
  RefreshButton,
  useUI,
  type Option,
} from './ui';
import { UsageSection, useUsage } from './usage';
import { HomePane, SideEdge, useShortcuts } from './wide';
import { WorkstreamPage } from './workstream';

// The filters on the dashboard. The CSS variables come from style.css,
// and eink.css sets its own.
const segmentedControl = {
  background: 'light-dark(#e7eaef, #20232b)',
  shadow: 'none',
  radius: '15px',
  inset: '3px',
  height: { s: '44px' },
  fontSize: { s: '13px' },
  fontWeight: 500,
  letterSpacing: '-0.01em',
  paddingInline: '7px',
  flex: 'auto',
  text: 'var(--dim)',
  checked: {
    background: 'light-dark(#fff, #3b404a)',
    text: 'var(--text)',
    fontWeight: 600,
    shadow:
      '0 1px 3px #16192b1f, 0 1px 1px #16192b0f, inset 0 0.5px 0 light-dark(#fff, #ffffff18)',
  },
  count: {
    background: 'transparent',
    fontSize: '12px',
    // As heavy as the label: style.css makes it 600 when chosen.
    fontWeight: 500,
    padding: '0',
    minWidth: '0',
  },
};
const base = {
  fonts: { base: '-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif' },
  borderRadius: { m: '14px', s: '10px' },
  segmentedControl,
  mobilePage: { background: 'var(--bg)' },
};
const light = createTheme({
  ...base,
  colors: {
    primary: '#305eb6',
    secondary: '#de9000',
    base: '#f4f5f7',
    surface: '#ffffff',
    primaryText: '#171a22',
    formsBackground: '#ffffff',
    formsBackgroundHover: '#ffffff',
    formsBackgroundFocus: '#ffffff',
    formsBorder: '#d9dde5',
    formsBorderHover: '#b8bfcc',
    formsText: '#171a22',
    // --signal and --blocked in style.css, for the Needs you filter.
    warning: '#ffb61e',
    warningText: '#995100',
    onWarning: '#201809',
  },
});
const dark = createTheme({
  ...base,
  colors: {
    primary: '#91bbff',
    secondary: '#ffb61e',
    base: '#101216',
    surface: '#1b1e24',
    primaryText: '#f5f6f9',
    formsBackground: '#22262e',
    formsBackgroundHover: '#272b33',
    formsBackgroundFocus: '#272b33',
    formsBorder: '#383d47',
    formsBorderHover: '#4d5565',
    formsText: '#f5f6f9',
    warning: '#ffb61e',
    warningText: '#ffbf4b',
    onWarning: '#201809',
  },
});
const ink = createTheme({
  ...base,
  colors: {
    primary: '#000000',
    secondary: '#000000',
    base: '#ffffff',
    surface: '#ffffff',
    formsText: '#000000',
    formsBorder: '#555555',
    formsBorderHover: '#000000',
    warning: '#000000',
    warningText: '#000000',
    onWarning: '#ffffff',
  },
  segmentedControl: {
    ...segmentedControl,
    background: '#ffffff',
    shadow: 'inset 0 0 0 1px var(--line)',
    checked: {
      ...segmentedControl.checked,
      background: '#000000',
      text: '#ffffff',
      shadow: 'none',
    },
  },
});
const themes = [
  { id: '', label: 'System', Icon: LuMonitor },
  { id: 'light', label: 'Light', Icon: LuSun },
  { id: 'dark', label: 'Dark', Icon: LuMoon },
  {
    id: 'eink',
    label: 'E Ink',
    Icon: LuBookOpen,
    note: 'High contrast, larger terminal text and fewer refreshes',
  },
];
type Theme = (typeof themes)[number];
function Root() {
  const [theme, setTheme] = useState(() => {
    const saved = store.get('theme');
    return themes.find((t) => t.id === saved) || themes[0];
  });
  const systemDark = useMedia('(prefers-color-scheme: dark)');
  const night = theme.id ? theme.id === 'dark' : systemDark;
  useLayoutEffect(() => {
    const root = document.documentElement;
    root.dataset.theme = theme.id;
    store.set('theme', theme.id);
    for (const meta of document.querySelectorAll<HTMLMetaElement>(
      'meta[name="theme-color"]',
    )) {
      meta.content =
        theme.id === 'eink' ? '#ffffff' : night ? '#101216' : '#f4f5f7';
    }
  }, [theme, night]);
  return (
    <LocaleProvider locale="en-GB">
      <ThemeProvider theme={theme.id === 'eink' ? ink : night ? dark : light}>
        <HapticsProvider haptic={haptic}>
          <ToastProvider>
            <ActionsProvider>
              <App theme={theme} setTheme={setTheme} />
            </ActionsProvider>
          </ToastProvider>
        </HapticsProvider>
      </ThemeProvider>
    </LocaleProvider>
  );
}

// The list says how old it is from here on.
const oldMs = 45000;

function failureText(error: RequestError, answer?: Answer) {
  const more = [
    bridge && error.offline && 'Is Tailscale on?',
    answer &&
      Date.now() - answer.at > oldMs &&
      `This is from ${ago(new Date(answer.at).toISOString())}.`,
  ].filter(Boolean);
  return more.length
    ? [error.message.replace(/[.\s]*$/, '.'), ...more].join(' ')
    : error.message;
}

function Conn({ error, old }: { error?: RequestError; old: boolean }) {
  return (
    <span
      id="conn"
      role="status"
      className={error ? 'show' : old ? 'show updating' : ''}
      title={error?.message}
    >
      {error
        ? error.offline
          ? 'Offline'
          : /forbidden|only /i.test(error.message)
            ? 'No access'
            : 'Error'
        : old
          ? 'Updating…'
          : ''}
    </span>
  );
}
const empty: Hub = {
  agents: [],
  jobs: [],
  queue: [],
  workstreams: [],
  loops: [],
  loopTemplates: [],
  drafts: [],
  todos: [],
  pages: [],
  repos: [],
  repoDirs: [],
  machines: [],
  choices: {},
  kinds: [],
  harness: '',
  gh: false,
};
function App({
  theme,
  setTheme,
}: {
  theme: Theme;
  setTheme: (theme: Theme) => void;
}) {
  const eink = theme.id === 'eink';
  const visible = useVisible();
  const hub = useHubName();
  const keyboard = useKeyboard();
  useViewport();
  const { wide, roomy, side: sideChosen, chooseSide } = useRoom();
  const side = useRef<HTMLElement>(null);
  // Only the iOS app and a Home Screen app lack a native back gesture.
  const swipeBack = useIsStandalone() || !!bridge;
  // Let the app uncover the page as soon as the dashboard has mounted.
  useLayoutEffect(() => {
    void hello();
  }, []);
  const { choose, fail } = useUI();
  const { path, routes, merged, repeat, animate } = useNavigation();
  const home = routes.length === 0;
  const [composing, setComposing] = useState(false);
  const [composerKey, setComposerKey] = useState(0);
  const [newRepo, setNewRepo] = useState(false);
  const [newStream, setNewStream] = useState(false);
  const [start, setStart] = useState<Start>();
  const [loop, setLoop] = useState<Repeat>();
  const [prompt, setPrompt] = useState<Loop | string>();
  const [edit, setEdit] = useState<Loop | string>();
  const [once, setOnce] = useState<Once>();
  const [cleaning, setCleaning] = useState(false);
  const [saved] = useState(lastAnswer);
  const state = usePoll<Answer>(
    visible,
    readAnswer,
    eink
      ? einkPollMs
      : (a, err) =>
          err
            ? 5000
            : a?.state.old
              ? 1000
              : a?.state.jobs.some((j) =>
                    ['running', 'waiting'].includes(j.status),
                  )
                ? 1500
                : 4000,
    saved,
  );
  const answer = state.data;
  const data = answer?.state || empty;
  // The hub answered, so the list is not only the one from last time.
  const fresh = !!answer && answer !== saved;
  // What is not in the list is not there.
  const complete = fresh && !answer.state.old;
  const old = !!answer && Date.now() - answer.at > oldMs;
  const keep = useEffectEvent(() => {
    if (answer && fresh) {
      keepAnswer(answer);
    }
  });
  // Not on every poll: it is about 100 kB. The phone can end the app any time
  // after it is hidden, so keep the newest then.
  useEffect(() => keep(), [fresh, visible]);
  const archive = useArchive(visible);
  const usage = useUsage(visible, eink);
  const waiting =
    data.agents.filter(needsYou).length +
    data.workstreams.filter((w) => w.go).length +
    data.todos.length;
  useEffect(() => {
    document.title = waiting ? `(${waiting}) Hagos` : 'Hagos';
  }, [waiting]);
  useEffect(() => {
    setComposing(false);
    setNewRepo(false);
    setNewStream(false);
    setStart(undefined);
    setLoop(undefined);
    setPrompt(undefined);
    setEdit(undefined);
    setOnce(undefined);
    setCleaning(false);
  }, [path]);
  useEffect(() => {
    if (repeat) {
      pages.open('', { replace: true });
      void api<Repeat>(`api/loops/repeat/${encodeURIComponent(repeat)}`).then(
        (r) => {
          if (!location.hash) {
            setLoop(r);
          }
        },
        fail,
      );
    }
  }, [repeat, fail]);
  // Only refresh on entering the archive. Loading another page changes the list too.
  const openArchive = useEffectEvent(() => {
    if (archive.list.length) {
      void archive.refresh();
    }
  });
  useEffect(() => {
    if (merged) {
      openArchive();
    }
  }, [merged]);
  const got = !!answer;
  const hasDraft = Boolean(
    store.get('task').trim() || hasRetainedPhotos('task'),
  );
  // On a wide screen the task box is in the page beside the list.
  function compose() {
    if (!wide) {
      flushSync(() => setComposing(true));
      return;
    }
    flushSync(() => pages.open('', { reset: true }));
    document.getElementById('task')?.focus();
  }

  // The window got wider with the sheet open. Its text is in the page now, so
  // do not open the sheet again when the window gets narrow.
  if (wide && composing) {
    setComposing(false);
  }

  useShortcuts(wide, side, compose);

  // With room for both, an agent's PR or diff opens beside it, in the same
  // view. Both can be over the agent, when the window was narrow before.
  const last = routes.at(-1);
  const underAt = routes
    .map((page) => page.pane !== last?.pane || !page.of)
    .lastIndexOf(true);
  const under = routes[underAt];
  const besideAgent = roomy && !!last?.of && under?.pane === last.pane;

  const openPane = wide ? last?.pane : undefined;
  const openStream = wide ? last?.workstream : undefined;
  // Also after a reload, or from an issue: show where the open agent is.
  useEffect(() => {
    if (openPane && got) {
      side.current
        ?.querySelector('.agent[aria-current]')
        ?.scrollIntoView({ block: 'nearest' });
    }
  }, [openPane, got]);

  function openDraft() {
    flushSync(() => setComposerKey((n) => n + 1));
    compose();
  }

  function click(event: React.MouseEvent) {
    if (!wide) {
      follow(event, false);
      return;
    }
    const to = flushSync(() => follow(event, true, besideAgent));
    const { pane, of } = route(to ?? '');
    // Type a reply at once. By touch this would open the keyboard over the
    // page you came to read. Enter is a click with detail 0: an iPad with a
    // keyboard is still a touch screen.
    const byKey = event.detail === 0;
    if (pane && !of && (byKey || !matchMedia('(pointer: coarse)').matches)) {
      document.getElementById('msg')?.focus();
    }
  }

  async function refresh() {
    await Promise.all([state.refresh(), archive.refresh(), usage.refresh()]);
  }

  async function pickTheme() {
    const i = await choose(
      'Theme',
      '',
      themes.map<Option>((t) => [
        t.label,
        false,
        t.note,
        t === theme ? LuCheck : t.Icon,
      ]),
    );
    if (i >= 0) {
      setTheme(themes[i]);
    }
  }

  async function more() {
    const plugins = data.pages.filter((p) => {
      try {
        const url = new URL(p.href, location.href);
        return (
          url.origin === location.origin &&
          /^\/(api\/plugins|p)\/[^/]+\//.test(url.pathname)
        );
      } catch {
        return false;
      }
    });
    const items: [Option, () => void][] = [
      ...plugins.map<[Option, () => void]>((p) => [
        [p.title, false, `${p.plugin} plugin`, LuFileText],
        () => {
          location.href = p.href;
        },
      ]),
      [
        ['Clean up', false, 'Remove worktrees that are done', LuSparkles],
        () => setCleaning(true),
      ],
      [
        ['Reload the app', false, "Loads this hub's page again", LuRefreshCw],
        () => location.reload(),
      ],
      [['Theme', false, theme.label, theme.Icon], () => void pickTheme()],
    ];

    const i = await choose(
      'More',
      `Hagos Web ${document.documentElement.dataset.version}`,
      items.map(([option]) => option),
    );
    if (i >= 0) {
      items[i][1]();
    }
  }
  const dashboard = (
    <div id="home">
      <header>
        <div className="brand">
          <img alt="" src="icon-180.png" />
          Hagos
        </div>
        {!hub && <Conn error={state.error} old={old} />}
        <Bell />
        {eink && !hub && (
          <RefreshButton label="Refresh dashboard" refresh={refresh} />
        )}
        <button
          id="theme"
          className="icon"
          aria-label={`Theme: ${theme.label}`}
          onClick={pickTheme}
        >
          <theme.Icon />
        </button>
        <button className="icon" aria-label="More" onClick={more}>
          <LuEllipsis />
        </button>
        {wide && got && (
          <button
            className={`newWork${hasDraft && !home ? ' hasDraft' : ''}`}
            title="New work (N)"
            aria-current={home ? 'page' : undefined}
            onClick={compose}
          >
            <LuPenLine />
            New work
          </button>
        )}
      </header>
      <PullToRefresh as="main" disabled={!home && !wide} onRefresh={refresh}>
        <div className="wrap">
          {state.error && (
            <Failure text={failureText(state.error, answer)} retry={refresh} />
          )}
          {!got ? (
            !state.error && (
              <div className="loading">
                <Skeleton width="40%" height={30} />
                <Skeleton height={230} />
              </div>
            )
          ) : (
            <>
              {!wide && <Drafts open={compose} />}
              <Jobs />
              <Queue />
              <Agents />
              {!wide && (
                <>
                  <UsageSection usage={usage.data} />
                  <Recent archive={archive} />
                </>
              )}
            </>
          )}
        </div>
      </PullToRefresh>
      <nav id="dock" hidden={!hub} aria-label="Hub">
        {hub && <Conn error={state.error} old={old} />}
        <button
          id="hubs"
          hidden={!hub}
          aria-label={`Switch hub, now ${hub}`}
          onClick={switchHub}
        >
          <span id="hubName">{hub}</span>
          <LuChevronsUpDown />
        </button>
        {eink && hub && (
          <RefreshButton label="Refresh dashboard" refresh={refresh} />
        )}
        <button id="dockMore" className="icon" aria-label="More" onClick={more}>
          <LuEllipsis />
        </button>
      </nav>
      {got && !wide && (
        <button
          className={`composeShortcut${hasDraft ? ' hasDraft' : ''}`}
          aria-label="New work"
          onClick={compose}
        >
          <LuPenLine />
        </button>
      )}
    </div>
  );
  // Before the first answer, a failure shows in the list.
  const homePane = (got || !state.error) && (
    <HomePane
      ready={got}
      composerKey={composerKey}
      onDraft={openDraft}
      onNewRepo={() => setNewRepo(true)}
      onNewStream={() => setNewStream(true)}
      usage={usage.data}
      archive={archive}
    />
  );
  const views = [{ key: 'home', content: wide ? homePane : dashboard }];

  // The pages about an agent, over it or beside it.
  function about(pane: string, of: string) {
    const agent = data.agents.find((a) => a.pane === pane);
    return of === 'diff' ? (
      <DiffPage
        key={`diff:${pane}`}
        pane={pane}
        agent={agent}
        complete={complete && !state.error}
      />
    ) : (
      <Reader key={`pr:${pane}`} pane={pane} />
    );
  }

  for (const page of besideAgent ? routes.slice(0, underAt + 1) : routes) {
    const { key, pane, repo, of, workstream } = page;
    const beside = besideAgent && page === under;
    const active = page === last || beside;
    let content: ReactNode;
    if (repo === '') {
      content = <Overview agents={data.agents} active={active} />;
    } else if (repo) {
      content = (
        <IssueList
          active={active}
          repo={repo}
          agents={data.agents}
          jobs={data.jobs}
          start={setStart}
        />
      );
    } else if (workstream) {
      content = (
        <WorkstreamPage
          key={workstream}
          name={workstream}
          active={active}
          complete={complete}
        />
      );
    } else if (page.merged) {
      content = <ArchivePage archive={archive} />;
    } else if (pane && of) {
      content = about(pane, of);
    } else if (pane) {
      const agent = data.agents.find((a) => a.pane === pane);
      content = (
        <>
          <Terminal
            pane={pane}
            agent={agent}
            under={!active}
            complete={complete && !state.error}
          />
          {beside && (
            <div className="beside">
              <LeaveContext value="close">
                {about(pane, last!.of!)}
              </LeaveContext>
            </div>
          )}
        </>
      );
    }
    views.push({
      key,
      content: (
        <LeaveContext value={wide && page.first ? 'none' : 'back'}>
          {content}
        </LeaveContext>
      ),
    });
  }
  return (
    <HubContext
      value={{
        state: data,
        refresh: state.refresh,
        start: setStart,
        newLoop: setLoop,
        viewPrompt: setPrompt,
        editLoop: setEdit,
        runOnce: setOnce,
        eink,
        wide,
        pane: openPane,
        workstream: openStream,
      }}
    >
      <div role="presentation" className="split" onClick={click}>
        {wide && (
          <aside className="side" aria-label="Agents" ref={side}>
            {dashboard}
          </aside>
        )}
        {wide && <SideEdge chosen={sideChosen} choose={chooseSide} />}
        <MobileNavigationStack
          className="navigation"
          views={views}
          onBack={pages.back}
          // A browser animates its own Back gesture.
          animate={swipeBack && animate}
          // A swipe would take the agent away with its PR or diff. They have
          // Close.
          swipeBack={swipeBack && !keyboard.open && !besideAgent}
          swipeArea="screen"
          avoidKeyboard
        />
        {composing && (
          <Composer
            close={() => setComposing(false)}
            onNewRepo={() => setNewRepo(true)}
            onNewStream={() => setNewStream(true)}
          />
        )}
        {newRepo && <RepoSheet close={() => setNewRepo(false)} />}
        {newStream && <NewStreamSheet close={() => setNewStream(false)} />}
        {start && (
          <Composer
            key={`start:${start.followUp?.url || start.repo}`}
            start={start}
            close={() => setStart(undefined)}
          />
        )}
        {loop && <LoopSheet repeat={loop} close={() => setLoop(undefined)} />}
        {prompt && (
          <LoopPromptSheet target={prompt} close={() => setPrompt(undefined)} />
        )}
        {edit && (
          <LoopEditSheet
            key={typeof edit === 'string' ? `template:${edit}` : edit.key}
            target={edit}
            close={() => setEdit(undefined)}
          />
        )}
        {once && (
          <RunOnceSheet
            key={`${once.repo}/${once.name}`}
            once={once}
            close={() => setOnce(undefined)}
          />
        )}
        {cleaning && <CleanSheet close={() => setCleaning(false)} />}
      </div>
    </HubContext>
  );
}

createRoot(document.getElementById('root')!).render(<Root />);
