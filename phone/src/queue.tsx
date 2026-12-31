import {
  Button,
  Input,
  LinkOverlay,
  ListGroup,
  ListGroupItem,
} from '@devmoods/ui';
import { useState } from 'react';
import {
  LuArrowDown,
  LuArrowUp,
  LuArrowUpToLine,
  LuEllipsis,
  LuHourglass,
  LuLoaderCircle,
  LuPencil,
  LuTrash2,
} from 'react-icons/lu';

import { api, useAction } from './api';
import { ago, statusLabels, type QueueItem } from './model';
import {
  Failure,
  Sheet,
  SheetSlot,
  Tag,
  useHub,
  useUI,
  type Action,
} from './ui';

function useQueueChange() {
  const { refresh } = useHub();
  const { toast } = useUI();
  return async (q: QueueItem, action: string, text?: string) => {
    try {
      const result = await api(`api/queue/${q.id}/${action}`, {
        version: q.version,
        text,
      });
      toast(result.message);
    } finally {
      // The item might have started, or changed on another device.
      void refresh();
    }
  };
}

function EditPrompt({ item, close }: { item: QueueItem; close: () => void }) {
  const [text, setText] = useState(item.task);
  const action = useAction();
  const change = useQueueChange();
  async function save() {
    await change(item, 'edit', text);
    close();
  }

  return (
    <Sheet
      id="queueEdit"
      title={`Edit prompt · #${item.id}`}
      description={`${item.repo} · This task can start while you edit.`}
      onClose={close}
      busy={action.busy}
    >
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void action.run(save);
        }}
      >
        <fieldset className="fields" disabled={action.busy}>
          <Input
            multiline
            rows={6}
            label="Prompt"
            id="queuePrompt"
            data-focus=""
            value={text}
            onChange={(e) => setText(e.target.value)}
          />
          <Failure text={action.error} />
          <Button
            type="submit"
            className="primary"
            isPending={action.busy}
            disabled={!text.trim() || text.trim() === item.task}
          >
            Save prompt
          </Button>
        </fieldset>
      </form>
    </Sheet>
  );
}

// Keep the editor and its text even if the last item leaves during a poll.
export function Queue() {
  const { state } = useHub();
  const { choose, ask, fail } = useUI();
  const [editing, setEditing] = useState<QueueItem>();
  const action = useAction(fail);
  const change = useQueueChange();
  const items = state.queue;
  const failed = items.find((q) => q.status === 'failed');

  async function manage(q: QueueItem) {
    const waiting = items.filter((item) => item.status === 'waiting');
    const index = waiting.indexOf(q);
    const actions: Action[] = [];
    if (index > 0) {
      actions.push({
        id: 'front',
        label: 'Move to front',
        icon: <LuArrowUpToLine />,
        description: 'First in line when there’s room and the task is ready.',
      });
    }
    if (index > 1) {
      actions.push({ id: 'up', label: 'Move up', icon: <LuArrowUp /> });
    }
    if (index >= 0 && index < waiting.length - 1) {
      actions.push({ id: 'down', label: 'Move down', icon: <LuArrowDown /> });
    }
    if (q.editable) {
      actions.push({ id: 'edit', label: 'Edit prompt', icon: <LuPencil /> });
    }
    actions.push({
      id: 'remove',
      label: 'Remove from queue',
      icon: <LuTrash2 />,
      intent: 'danger',
    });

    const summary = q.task.length > 200 ? `${q.task.slice(0, 200)}…` : q.task;
    const selected = await choose({
      title: `#${q.id} · ${q.repo}`,
      message: summary,
      actions,
    });
    if (!selected) {
      return;
    }
    if (selected === 'edit') {
      setEditing(q);
      return;
    }
    if (selected === 'remove') {
      const warning = q.loop
        ? 'This skips all pending runs of this loop. Its schedule stays the same.'
        : q.needed
          ? 'Other tasks are waiting for this one. They may fail to start.'
          : '';
      if (
        !(await ask(
          `Remove #${q.id} from the queue?`,
          [warning, summary].filter(Boolean).join(' '),
          'Remove',
          true,
        ))
      ) {
        return;
      }
    }
    await change(q, selected);
  }

  return (
    <>
      {(!!items.length || !!state.queueError) && (
        <section id="queue">
          <h2 className="sectionTitle">
            <LuHourglass />
            Queue {!!items.length && <span>{items.length}</span>}
          </h2>
          <Failure text={state.queueError} />
          {!!items.length && (
            <ListGroup>
              {items.map((q) => (
                <ListGroupItem
                  className="queued"
                  key={`${q.id}/${q.added}`}
                  data-queue={q.id}
                >
                  <div className="line">
                    <strong className="fill clamp">{q.task}</strong>
                    <Tag className={q.status === 'failed' ? 'danger' : ''}>
                      {q.status === 'starting' && (
                        <LuLoaderCircle className="spin" />
                      )}
                      {statusLabels[q.status] || q.status}
                    </Tag>
                    {state.manageQueue &&
                      q.version &&
                      q.status !== 'starting' && (
                        <LinkOverlay
                          as="button"
                          className="icon"
                          aria-label={`Manage queued task #${q.id}`}
                          disabled={action.busy}
                          onClick={() => action.run(() => manage(q))}
                        >
                          <LuEllipsis />
                        </LinkOverlay>
                      )}
                  </div>
                  <small>
                    {[`#${q.id}`, q.repo, q.on && `on ${q.on}`, ago(q.added)]
                      .filter(Boolean)
                      .join(' · ')}
                  </small>
                  {q.failed ? (
                    <Failure text={`Could not start: ${q.failed}`} />
                  ) : (
                    q.waits && <small className="why">Waits: {q.waits}</small>
                  )}
                </ListGroupItem>
              ))}
            </ListGroup>
          )}
          {failed && (
            <small className="queueHint">
              In a terminal, hagos queue start {failed.id} tries again and hagos
              queue rm {failed.id} drops it.
            </small>
          )}
        </section>
      )}
      <SheetSlot value={editing}>
        {(item) => (
          <EditPrompt item={item} close={() => setEditing(undefined)} />
        )}
      </SheetSlot>
    </>
  );
}
