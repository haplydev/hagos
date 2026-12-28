import {
  isDeepEqual,
  MobilePage,
  Segment,
  SegmentedControl,
  useHaptic,
  useStickToEnd,
} from '@devmoods/ui';
import {
  memo,
  useCallback,
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useRef,
  useState,
  type CSSProperties,
  type Ref,
  type RefObject,
} from 'react';
import { type IconType } from 'react-icons';
import {
  LuArrowUp,
  LuEllipsis,
  LuFileDiff,
  LuGitPullRequest,
  LuMessagesSquare,
  LuRocket,
  LuTerminal,
  LuTrash2,
  LuKeyboard,
  LuGitMerge,
  LuGitBranch,
  LuShare2,
  LuSquare,
} from 'react-icons/lu';

import { Kind, PRTag, Review, Status } from './agents';
import {
  api,
  einkPollMs,
  message,
  RequestError,
  useAction,
  usePoll,
} from './api';
import { AppLink, useApp, type App } from './app';
import { ChatView, type Chat } from './chat';
import keys from './keys.json';
import { useGone } from './laststate';
import {
  agentLink,
  agentPath,
  diffLink,
  store,
  uploadName,
  webURL,
  type Agent,
} from './model';
import { pages, route } from './navigation';
import {
  canPutBack,
  forget,
  isFailed,
  isSending,
  send,
  sendingTo,
  settle,
  useOutbox,
  type Sent,
} from './outbox';
import { tooManyPhotos, usePhotos, useTextarea } from './photos';
import { useVisible } from './platform';
import { Zoom, type Picture } from './reader';
import {
  Failure,
  Latest,
  RefreshButton,
  useHub,
  usePage,
  useUI,
  type Action,
} from './ui';

interface Run {
  t: string;
  link?: boolean;
  fg?: string;
  bg?: string;
  b?: boolean;
  dim?: boolean;
  i?: boolean;
  u?: boolean;
  s?: boolean;
}
interface Line {
  bar?: string;
  hang?: number;
  runs?: Run[];
  shots?: string[];
}
interface Screen {
  lines: Line[];
  status?: string;
  // Names the finished reply on a done agent's screen.
  reply?: string;
}
const screens = new Map<string, Screen>();
const chats = new Map<string, Chat>();
// Replies the hub has been told were shown, by pane and reply. Auto gc on
// the hub counts them as seen, as Herdr does when you look at the desk.
const shown = new Set<string>();
function color(c?: string) {
  if (c === 'screen' || c === 'screen-text') {
    return `var(--${c})`;
  }
  return typeof c === 'string' && /^#[0-9a-f]{6}$/i.test(c) ? c : undefined;
}

function run(r: Run, i: number, eink: boolean) {
  if (!r || typeof r !== 'object') {
    return null;
  }
  const t = String(r.t ?? '');
  const text =
    r.link && webURL(t) ? (
      <a key={i} href={t} target="_blank" rel="noopener noreferrer">
        {t}
      </a>
    ) : (
      t
    );
  if (!(r.fg || r.bg || r.b || r.i || r.u || r.s || r.dim)) {
    return text;
  }
  // ANSI palettes assume a dark screen. Keep selection and inverse
  // highlights visible on paper without letting them obscure the text.
  const bg = color(r.bg);
  return (
    <span
      key={i}
      style={{
        color: eink ? undefined : color(r.fg),
        backgroundColor: eink && bg ? 'var(--soft)' : bg,
        fontWeight: r.b ? 600 : undefined,
        fontStyle: r.i ? 'italic' : undefined,
        opacity: !eink && r.dim ? 0.6 : undefined,
        textDecoration: [r.u && 'underline', r.s && 'line-through']
          .filter(Boolean)
          .join(' '),
      }}
    >
      {text}
    </span>
  );
}

