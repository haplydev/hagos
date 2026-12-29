import { type FileDiffMetadata } from '@pierre/diffs';
import { useEffect, useState } from 'react';

import { store } from './model';

// What you write on the lines of a diff. It stays on the phone until you send
// it: the agent may be busy, and you may look at something else in between.

export interface Note {
  id: string;
  path: string;
  // A removed line: line counts in the file before the change.
  old?: boolean;
  line: number;
  // The line itself. The agent may move it while you write.
  code: string;
  text: string;
}

interface Saved {
  // The worktree. Another one can get the same pane later.
  name: string;
  at: number;
  notes: Note[];
}

const prefix = 'notes:';
const keptMs = 30 * 864e5;

function saved(key: string): Saved | undefined {
  try {
    const s = JSON.parse(store.get(key)) as Saved;
    if (s && Array.isArray(s.notes) && Date.now() - s.at < keptMs) {
      return s;
    }
  } catch {}
  return undefined;
}

function read(pane: string, name: string) {
  const s = saved(prefix + pane);
  return s?.name === name ? s.notes : [];
}

function write(pane: string, name: string, notes: Note[]) {
  store.set(
    prefix + pane,
    notes.length ? JSON.stringify({ name, at: Date.now(), notes }) : '',
  );
}

// Notes nobody sent, for agents that may be gone for a long time.
function prune() {
  try {
    for (const key of Object.keys(localStorage)) {
      if (key.startsWith(prefix) && !saved(key)) {
        localStorage.removeItem(key);
      }
    }
  } catch {}
}

// The notes of the agent in pane. name is its worktree, "" until we know it.
export function useNotes(pane: string, name: string) {
  const [notes, setNotes] = useState<Note[]>([]);
  useEffect(() => {
    prune();
    setNotes(name ? read(pane, name) : []);
  }, [pane, name]);

  // Start from what is saved: a send that ended after you left the page and
  // came back has taken its notes out.
  function change(f: (notes: Note[]) => Note[]) {
    const next = f(read(pane, name));
    write(pane, name, next);
    setNotes(next);
  }
  return [notes, change] as const;
}

const lines = (diff: FileDiffMetadata, old = false) =>
  diff.hunks.map((h) =>
    old
      ? {
          start: h.deletionStart,
          text: diff.deletionLines.slice(
            h.deletionLineIndex,
            h.deletionLineIndex + h.deletionCount,
          ),
        }
      : {
          start: h.additionStart,
          text: diff.additionLines.slice(
            h.additionLineIndex,
            h.additionLineIndex + h.additionCount,
          ),
        },
  );

// The text of a line the diff shows, or undefined when it does not show it.
export function lineText(diff: FileDiffMetadata, line: number, old?: boolean) {
  for (const { start, text } of lines(diff, old)) {
    if (line >= start && line < start + text.length) {
      return text[line - start].replace(/\r?\n$/, '');
    }
  }
  return undefined;
}

// Where the line of a note is now: the same text at the same number, else the
// nearest line with that text. undefined when the diff has it no more.
export function findLine(
  diff: FileDiffMetadata,
  { line, code, old }: Pick<Note, 'line' | 'code' | 'old'>,
) {
  if (lineText(diff, line, old) === code) {
    return line;
  }
  if (!code.trim()) {
    return undefined;
  }

  let found: number | undefined;

  for (const { start, text } of lines(diff, old)) {
    for (const [i, t] of text.entries()) {
      const at = start + i;
      if (
        t.replace(/\r?\n$/, '') === code &&
        (found === undefined || Math.abs(at - line) < Math.abs(found - line))
      ) {
        found = at;
      }
    }
  }
  return found;
}

// The last line of a finding that the diff shows.
export function lastShown(diff: FileDiffMetadata, from: number, to: number) {
  let found: number | undefined;

  for (const { start, text } of lines(diff)) {
    const last = Math.min(to, start + text.length - 1);
    if (text.length && last >= from && last >= start) {
      found = last;
    }
  }
  return found;
}
