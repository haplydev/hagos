import { memo, useMemo, type ReactNode, type RefObject } from 'react';
import {
  LuCheck,
  LuClock,
  LuPencil,
  LuRotateCw,
  LuTerminal,
  LuTriangleAlert,
} from 'react-icons/lu';

import { MediaContext } from './media';
import { agentPath, uploadName } from './model';
import {
  canRetry,
  isFailed,
  retry,
  rows as rowsOf,
  type Row,
  type Sent,
} from './outbox';
import { Fold, PromptCard, cardOf, type Card } from './promptcard';
import { type Picture } from './reader';
import { richText } from './richtext';
import { Latest } from './ui';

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
  // Which answer it is (outbox.ts).
  seq?: number;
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

// Beside a message the agent's log does not have yet. It takes no room, so
// nothing moves when it goes.
function OnItsWay({ sent }: { sent: Sent }) {
  const there = sent.state === 'sent';
  const label = there ? 'Sent. The agent has not read it yet' : 'Sending';
  return (
    <span className="onItsWay" role="img" aria-label={label} title={label}>
      {there ? <LuCheck /> : <LuClock />}
    </span>
  );
}

// Why a message was not sent, and what you can do.
function NotSent({ sent, edit }: { sent: Sent; edit: (sent: Sent) => void }) {
  const again = canRetry(sent);
  const lost = sent.photoCount;
  return (
    <div className="notSent">
      <p role="alert">
        <LuTriangleAlert />
        <span>
          {sent.why}
          {!again &&
            (lost === 1
              ? ' Its photo is gone: add it again.'
              : ` Its ${lost} photos are gone: add them again.`)}
        </span>
      </p>
      <div className="actions">
        {again && (
          <button className="retrySend" onClick={() => retry(sent.id)}>
            <LuRotateCw />
            Try again
          </button>
        )}
        <button className="editSend" onClick={() => edit(sent)}>
          <LuPencil />
          Edit
        </button>
      </div>
    </div>
  );
}

const Bubble = memo(function Bubble({
  message: m,
  last,
  pane,
  zoom,
  photos,
  sent,
  edit,
}: {
  message: Message;
  last: boolean;
  pane: string;
  zoom: (picture: Picture) => void;
  // For a message sent from this page: its photos, from the phone.
  photos?: string[];
  // Set while the agent's log does not have the message.
  sent?: Sent;
  edit: (sent: Sent) => void;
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
      />
    );
  }

  // The hub sends the whole prompt, which starts with what you asked for.
  const text = card ? (card.text ?? '') : all;
  const notes = all.startsWith(text) ? all.slice(text.length).trim() : all;
  const cut = m.truncated && (
    <div className="cut">Cut short. The terminal may have the rest.</div>
  );
  // The phone's own copy of a photo stays when the hub has it too, so it does
  // not load again.
  const uploads = pictures(m);
  const local =
    photos?.length && (sent || photos.length === uploads.length) ? photos : [];
  const shots = local.length
    ? local.map((src, i) => ({ src, alt: uploads[i] ?? `photo ${i + 1}` }))
    : uploads.map((name) => ({
        src: `${agentPath(pane)}/upload/${encodeURIComponent(name)}`,
        alt: name,
      }));
  const time = last ? when(m.at) : '';
  return (
    <div
      className={`bubble ${m.from}${last ? ' last' : ''}${photos ? ' mine' : ''}`}
    >
      {shots.length > 0 && (
        <div className="shots">
          {shots.map(({ src, alt }, i) => (
            <button
              // oxlint-disable-next-line react/no-array-index-key -- The photos of a message never change places.
              key={i}
              aria-label={`View ${alt}`}
              onClick={() => zoom({ src, alt })}
            >
              <img alt={alt} loading="lazy" src={src} />
            </button>
          ))}
        </div>
      )}
      {text && <div className="text">{richText(text)}</div>}
      {notes ? (
        <Fold label="Instructions from Hagos">
          <div className="text">{richText(notes)}</div>
          {cut}
        </Fold>
      ) : (
        cut
      )}
      {time && <time dateTime={m.at}>{time}</time>}
      {sent &&
        (isFailed(sent) ? (
          <NotSent sent={sent} edit={edit} />
        ) : (
          <OnItsWay sent={sent} />
        ))}
    </div>
  );
});

