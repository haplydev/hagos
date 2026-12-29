import { isDeepEqual } from '@devmoods/ui';
import { useMemo, useSyncExternalStore } from 'react';

import { api, photoBody, RequestError } from './api';
import { agentPath, int, store } from './model';

// The messages you send to an agent, from Send until the agent's log has
// them. The page shows them at once, and puts the log's own message in their
// place when it comes. This file has no looks: chat.tsx draws the bubbles.
//
// A message stays in localStorage until the log has it, so nothing is lost
// when the app closes. Its photos are too big for that, and stay in memory.
// Nothing here sends a message a second time by itself.

export interface Sent {
  id: string;
  pane: string;
  // The agent's name. A pane can get another agent later.
  agent: string;
  // As you wrote it.
  text: string;
  photos: string[];
  // More than photos has, when the app was closed in between.
  photoCount: number;
  // The app wrote the text (Ship it), not you.
  action: boolean;
  // The agent had asked you something. Its log can have an answer as part of
  // the question, and not as a message.
  answer?: boolean;
  at: number;
  // waiting for the one before it, on its way to the hub, with the agent but
  // not in its log yet, or not sent for the reason in why.
  state: 'waiting' | 'sending' | 'sent' | 'failed';
  why?: string;
  // A try that ended without a clear no: the agent can have it already.
  unsure?: boolean;
  // It has been on its way, so the log can have it.
  tried: boolean;
  // Messages in the log that look like it, but were there before it.
  before: string[];
  // An answer from after the send has been compared with it.
  looked: boolean;
  // Since when the agent has nothing to do and the log still lacks it.
  idleSince?: number;
  // How many messages the log had when we first looked for it.
  total?: number;
  // The message in the log that is this one, and the answer it came with.
  as?: string;
  seq?: number;
}

// What the hub answers about a chat, as far as this file needs it.
interface Log {
  messages: LogMessage[];
  more?: number;
  status?: string;
  unsupported?: boolean;
  // Set here: a later answer has a higher number.
  seq?: number;
}
interface LogMessage {
  from: string;
  text: string;
  at?: string;
  truncated?: boolean;
  shots?: string[];
  card?: unknown;
}

const prefix = 'sent:';
// How long a message waits for the log, and one that was not sent for you.
const keepMs = 24 * 3600e3;
const keepUnsentMs = 7 * keepMs;
// The clocks of the phone and the Mac can differ a little.
const clockMs = 60_000;
// An answer this new knows what the log had when you sent.
const freshMs = 15_000;
// An agent with nothing to do reads a message at once.
const idleMs = 20_000;
// Claimed messages we remember, and how many of them with their photos.
const maxClaimed = 100;
const maxWithPhotos = 5;

const maybe = 'It may have gone through.';

let all: Sent[] = load();
const listeners = new Set<() => void>();
const queues = new Map<string, Promise<Sent | undefined>>();
let answers = 0;
let last: { pane: string; at: number; log: Log } | undefined;

function load() {
  const found: Sent[] = [];
  try {
    for (const key of Object.keys(localStorage)) {
      if (!key.startsWith(prefix)) {
        continue;
      }
      const e = restore(store.get(key));
      if (e) {
        found.push(e);
      } else {
        store.set(key, '');
      }
    }
  } catch {}
  return found.sort((a, b) => a.at - b.at);
}

// A message from the last time the app was open, or undefined for one that is
// too old or not ours.
function restore(saved: string): Sent | undefined {
  let e: Sent;
  try {
    e = JSON.parse(saved);
  } catch {
    return undefined;
  }
  const age = Date.now() - e?.at;
  if (
    !(age < (e.state === 'sent' ? keepMs : keepUnsentMs)) ||
    typeof e.id !== 'string' ||
    typeof e.pane !== 'string' ||
    typeof e.text !== 'string' ||
    !Array.isArray(e.before)
  ) {
    return undefined;
  }
  const open = { ...e, photos: [], idleSince: undefined };
  if (e.state === 'waiting' && !e.tried) {
    return {
      ...open,
      state: 'failed',
      why: 'Not sent: the app closed before it was its turn.',
    };
  }
  if (e.state === 'waiting' || e.state === 'sending') {
    return {
      ...open,
      state: 'failed',
      unsure: true,
      why: `The app closed before your Mac answered. ${maybe}`,
    };
  }
  return open;
}

function save(e: Sent) {
  const { photos: _, ...rest } = e;
  store.set(prefix + e.id, JSON.stringify(rest));
}

