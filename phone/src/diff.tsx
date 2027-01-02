import { isDeepEqual, MobilePage, Skeleton, useHaptic } from '@devmoods/ui';
import {
  type CodeViewDiffItem,
  type DiffLineAnnotation,
  type FileDiffMetadata,
} from '@pierre/diffs';
import { type CodeViewHandle, type CodeViewProps } from '@pierre/diffs/react';
import {
  memo,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import {
  LuChevronRight,
  LuFiles,
  LuLoaderCircle,
  LuMessageSquareText,
  LuRefreshCw,
  LuSearchCheck,
  LuSend,
  LuTrash2,
} from 'react-icons/lu';

import { api, isOlder, message, RequestError, useAction, usePoll } from './api';
import { loadDiffLib } from './difflib';
import {
  findLine,
  lastShown,
  lineText,
  useNotes,
  type Note,
} from './diffnotes';
import { type DiffLib } from './diffview';
import { useGone } from './laststate';
import { agentPath, int, type Agent } from './model';
import { useVisible } from './platform';
import { richText } from './richtext';
import { Failure, useHub, usePage, useUI } from './ui';

// The Diff page: what the agent's branch changed. Tap a line to write a
// comment on it, and send all comments as one prompt. The findings of the
// last review are on the lines they are about.

// The answers of the hub (internal/phone/diff.go).
interface DiffFile {
  path: string;
  // Its path before, when it was moved.
  old?: string;
  added: number;
  deleted: number;
  binary?: boolean;
  patch?: string;
  // The hub left the patch out.
  tooBig?: boolean;
}
interface Finding {
  title: string;
  severity?: string;
  where?: string;
  text?: string;
  truncated?: boolean;
  path?: string;
  line?: number;
  end?: number;
}
interface Diff {
  name: string;
  base: string;
  files: DiffFile[];
  review?: { outdated?: boolean; findings: Finding[]; more?: number };
}

// A file as the page shows it.
interface Shown {
  id: string;
  file: DiffFile;
  diff: FileDiffMetadata;
  // Changes when the patch does.
  hash: number;
}
// What is on a line. The view keeps it, so it only names a note or a finding:
// their text is looked up when it draws.
interface Mark {
  note?: string;
  finding?: number;
}
type Item = CodeViewDiffItem<Mark>;
type ViewOptions = NonNullable<CodeViewProps<Mark, undefined>['options']>;

// Kept stable: CodeView compares options shallowly and forces a full re-render
// of every visible diff file whenever any option reference changes.
const diffTheme = { light: 'pierre-light', dark: 'pierre-dark' };
const diffLayout = { paddingTop: 0, paddingBottom: 8, gap: 8 };
const diffItemMetrics = { diffHeaderHeight: 44, lineHeight: 19 };

// Placement only depends on where each note sits, not on its text.
function sameAnchors(a: Note[], b: Note[]) {
  return (
    a.length === b.length &&
    a.every(
      (n, i) =>
        n.id === b[i].id &&
        n.path === b[i].path &&
        n.line === b[i].line &&
        !!n.old === !!b[i].old &&
        n.code === b[i].code,
    )
  );
}

// The last answers for a few agents, so a diff opened again shows at once.
const diffs = new Map<string, Diff>();

// A big file starts closed: it is often a generated one, and you can open it.
const bigLines = 800;
const bigPatch = 100_000;
const startsClosed = (f: DiffFile) =>
  int(f.added) + int(f.deleted) > bigLines || (f.patch?.length ?? 0) > bigPatch;

const opened = (f: DiffFile, open: Record<string, boolean>) =>
  open[f.path] ?? !startsClosed(f);

function hashOf(text: string, hash = 0) {
  for (let i = 0; i < text.length; i++) {
    hash = (Math.imul(hash, 31) + text.charCodeAt(i)) | 0;
  }
  return hash;
}

const noLines = (file: DiffFile): FileDiffMetadata => ({
  name: file.path,
  type: 'change',
  hunks: [],
  splitLineCount: 0,
  unifiedLineCount: 0,
  isPartial: true,
  deletionLines: [],
  additionLines: [],
  deletionCharacterCount: 0,
  additionCharacterCount: 0,
});

function parse(lib: DiffLib, files: DiffFile[]) {
  return files.flatMap<Shown>((file) => {
    let parsed: FileDiffMetadata[] = [];
    try {
      parsed = lib.parsePatchFiles(file.patch ?? '').flatMap((p) => p.files);
    } catch {
      /* Show its name and counts. */
    }
    if (!parsed.length) {
      parsed = [noLines(file)];
    }
    const hash = hashOf(file.patch ?? '');
    // A file that became a link has two parts.
    return parsed.map((diff, i) => ({
      id: `${i}:${file.path}`,
      file,
      // git quotes some names in a patch.
      diff: { ...diff, name: file.path, prevName: file.old },
      hash,
    }));
  });
}

// Where the notes and the findings go. loose are findings on no line of the
// diff; placedLines maps each placed note id to its current line number.
function place(
  files: Shown[] | undefined,
  findings: Finding[],
  notes: Note[],
  open: Record<string, boolean>,
) {
  const marks = new Map<string, DiffLineAnnotation<Mark>[]>();
  const placedLines = new Map<string, number>();
  const loose: number[] = [];
  const byPath = new Map<string, Shown[]>();
  const put = (id: string, line: number, metadata: Mark, old?: boolean) => {
    const list = marks.get(id) ?? [];
    list.push({
      side: old ? 'deletions' : 'additions',
      lineNumber: line,
      metadata,
    });
    marks.set(id, list);
  };

  if (files) {
    for (const f of files) {
      const list = byPath.get(f.file.path) ?? [];
      list.push(f);
      byPath.set(f.file.path, list);
    }
  }

  for (const [i, f] of findings.entries()) {
    const from = f.line || 0;
    const to = f.end || from;
    let on: Shown | undefined;
    let line: number | undefined;
    if (from && f.path !== undefined) {
      for (const candidate of byPath.get(f.path) ?? []) {
        const at = lastShown(candidate.diff, from, to);
        if (at) {
          on = candidate;
          line = at;
          break;
        }
      }
    }
    if (on && line) {
      put(on.id, line, { finding: i });
    } else {
      loose.push(i);
    }
  }

  for (const n of notes) {
    let on: Shown | undefined;
    let line: number | undefined;

    for (const candidate of byPath.get(n.path) ?? []) {
      const at = findLine(candidate.diff, n);
      if (at) {
        on = candidate;
        line = at;
        break;
      }
    }
    if (on && line) {
      put(on.id, line, { note: n.id }, n.old);
      placedLines.set(n.id, line);
    }
  }

  const items = files?.map<Item>(({ id, file, diff: fileDiff, hash }) => {
    const annotations = marks.get(id) ?? [];
    const collapsed = !opened(file, open);
    return {
      id,
      type: 'diff',
      fileDiff,
      annotations,
      collapsed,
      // The view draws an item again when its version is another.
      version: hashOf(JSON.stringify([annotations, collapsed]), hash),
    };
  });
  return { items, placedLines, loose };
}

function explain(error: RequestError, machine?: string) {
  if (isOlder(error)) {
    return machine
      ? `Update Hagos on ${machine} to see the diff here.`
      : 'This Hagos cannot show the diff. Update it and reload the app.';
  }
  return error.message;
}

function useDiffLib() {
  const [lib, setLib] = useState<DiffLib>();
  const [error, setError] = useState('');
  const [tries, setTries] = useState(0);
  useEffect(() => {
    let mounted = true;
    setError('');
    loadDiffLib().then(
      (l) => mounted && setLib(l),
      (e) => mounted && setError(message(e)),
    );
    return () => {
      mounted = false;
    };
  }, [tries]);
  return { lib, error, retry: () => setTries((n) => n + 1) };
}

const count = (n: number, one: string) => `${n} ${n === 1 ? one : `${one}s`}`;

export function DiffPage({
  pane,
  agent,
  complete,
}: {
  pane: string;
  // Not there before the first answer from the hub.
  agent?: Agent;
  // The state is new, so an agent that is not in it has stopped.
  complete: boolean;
}) {
  const gone = useGone(!!agent, complete);
  const { eink } = useHub();
  const { choose, toast, fail } = useUI();
  const action = useAction(fail);
  const haptic = useHaptic();
  const { lib, error: libError, retry } = useDiffLib();
  const look = usePoll(
    useVisible(),
    async (signal) => {
      const data = await api<Diff>(
        `${agentPath(pane)}/diff`,
        undefined,
        45000,
        signal,
      );
      if (!data || !Array.isArray(data.files)) {
        throw new RequestError('Invalid response from your Mac');
      }
      const last = diffs.get(pane);
      const next = last && isDeepEqual(last, data) ? last : data;
      if (!signal.aborted) {
        diffs.delete(pane);
        diffs.set(pane, next);
        if (diffs.size > 4) {
          diffs.delete(diffs.keys().next().value!);
        }
      }
      return next;
    },
    undefined,
    diffs.get(pane),
  );
  const { data: diff, error, refresh } = look;
  const [notes, change] = useNotes(pane, diff?.name ?? '');
  // The note you write now.
  const [editing, setEditing] = useState('');
  // The files you opened or closed yourself, by path.
  const [open, setOpen] = useState<Record<string, boolean>>({});
  const view = useRef<CodeViewHandle<Mark, undefined>>(null);

  const files = useMemo(
    () => (lib && diff ? parse(lib, diff.files) : undefined),
    [lib, diff],
  );
  const review = diff?.review;
  const findings = useMemo(() => review?.findings ?? [], [review]);
  const isOpen = (f: DiffFile) => opened(f, open);

  // The agent is done: show what it did. Not while you write, as the lines
  // would move under you.
  const working = agent?.status === 'working';
  const worked = useRef(false);
  const reload = useEffectEvent(() => void refresh());
  useEffect(() => {
    if (working) {
      worked.current = true;
    } else if (worked.current && !editing) {
      worked.current = false;
      reload();
    }
  }, [working, editing]);

  const anchorsRef = useRef(notes);
  if (!sameAnchors(anchorsRef.current, notes)) {
    anchorsRef.current = notes;
  }
  const anchors = anchorsRef.current;

  const { items, placedLines, loose } = useMemo(
    () => place(files, findings, anchors, open),
    [files, findings, anchors, open],
  );

  const placed: Note[] = [];
  const lost: Note[] = [];

  for (const n of notes) {
    const line = placedLines.get(n.id);
    if (line !== undefined) {
      placed.push({ ...n, line });
    } else {
      lost.push(n);
    }
  }

  // In the order of the page.
  const order = new Map(diff?.files.map((f, i) => [f.path, i]));
  const ready = [...placed, ...lost]
    .filter((n) => n.text.trim())
    .sort(
      (a, b) =>
        (order.get(a.path) ?? 1e9) - (order.get(b.path) ?? 1e9) ||
        a.line - b.line,
    );

  // Leaves the note you write now, and drops it when it is empty.
  function finish(next = '') {
    if (editing) {
      change((all) => all.filter((n) => n.id !== editing || n.text.trim()));
    }
    setEditing(next);
  }

  function tap(id: string, line: number, old: boolean) {
    const shown = files?.find((f) => f.id === id);
    const code = shown && lineText(shown.diff, line, old);
    // Dragging over text to copy it ends with a click too.
    if (action.busy || code === undefined || getSelection()?.toString()) {
      return;
    }
    haptic('impact');
    const { path } = shown!.file;
    const there = placed.find(
      (n) => n.path === path && n.line === line && !!n.old === old,
    );
    if (there) {
      finish(there.id);
      return;
    }
    const note: Note = {
      id: `${Date.now()}-${Math.random()}`,
      path,
      old,
      line,
      code,
      text: '',
    };
    finish(note.id);
    change((all) => [...all, note]);
  }

  async function send() {
    const sent = ready.map((n) => n.id);
    const { message: said } = await api(
      `${agentPath(pane)}/comments`,
      {
        comments: ready.map(({ path, line, old, code, text }) => ({
          path,
          line,
          old,
          code,
          text,
        })),
      },
      30000,
    ).catch((e: RequestError) => {
      e.message = explain(e, agent?.machine);
      throw e;
    });
    change((all) => all.filter((n) => !sent.includes(n.id)));
    setEditing('');
    toast(said);
  }

  async function pickFile() {
    const changed = diff?.files ?? [];
    const path = await choose({
      title: 'Files',
      actions: changed.map((f) => ({
        id: f.path,
        label: f.path,
        description: f.binary
          ? 'Binary'
          : `+${int(f.added)} −${int(f.deleted)}`,
      })),
    });
    const picked = changed.find((f) => f.path === path);
    if (picked) {
      setOpen((all) => ({ ...all, [picked.path]: true }));
      view.current?.scrollTo({
        type: 'item',
        id: `0:${picked.path}`,
        align: 'start',
      });
    }
  }

  const noteBox = (note: Note, isLost = false) => (
    <NoteBox
      key={note.id}
      note={note}
      lost={isLost}
      editing={editing === note.id}
      busy={action.busy}
      edit={() => finish(note.id)}
      done={() => finish()}
      write={(text) =>
        change((all) => all.map((n) => (n.id === note.id ? { ...n, text } : n)))
      }
      remove={() => {
        change((all) => all.filter((n) => n.id !== note.id));
        setEditing('');
      }}
    />
  );

  const tapRef = useRef(tap);
  useLayoutEffect(() => {
    tapRef.current = tap;
  });

  const viewOptions = useMemo<ViewOptions>(
    () => ({
      preferredHighlighter: 'highlights',
      diffStyle: 'unified',
      overflow: 'wrap',
      theme: diffTheme,
      diffIndicators: eink ? 'classic' : 'bars',
      stickyHeaders: true,
      layout: diffLayout,
      itemMetrics: diffItemMetrics,
      // The app's theme, which is not always the system's.
      unsafeCSS: `:host { --diffs-bg: var(--card); color-scheme: inherit; }
        ${eink ? '[data-line] span { color: inherit; }' : ''}`,
      onLineClick: (line, item) =>
        tapRef.current(
          item.item.id,
          line.lineNumber,
          'annotationSide' in line && line.annotationSide === 'deletions',
        ),
    }),
    [eink],
  );

  const waits = gone
    ? 'The agent is gone.'
    : working
      ? 'The agent is working. Send them when it is done.'
      : agent?.status === 'blocked'
        ? 'The agent waits for an answer. Answer it first.'
        : '';
  const View = lib?.CodeView;
  const sum = (key: 'added' | 'deleted') =>
    diff!.files.reduce((n, f) => n + int(f[key]), 0);

  return (
    <MobilePage
      {...usePage()}
      id="diffView"
      scroll="content"
      title="Diff"
      subtitle={
        diff && (
          <div className="sub">
            <span>{count(diff.files.length, 'file')}</span>
            <span className="approved">+{sum('added')}</span>
            <span className="danger">−{sum('deleted')}</span>
            {diff.base && <span className="truncate">since {diff.base}</span>}
          </div>
        )
      }
      end={
        <>
          {!!diff && diff.files.length > 1 && (
            <button className="icon" aria-label="Files" onClick={pickFile}>
              <LuFiles />
            </button>
          )}
          <button
            className="icon"
            aria-label="Refresh diff"
            disabled={look.busy}
            onClick={() => refresh()}
          >
            <LuRefreshCw className={look.busy && !eink ? 'spin' : undefined} />
          </button>
        </>
      }
      toolbar={
        ready.length > 0 && (
          <form
            id="sendNotes"
            onSubmit={(e) => {
              e.preventDefault();
              void action.run(send);
            }}
          >
            <span className="fill" role="status">
              {waits || count(ready.length, 'comment')}
            </span>
            <button
              type="submit"
              className="primary"
              disabled={!agent || !!waits || action.busy}
            >
              {action.busy ? <LuLoaderCircle className="spin" /> : <LuSend />}
              Send {ready.length > 1 && ready.length}
            </button>
          </form>
        )
      }
    >
      <Failure
        text={error && explain(error, agent?.machine)}
        retry={() => refresh()}
      />
      <Failure text={libError} retry={retry} />
      {diff && !diff.files.length && (
        <p className="empty">Nothing is changed yet.</p>
      )}
      {!items && !error && !libError && (
        <div className="wrap loading">
          <Skeleton height={44} />
          <Skeleton height={230} />
        </div>
      )}
      {View && !!items?.length && (
        <View<Mark>
          ref={view}
          className="diff"
          items={items}
          disableWorkerPool
          options={viewOptions}
          renderCodeViewHeader={() =>
            (loose.length > 0 || lost.length > 0 || review?.outdated) && (
              <div className="overDiff">
                {review?.outdated && (
                  <p className="hint">
                    The branch changed after the review, so its findings may be
                    on the wrong lines or fixed.
                  </p>
                )}
                {loose.map((i) => (
                  <FindingBox key={i} finding={findings[i]} where />
                ))}
                {!!review?.more && (
                  <p className="hint">
                    {count(int(review.more), 'more finding')} in the review.
                  </p>
                )}
                {lost.map((n) => noteBox(n, true))}
              </div>
            )
          }
          renderCustomHeader={(item) => {
            // The view may still have a file that a new diff has no more.
            const file = files?.find((f) => f.id === item.id)?.file;
            return (
              file && (
                <FileHead
                  file={file}
                  open={isOpen(file)}
                  marks={item.annotations?.length ?? 0}
                  toggle={() =>
                    setOpen((all) => ({ ...all, [file.path]: !isOpen(file) }))
                  }
                />
              )
            );
          }}
          renderAnnotation={(...args) => {
            const mark = args[0].metadata;
            if (mark.finding !== undefined) {
              const finding = findings[mark.finding];
              return finding && <FindingBox finding={finding} />;
            }
            const note = notes.find((n) => n.id === mark.note);
            return note && noteBox(note);
          }}
        />
      )}
    </MobilePage>
  );
}

function FileHead({
  file,
  open,
  marks,
  toggle,
}: {
  file: DiffFile;
  open: boolean;
  marks: number;
  toggle: () => void;
}) {
  const cut = file.path.lastIndexOf('/') + 1;
  const empty = !file.patch || file.binary;
  return (
    <button
      className="fileHead"
      aria-expanded={open && !empty}
      disabled={empty}
      onClick={toggle}
    >
      <LuChevronRight />
      <span
        className="path"
        title={file.old ? `${file.old} → ${file.path}` : file.path}
      >
        <span className="folder">{file.path.slice(0, cut)}</span>
        <b>{file.path.slice(cut)}</b>
      </span>
      {!!file.old && <small>Moved</small>}
      {marks > 0 && !open && (
        <span className="marks">
          <LuMessageSquareText />
          {marks}
        </span>
      )}
      {file.tooBig && <small>Too big to show</small>}
      {file.binary ? (
        <small>Binary</small>
      ) : (
        <span className="changed">
          <span className="approved">+{int(file.added)}</span>
          <span className="danger">−{int(file.deleted)}</span>
        </span>
      )}
    </button>
  );
}

const FindingBox = memo(function FindingBox({
  finding: f,
  where = false,
}: {
  finding: Finding;
  // Also say which lines it is about.
  where?: boolean;
}) {
  return (
    <details className="onLine finding">
      <summary>
        <LuSearchCheck aria-label="Review" />
        <span className="fill">
          {f.severity && (
            <span className={`severity ${f.severity}`}>{f.severity}</span>
          )}
          {f.title}
          {where && f.where && <small className="where">{f.where}</small>}
        </span>
      </summary>
      {f.text && <div className="text">{richText(f.text)}</div>}
      {f.truncated && <div className="cut">Cut short.</div>}
    </details>
  );
});

function NoteBox({
  note,
  lost,
  editing,
  busy,
  edit,
  done,
  write,
  remove,
}: {
  note: Note;
  // Its line is not in the diff any more.
  lost: boolean;
  editing: boolean;
  busy: boolean;
  edit: () => void;
  done: () => void;
  write: (text: string) => void;
  remove: () => void;
}) {
  const box = useRef<HTMLTextAreaElement>(null);
  useLayoutEffect(() => {
    if (editing) {
      box.current?.focus({ preventScroll: true });
    }
  }, [editing]);

  return (
    <div className="onLine note">
      {lost && (
        <small className="where">
          {note.path}:{note.line} is not in the diff any more
          <code>{note.code}</code>
        </small>
      )}
      {editing ? (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            done();
          }}
        >
          <textarea
            ref={box}
            aria-label={`Comment on line ${note.line}`}
            placeholder="Write a comment…"
            rows={2}
            // What you type while it is sent would be lost.
            readOnly={busy}
            value={note.text}
            onChange={(e) => write(e.currentTarget.value)}
            onKeyDown={(e) => {
              if (
                e.key === 'Enter' &&
                (e.metaKey || e.ctrlKey) &&
                !e.nativeEvent.isComposing
              ) {
                e.preventDefault();
                done();
              }
            }}
          />
          <div className="noteActions">
            <button
              type="button"
              className="icon"
              aria-label="Delete the comment"
              onClick={remove}
            >
              <LuTrash2 />
            </button>
            <button type="submit" className="link">
              {note.text.trim() ? 'Done' : 'Cancel'}
            </button>
          </div>
        </form>
      ) : (
        <button className="written" disabled={busy} onClick={edit}>
          {note.text}
        </button>
      )}
    </div>
  );
}