export function ChatView({
  id = 'messages',
  pane,
  chat,
  outbox,
  missing,
  machine,
  loading,
  status,
  view,
  atEnd,
  scrollToEnd,
  zoom,
  terminal,
  edit,
}: {
  id?: string;
  pane: string;
  chat?: Chat;
  // What you sent (useOutbox).
  outbox: Sent[];
  // Why the hub has no messages for this agent, when it does not know
  // GET messages (an older Hagos on the agent's machine).
  missing?: string;
  machine?: string;
  loading: boolean;
  status: string;
  // What scrolls, and useStickToEnd for it.
  view: RefObject<HTMLDivElement | null>;
  atEnd: boolean;
  scrollToEnd: () => void;
  zoom: (picture: Picture) => void;
  terminal: () => void;
  // Puts a failed message back in the reply box. Keep it the same between
  // renders: each bubble gets it.
  edit: (sent: Sent) => void;
}) {
  const unreadable = missing !== undefined || !!chat?.unsupported;
  const messages = useMemo((): Row<Message>[] => {
    if (unreadable) {
      // Nothing can take the place of a sent one here.
      const open = outbox.filter((e) => !e.as && e.state !== 'sent');
      return rowsOf(undefined, open);
    }
    return rowsOf(chat, outbox).filter(
      ({ message, mine }) => isMessage(message) || !!mine?.photos.length,
    );
  }, [chat, outbox, unreadable]);
  const more =
    Number.isSafeInteger(chat?.more) && chat!.more! > 0 ? chat!.more! : 0;
  const media = useMemo(() => ({ pane, zoom }), [pane, zoom]);

  const show = (
    <button className="link" onClick={terminal}>
      <LuTerminal /> Show the terminal
    </button>
  );
  let note: ReactNode;
  if (missing !== undefined) {
    note = (
      <p className="placeholder">
        Can’t show this agent’s messages: {missing}
        {machine &&
          ` If ${machine} runs an older Hagos, run hagos machine sync ${machine} on the Mac.`}
        {show}
      </p>
    );
  } else if (chat?.unsupported) {
    note = (
      <p className="placeholder">
        Hagos can’t read this agent’s messages.
        {show}
      </p>
    );
  } else if (!messages.length) {
    note = (
      <p className="placeholder">
        {!chat && loading ? 'Loading…' : 'No messages yet.'}
      </p>
    );
  }

  // Show progress as it arrives. Once there's an answer, keep the
  // updates together just above it, a tap away. An interrupted run
  // without an answer stays visible.
  const rows: ReactNode[] = [];
  let updates: ReactNode[] = [];

  for (const [i, { key, message: m, mine }] of messages.entries()) {
    const next = messages[i + 1]?.message;
    const progress = m.from === 'agent' && m.progress === true;
    const bubble = (
      <Bubble
        key={key}
        message={m}
        last={progress || m.from !== next?.from}
        pane={pane}
        zoom={zoom}
        photos={mine?.photos}
        sent={mine?.sent}
        edit={edit}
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
          key={`updates-${key}`}
          className="updates"
          label={
            updates.length === 1
              ? '1 progress update'
              : `${updates.length} progress updates`
          }
        >
          {updates}
        </Fold>,
      );
    } else {
      continue;
    }
    updates = [];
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
      >
        <div className="thread">
          <MediaContext value={media}>
            {note}
            {more > 0 && !unreadable && (
              <p className="earlier">
                {more === 1
                  ? '1 older message is not shown.'
                  : `${more} older messages are not shown.`}
              </p>
            )}
            {rows}
          </MediaContext>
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
      <Latest atEnd={atEnd} onClick={scrollToEnd} />
    </div>
  );
}
