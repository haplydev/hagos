import { useState } from 'react';

import { completeState, readState } from './api';
import { store, type Hub } from './model';

// What the hub answered (GET state), and when. The last answer stays on the
// phone, so the app opens with the list you saw last, and not with an empty
// page while a busy hub works on a new one.
export interface Answer {
  at: number;
  state: Hub;
}

const key = 'lastState';
const keepMs = 24 * 3600e3;

export async function readAnswer(signal: AbortSignal): Promise<Answer> {
  const state = await readState(signal);
  return { at: Date.now(), state };
}

// Only this build's own answer: another build can expect another shape.
export function lastAnswer(): Answer | undefined {
  try {
    const { build, at, state } = JSON.parse(store.get(key));
    const age = Date.now() - at;
    if (build === BUILD && age >= 0 && age < keepMs) {
      return { at, state: completeState(state) };
    }
  } catch {}
  return undefined;
}

export function keepAnswer({ at, state }: Answer) {
  store.set(key, JSON.stringify({ build: BUILD, at, state }));
}

// Whether something that can be in the state is gone. Only a complete state
// can say so. An old one after it says nothing new: it stays gone until it
// shows up again.
export function useGone(there: boolean, complete: boolean) {
  const [was, setWas] = useState(false);
  const gone = !there && (was || complete);
  if (gone !== was) {
    setWas(gone);
  }
  return gone;
}
