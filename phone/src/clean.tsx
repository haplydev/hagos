import { LuLoaderCircle, LuTriangleAlert } from 'react-icons/lu';

import { api, useAction, usePoll } from './api';
import { useVisible } from './platform';
import { Failure, Sheet, useHub, useSheetOpen, useUI } from './ui';

interface Item {
  name: string;
  repo: string;
  why: string;
  path: string;
}

interface Plan {
  remove: Item[];
  keep: Item[];
}

const lines = (items: Item[]) =>
  items.map((i) => `${i.name} (${i.repo}) · ${i.why}`).join('\n');

// CleanSheet shows what gc would remove in all repos, and removes it when you
// say so. The check asks about every worktree, so it can take many seconds.
export function CleanSheet({ close }: { close: () => void }) {
  const { refresh } = useHub();
  const { toast, fail } = useUI();
  const visible = useVisible();
  const isOpen = useSheetOpen();
  // An error is a toast: it also shows when another page took the sheet away.
  const action = useAction(fail);

  // The hub runs one clean up at a time, and answers 409 to the next. That can
  // be a check from a sheet you just closed, so wait for it.
  const look = usePoll(
    // Not when it slides away: the next one would wait for that check.
    visible && isOpen && !action.busy,
    (signal) => api<Plan>('api/gc', undefined, 90000, signal),
    (_, err) => (err?.status === 409 ? 2000 : undefined),
  );
  const { data: plan, error } = look;
  const waiting = error?.status === 409;
  const checking = !action.busy && (look.busy || waiting || (!plan && !error));

  const n = plan?.remove.length ?? 0;
  const count = `${n} worktree${n === 1 ? '' : 's'}`;

  async function remove(items: Item[]) {
    const r = await api('api/gc', { paths: items.map((i) => i.path) }, 90000);
    close();
    toast(r.message);
    setTimeout(refresh, 1500);
  }

  return (
    <Sheet id="cleanSheet" title="Clean up" onClose={close} busy={action.busy}>
      {checking ? (
        <p className="line" role="status">
          <LuLoaderCircle className="spin" />
          {waiting
            ? 'Waiting for another clean up to finish…'
            : 'Checking all worktrees…'}
        </p>
      ) : error ? (
        <Failure text={error.message} retry={() => look.refresh()} />
      ) : (
        plan && (
          <>
            <div className="explain">
              {n
                ? `Remove\n${lines(plan.remove)}\n\nTheir agents stop, teardown runs and branches go.`
                : 'Nothing to clean up.'}
              {plan.keep.length > 0 && `\n\nKept\n${lines(plan.keep)}`}
            </div>
            {n > 0 && (
              <button
                id="cleanGo"
                className="row option danger"
                disabled={action.busy}
                onClick={() => action.run(() => remove(plan.remove))}
              >
                {action.busy ? (
                  <LuLoaderCircle className="spin" />
                ) : (
                  <LuTriangleAlert />
                )}
                <span className="fill">
                  {action.busy ? `Removing ${count}…` : `Remove ${count}`}
                </span>
              </button>
            )}
          </>
        )
      )}
    </Sheet>
  );
}
