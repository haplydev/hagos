import { Button, Input, Select } from '@devmoods/ui';
import { useState } from 'react';
import {
  LuArrowUpRight,
  LuChevronDown,
  LuHourglass,
  LuLoaderCircle,
  LuPause,
  LuPlay,
  LuPlus,
  LuRepeat2,
  LuTrash2,
  LuX,
} from 'react-icons/lu';

import { api, message, useAction, usePoll } from './api';
import {
  ago,
  agentLink,
  store,
  webURL,
  type Job,
  type Loop,
  type QueueItem,
  type Repeat,
} from './model';
import { haptic } from './platform';
import { Failure, Sheet, useHub, useUI, type Option } from './ui';

const onceWarning =
  'A new agent starts in a new worktree and uses tokens. No schedules will change.';
function useLoops() {
  const { state, refresh, newLoop } = useHub();
  const { choose, ask, toast, fail } = useUI();
  const action = useAction(fail);
  function finish(r: { message: string }) {
    toast(r.message);
    void refresh();
  }
  async function once(repo: string, name: string, template?: boolean) {
    finish(await api('api/loops/once', { repo, name, template }));
  }
  async function turn(repo: string, name: string, on: boolean) {
    const args = { repo, name, on };
    const r = await api<{ message: string; confirm?: string }>('api/loops', {
      ...args,
      force: false,
    });
    if (r.confirm) {
      if (
        await ask(
          `Remove ${name}?`,
          `${r.confirm}. Remove it all?`,
          'Remove all',
          true,
        )
      ) {
        finish(await api('api/loops', { ...args, force: true }));
      }
    } else {
      finish(r);
    }
  }
  async function pickRepo(title: string) {
    const repos = state.repos;
    if (repos.length <= 1) {
      return repos[0];
    }
    const index = await choose(
      title,
      'Which repo?',
      repos.map((r) => [r]),
    );
    if (index >= 0) {
      return repos[index];
    }
  }
  async function runTemplate(name: string) {
    const repo = await pickRepo(`Run ${name} once`);
    if (
      repo &&
      (await ask(`Run ${name} once?`, `${repo}\n\n${onceWarning}`, 'Run once'))
    ) {
      await once(repo, name, true);
    }
  }
  async function add() {
    const repo = await pickRepo('Add a loop');
    if (!repo) {
      return;
    }
    const { loops } = await api<{
      loops: { name: string; schedule: string }[];
    }>(`api/loops/choices?repo=${encodeURIComponent(repo)}`);
    if (!loops?.length) {
      newLoop({ repo });
      return;
    }
    const opts = loops.map<Option>((l) => [
      l.name,
      false,
      l.schedule,
      LuRepeat2,
    ]);
    const i = await choose(`Loops for ${repo}`, '', [
      ...opts,
      [
        'New loop…',
        false,
        'Describe the work and Claude writes the template.',
        LuPlus,
      ],
    ]);
    if (i < 0) {
      return;
    }
    if (i === loops.length) {
      newLoop({ repo });
      return;
    }
    const { name, schedule } = loops[i];
    const k = await choose(name, repo, [
      ['Turn on', false, schedule],
      ['Run once', false, onceWarning],
    ]);
    if (k === 0) {
      await turn(repo, name, true);
    }
    if (k === 1) {
      await once(repo, name);
    }
  }
  async function save(j: Job, act: string) {
    const name = j.loop!;
    if (
      act === 'once' &&
      !(await ask(`Run ${name} once?`, onceWarning, 'Run once'))
    ) {
      return;
    }
    const r = await api(`api/loops/new/${encodeURIComponent(j.id)}`, {});
    try {
      if (act === 'on') {
        await turn(j.repo, name, true);
      } else if (act === 'once') {
        await once(j.repo, name);
      } else {
        finish(r);
      }
    } catch (e) {
      void refresh();
      fail(`Template saved. ${message(e)}`);
    }
  }
  return { ...action, turn, add, save, once, runTemplate, finish };
}

export function AddLoop() {
  const a = useLoops();
  return (
    <button
      id="addLoop"
      className="link"
      disabled={a.busy}
      onClick={() => a.run(a.add)}
    >
      {a.busy ? <LuLoaderCircle className="spin" /> : <LuPlus />}Add loop
    </button>
  );
}

function loopPath(l: Loop) {
  return `api/loops/${l.key.split('/').map(encodeURIComponent).join('/')}/`;
}