// Even cached lines are untrusted. React escapes text, and the only
// styles or paths a remote can supply are the ones checked here.
const Lines = memo(function Lines({
  lines,
  pane,
  eink,
  zoom,
}: {
  lines: Line[];
  pane: string;
  eink: boolean;
  zoom: (picture: Picture) => void;
}) {
  return (
    <>
      {lines.map((l, i) => {
        if (!l || typeof l !== 'object') {
          return null;
        }
        const bar = color(l.bar);
        const indent =
          Number.isInteger(l.hang) && l.hang! > 0 ? Math.min(l.hang!, 16) : 0;
        const shots = Array.isArray(l.shots)
          ? l.shots.filter((n) => typeof n === 'string' && uploadName.test(n))
          : [];
        return (
          <div
            // oxlint-disable-next-line react/no-array-index-key -- Each row is a fixed screen position, even when the text changes.
            key={i}
            className={bar ? 'bar' : undefined}
            style={
              {
                backgroundColor: eink ? undefined : bar,
                '--indent': `${indent}ch`,
              } as CSSProperties
            }
          >
            {Array.isArray(l.runs) &&
              l.runs.map((r, column) => run(r, column, eink))}
            {shots.length > 0 && (
              <div className="shots">
                {shots.map((name) => {
                  const src = `${agentPath(pane)}/upload/${encodeURIComponent(name)}`;
                  return (
                    <button
                      key={name}
                      aria-label={`View ${name}`}
                      onClick={() => zoom({ src, alt: name })}
                    >
                      <img alt={name} loading="lazy" src={src} />
                    </button>
                  );
                })}
              </div>
            )}
          </div>
        );
      })}
    </>
  );
});

// What GET screen and GET messages both answer.
interface View {
  status?: string;
  reply?: string;
}

// Polls one of the agent's views while it shows, and keeps the last
// answers for a few agents, so a view opened again shows at once.
function useAgentPoll<T extends View>(
  cache: Map<string, T>,
  pane: string,
  path: string,
  active: boolean,
  clean: (data: T, prev?: T) => void,
) {
  const { eink } = useHub();
  // The last answer this view loaded itself, not one from the cache.
  const fresh = useRef<T>(undefined);
  const poll = usePoll(
    active,
    async (signal) => {
      const data = await api<T>(
        `${agentPath(pane)}/${path}`,
        undefined,
        10000,
        signal,
      );
      if (!data || typeof data !== 'object') {
        throw new RequestError('Invalid response from your Mac');
      }
      clean(data, cache.get(pane));
      if (!signal.aborted) {
        fresh.current = data;
        cache.delete(pane);
        cache.set(pane, data);
        if (cache.size > 12) {
          cache.delete(cache.keys().next().value!);
        }
      }
      return data;
    },
    eink ? einkPollMs : 2500,
    cache.get(pane),
  );
  return { ...poll, fresh };
}

// A done agent's reply counts as seen once a fresh load of it is on
// screen in this view: not from the cache, not after a failed load, and
// not under another page, in the background or in the other tab. The hub
// refuses a reply that is no longer the agent's last.
function useSeen(
  pane: string,
  poll: {
    data?: View;
    error?: RequestError;
    fresh: RefObject<View | undefined>;
  },
  active: boolean,
) {
  const { data: d, error, fresh } = poll;
  useEffect(() => {
    if (!active || error || !d || d !== fresh.current) {
      return;
    }
    if (d.status !== 'done' || typeof d.reply !== 'string' || !d.reply) {
      return;
    }
    const key = `${pane}\n${d.reply}`;
    if (shown.has(key)) {
      return;
    }
    shown.add(key);
    if (shown.size > 100) {
      shown.delete(shown.values().next().value!);
    }
    api(`${agentPath(pane)}/seen`, { reply: d.reply }).catch(
      (e: RequestError) => {
        // Try again with the next load, unless the hub said no for good.
        if (![400, 404, 405, 409].includes(e.status ?? 0)) {
          shown.delete(key);
        }
      },
    );
  }, [d, error, fresh, active, pane]);
}

