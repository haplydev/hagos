import { isDeepEqual } from '@devmoods/ui';
import {
  memo,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type CSSProperties,
} from 'react';
import {
  LuArrowDown,
  LuArrowUp,
  LuArrowUpRight,
  LuEllipsis,
  LuGitPullRequest,
  LuLoaderCircle,
  LuRocket,
  LuTrash2,
  LuKeyboard,
  LuGitMerge,
  LuGitBranch,
  LuShare2,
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
import keys from './keys.json';
import { agentLink, agentPath, store, webURL, type Agent } from './model';
import { Page, back, route } from './navigation';
import { usePhotos, useTextarea } from './photos';
import { calm, haptic, useVisible } from './platform';
import { Zoom, type Picture } from './reader';
import { RefreshButton, useHub, useUI, type Option } from './ui';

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
// Replies the hub has been told were shown, by pane and reply. Auto gc on
// the hub counts them as seen, as Herdr does when you look at the desk.
const shown = new Set<string>();
const upload = /^[\w.-]+\.(?:jpe?g|png|gif|webp)$/i;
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
          ? l.shots.filter((n) => typeof n === 'string' && upload.test(n))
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

export function Terminal({
  pane,
  agent,
  gone,
  under,
}: {
  pane: string;
  agent?: Agent;
  gone: boolean;
  under: boolean;
}) {
  const { eink, refresh } = useHub();
  const [zoom, setZoom] = useState<Picture>();
  const [stick, setStick] = useState(true);
  const pre = useRef<HTMLPreElement>(null);
  const active = useVisible() && !gone;
  // The last screen this view loaded itself, not one from the cache.
  const fresh = useRef<Screen>(undefined);
  const screen = usePoll(
    active,
    async (signal) => {
      const data = await api<Screen>(
        `${agentPath(pane)}/screen`,
        undefined,
        10000,
        signal,
      );
      if (!Array.isArray(data.lines)) {
        data.lines = [];
      }
      const prev = screens.get(pane);
      if (prev && isDeepEqual(prev.lines, data.lines)) {
        data.lines = prev.lines;
      }
      if (!signal.aborted) {
        fresh.current = data;
        screens.delete(pane);
        screens.set(pane, data);
        if (screens.size > 12) {
          screens.delete(screens.keys().next().value!);
        }
      }
      return data;
    },
    eink ? einkPollMs : 2500,
    screens.get(pane),
  );
  // A done agent's reply counts as seen once a fresh load of it is on
  // screen in this view: not from the cache, not after a failed load, and
  // not under another page or in the background. The hub refuses a reply
  // that is no longer the agent's last.
  useEffect(() => {
    const d = screen.data;
    if (!active || under || screen.error || !d || d !== fresh.current) {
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
  }, [screen.data, screen.error, active, under, pane]);
  const stopped = gone || screen.error?.status === 404;
  const lines = screen.data?.lines;
  useLayoutEffect(() => {
    if (!stick) {
      return;
    }
    const el = pre.current!;
    const fit = () => {
      el.scrollTop = el.scrollHeight;
    };
    fit();
    const obs = new ResizeObserver(fit);
    obs.observe(el);
    return () => obs.disconnect();
  }, [stick, lines]);
  const status = screen.data?.status || agent?.status || 'unknown';
  return (
    <Page
      id="agentView"
      under={under}
      title={agent?.name || 'Terminal'}
      sub={
        stopped ? (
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
        )
      }
      actions={
        <div id="aLink">
          {eink && !gone && (
            <RefreshButton
              label="Refresh terminal"
              refresh={async () => {
                await Promise.all([screen.refresh(), refresh()]);
              }}
            />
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
          {webURL(agent?.url) && (
            <a
              className="link"
              href={webURL(agent?.url)}
              target="_blank"
              rel="noopener noreferrer"
            >
              App
              <LuArrowUpRight />
            </a>
          )}
        </div>
      }
    >
      <div className="terminal">
        <pre
          id="screen"
          ref={pre}
          // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex -- Keyboard users need to focus the scrollable terminal.
          tabIndex={0}
          aria-label="Terminal output"
          onScroll={(e) => {
            const el = e.currentTarget;
            setStick(el.scrollHeight - el.scrollTop - el.clientHeight < 40);
          }}
        >
          {lines?.length ? (
            <Lines lines={lines} pane={pane} eink={eink} zoom={setZoom} />
          ) : (
            <span className="placeholder">
              {!lines && !stopped ? 'Loading…' : 'Nothing on screen yet.'}
            </span>
          )}
        </pre>
        {!stick && (
          <button
            id="latest"
            onClick={() => {
              haptic();
              pre.current?.scrollTo({
                top: pre.current.scrollHeight,
                behavior: calm() ? 'auto' : 'smooth',
              });
            }}
          >
            <LuArrowDown /> Latest
          </button>
        )}
      </div>
      {screen.error && !stopped && (
        <button id="note" onClick={() => screen.refresh()}>
          {screen.error.message} · Retrying
        </button>
      )}
      <Reply
        pane={pane}
        agent={agent}
        stopped={stopped}
        status={status}
        refresh={refresh}
        sent={(kind) => {
          if (kind === 'prompt') {
            setStick(true);
          }
          void screen.refresh(kind === 'prompt' ? 500 : 350);
        }}
      />
      {zoom && <Zoom picture={zoom} close={() => setZoom(undefined)} />}
    </Page>
  );
}

// A POST can outlive its view. If the user comes back before it finishes,
// lock just that pane and reconcile its draft with the same result.
const pending = new Map<string, Promise<string>>();
const prompts = [
  ['Rebase on main', 'rebase on main'],
  ['Share', 'start the dev server and share it'],
  [
    'Merge to main',
    'merge to main',
    'This merges the branch into main on your Mac without a pull request or review.',
  ],
];
function Reply({
  pane,
  agent,
  status,
  stopped,
  refresh,
  sent,
}: {
  pane: string;
  agent?: Agent;
  status: string;
  stopped: boolean;
  refresh: () => Promise<void>;
  sent: (kind: 'key' | 'prompt') => void;
}) {
  const { choose, ask, toast, fail } = useUI();
  const action = useAction(fail);
  const key = `draft:${pane}`;
  const [expanded, expand] = useState(false);
  const [text, update] = useState(() => store.get(key));
  const box = useTextarea(text);
  const [resuming, setResuming] = useState(() => pending.has(pane));
  useLayoutEffect(() => {
    const request = pending.get(pane);
    if (!request) {
      setResuming(false);
      return;
    }
    let mounted = true;
    request
      .then(
        (old) => {
          if (mounted) {
            update((current) => (current === old ? '' : current));
          }
        },
        () => {},
      )
      .finally(() => {
        if (mounted) {
          setResuming(false);
        }
      });
    return () => {
      mounted = false;
    };
  }, [pane]);
  const busy = action.busy || resuming || stopped || !agent;
  const photos = usePhotos('msg', busy);
  const base = agentPath(pane);
  const here = () => route(location.hash).pane === pane && box.current !== null;
  function edit(value: string) {
    update(value);
    store.set(key, value);
  }
  async function submit() {
    const value = text.trim();
    if (busy || photos.busy || (!value && !photos.count)) {
      return;
    }
    if (pending.has(pane)) {
      return;
    }
    const request = api(
      `${base}/prompt`,
      { text: value, ...photos.body() },
      photos.count ? 90000 : 15000,
    ).then(() => text);
    pending.set(pane, request);
    try {
      await request;
    } finally {
      pending.delete(pane);
    }
    if (store.get(key) === text) {
      store.set(key, '');
    }
    if (here()) {
      update((current) => (current === text ? '' : current));
      photos.clear();
      sent('prompt');
      haptic();
    }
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
    haptic();
    await api(`${base}/keys`, { keys: [k] });
    sent('key');
  }
  async function prompt(value: string) {
    if (!here()) {
      return;
    }
    await api(`${base}/prompt`, { text: value, action: true }, 15000);
    sent('prompt');
    toast('Sent');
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
        )) ||
        !here()
      ) {
        return;
      }
      r = await api(`${base}/destroy`, { force: true }, 30000);
    }
    toast(r.message);
    if (here()) {
      back();
    }
    setTimeout(refresh, 1500);
  }
  async function more() {
    const icons = [LuGitBranch, LuShare2, LuGitMerge];
    const options = prompts.map<Option>(([label, , warn], i) => [
      label,
      !!warn,
      undefined,
      icons[i],
    ]);
    if (!agent?.main) {
      options.push(['Destroy', true, undefined, LuTrash2]);
    }
    const i = await choose(agent?.name || 'Actions', '', options);
    if (i < 0 || !here()) {
      return;
    }
    if (i === prompts.length) {
      return destroy();
    }
    const [label, value, warning] = prompts[i];
    if (
      !warning ||
      (await ask(`Send “${value}” to the agent?`, warning, label, true))
    ) {
      await prompt(value);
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
    const opts = (Array.isArray(commands) ? commands : [])
      .filter((c) => typeof c?.name === 'string')
      .map<Option>((c) => [`/${c.name}`, false, String(c.about ?? '')]);
    const i = await choose(
      'Slash commands',
      note || (!opts.length ? 'No commands found for this agent.' : ''),
      [['Type one…'], ...opts],
    );
    if (i < 0 || !here()) {
      return;
    }
    const rest = box.current!.value.replace(/^\/[\w.:-]*(?=\s|$)/, '').trim();
    const cmd = i ? opts[i - 1][0] : '/';
    const value = !i && !rest ? cmd : `${cmd} ${rest}`;
    edit(value);
    requestAnimationFrame(() => {
      box.current?.focus();
      const at = i ? value.length : 1;
      box.current?.setSelectionRange(at, at);
    });
  }
  return (
    <div
      className="controls"
      role="group"
      aria-label="Terminal controls"
      onMouseDown={(e) => {
        if (
          document.activeElement === box.current &&
          (e.target as Element).closest('button')
        ) {
          e.preventDefault();
        }
      }}
    >
      <div className={`keyBar${expanded ? ' expanded' : ''}`}>
        <button
          className="keyboardToggle"
          aria-expanded={expanded}
          aria-controls="keys"
          aria-label={expanded ? 'Collapse keys' : 'Show all keys'}
          onClick={() => {
            expand(!expanded);
            haptic();
          }}
        >
          <LuKeyboard />
        </button>
        <div id="keys">
          {keys.map(([label, k]) => (
            <button
              key={k}
              data-key={k}
              disabled={busy}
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
            disabled={busy}
            onClick={() => action.run(() => prompt('ship it'))}
          >
            <LuRocket />
            Ship it
          </button>
        )}
        <button
          id="more"
          aria-label="Actions"
          disabled={busy}
          onClick={() => action.run(more)}
        >
          <LuEllipsis />
        </button>
      </div>
      {photos.strip}
      <form
        id="reply"
        onSubmit={(e) => {
          e.preventDefault();
          void action.run(submit);
        }}
      >
        {photos.picker}
        <div className="replyBox">
          <textarea
            ref={box}
            id="msg"
            aria-label="Reply"
            rows={1}
            enterKeyHint="send"
            placeholder={
              stopped
                ? 'This agent has stopped'
                : status === 'blocked'
                  ? 'Answer…'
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
            id="send"
            type="submit"
            aria-label="Send"
            disabled={busy || photos.busy || !(text.trim() || photos.count)}
          >
            {action.busy ? <LuLoaderCircle className="spin" /> : <LuArrowUp />}
          </button>
        </div>
      </form>
    </div>
  );
}
