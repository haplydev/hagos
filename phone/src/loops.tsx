import {
  Button,
  Input,
  LinkOverlay,
  ListGroup,
  ListGroupItem,
  type ListGroupItemAction,
  Select,
  useHaptic,
} from '@devmoods/ui';
import { useState, type ReactNode } from 'react';
import {
  LuArrowUpRight,
  LuChevronDown,
  LuFileText,
  LuHourglass,
  LuLoaderCircle,
  LuPause,
  LuPencil,
  LuPlay,
  LuPlus,
  LuPower,
  LuRepeat2,
  LuTrash2,
  LuX,
} from 'react-icons/lu';

import { api, message, useAction, usePoll } from './api';
import { available, options } from './composer';
import {
  ago,
  agentLink,
  store,
  webURL,
  workstreamLink,
  type Job,
  type Loop,
  type Once,
  type Repeat,
} from './model';
import { Failure, Sheet, Tag, useHub, useUI } from './ui';

const onceWarning =
  'A new agent starts in a new worktree and uses tokens. No schedules will change.';

// Agent is the harness, model and effort picked for a loop. No harness
// keeps the loop's own (or the repo's, for a new loop).
interface Agent {
  harness: string;
  model: string;
  effort: string;
}
const noAgent: Agent = { harness: '', model: '', effort: '' };
// agentBody is what the loop calls get: nothing without a harness, so
// the loop keeps its own.
const agentBody = (a: Agent) => (a.harness ? a : {});

// AgentFields picks the harness, model and effort, like the composer.
// A harness starts with the model and effort last used with it there.
function AgentFields({
  id,
  none,
  value,
  onChange,
}: {
  id: string;
  none: string;
  value: Agent;
  onChange: (a: Agent) => void;
}) {
  const { state } = useHub();
  if (!state.kinds.length) {
    return null;
  }
  const { models, efforts } = state.choices?.[value.harness] || {};
  function pick(harness: string) {
    const c = state.choices?.[harness];
    onChange({
      harness,
      model: available(c?.models, store.get(`model:${harness}`)),
      effort: available(c?.efforts, store.get(`effort:${harness}`)),
    });
  }
  return (
    <>
      <Select
        label="Harness"
        id={`${id}Harness`}
        value={value.harness}
        onChange={(e) => pick(e.target.value)}
      >
        <option value="">{none}</option>
        {options(state.kinds)}
      </Select>
      {value.harness && !!models?.length && (
        <Select
          label="Model"
          id={`${id}Model`}
          value={value.model}
          onChange={(e) => onChange({ ...value, model: e.target.value })}
        >
          <option value="">Default model</option>
          {options(models)}
        </Select>
      )}
      {value.harness && !!efforts?.length && (
        <Select
          label="Effort"
          id={`${id}Effort`}
          value={value.effort}
          onChange={(e) => onChange({ ...value, effort: e.target.value })}
        >
          <option value="">Default effort</option>
          {options(efforts)}
        </Select>
      )}
    </>
  );
}

// loopAgent is how a loop's own harness, model and effort read.
const loopAgent = (l?: Loop) =>
  l ? [l.harness, l.model, l.effort].filter(Boolean).join(' · ') : '';