// The messages of an agent, while active. under: another page covers them, so
// a reply in them does not count as seen.
export function useChat(pane: string, active: boolean, under: boolean) {
  const chat = useAgentPoll(chats, pane, 'messages', active, (data, prev) => {
    if (!Array.isArray(data.messages)) {
      data.messages = [];
    }
    if (prev && isDeepEqual(prev.messages, data.messages)) {
      data.messages = prev.messages;
    }
    settle(pane, data);
  });
  useSeen(pane, chat, active && !under);

  // The hub and its machines answer 404 "that agent is gone" for an agent
  // that stopped. A machine with an older Hagos has no GET messages, and
  // answers 404 or 405 with other words: Chat says so, the agent goes on.
  const { error } = chat;
  const missing =
    error &&
    [404, 405].includes(error.status ?? 0) &&
    !error.message.includes('agent is gone')
      ? error.message
      : undefined;
  return { ...chat, missing };
}

type Mode = 'chat' | 'terminal';
// The tab you chose last, for every agent.
const modeKey = 'agentMode';

// The agent whose page opens with Terminal the next time, whatever tab you
// chose last.
let terminalFor = '';
export function openTerminal(pane: string) {
  terminalFor = pane;
  pages.open(agentLink(pane));
}

export function Terminal({
  pane,
  agent,
  complete,
  under,
}: {
  pane: string;
  agent?: Agent;
  // The state is new, so an agent that is not in it has stopped.
  complete: boolean;
  under: boolean;
}) {
  const { eink, refresh } = useHub();
  const [mode, setMode] = useState<Mode>(() =>
    store.get(modeKey) === 'chat' && terminalFor !== pane ? 'chat' : 'terminal',
  );
  useEffect(() => {
    terminalFor = '';
  }, []);
  const haptic = useHaptic();
  const [zoom, setZoom] = useState<Picture>();
  // The terminal or the chat, whichever shows.
  const output = useRef<HTMLPreElement & HTMLDivElement>(null);
  const { atEnd, scrollToEnd } = useStickToEnd(output, {
    behavior: eink ? 'instant' : 'smooth',
  });
  const gone = useGone(!!agent, complete);
  const active = useVisible() && !gone;

  const screen = useAgentPoll(
    screens,
    pane,
    'screen',
    active && mode === 'terminal',
    (data, prev) => {
      if (!Array.isArray(data.lines)) {
        data.lines = [];
      }
      if (prev && isDeepEqual(prev.lines, data.lines)) {
        data.lines = prev.lines;
      }
    },
  );
  useSeen(pane, screen, active && !under && mode === 'terminal');
  const chat = useChat(pane, active && mode === 'chat', under);
  const outbox = useOutbox(pane, agent?.name);
  const unsent = outbox.filter(isFailed).length;
  const reply = useRef<Writer>(null);
  const edit = useCallback((e: Sent) => reply.current?.putBack(e), []);
  const app = useApp(pane, agent, active && !under);

  const view = mode === 'chat' ? chat : screen;
  const noChat = mode === 'chat' && chat.missing !== undefined;
  const stopped = gone || (view.error?.status === 404 && !noChat);
  const status = view.data?.status || agent?.status || 'unknown';
  const lines = screen.data?.lines;

  // keep: the tab you chose. The notes in Chat open Terminal only for now.
  function show(m: Mode, keep: boolean) {
    setMode(m);
    if (keep) {
      store.set(modeKey, m);
    }
  }
  return (
    <MobilePage
      {...usePage()}
      id="agentView"
      scroll="content"
      title={agent?.name || 'Terminal'}
      subtitle={
        <div className="sub">
          {stopped ? (
            'This agent has stopped.'
          ) : !agent ? (
            'Loading…'
          ) : (
            <>
              <Status status={status} />
              <PRTag number={agent.prNumber} status={agent.prStatus} />
              <Review agent={agent} />
              <Kind kind={agent.kind} />
              <span className="truncate">
                {[agent.repo, agent.branch, agent.machine]
                  .filter(Boolean)
                  .join(' · ')}
              </span>
            </>
          )}
        </div>
      }
      end={
        <div id="aLink">
          {eink && !gone && (
            <RefreshButton
              label={mode === 'chat' ? 'Refresh messages' : 'Refresh terminal'}
              refresh={async () => {
                await Promise.all([view.refresh(), refresh()]);
              }}
            />
          )}
          {agent && !gone && (
            <a
              className="link"
              href={diffLink(pane)}
              aria-label="Show the diff"
            >
              <LuFileDiff />
              Diff
            </a>
          )}
          {agent?.pr && (
            <a
              className="link"
              href={`${agentLink(pane)}/pr`}
              aria-label="Show the PR"
            >
              <LuGitPullRequest />
              PR
            </a>
          )}
          {!gone && <AppLink app={app} />}
        </div>
      }
      toolbar={
        <Reply
          ref={reply}
          pane={pane}
          agent={agent}
          app={app}
          stopped={stopped}
          status={status}
          bubbles={mode === 'chat'}
          refresh={refresh}
          wrote={scrollToEnd}
          sent={(kind) => void view.refresh(kind === 'prompt' ? 500 : 350)}
        />
      }
    >
      {!gone && <Failure text={app.error} retry={app.retry} />}
      <div className="modes">
        <SegmentedControl
          aria-label="Show"
          size="s"
          fullWidth
          value={mode}
          onChange={(m) => {
            show(m as Mode, true);
            haptic('selection');
          }}
        >
          <Segment value="chat" className="chatMode">
            <span className="mode">
              <LuMessagesSquare />
              Chat
            </span>
          </Segment>
          <Segment value="terminal" className="terminalMode">
            <span className="mode">
              <LuTerminal />
              Terminal
            </span>
          </Segment>
        </SegmentedControl>
      </div>
      {mode === 'chat' ? (
        <ChatView
          pane={pane}
          chat={chat.data}
          outbox={outbox}
          missing={chat.missing}
          machine={agent?.machine}
          loading={!stopped}
          status={status}
          view={output}
          atEnd={atEnd}
          scrollToEnd={scrollToEnd}
          zoom={setZoom}
          terminal={() => show('terminal', false)}
          edit={edit}
        />
      ) : (
        <div className="terminal">
          <pre
            id="screen"
            ref={output}
            // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex -- Keyboard users need to focus the scrollable terminal.
            tabIndex={0}
            aria-label="Terminal output"
          >
            {lines?.length ? (
              <Lines lines={lines} pane={pane} eink={eink} zoom={setZoom} />
            ) : (
              <span className="placeholder">
                {!lines && !stopped ? 'Loading…' : 'Nothing on screen yet.'}
              </span>
            )}
          </pre>
          {!atEnd && <Latest onClick={scrollToEnd} />}
        </div>
      )}
      {mode === 'terminal' && unsent > 0 && (
        <button className="pollNote" onClick={() => show('chat', false)}>
          {unsent === 1
            ? '1 message may not have come through.'
            : `${unsent} messages may not have come through.`}{' '}
          <b>Show in Chat</b>
        </button>
      )}
      {view.error && !stopped && !noChat && (
        <button id="note" className="pollNote" onClick={() => view.refresh()}>
          {view.error.message} · Retrying
        </button>
      )}
      <Zoom picture={zoom} close={() => setZoom(undefined)} />
    </MobilePage>
  );
}