function PromptButton({ target }: { target: Loop | string }) {
  const { viewPrompt } = useHub();
  const name = typeof target === 'string' ? `template ${target}` : target.key;
  return (
    <button
      className="link"
      data-loop-act="prompt"
      aria-label={`View prompt for ${name}`}
      onClick={() => viewPrompt(target)}
    >
      Prompt
    </button>
  );
}

export function LoopPromptSheet({
  target,
  close,
}: {
  target: Loop | string;
  close: () => void;
}) {
  const template = typeof target === 'string';
  const path = template
    ? `api/loops/templates/${encodeURIComponent(target)}`
    : `${loopPath(target)}prompt`;
  const { data, error, busy, refresh } = usePoll(true, (signal) =>
    api<{ prompt: string }>(path, undefined, 10000, signal),
  );
  return (
    <Sheet
      id="promptSheet"
      title={template ? 'Template prompt' : 'Loop prompt'}
      description={template ? target : target.key}
      onClose={close}
    >
      {busy ? (
        <div role="status">Loading prompt…</div>
      ) : error ? (
        <Failure text={error.message} retry={refresh} />
      ) : (
        <div className="full">{data?.prompt}</div>
      )}
    </Sheet>
  );
}

export function LoopTemplates({ names }: { names: string[] }) {
  const a = useLoops();
  const [expanded, setExpanded] = useState(false);
  const more = names.length > 5;
  return (
    <section className="templates">
      <h2 className="sectionTitle">
        Templates <span>{names.length}</span>
      </h2>
      <small>Run in any repo without changing its schedule.</small>
      <div className="card list">
        {(more && !expanded ? names.slice(0, 4) : names).map((name) => (
          <div className="line" key={name}>
            <button
              className="row option fill"
              data-template={name}
              disabled={a.busy}
              onClick={() => a.run(() => a.runTemplate(name))}
            >
              <LuRepeat2 />
              <strong className="fill">{name}</strong>
              <span className="link">
                <LuPlay /> Run once
              </span>
            </button>
            <PromptButton target={name} />
          </div>
        ))}
        {more && (
          <button
            className="link"
            aria-expanded={expanded}
            onClick={() => setExpanded(!expanded)}
          >
            {expanded ? 'Show fewer' : `Show all ${names.length} templates`}
            <LuChevronDown className="chevron" />
          </button>
        )}
      </div>
    </section>
  );
}

