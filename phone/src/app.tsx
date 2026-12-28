import { useEffect, useEffectEvent, useRef } from 'react';
import { LuArrowUpRight, LuLoaderCircle, LuPlay } from 'react-icons/lu';

import { api, RequestError, useAction, usePoll } from './api';
import { agentPath, webURL, type Agent } from './model';
import { useUI } from './ui';

interface AppState {
  state: 'off' | 'starting' | 'on' | 'stopping';
  url?: string;
  error?: string;
}

// Starting a dev server takes seconds. Otherwise only a start or stop from
// somewhere else changes the state.
const busyMs = 1500;
const idleMs = 10000;

const isBusy = (state?: string) => state === 'starting' || state === 'stopping';

// The app of an agent's worktree: whether it runs and is shared on the
// tailnet, and the start and stop of it (hagos share and unshare). Only where
// canOpen is set; else url is the share the agent made, if any.
export function useApp(
  pane: string,
  agent: Agent | undefined,
  active: boolean,
) {
  const { ask, toast, fail } = useUI();
  const canOpen = !!agent?.canOpen;
  const look = usePoll(
    active && canOpen,
    (signal) =>
      api<AppState>(`${agentPath(pane)}/app`, undefined, 10000, signal),
    (data) => (isBusy(data?.state) ? busyMs : idleMs),
  );
  const action = useAction(fail);
  // What you asked for on this page, until it is done.
  const wanted = useRef<'on' | 'off' | undefined>(undefined);

  const { data } = look;
  const ended = useEffectEvent((now: AppState) => {
    const want = wanted.current;
    wanted.current = undefined;
    if (now.error || !want) {
      return;
    }
    if (want === 'off') {
      toast('The app is stopped');
      return;
    }
    if (now.state !== 'on') {
      fail('The dev server stopped again. Tap App to start it.');
      return;
    }
    // A browser may refuse a window this long after the tap (iPhones do), and
    // then the link is there.
    const url = webURL(now.url);
    const opened = url ? window.open(url, '_blank') : null;
    if (opened) {
      opened.opener = null;
    } else {
      toast('The app is ready. Tap App to open it.');
    }
  });
  useEffect(() => {
    if (data && !isBusy(data.state)) {
      ended(data);
    }
  }, [data]);

  function change(path: string, want: 'on' | 'off') {
    void action.run(async () => {
      const url = `${agentPath(pane)}/${path}`;
      try {
        await api(url, {}, 30000);
      } catch (e) {
        if (!(e instanceof RequestError && e.status === 409)) {
          throw e;
        }
        if (
          !(await ask(
            'Restart the dev server?',
            'This restarts the dev server the agent may be using, as the app gets another address.',
            'Restart it',
            false,
            `App not ${want === 'on' ? 'opened' : 'stopped'}: the dev server would restart`,
          ))
        ) {
          return;
        }
        await api(url, { restart: true }, 30000);
      }
      wanted.current = want;
      await look.refresh();
    });
  }

  const known = canOpen && data;
  const open = () => change('app', 'on');
  const stop = () => change('app/stop', 'off');
  return {
    canOpen,
    busy: action.busy || isBusy(data?.state),
    stopping: data?.state === 'stopping',
    on: known ? data.state === 'on' : !!webURL(agent?.url),
    url: webURL(known ? data.url : agent?.url),
    error: canOpen && !action.busy ? data?.error : undefined,
    open,
    stop,
    // An error while the app still runs is from a stop.
    retry: data?.state === 'on' ? stop : open,
  };
}
export type App = ReturnType<typeof useApp>;

export function AppLink({ app }: { app: App }) {
  if (app.busy) {
    return (
      <button
        type="button"
        className="link"
        disabled
        aria-label={app.stopping ? 'Stopping the app' : 'Starting the app'}
      >
        <LuLoaderCircle className="spin" />
        App
      </button>
    );
  }
  if (app.on && app.url) {
    return (
      <a
        className="link"
        href={app.url}
        target="_blank"
        rel="noopener noreferrer"
      >
        App
        <LuArrowUpRight />
      </a>
    );
  }
  if (!app.canOpen) {
    return null;
  }
  return (
    <button
      type="button"
      id="openApp"
      className="link"
      aria-label="Start and open the app"
      onClick={app.open}
    >
      <LuPlay />
      App
    </button>
  );
}