// Run now queues a run with the loop's history and limits. Run once
// starts independent work. Both default to the loop's own agent.
export function RunOnceSheet({
  once,
  close,
}: {
  once: Once;
  close: () => void;
}) {
  const { state, refresh } = useHub();
  const { toast } = useUI();
  const action = useAction();
  const [agent, setAgent] = useState(noAgent);
  const own = loopAgent(once.loop);
  const scheduled = once.loop?.can_run ? once.loop : undefined;

  async function submit() {
    if (once.draft) {
      // Save and run once: a second tap after a failed start finds it
      // saved.
      await api(`api/loops/new/${encodeURIComponent(once.draft)}`, {});
      void refresh();
    }
    const r = scheduled
      ? await api(`${loopPath(scheduled)}run`, agentBody(agent))
      : await api('api/loops/once', {
          repo: once.repo,
          name: once.name,
          template: once.template,
          ...agentBody(agent),
        });
    close();
    toast(r.message);
    void refresh();
  }
  return (
    <Sheet
      id="onceSheet"
      title={`Run ${once.name} ${scheduled ? 'now' : 'once'}?`}
      onClose={close}
      busy={action.busy}
      description={
        <>
          {once.repo} · {onceWarning}
        </>
      }
    >
      <form
        id="onceForm"
        onSubmit={(e) => {
          e.preventDefault();
          void action.run(submit);
        }}
      >
        <fieldset className="fields" disabled={action.busy}>
          {scheduled && !state.loopRunAgent ? (
            <small>
              Update Hagos on the hub to pick a harness for this run.
            </small>
          ) : (
            <AgentFields
              id="once"
              none={own ? `The loop's own (${own})` : "The loop's own"}
              value={agent}
              onChange={setAgent}
            />
          )}
          <Failure text={action.error} />
          <Button
            type="submit"
            className="primary"
            id="onceGo"
            isPending={action.busy}
          >
            {scheduled ? 'Run now' : 'Run once'}
          </Button>
        </fieldset>
      </form>
    </Sheet>
  );
}