export function LoopRow({ loop: l }: { loop: Loop }) {
  const { refresh } = useHub();
  const { ask, fail } = useUI();
  const [open, setOpen] = useState(false);
  const a = useLoops();
  const path = loopPath(l);
  function toggle() {
    setOpen(!open);
    haptic();
    if (!open && l.unread) {
      void api(`${path}read`, {}).then(refresh, fail);
    }
  }
  async function act(key: string) {
    if (
      key === 'remove' &&
      !(await ask(
        `Remove ${l.name}?`,
        `It stops running for ${l.repo}. Open PRs and reports stay.`,
        'Remove',
        true,
      ))
    ) {
      return;
    }
    if (key === 'add' || key === 'remove') {
      return a.turn(l.repo, l.name, key === 'add');
    }
    if (key === 'once') {
      if (await ask(`Run ${l.name} once?`, onceWarning, 'Run once')) {
        await a.once(l.repo, l.name);
      }
      return;
    }
    if (
      key === 'run' &&
      !(await ask(
        `Run ${l.name} now?`,
        'A new agent starts in a new worktree and uses tokens.',
        'Run now',
      ))
    ) {
      return;
    }
    a.finish(await api(path + key, {}));
  }
  const costs =
    l.week &&
    l.week !== '-' &&
    [l.today && l.today !== '-' && `${l.today} today`, `${l.week} in 7 days`]
      .filter(Boolean)
      .join(', ');
  const details = [
    l.schedule,
    l.next,
    l.skipped,
    l.machine,
    l.busy > 0 && `${l.busy} running`,
    l.prs > 0 && `${l.prs} open PR${l.prs === 1 ? '' : 's'}`,
    costs,
  ];
  const result =
    (l.last?.text || '')
      .trim()
      .replace(/^[#*`\s]*result:.*\n?/i, '')
      .trim() || '(no text)';
  const control = (key: string, label: string, icon?: React.ReactNode) => (
    <button
      data-loop-act={key}
      className={`link ${key === 'remove' ? 'danger' : ''}`}
      disabled={a.busy}
      onClick={() => a.run(() => act(key))}
    >
      {icon}
      {label}
    </button>
  );
  return (
    <div className="loop" data-loop={l.key}>
      <button className="loopBody" onClick={toggle} aria-expanded={open}>
        <span className="line">
          <LuRepeat2 />
          <strong className="fill">{l.name}</strong>
          {l.unread > 0 && (
            <span className="tag unread">{l.unread} unread</span>
          )}
          <LuChevronDown className="chevron" />
        </span>
        <small>{details.filter(Boolean).join(' · ')}</small>
        {l.last && (
          <span className="report">
            <small>
              {l.last_kind || 'Last run'} · {ago(l.last.started)}
            </small>
            <span className={open ? 'full' : 'clamp'}>{result}</span>
          </span>
        )}
      </button>
      <div className="loopActions">
        {l.can_run && (
          <>
            {control('run', 'Run now', <LuPlay />)}
            {l.paused
              ? control('resume', 'Resume')
              : control('pause', 'Pause', <LuPause />)}
          </>
        )}
        <PromptButton target={l} />
        {webURL(l.last?.pr) && (
          <a
            className="link"
            href={webURL(l.last?.pr)}
            target="_blank"
            rel="noopener noreferrer"
          >
            PR
            <LuArrowUpRight />
          </a>
        )}
        {l.on ? (
          control('remove', 'Remove', <LuTrash2 />)
        ) : (
          <>
            {control('add', 'Turn on')}
            {control('once', 'Run once')}
          </>
        )}
      </div>
    </div>
  );
}

export function LoopSheet({
  repeat,
  close,
}: {
  repeat: Repeat;
  close: () => void;
}) {
  const { refresh } = useHub();
  const { toast } = useUI();
  const action = useAction();
  const { repo, at } = repeat;
  const [name, setName] = useState(repeat.name ?? store.get('loopName'));
  const [want, setWant] = useState(repeat.prompt ?? store.get('loopWant'));
  const slug = name
    .trim()
    .toLowerCase()
    .replace(/[\s_]+/g, '-');
  async function submit(every: string) {
    if (!slug || !want.trim()) {
      return;
    }
    const r = await api('api/loops/new', {
      repo,
      name: slug,
      want: want.trim(),
      every,
      at,
    });
    if (!at) {
      store.set('loopWant', '');
      store.set('loopName', '');
    }
    close();
    toast(r.message);
    void refresh();
  }
  return (
    <Sheet
      id="loopSheet"
      title={at ? 'Make it a loop?' : 'New loop'}
      onClose={close}
      busy={action.busy}
      description={<>{repo} · Review the template before saving it.</>}
    >
      <form
        id="loopForm"
        onSubmit={(e) => {
          e.preventDefault();
          const every = String(new FormData(e.currentTarget).get('every'));
          void action.run(() => submit(every));
        }}
      >
        <fieldset className="fields" disabled={action.busy}>
          <Input
            label="Name"
            id="loopName"
            data-focus={!at ? '' : undefined}
            placeholder="ux or deps"
            value={name}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            maxLength={30}
            onChange={(e) => {
              setName(e.target.value);
              if (!at) {
                store.set('loopName', e.target.value);
              }
            }}
          />
          <Input
            multiline
            autoGrow
            rows={3}
            id="loopWant"
            label="What should it do on each run?"
            placeholder="Claude writes a template from this…"
            value={want}
            onChange={(e) => {
              setWant(e.target.value);
              if (!at) {
                store.set('loopWant', e.target.value);
              }
            }}
          />
          <Select
            label="How often"
            id="loopOften"
            name="every"
            data-focus={at ? '' : undefined}
            defaultValue={at ? 'day' : ''}
          >
            <option value="">Let Claude pick</option>
            <option value="day">Every day</option>
            <option value="week">Every week</option>
            <option value="merge">After each merge</option>
          </Select>
          <Failure text={action.error} />
          <Button
            type="submit"
            className="primary"
            id="loopGo"
            disabled={!slug || !want.trim()}
            isPending={action.busy}
          >
            Write template
          </Button>
        </fieldset>
      </form>
    </Sheet>
  );
}

function log(j: Job) {
  const lines = j.log.trim().split('\n');
  const last = lines.slice(-12);
  const errors =
    j.status === 'failed'
      ? lines
          .filter(
            (l) =>
              /error|failed|!!|not found|denied/i.test(l) && !last.includes(l),
          )
          .slice(-8)
      : [];
  return [...errors, ...(errors.length ? ['…'] : []), ...last].join('\n');
}
function JobCard({ job: j, dismiss }: { job: Job; dismiss: () => void }) {
  const { state } = useHub();
  const a = useLoops();
  const draft = j.loop && j.status === 'done' && !j.saved;
  const agent = j.name && state.agents.find((x) => x.name === j.name);
  const running = j.status === 'running';
  const label = j.saved
    ? 'Saved'
    : draft
      ? 'Draft'
      : running
        ? j.loop
          ? 'Writing'
          : 'Starting'
        : j.status === 'done'
          ? j.repoOnly
            ? 'Created'
            : 'Started'
          : j.status === 'queued'
            ? 'Queued'
            : j.status;
  return (
    <div className="card job">
      <div className="line">
        <strong className="fill">{j.text}</strong>
        <span className={`tag ${j.status === 'failed' ? 'danger' : ''}`}>
          {running && <LuLoaderCircle className="spin" />}
          {label}
        </span>
        {!running && j.status !== 'waiting' && (
          <button
            className="icon"
            aria-label={draft ? 'Throw away' : 'Dismiss'}
            disabled={a.busy}
            onClick={dismiss}
          >
            <LuX />
          </button>
        )}
      </div>
      <small>
        {agent ? (
          <a href={agentLink(agent.pane)}>{agent.name} · </a>
        ) : (
          j.name && `${j.name} · `
        )}
        {j.repo} · {ago(j.started)}
      </small>
      {j.warnings?.map((w, i) => (
        // oxlint-disable-next-line react/no-array-index-key -- Log lines can repeat and never reorder.
        <Failure key={i} text={w} />
      ))}
      {draft ? (
        <>
          <pre>{j.draft}</pre>
          <div className="loopActions">
            {[
              ['on', 'Save and turn on'],
              ['once', 'Save and run once'],
              ['save', 'Save'],
            ].map(([act, actionLabel]) => (
              <button
                className="link"
                key={act}
                disabled={a.busy}
                onClick={() => a.run(() => a.save(j, act))}
              >
                {actionLabel}
              </button>
            ))}
          </div>
        </>
      ) : (
        j.status !== 'done' && j.log && <pre>{log(j)}</pre>
      )}
    </div>
  );
}

export function Jobs() {
  const { state } = useHub();
  const [hidden, setHidden] = useState(() => store.list<string>('dismissed'));
  function dismiss(id: string) {
    const next = [...hidden, id].slice(-50);
    setHidden(next);
    store.set('dismissed', JSON.stringify(next));
  }
  const jobs = state.jobs.filter(
    (j) =>
      !hidden.includes(j.id) &&
      !inQueue(j, state.queue) &&
      (!['done', 'queued'].includes(j.status) ||
        j.warnings?.length ||
        (j.draft && !j.saved) ||
        Date.now() - Date.parse(j.started) < 900000),
  );
  if (!jobs.length) {
    return null;
  }
  return (
    <section id="jobs">
      <h2 className="sectionTitle">
        {jobs.some((j) => ['waiting', 'running'].includes(j.status))
          ? 'Starting'
          : 'Recent starts'}
      </h2>
      {jobs.map((j) => (
        <JobCard key={j.id} job={j} dismiss={() => dismiss(j.id)} />
      ))}
    </section>
  );
}

// inQueue tells whether the Queue section shows this start. Queue numbers
// start again at 1 once the queue is empty, so the item must also be newer
// than the start.
function inQueue(j: Job, queue: QueueItem[]) {
  return (
    j.status === 'queued' &&
    queue.some(
      (q) => q.id === j.queue && Date.parse(q.added) >= Date.parse(j.started),
    )
  );
}
const queueLabels: Record<string, string> = {
  waiting: 'Waiting',
  starting: 'Starting',
  failed: 'Failed',
};
// Queue shows the work that waits for room on a machine (hagos queue).
export function Queue() {
  const { state } = useHub();
  const items = state.queue;
  if (!items.length && !state.queueError) {
    return null;
  }
  const failed = items.filter((q) => q.status === 'failed');
  return (
    <section id="queue">
      <h2 className="sectionTitle">
        <LuHourglass />
        Queue {!!items.length && <span>{items.length}</span>}
      </h2>
      <Failure text={state.queueError} />
      {!!items.length && (
        <div className="list card">
          {items.map((q) => (
            <div className="queued" key={q.id} data-queue={q.id}>
              <div className="line">
                <strong className="fill clamp">{q.task}</strong>
                <span
                  className={`tag ${q.status === 'failed' ? 'danger' : ''}`}
                >
                  {q.status === 'starting' && (
                    <LuLoaderCircle className="spin" />
                  )}
                  {queueLabels[q.status] || q.status}
                </span>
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
            </div>
          ))}
        </div>
      )}
      {!!failed.length && (
        <small className="queueHint">
          In a terminal, hagos queue start {failed[0].id} tries again and hagos
          queue rm {failed[0].id} drops it.
        </small>
      )}
    </section>
  );
}