function publish(next: Sent[]) {
  all = next;
  for (const listener of listeners) {
    listener();
  }
}

function change(id: string, fields: Partial<Sent>) {
  publish(
    all.map((e) => {
      // Once the log has it, a late answer to the POST says nothing new.
      if (e.id !== id || e.as) {
        return e;
      }
      const next = { ...e, ...fields };
      save(next);
      return next;
    }),
  );
}

export function forget(id: string) {
  store.set(prefix + id, '');
  publish(all.filter((e) => e.id !== id));
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

// What you sent to the agent, also what its log has since.
export function useOutbox(pane: string, agent?: string) {
  const list = useSyncExternalStore(subscribe, () => all);
  return useMemo(
    () =>
      list.filter(
        (e) => e.pane === pane && (!agent || !e.agent || e.agent === agent),
      ),
    [list, pane, agent],
  );
}

export const isSending = (e: Sent) =>
  !e.as && (e.state === 'waiting' || e.state === 'sending');

// Whether something is on its way to the agent now, also before React knows.
export const sendingTo = (pane: string) =>
  all.some((e) => e.pane === pane && isSending(e));

export const isFailed = (e: Sent) => !e.as && e.state === 'failed';

// The hub makes a prompt one line, and the log has it like that.
const oneLine = (text: string) => text.trim().split(/\s+/).join(' ');

// A clear no from the Mac: the agent did not get it.
const refused = (e: unknown) => e instanceof RequestError && !e.offline;

function reason(e: unknown) {
  if (!(e instanceof RequestError)) {
    return `Your Mac’s answer was cut off. ${maybe}`;
  }
  if (!e.offline) {
    return `Not sent: ${e.message.slice(0, 300)}`;
  }
  return e.message.includes(maybe) ? e.message : `${e.message}. ${maybe}`;
}

async function deliver(id: string): Promise<Sent | undefined> {
  const e = all.find((s) => s.id === id);
  if (e?.state !== 'waiting' || e.as) {
    return undefined;
  }
  change(id, { state: 'sending', tried: true });
  try {
    await api(
      `${agentPath(e.pane)}/prompt`,
      {
        text: e.text.trim(),
        ...photoBody(e.photos),
        ...(e.action && { action: true }),
      },
      e.photos.length ? 90_000 : 15_000,
    );
    change(id, { state: 'sent' });
  } catch (err) {
    change(id, {
      state: 'failed',
      why: reason(err),
      ...(!refused(err) && { unsure: true }),
    });
  }
  return all.find((s) => s.id === id && isFailed(s));
}

// One at a time for each agent: two requests at once can arrive in the wrong
// order. A failed one does not stop the next.
function post(id: string, pane: string) {
  const ahead = queues.get(pane);
  const turn = ahead ? ahead.then(() => deliver(id)) : deliver(id);
  queues.set(pane, turn);
  void turn.then(() => {
    if (queues.get(pane) === turn) {
      queues.delete(pane);
    }
  });
  return turn;
}

// Sends a message. It is in the outbox when this returns. The answer is the
// message if it failed.
export function send(
  pane: string,
  agent: string,
  text: string,
  {
    photos = [],
    action = false,
    answer = false,
  }: { photos?: string[]; action?: boolean; answer?: boolean } = {},
) {
  const now = Date.now();
  const e: Sent = {
    id: `${now.toString(36)}-${Math.random().toString(36).slice(2, 10)}`,
    pane,
    agent,
    text,
    photos,
    photoCount: photos.length,
    action,
    answer,
    at: now,
    state: 'waiting',
    tried: false,
    before: [],
    looked: false,
  };
  if (last?.pane === pane) {
    e.before = yours(last.log)
      .filter((m) => fits(e, m))
      .map((m) => m.key);
    if (now - last.at < freshMs) {
      e.looked = true;
      e.total = countOf(last.log);
    }
  }
  save(e);

  for (const old of all) {
    if (now - old.at > keepMs && old.state === 'sent') {
      store.set(prefix + old.id, '');
    }
  }
  publish([
    ...all.filter((s) => now - s.at <= keepMs || s.state !== 'sent'),
    e,
  ]);
  return post(e.id, pane);
}

// Whether a failed message can go again as it was. Not when its photos went
// with the app.
export const canRetry = (e: Sent) => e.photos.length === e.photoCount;

// Whether it can go back in the box with nothing lost, and no risk that the
// agent gets it twice.
export const canPutBack = (e: Sent) =>
  isFailed(e) && !e.action && !e.unsure && canRetry(e);

// Sends a failed message again, after what you sent since.
export function retry(id: string) {
  const e = all.find((s) => s.id === id);
  if (!e || !isFailed(e) || !canRetry(e)) {
    return;
  }
  const again: Sent = {
    ...e,
    // The agent can have asked something since, or have its answer.
    answer: last?.pane === e.pane ? last.log.status === 'blocked' : e.answer,
    at: Date.now(),
    state: 'waiting',
    why: undefined,
    idleSince: undefined,
    total: undefined,
  };
  save(again);
  publish([...all.filter((s) => s.id !== id), again]);
  void post(id, e.pane);
}

interface Yours {
  key: string;
  text: string;
  photos: number;
  truncated: boolean;
  card: boolean;
  at: number;
}

const countOf = (log: Log) => int(log.more ?? 0) + log.messages.length;

// A name for each message in the log that stays the same in the next answer,
// also when the log drops the oldest ones.
function keysOf(log: Log) {
  const count = new Map<string, number>();
  return log.messages.map((m, i) => {
    const text = typeof m?.text === 'string' ? m.text.slice(0, 80) : '';
    const name = `${m?.at || `#${int(log.more ?? 0) + i}`} ${m?.from} ${text}`;
    const n = (count.get(name) ?? 0) + 1;
    count.set(name, n);
    return n > 1 ? `${name} ${n}` : name;
  });
}

// The hub takes this note off when it still has the photos.
const photoNote =
  /(?:^| \()Photos? from the phone, look at (?:it|them): ([^)]+)\)?$/;

