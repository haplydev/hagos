import { Skeleton, useHotkeys } from '@devmoods/ui';
import { useState, type RefObject } from 'react';

import { Composer, Drafts } from './composer';
import { Recent, type History } from './github';
import { show } from './navigation';
import { UsageSection, type Usage } from './usage';

// The page beside the list when nothing is open: new work, and what the
// phone shows above and below its list.
export function HomePane({
  ready,
  composerKey,
  onDraft,
  onNewRepo,
  usage,
  archive,
}: {
  ready: boolean;
  // A new key makes the task box read the draft you picked.
  composerKey: number;
  onDraft: () => void;
  onNewRepo: () => void;
  usage?: Usage;
  archive: History;
}) {
  // The task box and the drafts share the text, so the one waits while the
  // other sends or saves it. The box with the draft in it has a new key, and
  // is ready at once.
  const [sending, setSending] = useState(false);
  const [savingKey, setSavingKey] = useState<number>();

  return (
    <section id="homePane" className="page">
      <div className="scroll">
        <div className="wrap">
          <h1>New work</h1>
          {ready ? (
            <>
              <div className="card">
                <Composer
                  key={composerKey}
                  inline
                  disabled={savingKey === composerKey}
                  onBusy={setSending}
                  close={() => {}}
                  onNewRepo={onNewRepo}
                />
              </div>
              <Drafts
                open={onDraft}
                disabled={sending}
                onBusy={(busy) => setSavingKey(busy ? composerKey : undefined)}
              />
              <div className="columns">
                <Recent archive={archive} />
                <UsageSection usage={usage} />
              </div>
              <p className="shortcuts">
                <kbd>N</kbd> New work <kbd>/</kbd> Search <kbd>J</kbd>{' '}
                <kbd>K</kbd> Next and previous agent <kbd>Enter</kbd> Reply{' '}
                <kbd>Esc</kbd> Back
              </p>
            </>
          ) : (
            <Skeleton height={230} />
          )}
        </div>
      </div>
    </section>
  );
}

// Opens the agent after (1) or before (-1) the open one, in the order the
// list shows them: filtered, and without collapsed repos.
function step(list: HTMLElement | null, by: 1 | -1) {
  const rows = [
    ...(list?.querySelectorAll<HTMLAnchorElement>('a.agent') ?? []),
  ].filter((a) => a.checkVisibility());
  const at = rows.findIndex((a) => a.ariaCurrent === 'page');
  const next = at < 0 ? rows.at(by > 0 ? 0 : -1) : rows[at + by];
  if (next) {
    show(next.getAttribute('href')!);
    next.focus();
  }
}

// The keys for a wide screen, listed at the bottom of HomePane. The list
// has / itself (agents.tsx), and Escape is in Page.
export function useShortcuts(
  enabled: boolean,
  list: RefObject<HTMLElement | null>,
  compose: () => void,
) {
  useHotkeys('n', compose, { enabled });
  useHotkeys(['j', 'k'], (_, key) => step(list.current, key === 'j' ? 1 : -1), {
    enabled,
  });
  useHotkeys(
    ['down', 'up'],
    (_, key) => step(list.current, key === 'down' ? 1 : -1),
    { enabled, target: list },
  );
}
