import { Button, Input } from '@devmoods/ui';
import { useEffect, useState } from 'react';
import { LuCheck, LuPlus } from 'react-icons/lu';

import { api, message, RequestError, useAction, usePoll } from './api';
import { preferred, valid } from './composer';
import { store } from './model';
import { Failure, Search, Sheet, useHub, useUI } from './ui';

// A repo the workstream can have (POST workstreams/repos, and GET
// workstreams/{name}/repos for one that is there), the likely ones first.
interface Repo {
  path: string;
  name: string;
  ticked?: boolean;
  why?: string;
  // Its open pieces: it cannot go off the list now.
  open?: string;
}

// While you type, the hub is asked once you stop for a moment.
const typingMs = 700;
// So many matches of a search are shown.
const maxFound = 12;

// useRepos are the repos for goal, as the hub guesses them.
function useRepos(goal: string) {
  const [answer, setAnswer] = useState<{ goal: string; repos: Repo[] }>();
  const [error, setError] = useState('');
  const [again, setAgain] = useState(0);

  useEffect(() => {
    if (!goal) {
      return;
    }
    const ctl = new AbortController();
    const timer = setTimeout(async () => {
      try {
        const { repos } = await api<{ repos: Repo[] }>(
          'api/workstreams/repos',
          { goal },
          20000,
          ctl.signal,
        );
        if (!ctl.signal.aborted) {
          setAnswer({ goal, repos });
        }
      } catch (e) {
        if (!ctl.signal.aborted) {
          setError(message(e));
        }
      }
    }, typingMs);
    return () => {
      clearTimeout(timer);
      ctl.abort();
      setError(''); // it was about this look
    };
  }, [goal, again]);

  return {
    repos: answer?.repos ?? [],
    // The list is still the one for an earlier goal, or there is none.
    looking: !!goal && answer?.goal !== goal && !error,
    error,
    retry: () => setAgain((n) => n + 1),
  };
}

function RepoChip({
  repo,
  on,
  toggle,
}: {
  repo: Repo;
  on: boolean;
  toggle: () => void;
}) {
  return (
    <button
      type="button"
      className="repoChip"
      aria-pressed={on}
      data-repo={repo.path}
      disabled={!!repo.open}
      onClick={toggle}
    >
      {on ? <LuCheck /> : <LuPlus />}
      <span>
        <strong>{repo.name}</strong>
        <small>
          {repo.open ? `Open work: ${repo.open}` : repo.why || repo.path}
        </small>
      </span>
    </button>
  );
}

// The chips you tapped, by path. The others are as the hub gave them.
type Tapped = ReadonlyMap<string, boolean>;

// A repo with open work stays on.
const isOn = (r: Repo, tapped: Tapped) =>
  !!r.open || (tapped.get(r.path) ?? !!r.ticked);

// The repos as chips you tap on and off: the likely ones, and a search for
// the rest.
function RepoPicker({
  repos,
  tapped,
  setTapped,
}: {
  repos: Repo[];
  tapped: Tapped;
  setTapped: (tapped: Tapped) => void;
}) {
  const [term, setTerm] = useState('');

  // One you tapped stays, also when it is off again.
  const likely = repos.filter(
    (r) => isOn(r, tapped) || r.why || tapped.has(r.path),
  );
  const search = term.trim().toLowerCase();
  const found = search
    ? repos.filter(
        (r) =>
          !likely.includes(r) &&
          `${r.name} ${r.path}`.toLowerCase().includes(search),
      )
    : [];

  function toggle(r: Repo) {
    setTapped(new Map(tapped).set(r.path, !isOn(r, tapped)));
    if (found.includes(r)) {
      setTerm('');
    }
  }

  const chips = (list: Repo[]) =>
    list.map((r) => (
      <RepoChip
        key={r.path}
        repo={r}
        on={isOn(r, tapped)}
        toggle={() => toggle(r)}
      />
    ));

  return (
    <>
      {likely.length > 0 && (
        <div className="repoChips" id="streamLikely">
          {chips(likely)}
        </div>
      )}
      {repos.length > likely.length && (
        <div
          role="presentation"
          onKeyDown={(e) => {
            // Enter takes the first match, and does not send the form.
            if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
              e.preventDefault();
              if (found.length > 0) {
                toggle(found[0]);
              }
            }
          }}
        >
          <Search value={term} set={setTerm} placeholder="Find another repo" />
        </div>
      )}
      {search && (
        <div className="repoChips" id="streamFound">
          {chips(found.slice(0, maxFound))}
          {found.length === 0 && (
            <p className="hint">No other repo has that name.</p>
          )}
          {found.length > maxFound && (
            <p className="hint">
              {found.length - maxFound} more. Type more of the name.
            </p>
          )}
        </div>
      )}
    </>
  );
}