function yours(log: Log): Yours[] {
  const keys = keysOf(log);
  return log.messages.flatMap((m, i) => {
    if (m?.from !== 'you' || typeof m.text !== 'string') {
      return [];
    }
    const note = photoNote.exec(m.text);
    return {
      key: keys[i],
      text: oneLine(note ? m.text.slice(0, note.index) : m.text),
      photos: note
        ? oneLine(note[1]).split(' ').length
        : Array.isArray(m.shots)
          ? m.shots.length
          : 0,
      truncated: m.truncated === true,
      card: !!m.card,
      at: Date.parse(m.at ?? ''),
    };
  });
}

// Whether m is e, word for word.
function same(e: Sent, m: Yours) {
  const text = oneLine(e.text);
  if (!text) {
    return !m.text && m.photos === e.photoCount;
  }
  return m.text === text || (m.truncated && text.startsWith(m.text));
}

// Whether m starts with e. An agent can read more messages as one, and a note
// can come after your text.
const startsWith = (text: string, e: Sent) => {
  const start = oneLine(e.text);
  return !!start && (text === start || text.startsWith(`${start} `));
};

const fits = (e: Sent, m: Yours) =>
  same(e, m) || (!m.card && startsWith(m.text, e));

// A slash command is not in the log as a message, and an answer to the agent's
// question is not always.
const mayNotShow = (e: Sent) =>
  e.answer || /^\/[\w:.-]+(?:\s|$)/.test(e.text.trim());

// Finds what you sent in a new answer from the hub. Call it before the answer
// is shown.
export function settle(pane: string, log: Log) {
  const seq = ++answers;
  const now = Date.now();
  log.seq = seq;
  last = { pane, at: now, log };

  const here = all.filter((e) => e.pane === pane);
  const pending = here.filter((e) => !e.as);
  if (!pending.length) {
    return;
  }
  // You can have written a failed one again: then the log has the new one.
  const open = [
    ...pending.filter((e) => !isFailed(e)),
    ...pending.filter(isFailed),
  ];
  const claimed = new Set(here.map((e) => e.as));
  const messages = yours(log).filter((m) => !claimed.has(m.key));

  // The first look also finds what the log had before: by its time.
  const before = new Map(
    open.map((e) => {
      const old = e.looked
        ? []
        : messages.filter((m) => m.at < e.at - clockMs && fits(e, m));
      return [e.id, [...e.before, ...old.map((m) => m.key)]];
    }),
  );
  const found = new Map<string, string>();
  const free = (e: Sent, m: Yours) =>
    e.tried && !found.has(e.id) && !before.get(e.id)!.includes(m.key);

  const rest = messages.filter((m) => {
    const e = open.find((s) => free(s, m) && same(s, m));
    if (e) {
      found.set(e.id, m.key);
    }
    return !e;
  });

  // A failed one must be there word for word. Else a failed "yes" goes away
  // when somebody writes "yes but wait" at the desk.
  for (const m of rest) {
    let { text } = m;

    for (const e of open) {
      if (!m.card && !isFailed(e) && free(e, m) && startsWith(text, e)) {
        found.set(e.id, m.key);
        text = text.slice(oneLine(e.text).length).trimStart();
      }
    }
  }

  const total = countOf(log);
  const next = all.flatMap((e): Sent[] => {
    if (e.pane !== pane || e.as) {
      return [e];
    }
    const as = found.get(e.id);
    if (as) {
      store.set(prefix + e.id, '');
      return [{ ...e, as, seq }];
    }
    const seen = {
      ...e,
      before: before.get(e.id)!,
      looked: true,
      total: e.total ?? total,
    };
    const after = e.state === 'sent' ? overdue(seen, log, total, now) : seen;
    if (!after) {
      store.set(prefix + e.id, '');
      return [];
    }
    if (isDeepEqual(after, e)) {
      return [e];
    }
    save(after);
    return [after];
  });
  if (next.length !== all.length || next.some((e, i) => e !== all[i])) {
    publish(trim(next));
  }
}

