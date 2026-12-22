import { memo, useMemo, useRef, type ReactNode } from 'react';
import { LuChevronRight, LuTerminal } from 'react-icons/lu';

import { agentPath, uploadName, webURL } from './model';
import { type Picture } from './reader';
import { Latest, atEnd, useStickToEnd } from './ui';

// The Chat tab of the agent page: what you and the agent said to each
// other, as bubbles, from GET messages. The hub reads it from the agent's
// session log, without tool calls. The Terminal tab shows the rest.

export interface Message {
  from: 'you' | 'agent';
  text: string;
  at?: string;
  truncated?: boolean;
  // An update from the agent while it works on its answer.
  progress?: boolean;
  shots?: string[];
}
export interface Chat {
  messages: Message[];
  // How many older messages the hub left out.
  more?: number;
  // The hub can't read the logs of this agent's harness.
  unsupported?: boolean;
  status?: string;
  reply?: string;
}

// Markdown the bubbles show: headings, `code`, **bold** and web links.
// Anything else stays as the text it is.
const inlineRe =
  /^#{1,6} +([^\n]+)$|`([^`\n]+)`|\*\*([^*\n]+)\*\*|(https?:\/\/[^\s<>"'`]+[^\s<>"'`.,;:!?)\]])/gm;
const fenceRe = /```[^\n]*\n([\s\S]*?)(?:\n```|$)/g;

function inline(text: string, key: string) {
  const out: ReactNode[] = [];
  let last = 0;
  for (const m of text.matchAll(inlineRe)) {
    if (m.index > last) {
      out.push(text.slice(last, m.index));
    }
    const k = `${key}.${m.index}`;
    const href = webURL(m[4]);
    if (m[1] !== undefined || m[3] !== undefined) {
      out.push(<strong key={k}>{m[1] ?? m[3]}</strong>);
    } else if (m[2] !== undefined) {
      out.push(<code key={k}>{m[2]}</code>);
    } else if (href) {
      out.push(
        <a key={k} href={href} target="_blank" rel="noopener noreferrer">
          {href}
        </a>,
      );
    } else {
      out.push(m[0]);
    }
    last = m.index + m[0].length;
  }
  if (last < text.length) {
    out.push(text.slice(last));
  }
  return out;
}

// The text of a message as React nodes, so markup in it stays text.
export function richText(text: string) {
  const out: ReactNode[] = [];
  let last = 0;
  for (const m of text.matchAll(fenceRe)) {
    out.push(
      ...inline(text.slice(last, m.index).replace(/\n$/, ''), `${last}`),
    );
    out.push(
      <pre key={`code${m.index}`}>
        <code>{m[1]}</code>
      </pre>,
    );
    last = m.index + m[0].length;
    if (text[last] === '\n') {
      last++;
    }
  }
  out.push(...inline(text.slice(last), `${last}`));
  return out;
}

const clock = new Intl.DateTimeFormat(undefined, {
  hour: '2-digit',
  minute: '2-digit',
});
const day = new Intl.DateTimeFormat(undefined, {
  day: 'numeric',
  month: 'short',
  hour: '2-digit',
  minute: '2-digit',
});

// When a message was sent: the time today, else the day too.
function when(at?: string) {
  const t = new Date(typeof at === 'string' ? at : '');
  if (Number.isNaN(t.getTime())) {
    return '';
  }
  return t.toDateString() === new Date().toDateString()
    ? clock.format(t)
    : day.format(t);
}

// Even cached messages are untrusted. React escapes the text, links must
// be web links, and only names that look like uploads become pictures.
function pictures(m: Message) {
  return Array.isArray(m.shots)
    ? m.shots.filter((n) => typeof n === 'string' && uploadName.test(n))
    : [];
}

// Whether m is a message with something to show.
function isMessage(m: Message) {
  return (
    !!m &&
    typeof m === 'object' &&
    (m.from === 'you' || m.from === 'agent') &&
    ((typeof m.text === 'string' && !!m.text) || pictures(m).length > 0)
  );
}

const Bubble = memo(function Bubble({
  message: m,
  last,
  pane,
  zoom,
}: {
  message: Message;
  last: boolean;
  pane: string;
  zoom: (picture: Picture) => void;
}) {
  const text = typeof m.text === 'string' ? m.text : '';
  const shots = pictures(m);
  const time = last ? when(m.at) : '';
  return (
    <div className={`bubble ${m.from}${last ? ' last' : ''}`}>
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
      {text && <div className="text">{richText(text)}</div>}
      {m.truncated && (
        <div className="cut">Cut short. The terminal may have the rest.</div>
      )}
      {time && <time dateTime={m.at}>{time}</time>}
    </div>
  );
});