const pickedHint = (n: number) =>
  n
    ? `The lead may work in ${n} ${n === 1 ? 'repo' : 'repos'}. Tap to change.`
    : 'Pick the repos it is about.';

// Starts a workstream: the goal, and the repos as chips you tap on and off.
export function NewStreamSheet({ close }: { close: () => void }) {
  const { state, refresh } = useHub();
  const { toast } = useUI();
  const action = useAction();
  const [text, setText] = useState(() => store.get('streamGoal'));
  const goal = text.trim();
  const { repos, looking, error, retry } = useRepos(goal);
  const [tapped, setTapped] = useState<Tapped>(new Map());
  const picked = repos.filter((r) => isOn(r, tapped));

  async function start() {
    const { agent, model, effort } = valid(state, preferred(state));
    const r = await api(
      'api/workstreams',
      {
        goal,
        repos: picked.map((p) => p.path),
        left: repos
          .filter((p) => p.ticked && !isOn(p, tapped))
          .map((p) => p.path),
        harness: agent,
        model,
        effort,
      },
      20000,
    );
    store.set('streamGoal', '');
    close();
    toast(r.message);
    void refresh();
  }

  return (
    <Sheet
      id="streamSheet"
      title="New workstream"
      description="One goal in more repos. A lead agent writes a plan, and starts nothing before you say go."
      onClose={close}
      busy={action.busy}
    >
      <form
        id="streamForm"
        onSubmit={(e) => {
          e.preventDefault();
          void action.run(start);
        }}
      >
        <fieldset className="fields" disabled={action.busy}>
          <Input
            multiline
            autoGrow
            rows={3}
            id="streamGoal"
            label="Goal"
            placeholder="What should be true when all of it is done?"
            data-focus=""
            value={text}
            onChange={(e) => {
              setText(e.target.value);
              store.set('streamGoal', e.target.value);
            }}
          />
          {goal && (
            <div role="group" aria-label="Repos" className="streamRepos">
              <p className="hint" role="status">
                {looking
                  ? 'Looking for the repos…'
                  : !error && pickedHint(picked.length)}
              </p>
              <Failure text={error} retry={retry} />
              <RepoPicker repos={repos} tapped={tapped} setTapped={setTapped} />
            </div>
          )}
          <Failure text={action.error} />
          <Button
            id="streamStart"
            className="primary"
            type="submit"
            disabled={!goal || looking || !!error || !picked.length}
            isPending={action.busy}
          >
            Start the lead
          </Button>
        </fieldset>
      </form>
    </Sheet>
  );
}

// Changes the repos of the workstream called name, with the same chips.
export function StreamReposSheet({
  name,
  close,
  changed,
}: {
  name: string;
  close: () => void;
  changed: () => void;
}) {
  const { toast } = useUI();
  const action = useAction();
  const path = `api/workstreams/${encodeURIComponent(name)}/repos`;
  const look = usePoll(true, async (signal) => {
    const data = await api<{ repos: Repo[] }>(path, undefined, 20000, signal);
    if (!Array.isArray(data?.repos)) {
      throw new RequestError('Invalid response from your Mac');
    }
    return data.repos;
  });
  const repos = look.data ?? [];
  const [tapped, setTapped] = useState<Tapped>(new Map());

  // Only what you changed goes to the hub, so a repo the lead adds meanwhile
  // stays.
  const picked = repos.filter((r) => isOn(r, tapped));
  const add = picked.filter((r) => !r.ticked);
  const remove = repos.filter((r) => r.ticked && !isOn(r, tapped));

  async function save() {
    const paths = (list: Repo[]) => list.map((r) => r.path);
    try {
      const r = await api(
        path,
        { add: paths(add), remove: paths(remove) },
        45000,
      );
      close();
      toast(r.message);
      changed();
    } catch (e) {
      void look.refresh(); // it can have open work now
      throw e;
    }
  }

  return (
    <Sheet
      id="streamReposSheet"
      title="Repos"
      description="The lead starts work only in these. It is told what you change."
      onClose={close}
      busy={action.busy}
    >
      <form
        id="streamReposForm"
        onSubmit={(e) => {
          e.preventDefault();
          void action.run(save);
        }}
      >
        <fieldset className="fields" disabled={action.busy}>
          <div role="group" aria-label="Repos" className="streamRepos">
            <p className="hint" role="status">
              {look.data
                ? pickedHint(picked.length)
                : !look.error && 'Looking for the repos…'}
            </p>
            <Failure text={look.error?.message} retry={() => look.refresh()} />
            <RepoPicker repos={repos} tapped={tapped} setTapped={setTapped} />
          </div>
          <Failure text={action.error} />
          <Button
            id="streamReposSave"
            className="primary"
            type="submit"
            disabled={!picked.length || !(add.length + remove.length)}
            isPending={action.busy}
          >
            Save
          </Button>
        </fieldset>
      </form>
    </Sheet>
  );
}