// A message the agent has, but its log has not. undefined when the log will
// never have it.
function overdue(
  e: Sent,
  log: Log,
  total: number,
  now: number,
): Sent | undefined {
  if (log.unsupported || (mayNotShow(e) && total > e.total!)) {
    return undefined;
  }
  // A busy agent can take long before it reads the message.
  if (log.status !== 'idle' && log.status !== 'done') {
    return { ...e, idleSince: undefined };
  }
  const idleSince = e.idleSince ?? now;
  if (now - idleSince < idleMs) {
    return { ...e, idleSince };
  }
  return mayNotShow(e)
    ? undefined
    : {
        ...e,
        state: 'failed',
        unsure: true,
        why: 'Sent, but it is not in the agent’s log. Look at the terminal.',
      };
}

// Forgets the oldest messages the log has, and before that their photos.
function trim(list: Sent[]) {
  const claimed = list.filter((e) => e.as);
  const old = new Set(claimed.slice(0, -maxClaimed));
  const heavy = new Set(
    claimed.filter((e) => e.photos.length).slice(0, -maxWithPhotos),
  );
  return list.flatMap((e) =>
    old.has(e) ? [] : heavy.has(e) ? [{ ...e, photos: [] }] : [e],
  );
}

// A message as the log would have it.
interface Own {
  from: 'you';
  text: string;
  at: string;
}
export interface Row<M> {
  // Stays the same when the log's message takes the place of yours.
  key: string | number;
  message: M;
  // Yours, sent from this page. sent is set while the log does not have it.
  mine?: { photos: string[]; sent?: Sent };
}

function ownMessage(e: Sent): Own {
  const lost = e.photos.length < e.photoCount;
  return {
    from: 'you',
    text:
      oneLine(e.text) ||
      (lost ? (e.photoCount === 1 ? 'Photo' : `${e.photoCount} photos`) : ''),
    at: new Date(e.at).toISOString(),
  };
}

// The messages of a chat with what you sent after them. log is the answer that
// is on screen: what a later one found is still on its way here.
export function rows<M extends LogMessage>(
  log: (Omit<Log, 'messages'> & { messages: M[] }) | undefined,
  outbox: Sent[],
): Row<M | Own>[] {
  const seq = log?.seq ?? 0;
  const mine = new Map<string, Sent[]>();

  for (const e of outbox) {
    if (e.as && e.seq! <= seq) {
      mine.set(e.as, [...(mine.get(e.as) ?? []), e]);
    }
  }
  const more = int(log?.more ?? 0);
  const keys = log ? keysOf(log) : [];
  const inLog = (log?.messages ?? []).map((message, i) => {
    const from = mine.get(keys[i]);
    return {
      key: from?.[0].id ?? more + i,
      message,
      mine: from && {
        photos:
          from.length === 1 ? from[0].photos : from.flatMap((e) => e.photos),
      },
    };
  });

  // An old one can be in the log already, which we do not know yet.
  const recent = Date.now() - clockMs;
  const after = outbox
    .filter((e) => (e.as ? e.seq! > seq : log || isFailed(e) || e.at > recent))
    .map((e) => ({
      key: e.id,
      message: ownMessage(e),
      mine: { photos: e.photos, sent: e },
    }));
  return [...inLog, ...after];
}