function useLoops() {
  const { state, refresh, newLoop, runOnce } = useHub();
  const { choose, ask, toast, fail } = useUI();
  const action = useAction(fail);
  function finish(r: { message: string }) {
    toast(r.message);
    void refresh();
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
          `${name} not removed: ${r.confirm}`,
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
    return choose({
      title,
      message: 'Which repo?',
      actions: repos.map((r) => ({ id: r, label: r })),
    });
  }

  async function runTemplate(name: string) {
    const repo = await pickRepo(`Run ${name} once`);
    if (repo) {
      runOnce({ repo, name, template: true });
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
    const id = await choose({
      title: `Loops for ${repo}`,
      actions: [
        ...loops.map((l, i) => ({
          id: `${i}`,
          label: l.name,
          description: l.schedule,
          icon: <LuRepeat2 />,
        })),
        {
          id: 'new',
          label: 'New loop…',
          description: 'Describe the work and Claude writes the template.',
          icon: <LuPlus />,
        },
      ],
    });
    if (!id) {
      return;
    }
    if (id === 'new') {
      newLoop({ repo });
      return;
    }
    const { name, schedule } = loops[Number(id)];
    const act = await choose({
      title: name,
      message: repo,
      actions: [
        { id: 'on', label: 'Turn on', description: schedule },
        { id: 'once', label: 'Run once', description: onceWarning },
      ],
    });
    if (act === 'on') {
      await turn(repo, name, true);
    }
    if (act === 'once') {
      runOnce({ repo, name });
    }
  }

  async function save(j: Job, act: string) {
    const name = j.loop!;
    if (act === 'once') {
      runOnce({ repo: j.repo, name, draft: j.id }); // it saves first
      return;
    }
    const r = await api(`api/loops/new/${encodeURIComponent(j.id)}`, {});
    try {
      if (act === 'on') {
        await turn(j.repo, name, true);
      } else {
        finish(r);
      }
    } catch (e) {
      void refresh();
      fail(`Template saved. ${message(e)}`);
    }
  }
  return { ...action, turn, add, save, runOnce, runTemplate, finish };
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

function EditButton({ target }: { target: Loop | string }) {
  const { editLoop } = useHub();
  const name = typeof target === 'string' ? `template ${target}` : target.key;
  return (
    <button
      className="link"
      data-loop-act="edit"
      aria-label={`Edit ${name}`}
      onClick={() => editLoop(target)}
    >
      Edit
    </button>
  );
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
      sizes={['medium', 'large']}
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
      <ListGroup>
        {(more && !expanded ? names.slice(0, 4) : names).map((name) => (
          <ListGroupItem
            className="template"
            key={name}
            start={<LuRepeat2 />}
            title={
              <LinkOverlay
                as="button"
                data-template={name}
                aria-label={`Run ${name} once`}
                disabled={a.busy}
                onClick={() => a.run(() => a.runTemplate(name))}
              >
                <strong>{name}</strong>
              </LinkOverlay>
            }
            end={
              <>
                <span className="link" aria-hidden>
                  <LuPlay /> Run once
                </span>
                <PromptButton target={name} />
                <EditButton target={name} />
              </>
            }
          />
        ))}
        {more && (
          <ListGroupItem className="allTemplates">
            <LinkOverlay
              as="button"
              className="link"
              aria-expanded={expanded}
              onClick={() => setExpanded(!expanded)}
            >
              {expanded ? 'Show fewer' : `Show all ${names.length} templates`}
              <LuChevronDown className="chevron" />
            </LinkOverlay>
          </ListGroupItem>
        )}
      </ListGroup>
    </section>
  );
}

// Something to do with a loop: a button in its row, and in a swipe on it.
interface Control {
  id: string;
  label: string;
  icon: ReactNode;
  danger?: boolean;
}

function loopBusy(l: Loop) {
  return l.busy > 0 && `${l.busy} running`;
}

function LoopDetails({ loop: l, open }: { loop: Loop; open: boolean }) {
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
    loopAgent(l),
    loopBusy(l),
    l.prs > 0 && `${l.prs} open PR${l.prs === 1 ? '' : 's'}`,
    costs,
  ];
  const result =
    (l.last?.text || '')
      .trim()
      .replace(/^[#*`\s]*result:.*\n?/i, '')
      .trim() || '(no text)';

  return (
    <>
      <small>{details.filter(Boolean).join(' · ')}</small>
      {l.last && (
        <div className="report">
          <small>
            {l.last_kind || 'Last run'} · {ago(l.last.started)}
          </small>
          <div className={open ? 'full' : 'clamp'}>{result}</div>
        </div>
      )}
    </>
  );
}

// Keep loops short among agents. In Loops and search results, show the
// controls and a preview without having to mark a report read.
export function LoopRow({
  loop: l,
  view,
}: {
  loop: Loop;
  view: 'hidden' | 'compact' | 'full';
}) {
  const { refresh, viewPrompt, editLoop } = useHub();
  const { ask, fail } = useUI();
  const [open, setOpen] = useState(false);
  const a = useLoops();
  const haptic = useHaptic();

  // Keep the lock on a pending action if the repo closes and opens again.
  if (view === 'hidden') {
    return null;
  }
  const summary = view === 'compact' && !open;
  const path = loopPath(l);

  function toggle() {
    setOpen(!open);
    haptic('impact');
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
    if (key === 'once' || key === 'run') {
      a.runOnce({ repo: l.repo, name: l.name, loop: l });
      return;
    }
    a.finish(await api(path + key, {}));
  }

  const status =
    loopBusy(l) ||
    (l.on === false ? 'off' : l.paused ? 'paused' : l.next || l.schedule);

  // Prompt, Edit and the PR are between these two in the row.
  const running: Control[] = l.can_run
    ? [
        { id: 'run', label: 'Run now', icon: <LuPlay /> },
        l.paused
          ? { id: 'resume', label: 'Resume', icon: <LuPlay /> }
          : { id: 'pause', label: 'Pause', icon: <LuPause /> },
      ]
    : [];
  const keeping: Control[] = l.on
    ? [{ id: 'remove', label: 'Remove', icon: <LuTrash2 />, danger: true }]
    : [
        { id: 'add', label: 'Turn on', icon: <LuPower /> },
        { id: 'once', label: 'Run once', icon: <LuPlay /> },
      ];
  const control = ({ id, label, icon, danger }: Control) => (
    <button
      key={id}
      data-loop-act={id}
      className={`link ${danger ? 'danger' : ''}`}
      disabled={a.busy}
      onClick={() => a.run(() => act(id))}
    >
      {/* In the row only these have an icon, so all fit on a line. */}
      {['run', 'pause', 'remove'].includes(id) && icon}
      {label}
    </button>
  );

  const swiped = ({
    id,
    label,
    icon,
    danger,
  }: Control): ListGroupItemAction => ({
    id,
    label,
    icon,
    intent: danger ? 'danger' : undefined,
    disabled: a.busy,
    onSelect: () => void a.run(() => act(id)),
  });
  return (
    <ListGroupItem
      as="div"
      className={summary ? 'loop compact' : 'loop'}
      data-loop={l.key}
      // The last ones have room in a swipe. The menu has them all.
      actions={[
        {
          id: 'prompt',
          label: 'Prompt',
          icon: <LuFileText />,
          onSelect: () => viewPrompt(l),
        },
        {
          id: 'edit',
          label: 'Edit',
          icon: <LuPencil />,
          onSelect: () => editLoop(l),
        },
        ...running.map(swiped),
        ...keeping.map(swiped),
      ]}
      title={
        <LinkOverlay
          as="button"
          className="loopBody line"
          onClick={toggle}
          aria-expanded={open}
        >
          <LuRepeat2 />
          <strong className={summary ? 'fill truncate' : 'fill'}>
            {l.name}
          </strong>
          {summary && status && <small className="truncate">{status}</small>}
          {l.unread > 0 && <Tag className="unread">{l.unread} unread</Tag>}
          <LuChevronDown className="chevron" />
        </LinkOverlay>
      }
    >
      {!summary && (
        <>
          <LoopDetails loop={l} open={open} />
          <div className="loopActions">
            {running.map(control)}
            <PromptButton target={l} />
            <EditButton target={l} />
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
            {keeping.map(control)}
          </div>
        </>
      )}
    </ListGroupItem>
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
  const [agent, setAgent] = useState(noAgent);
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
      ...agentBody(agent),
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
          <AgentFields
            id="loop"
            none="The repo's harness"
            value={agent}
            onChange={setAgent}
          />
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

// How a status reads on a start and in the queue.
const statusLabels: Record<string, string> = {
  waiting: 'Waiting',
  starting: 'Starting',
  queued: 'Queued',
  failed: 'Failed',
};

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
          : statusLabels[j.status] || j.status;
  return (
    <div className="card job">
      <div className="line">
        <strong className="fill">{j.text}</strong>
        <Tag className={j.status === 'failed' ? 'danger' : ''}>
          {running && <LuLoaderCircle className="spin" />}
          {label}
        </Tag>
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
          <a
            href={
              agent.lead && agent.workstream
                ? workstreamLink(agent.workstream)
                : agentLink(agent.pane)
            }
          >
            {agent.name} ·{' '}
          </a>
        ) : (
          j.name && `${j.name} · `
        )}
        {j.repo && `${j.repo} · `}
        {ago(j.started)}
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
      !movedOn(j, state.queueError) &&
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

// movedOn tells whether a start that went in the queue is shown elsewhere:
// in the Queue section while it waits, then under Agents once it started.
// Its status here stays "queued", so it is hidden for good. When the queue
// could not be read, it stays here.
function movedOn(j: Job, queueError?: string) {
  return j.status === 'queued' && !!j.queue && !queueError;
}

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
        <ListGroup>
          {items.map((q) => (
            <ListGroupItem className="queued" key={q.id} data-queue={q.id}>
              <div className="line">
                <strong className="fill clamp">{q.task}</strong>
                <Tag className={q.status === 'failed' ? 'danger' : ''}>
                  {q.status === 'starting' && (
                    <LuLoaderCircle className="spin" />
                  )}
                  {statusLabels[q.status] || q.status}
                </Tag>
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
      {!!failed.length && (
        <small className="queueHint">
          In a terminal, hagos queue start {failed[0].id} tries again and hagos
          queue rm {failed[0].id} drops it.
        </small>
      )}
    </section>
  );
}
