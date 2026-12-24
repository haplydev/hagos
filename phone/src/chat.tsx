import { memo, useMemo, useRef, type ReactNode } from 'react';
import { LuTerminal } from 'react-icons/lu';

import { MediaContext } from './media';
import { agentPath, uploadName } from './model';
import { Fold, PromptCard, cardOf, type Card } from './promptcard';
import { type Picture } from './reader';
import { richText } from './richtext';
import { Latest, atEnd, useStickToEnd } from './ui';

// The Chat tab of the agent page, and of a workstream's page: what you and the agent said to each
// other, as bubbles, from GET messages. The hub reads it from the agent's
// session log, without tool calls. The Terminal tab shows the rest.
// Prompts Hagos wrote are cards (promptcard.tsx), and the task an agent
// started with is your bubble, with Hagos' own notes folded under it.

export interface Message {
  from: 'you' | 'agent';
  text: string;
  at?: string;
  truncated?: boolean;
  // An update from the agent while it works on its answer.
  progress?: boolean;
  shots?: string[];
  card?: Card;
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
  setStick,
}: {
  message: Message;
  last: boolean;
  pane: string;
  zoom: (picture: Picture) => void;
  setStick: (stick: boolean) => void;
}) {
  const all = typeof m.text === 'string' ? m.text : '';
  const card = m.from === 'you' ? cardOf(m.card) : undefined;
  if (card && card.kind !== 'task') {
    return (
      <PromptCard
        card={card}
        text={all}
        truncated={m.truncated}
        at={m.at}
        time={when(m.at)}
        setStick={setStick}
      />
    );
  }

  // The hub sends the whole prompt, which starts with what you asked for.
  const text = card ? (card.text ?? '') : all;
  const notes = all.startsWith(text) ? all.slice(text.length).trim() : all;
  const cut = m.truncated && (
    <div className="cut">Cut short. The terminal may have the rest.</div>
  );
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
      {notes ? (
        <Fold label="Instructions from Hagos" setStick={setStick}>
          <div className="text">{richText(notes)}</div>
          {cut}
        </Fold>
      ) : (
        cut
      )}
      {time && <time dateTime={m.at}>{time}</time>}
    </div>
  );
});

export function ChatView({
  id = 'messages',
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
  id?: string;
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
  const media = useMemo(() => ({ pane, zoom }), [pane, zoom]);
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
          setStick={setStick}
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
          <Fold
            key={`updates-${more + i}`}
            className="updates"
            label={
              updates.length === 1
                ? '1 progress update'
                : `${updates.length} progress updates`
            }
            setStick={setStick}
          >
            {updates}
          </Fold>,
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
        id={id}
        className="messages"
        ref={view}
        role="log"
        aria-label="Messages"
        // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex -- Keyboard users need to focus the scrollable messages.
        tabIndex={0}
        onScroll={(e) => setStick(atEnd(e.currentTarget))}
      >
        <div className="thread" ref={thread}>
          <MediaContext value={media}>{body}</MediaContext>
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
