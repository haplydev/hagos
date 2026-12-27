import { useHaptic } from '@devmoods/ui';
import {
  useCallback,
  useEffect,
  useEffectEvent,
  useRef,
  useState,
} from 'react';

import { type Hub } from './model';

export class RequestError extends Error {
  status?: number;
  offline = false;
  data?: { lost?: string[] };
}

// An older Hagos does not know the request.
export const isOlder = (e: RequestError) =>
  e.status === 405 || e.message === '404 page not found';

// A change of network may stall even after headers have arrived. Bound
// reading the body as well. Only reads are cancelled when a view goes away.
export async function api<T = { message: string }>(
  path: string,
  body?: object,
  ms = 10000,
  signal?: AbortSignal,
): Promise<T> {
  const ctl = new AbortController();
  const abort = () => ctl.abort();
  const timer = setTimeout(abort, ms);
  if (signal?.aborted) {
    abort();
  }
  signal?.addEventListener('abort', abort);
  let r: Response, text: string;
  try {
    r = await fetch(path, {
      method: body ? 'POST' : 'GET',
      cache: 'no-store',
      signal: ctl.signal,
      headers: body ? { 'Content-Type': 'application/json' } : {},
      body: body ? JSON.stringify(body) : undefined,
    });
    text = await r.text();
  } catch {
    const err = new RequestError(
      ctl.signal.aborted
        ? body
          ? 'No answer from your Mac. It may have gone through.'
          : 'Your Mac does not answer'
        : 'Can’t reach your Mac',
    );
    err.offline = true;
    throw err;
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener('abort', abort);
  }
  if (!r.ok) {
    const err = new RequestError(text.trim() || r.statusText);
    err.status = r.status;
    try {
      err.data = JSON.parse(text);
    } catch {}
    throw err;
  }
  return (text ? JSON.parse(text) : null) as T;
}

// The photos in a request, from data URLs.
export const photoBody = (photos: string[]) =>
  photos.length
    ? {
        photos: photos.map((data) => ({
          data: data.slice(data.indexOf(',') + 1),
        })),
      }
    : {};

export function message(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}

export async function readState(signal: AbortSignal) {
  return completeState(await api<Hub>('api/state', undefined, 10000, signal));
}

// An older hub does not send every list.
export function completeState(data: Hub) {
  if (!data || typeof data !== 'object') {
    throw new RequestError('Invalid response from your Mac');
  }
  for (const k of [
    'agents',
    'loops',
    'loopTemplates',
    'jobs',
    'queue',
    'workstreams',
    'drafts',
    'todos',
    'pages',
    'repos',
    'repoDirs',
    'kinds',
    'machines',
  ] as const) {
    if (!Array.isArray(data[k])) {
      data[k] = [];
    }
  }
  return data;
}

export const einkPollMs = 10000;

// One timer and one request per mounted resource. The immediate refresh
// after a mutation supersedes a read that started before the mutation.
export function usePoll<T>(
  active: boolean,
  read: (signal: AbortSignal) => Promise<T>,
  delay?:
    | number
    | ((data: T | undefined, error?: RequestError) => number | undefined),
  initial?: T,
) {
  const [data, setData] = useState(initial);
  const [error, setError] = useState<RequestError>();
  const [busy, setBusy] = useState(false);
  const load = useEffectEvent(read);
  // Switching themes should replace a pending timer immediately. Inline
  // delay functions can change identity on every render without restarting it.
  const interval = typeof delay === 'number' ? delay : undefined;
  const next = useEffectEvent((result?: T, err?: RequestError) =>
    typeof delay === 'function' ? delay(result, err) : delay,
  );
  const ref = useRef<(ms?: number) => Promise<void>>(async () => {});
  useEffect(() => {
    if (!active) {
      setBusy(false);
      return;
    }
    let ctl: AbortController | undefined, timer: number | undefined;
    const stop = () => {
      clearTimeout(timer);
      ctl?.abort();
    };

    async function run(ms = 0) {
      stop();
      if (ms) {
        timer = window.setTimeout(run, ms);
        return;
      }
      ctl = new AbortController();
      const { signal } = ctl;
      setBusy(true);
      let result: T | undefined, err: RequestError | undefined;
      try {
        result = await load(signal);
      } catch (e) {
        err = e as RequestError;
      }
      if (signal.aborted) {
        return;
      }
      if (!err) {
        setData(result);
      }
      setError(err);
      setBusy(false);
      const wait = next(result, err);
      if (wait) {
        timer = window.setTimeout(run, wait);
      }
    }
    ref.current = run;
    void run();
    window.addEventListener('online', online);
    function online() {
      void run();
    }
    return () => {
      stop();
      ref.current = async () => {};
      window.removeEventListener('online', online);
    };
  }, [active, interval]);
  const refresh = useCallback((ms = 0) => ref.current(ms), []);
  return { data, error, busy, refresh };
}

// Also lock synchronously, before React has committed the disabled button.
export function useAction(onError?: (e: unknown) => void) {
  const haptic = useHaptic();
  const locked = useRef(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function run(fn: () => Promise<void>) {
    if (locked.current) {
      return;
    }
    locked.current = true;
    setBusy(true);
    setError('');
    try {
      await fn();
    } catch (e) {
      if (onError) {
        onError(e);
      } else {
        haptic('error');
        setError(message(e));
      }
    } finally {
      locked.current = false;
      setBusy(false);
    }
  }
  return { busy, error, run };
}