export function ChatView({
  pane,
  chat,
  missing,
  machine,
  loading,
  status,
  stick,
  setStick,
  zoom,
  terminal,
}: {
  pane: string;
  chat?: Chat;
  // Why the hub has no messages for this agent, when it does not know
  // GET messages (an older Hagos on the agent's machine).
  missing?: string;
  machine?: string;
  loading: boolean;
  status: string;
  stick: boolean;
  setStick: (stick: boolean) => void;
  zoom: (picture: Picture) => void;
  terminal: () => void;
}) {
  const view = useRef<HTMLDivElement>(null);
  const thread = useRef<HTMLDivElement>(null);
  const list = chat?.messages;
  const messages = useMemo(
    () => (Array.isArray(list) ? list.filter(isMessage) : undefined),
    [list],
  );
  const more =
    Number.isSafeInteger(chat?.more) && chat!.more! > 0 ? chat!.more! : 0;
  // The thread's size changes too when the working dots come and go.
  useStickToEnd(view, stick, messages, thread);

  const show = (
    <button className="link" onClick={terminal}>
      <LuTerminal /> Show the terminal
    </button>
  );
  let body: ReactNode;
  if (missing !== undefined) {
    body = (
      <p className="placeholder">
        Can’t show this agent’s messages: {missing}
        {machine &&
          ` If ${machine} runs an older Hagos, run hagos machine sync ${machine} on the Mac.`}
        {show}
      </p>
    );
  } else if (chat?.unsupported) {
    body = (
      <p className="placeholder">
        Hagos can’t read this agent’s messages.
        {show}
      </p>
    );
  } else if (!messages) {
    body = (
      <p className="placeholder">{loading ? 'Loading…' : 'No messages yet.'}</p>
    );
  } else if (!messages.length) {
    body = <p className="placeholder">No messages yet.</p>;
  } else {
    // Show progress as it arrives. Once there's an answer, keep the
    // updates together just above it, a tap away. An interrupted run
    // without an answer stays visible.
    const rows: ReactNode[] = [];
    let updates: ReactNode[] = [];
    for (const [i, m] of messages.entries()) {
      const next = messages[i + 1];
      const progress = m.from === 'agent' && m.progress === true;
      const bubble = (
        <Bubble
          key={more + i}
          message={m}
          last={progress || m.from !== next?.from}
          pane={pane}
          zoom={zoom}
        />
      );
      if (!progress) {
        rows.push(bubble);
        continue;
      }

      updates.push(bubble);
      if (next?.from !== 'agent') {
        rows.push(...updates);
      } else if (next.progress !== true) {
        rows.push(
          <details
            key={`updates-${more + i}`}
            className="updates"
            onToggle={() => {
              if (view.current) {
                setStick(atEnd(view.current));
              }
            }}
          >
            {/* Keep the summary in place while the thread grows. */}
            <summary onClick={() => setStick(false)}>
              <LuChevronRight />
              {updates.length === 1
                ? '1 progress update'
                : `${updates.length} progress updates`}
            </summary>
            {updates}
          </details>,
        );
      } else {
        continue;
      }
      updates = [];
    }

    body = (
      <>
        {more > 0 && (
          <p className="earlier">
            {more === 1
              ? '1 older message is not shown.'
              : `${more} older messages are not shown.`}
          </p>
        )}
        {rows}
      </>
    );
  }
  return (
    <div className="chat">
      <div
        id="messages"
        ref={view}
        role="log"
        aria-label="Messages"
        // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex -- Keyboard users need to focus the scrollable messages.
        tabIndex={0}
        onScroll={(e) => setStick(atEnd(e.currentTarget))}
      >
        <div className="thread" ref={thread}>
          {body}
          {status === 'working' && !chat?.unsupported && !missing && (
            <div className="typing" role="status" aria-label="Working">
              <span />
              <span />
              <span />
            </div>
          )}
          {status === 'blocked' && (
            <button className="waits" onClick={terminal}>
              <LuTerminal /> The agent waits for you on its screen. Show the
              terminal
            </button>
          )}
        </div>
      </div>
      {!stick && <Latest view={view} />}
    </div>
  );
}
