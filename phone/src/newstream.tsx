import { Button, Input } from '@devmoods/ui';
import { useEffect, useState } from 'react';
import { LuCheck, LuPlus } from 'react-icons/lu';

import { api, message, useAction } from './api';
import { preferred, valid } from './composer';
import { store } from './model';
import { Failure, Search, Sheet, useHub, useUI } from './ui';

// A repo the workstream can have (POST workstreams/repos), the likely ones
// first.
interface Repo {
  path: string;
  name: string;
  ticked?: boolean;
  why?: string;
}

// While you type, the hub is asked once you stop for a moment.
const typingMs = 700;
// So many matches of a search are shown.
const maxFound = 12;

// useRepos are the repos for goal, as the hub guesses them.
function useRepos(goal: string) {
  const [answer, setAnswer] = useState<{ goal: string; repos: Repo[] }>();
  const [failed, setFailed] = useState<{ goal: string; why: string }>();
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
          setFailed({ goal, why: message(e) });
        }
      }
    }, typingMs);
    return () => {
      clearTimeout(timer);
      ctl.abort();
    };
  }, [goal, again]);

  const error = failed?.goal === goal ? failed.why : undefined;
  return {
    repos: answer?.repos ?? [],
    // The list is still the one for an earlier goal, or there is none.
    looking: !!goal && answer?.goal !== goal && !error,
    error,
    retry: () => {
      setFailed(undefined);
      setAgain((n) => n + 1);
    },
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
      onClick={toggle}
    >
      {on ? <LuCheck /> : <LuPlus />}
      <span>
        <strong>{repo.name}</strong>
        <small>{repo.why || repo.path}</small>
      </span>
    </button>
  );
}

// Starts a workstream: the goal, and the repos as chips you tap on and off.
export function NewStreamSheet({ close }: { close: () => void }) {
  const { state, refresh } = useHub();
  const { toast } = useUI();
  const action = useAction();
  const [text, setText] = useState(() => store.get('streamGoal'));
  const goal = text.trim();
  const { repos, looking, error, retry } = useRepos(goal);
  // The chips you tapped, by path. The others follow the guess.
  const [tapped, setTapped] = useState<ReadonlyMap<string, boolean>>(new Map());
  const [term, setTerm] = useState('');

  const isOn = (r: Repo) => tapped.get(r.path) ?? !!r.ticked;
  const picked = repos.filter(isOn);
  // One you tapped stays, also when it is off again.
  const likely = repos.filter((r) => isOn(r) || r.why || tapped.has(r.path));
  const search = term.trim().toLowerCase();
  const found = search
    ? repos.filter(
        (r) =>
          !likely.includes(r) &&
          `${r.name} ${r.path}`.toLowerCase().includes(search),
      )
    : [];

  function toggle(r: Repo) {
    setTapped(new Map(tapped).set(r.path, !isOn(r)));
    if (found.includes(r)) {
      setTerm('');
    }
  }

  async function start() {
    const { agent, model, effort } = valid(state, preferred(state));
    const r = await api(
      'api/workstreams',
      {
        goal,
        repos: picked.map((p) => p.path),
        left: repos.filter((p) => p.ticked && !isOn(p)).map((p) => p.path),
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

  const chips = (list: Repo[]) =>
    list.map((r) => (
      <RepoChip key={r.path} repo={r} on={isOn(r)} toggle={() => toggle(r)} />
    ));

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
                  : !error &&
                    (picked.length
                      ? `The lead may work in ${picked.length} ${picked.length === 1 ? 'repo' : 'repos'}. Tap to change.`
                      : 'Pick the repos it is about.')}
              </p>
              <Failure text={error} retry={retry} />
              {likely.length > 0 && (
                <div className="repoChips" id="streamLikely">
                  {chips(likely)}
                </div>
              )}
              {repos.length > likely.length && (
                <div
                  role="presentation"
                  onKeyDown={(e) => {
                    // Enter takes the first match, and does not start.
                    if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
                      e.preventDefault();
                      if (found.length > 0) {
                        toggle(found[0]);
                      }
                    }
                  }}
                >
                  <Search
                    value={term}
                    set={setTerm}
                    placeholder="Find another repo"
                  />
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
            </div>
          )}
          <Failure text={action.error} />
          <Button
            id="streamStart"
            className="primary"
            type="submit"
            disabled={!goal || looking || !picked.length}
            isPending={action.busy}
          >
            Start the lead
          </Button>
        </fieldset>
      </form>
    </Sheet>
  );
}
