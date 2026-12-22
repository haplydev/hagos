import { Button } from '@devmoods/ui';
import { useEffect, useEffectEvent } from 'react';
import {
  LuCircleCheck,
  LuCircleDashed,
  LuGitMerge,
  LuLoaderCircle,
} from 'react-icons/lu';

import { api, RequestError, useAction, usePoll } from './api';
import { agentPath, int, type MergeState } from './model';
import { useVisible } from './platform';
import { Failure, useHub, useUI } from './ui';

const methods = new Map([
  ['squash', 'Squash and merge'],
  ['rebase', 'Rebase and merge'],
]);

// The hub asks GitHub, git and the agent each time, so look less often than
// at the terminal.
const lookMs = 15000;

function explain(error: RequestError, machine?: string) {
  if (machine && /page not found/i.test(error.message)) {
    return `Update Hagos on ${machine} to merge from here.`;
  }
  return error.message;
}

// Merges the PR, or says why it cannot be merged now. The hub checks it all
// again before it merges, so an old answer here can never merge by mistake.
export function MergeBox({
  pane,
  refresh,
}: {
  pane: string;
  refresh: () => Promise<void>;
}) {
  const hub = useHub();
  const { ask, toast, fail } = useUI();
  const action = useAction(fail);
  const look = usePoll(
    useVisible(),
    async (signal) => {
      const data = await api<MergeState>(
        `${agentPath(pane)}/merge`,
        undefined,
        45000,
        signal,
      );
      if (!data || !Array.isArray(data.blocks)) {
        throw new RequestError('Invalid response from your Mac');
      }
      return data;
    },
    lookMs,
  );
  const { data: merge, error } = look;
  const ended = !!merge && merge.state !== 'open';
  const ready = !!merge && !ended && !error && merge.blocks.length === 0;
  const label = methods.get(merge?.method ?? '') ?? 'Merge';

  const reload = useEffectEvent(() => void refresh());
  useEffect(() => {
    if (ended) {
      reload();
    }
  }, [ended]);

  async function submit() {
    if (!merge || !ready) {
      return;
    }
    const notes = (merge.notes ?? []).join('\n');
    if (
      !(await ask(
        `${label} #${int(merge.number)}?`,
        `It goes into ${merge.base}.${notes && `\n\n${notes}`}`,
        label,
      ))
    ) {
      return;
    }

    try {
      const done = await api(
        `${agentPath(pane)}/merge`,
        { head: merge.head },
        100000,
      );
      toast(done.message);
    } finally {
      void look.refresh();
      void refresh();
      void hub.refresh();
    }
  }

  if (ended) {
    return null;
  }
  return (
    <section className="mergeBox card" aria-label="Merge">
      {merge && !error && (
        <strong className={ready ? 'line approved' : 'line'}>
          {ready ? <LuCircleCheck /> : <LuCircleDashed />}
          {ready ? 'Ready to merge' : 'Not ready to merge'}
        </strong>
      )}
      {!merge && !error && (
        <strong className="line">
          <LuLoaderCircle className="spin" />
          Checking if it can merge…
        </strong>
      )}
      <Failure
        text={
          error &&
          explain(error, hub.state.agents.find((a) => a.pane === pane)?.machine)
        }
        retry={() => look.refresh()}
      />
      <div id="mergeWhy">
        {merge && !error && merge.blocks.length > 0 && (
          <ul>
            {merge.blocks.map((b) => (
              <li key={b.reason}>
                {String(b.reason)}
                {b.next && <small>{String(b.next)}</small>}
              </li>
            ))}
          </ul>
        )}
        {ready && (
          <p>
            Checks are green, the agent is done and everything is pushed.
            {merge.notes?.map((n) => (
              <span className="mergeNote" key={n}>
                {String(n)}
              </span>
            ))}
          </p>
        )}
      </div>
      <Button
        id="merge"
        className="primary"
        aria-describedby="mergeWhy"
        disabled={!ready || action.busy}
        onClick={() => action.run(submit)}
      >
        {action.busy ? <LuLoaderCircle className="spin" /> : <LuGitMerge />}
        {action.busy ? 'Merging' : label}
      </Button>
    </section>
  );
}