const prompts: {
  label: string;
  text: string;
  icon: IconType;
  warning?: string;
}[] = [
  { label: 'Rebase on main', text: 'rebase on main', icon: LuGitBranch },
  // Not where the app has its own button (AppLink).
  {
    label: 'Share',
    text: 'start the dev server and share it',
    icon: LuShare2,
  },
  {
    label: 'Merge to main',
    text: 'merge to main',
    icon: LuGitMerge,
    warning:
      'This merges the branch into main on your Mac without a pull request or review.',
  },
];

// What the page can do with its reply box.
export interface Writer {
  // Takes a message that was not sent out of the outbox, to change it.
  putBack: (e: Sent) => void;
}

// With stream it is the box on the page of that workstream, to write to its
// lead: the keys and the actions are on the lead's own page. That page can open
// over this one (under), with the same draft.
export function Reply({
  ref,
  pane,
  agent,
  app,
  status,
  stopped,
  stream,
  under = false,
  bubbles,
  refresh,
  wrote,
  sent,
}: {
  ref: Ref<Writer>;
  pane: string;
  agent?: Agent;
  app?: App;
  status: string;
  stopped: boolean;
  stream?: string;
  under?: boolean;
  // The page shows what you send as a bubble (outbox.ts), also when it fails.
  // Else a message that fails comes back in the box.
  bubbles: boolean;
  refresh: () => Promise<void>;
  // You sent a message. The hub does not have it yet.
  wrote: () => void;
  // The hub has it.
  sent: (kind: 'key' | 'prompt') => void;
}) {
  const { choose, ask, toast, fail } = useUI();
  const action = useAction(fail);
  const haptic = useHaptic();
  const key = `draft:${pane}`;
  const [expanded, expand] = useState(false);
  const [text, update] = useState(() => store.get(key));
  // The newest text, also before React has drawn it: a second Enter at once
  // must not send it twice.
  const draft = useRef(text);
  draft.current = text;
  const { box, attach } = useTextarea(text);
  useLayoutEffect(() => {
    if (stream && !under) {
      update(store.get(key));
    }
  }, [stream, under, key]);
  const outbox = useOutbox(pane, agent?.name);
  const sending = outbox.some(isSending);
  const busy = action.busy || stopped || !agent;
  const photos = usePhotos(stream ? 'leadMsg' : 'msg', busy);
  // Which tab shows when an answer comes, not when you sent.
  const shows = useRef(bubbles);
  shows.current = bubbles;
  const base = agentPath(pane);
  const here = () => {
    const at = route(location.hash);
    return (
      box.current !== null &&
      (stream ? at.workstream === stream : at.pane === pane)
    );
  };

  function edit(value: string) {
    draft.current = value;
    update(value);
    store.set(key, value);
  }

  function putBack(e: Sent) {
    if (!photos.put(e.photos)) {
      fail(tooManyPhotos);
      return;
    }
    edit([draft.current, e.text].filter((t) => t.trim()).join('\n'));
    forget(e.id);
    box.current?.focus();
  }
  useImperativeHandle(ref, () => ({ putBack }));

  // It failed while the page or the app was closed: with no bubbles to show it,
  // the text is in the box again. One the agent may have stays in the outbox,
  // and the page has a line about it.
  const hasAgent = !!agent;
  useEffect(() => {
    const e = hasAgent && !bubbles && outbox.find(canPutBack);
    if (e && !draft.current.trim() && photos.put(e.photos)) {
      edit(e.text);
      forget(e.id);
    }
    // oxlint-disable-next-line react-hooks/exhaustive-deps -- Only when the page opens and we know the agent: later the box is yours.
  }, [hasAgent]);

  // Shows the message at once, and says so when it fails.
  async function post(value: string, pictures: string[], isAction: boolean) {
    const request = send(pane, agent!.name, value, {
      photos: pictures,
      action: isAction,
      answer: status === 'blocked' || agent!.status === 'blocked',
    });
    wrote();
    haptic('impact');
    const failed = await request;
    if (!failed) {
      if (here()) {
        sent('prompt');
        if (isAction && !shows.current) {
          toast('Sent');
        }
      }
      return;
    }

    // The bubble says it, but not when the PR or the diff is over it.
    if (here() && shows.current) {
      if (route(location.hash).of) {
        fail(failed.why);
      } else {
        haptic('error');
      }
      return;
    }
    fail(failed.why);
    if (isAction) {
      forget(failed.id);
    } else if (here() && !draft.current.trim() && photos.put(pictures)) {
      edit(value);
      forget(failed.id);
    }
  }

  function submit() {
    if (busy || photos.busy) {
      return;
    }
    const value = draft.current;
    const pictures = photos.take();
    if (!value.trim() && !pictures.length) {
      return;
    }
    edit('');
    void post(value, pictures, false);
  }

  async function press(k: string) {
    if (
      k === 'esc' &&
      (status === 'working' || agent?.status === 'working') &&
      !(await ask(
        'Interrupt the agent?',
        'Esc stops what it is doing.',
        'Send Esc',
        true,
      ))
    ) {
      return;
    }
    if (!here()) {
      return;
    }
    haptic('impact');
    await api(`${base}/keys`, { keys: [k] });
    sent('key');
  }

  function prompt(value: string) {
    if (here() && !stopped && agent && !sendingTo(pane)) {
      void post(value, [], true);
    }
  }

  async function destroy() {
    if (
      !agent ||
      agent.main ||
      !(await ask(
        `Destroy ${agent.name}?`,
        'This stops the agent, runs teardown and removes the worktree and its branch.',
        'Destroy',
        true,
      )) ||
      !here()
    ) {
      return;
    }
    let r;
    try {
      r = await api(`${base}/destroy`, {}, 30000);
    } catch (e) {
      if (!(
        e instanceof RequestError &&
        e.status === 409 &&
        Array.isArray(e.data?.lost)
      )) {
        throw e;
      }
      if (
        !here() ||
        !(await ask(
          'Work would be lost',
          e.data.lost.join('\n'),
          'Destroy anyway',
          true,
          'Not destroyed: work would be lost',
        )) ||
        !here()
      ) {
        return;
      }
      r = await api(`${base}/destroy`, { force: true }, 30000);
    }
    toast(r.message);
    // Its PR or diff can be open beside or over it. Leave that page first.
    if (here() && route(location.hash).of) {
      await pages.back();
    }
    if (here()) {
      void pages.back();
    }
    setTimeout(refresh, 1500);
  }

  async function more() {
    const usual = prompts.filter((p) => p.label !== 'Share' || !app?.canOpen);
    const items: (Omit<Action, 'id'> & { run: () => unknown })[] = usual.map(
      (p) => ({
        label: p.label,
        intent: p.warning ? 'danger' : 'none',
        icon: p.icon && <p.icon />,
        run: async () => {
          if (
            !p.warning ||
            (await ask(
              `Send “${p.text}” to the agent?`,
              p.warning,
              p.label,
              true,
            ))
          ) {
            prompt(p.text);
          }
        },
      }),
    );
    if (app?.canOpen && app.url && !app.busy) {
      items.push({ label: 'Stop the app', icon: <LuSquare />, run: app.stop });
    }
    if (!agent?.main) {
      items.push({
        label: 'Destroy',
        intent: 'danger',
        icon: <LuTrash2 />,
        run: destroy,
      });
    }

    const id = await choose({
      title: agent?.name || 'Actions',
      actions: items.map(({ run: _, ...item }, i) => ({ ...item, id: `${i}` })),
    });
    if (id && here()) {
      await items[Number(id)].run();
    }
  }

  async function slash() {
    interface Command {
      name: string;
      about: string;
    }
    let commands: Command[] = [],
      note = '';
    try {
      commands =
        (await api<{ commands: Command[] }>(`${base}/commands`)).commands || [];
    } catch (e) {
      note = `Can’t list commands. ${message(e)}`;
    }
    if (!here()) {
      return;
    }
    const known = (Array.isArray(commands) ? commands : []).filter(
      (c) => typeof c?.name === 'string',
    );
    const id = await choose({
      title: 'Slash commands',
      message:
        note || (!known.length ? 'No commands found for this agent.' : ''),
      actions: [
        { id: 'type', label: 'Type one…' },
        ...known.map((c, i) => ({
          id: `${i}`,
          label: `/${c.name}`,
          description: String(c.about ?? ''),
        })),
      ],
    });
    if (!id || !here()) {
      return;
    }
    const picked = id === 'type' ? undefined : known[Number(id)];
    const rest = box.current!.value.replace(/^\/[\w.:-]*(?=\s|$)/, '').trim();
    const cmd = picked ? `/${picked.name}` : '/';
    const value = !picked && !rest ? cmd : `${cmd} ${rest}`;
    edit(value);
    requestAnimationFrame(() => {
      box.current?.focus();
      const at = picked ? value.length : 1;
      box.current?.setSelectionRange(at, at);
    });
  }
  return (
    <div
      className="controls"
      role="group"
      aria-label={stream ? 'Write to the lead' : 'Terminal controls'}
      onMouseDown={(e) => {
        if (
          document.activeElement === box.current &&
          (e.target as Element).closest('button')
        ) {
          e.preventDefault();
        }
      }}
    >
      {!stream && (
        <div className={`keyBar${expanded ? ' expanded' : ''}`}>
          <button
            className="keyboardToggle"
            aria-expanded={expanded}
            aria-controls="keys"
            aria-label={expanded ? 'Collapse keys' : 'Show all keys'}
            onClick={() => {
              expand(!expanded);
              haptic('impact');
            }}
          >
            <LuKeyboard />
          </button>
          <div id="keys">
            {keys.map(([label, k]) => (
              <button
                key={k}
                data-key={k}
                disabled={busy || sending}
                aria-label={k}
                onClick={() => action.run(() => press(k))}
              >
                {label}
              </button>
            ))}
          </div>
          <button
            id="slash"
            aria-label="Run a slash command"
            disabled={busy}
            onClick={() => action.run(slash)}
          >
            /
          </button>
          {!agent?.main && (
            <button
              id="shipIt"
              disabled={busy || sending}
              onClick={() => prompt('ship it')}
            >
              <LuRocket />
              Ship it
            </button>
          )}
          <button
            id="more"
            aria-label="Actions"
            disabled={busy || sending}
            onClick={() => action.run(more)}
          >
            <LuEllipsis />
          </button>
        </div>
      )}
      {photos.strip}
      <form
        id={stream ? 'leadReply' : 'reply'}
        className="reply"
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
      >
        {photos.picker}
        <div className="replyBox">
          <textarea
            ref={attach}
            id={stream ? 'leadMsg' : 'msg'}
            aria-label={stream ? 'Message to the lead' : 'Reply'}
            rows={1}
            enterKeyHint="send"
            placeholder={
              stopped
                ? 'This agent has stopped'
                : status === 'blocked'
                  ? 'Answer…'
                  : stream
                    ? 'Write to the lead…'
                    : 'Reply…'
            }
            value={text}
            disabled={stopped}
            onInput={(e) => edit(e.currentTarget.value)}
            onPaste={photos.paste}
            onKeyDown={(e) => {
              if (
                e.key === 'Enter' &&
                !e.shiftKey &&
                !e.nativeEvent.isComposing
              ) {
                e.preventDefault();
                e.currentTarget.form?.requestSubmit();
              }
            }}
          />
          <button
            id={stream ? 'leadSend' : 'send'}
            className="send"
            type="submit"
            aria-label="Send"
            disabled={busy || photos.busy || !(text.trim() || photos.count)}
          >
            <LuArrowUp />
          </button>
        </div>
      </form>
    </div>
  );
}
