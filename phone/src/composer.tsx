import {
  Button,
  Input,
  LinkOverlay,
  ListGroup,
  ListGroupItem,
  Select,
  Switch,
} from '@devmoods/ui';
import {
  useCallback,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useState,
} from 'react';
import {
  LuChevronDown,
  LuCircleDot,
  LuFolderGit2,
  LuFolderPlus,
  LuHistory,
  LuLightbulb,
  LuSlidersHorizontal,
  LuWaypoints,
  LuX,
} from 'react-icons/lu';

import { api, RequestError, useAction } from './api';
import {
  ago,
  store,
  type Draft,
  type Hub,
  type Past,
  type Picks,
  type Start,
} from './model';
import { usePhotos, useTextarea } from './photos';
import { calm } from './platform';
import { Failure, Sheet, useHub, useUI, type Action } from './ui';

const oldKinds = new Map([
  ['claude', 'claude-code'],
  ['pi', 'pi-coding-agent'],
  ['agy', 'antigravity'],
  ['grok', 'grok-build'],
]);
const kindName = (agent: string) => oldKinds.get(agent) || agent;

export const available = (items: string[] | undefined, value: string) =>
  items?.includes(value) ? value : '';

export const options = (items: string[]) =>
  items.map((i) => (
    <option key={i} value={i}>
      {i}
    </option>
  ));

export function preferred(
  state: Hub,
  agent = kindName(store.get('kind')) || state.harness,
): Picks {
  agent =
    available(state.kinds, agent) ||
    available(state.kinds, state.harness) ||
    state.kinds[0] ||
    '';
  return {
    agent,
    model: store.get(`model:${agent}`),
    effort: store.get(`effort:${agent}`),
    machine: store.get('machine'),
  };
}

export function valid(state: Hub, p: Picks) {
  const agent = available(state.kinds, p.agent) || preferred(state).agent;
  const choices = state.choices?.[agent];
  return {
    agent,
    model: available(choices?.models, p.model),
    effort: available(choices?.efforts, p.effort),
    machine: available(state.machines, p.machine),
  };
}

// The picks of an earlier start, with def for a harness that is gone.
const reused = (state: Hub, h: Past, def: string): Picks => ({
  agent: available(state.kinds, kindName(h.agent)) || def,
  model: h.model,
  effort: h.effort,
  machine: h.machine,
});

function useTuning(state: Hub, main: boolean, past?: Past) {
  const [raw, set] = useState(() => {
    const picks = preferred(state);
    return past ? reused(state, past, picks.agent) : picks;
  });
  const [open, expand] = useState(false);
  const [ship, toggle] = useState(
    () => past?.ship ?? store.get('ship') === '1',
  );
  const picks = valid(state, raw);
  const { agent, model, effort, machine } = picks;
  const { models, efforts } = state.choices?.[agent] || {};
  const summary = [
    agent !== state.harness && agent,
    model,
    effort,
    machine && `on ${machine}`,
    ship && 'PR',
  ]
    .filter(Boolean)
    .join(' · ');
  const id = (s: string) =>
    main ? s : `start${s[0].toUpperCase()}${s.slice(1)}`;

  function savePicks(p: Picks) {
    store.set('kind', p.agent);
    store.set(`model:${p.agent}`, p.model);
    store.set(`effort:${p.agent}`, p.effort);
    store.set('machine', p.machine);
  }

  function saveShip(value: boolean) {
    store.set('ship', value ? '1' : '');
  }

  function setShip(value: boolean) {
    toggle(value);
    if (main) {
      saveShip(value);
    }
  }

  function update(next: Picks) {
    set(next);
    if (main) {
      savePicks(valid(state, next));
    }
  }

  function select(
    name: keyof Picks,
    label: string,
    items: string[] | undefined,
    def?: string,
  ) {
    if (!items?.length) {
      return null;
    }
    return (
      <Select
        label={label}
        id={id(name === 'agent' ? 'kind' : name)}
        value={picks[name]}
        onChange={(e) => {
          const value = e.target.value;
          update(
            name === 'agent'
              ? { ...preferred(state, value), machine }
              : { ...picks, [name]: value },
          );
        }}
      >
        {def && <option value="">{def}</option>}
        {options(items)}
      </Select>
    );
  }
  return {
    picks,
    ship,
    remember: () => {
      savePicks(picks);
      saveShip(ship);
    },
    reuse: (h: Past) => {
      update(reused(state, h, agent));
      if (h.ship !== undefined) {
        setShip(h.ship);
      }
    },
    button: (
      <button
        className={`icon tune${summary ? ' picked' : ''}`}
        type="button"
        id={id('tuneBtn')}
        aria-label="Harness and model"
        aria-expanded={open}
        onClick={() => expand(!open)}
      >
        <LuSlidersHorizontal />
      </button>
    ),
    fields: open ? (
      <div className="fields" id={id('tune')}>
        {select('agent', 'Harness', state.kinds)}
        {select('model', 'Model', models, 'Default model')}
        {select('effort', 'Effort', efforts, 'Default effort')}
        {select('machine', 'Machine', state.machines, 'Any machine')}
        <Switch
          id={id('ship')}
          labelPosition="start"
          checked={ship}
          onChange={(e) => setShip(e.currentTarget.checked)}
        >
          Open a PR when done
        </Switch>
      </div>
    ) : (
      summary && (
        <button className="summary" type="button" onClick={() => expand(true)}>
          {summary}
        </button>
      )
    ),
  };
}

async function saveDraft(text: string, draft: Draft | undefined, repo: string) {
  const body = { text, repo: repo || undefined };
  if (draft) {
    try {
      return await api(`api/drafts/${draft.id}`, body);
    } catch (e) {
      if (!(e instanceof RequestError && e.status === 404)) {
        throw e;
      }
    }
  }
  return api('api/drafts', body);
}

// Tells the parent when busy changes.
function useBusy(busy: boolean, onBusy?: (busy: boolean) => void) {
  const report = useEffectEvent(() => onBusy?.(busy));
  useLayoutEffect(() => report(), [busy]);
}

export function Composer({
  start,
  close,
  onNewRepo,
  onNewStream,
  inline = false,
  disabled = false,
  onBusy,
}: {
  start?: Start;
  close: () => void;
  onNewRepo?: () => void;
  onNewStream?: () => void;
  // In the page itself, not in a sheet.
  inline?: boolean;
  disabled?: boolean;
  // Told when it starts and stops sending, saving or reading photos.
  onBusy?: (busy: boolean) => void;
}) {
  const { state, refresh, start: open } = useHub();
  const { toast, fail, choose, ask } = useUI();
  const action = useAction(start ? undefined : fail);
  const issue = start?.issue;
  const followUp = start?.followUp;
  // Text you typed for a follow-up stays with its PR.
  const key = followUp
    ? `followUp:${followUp.url}`
    : start
      ? `task:${start.repo}`
      : 'task';
  // What you set aside for a follow-up stays there when you reuse an earlier
  // one: that box keeps nothing, as the task is still under Reuse.
  const past = start?.past;
  const [text, update] = useState(() =>
    issue ? `#${issue.number} ` : past?.text || store.get(key),
  );
  const { box, attach } = useTextarea(text);
  const photos = usePhotos(
    start ? 'start' : 'task',
    action.busy || disabled,
    past
      ? undefined
      : start
        ? JSON.stringify([start.repo, issue?.number, followUp?.url])
        : 'task',
  );
  const busy = action.busy || photos.busy;
  useBusy(busy, onBusy);
  const [selected, select] = useState(() => store.get('repo'));
  const repo = start ? start.repo : available(state.repos, selected);
  function pickRepo(value: string) {
    select(value);
    if (!start) {
      store.set('repo', value);
    }
  }
  const tune = useTuning(state, !start, past);
  const [source, setSource] = useState(() => ({
    id: start ? 0 : Number(store.get('fromDraft')) || 0,
    repo: start ? '' : store.get('fromDraftRepo'),
  }));
  const draft = state.drafts.find((d) => d.id === source.id);
  const draftRepo = draft ? draft.repo || '' : text.trim() ? source.repo : '';
  const [history, remember] = useState(() => store.list<Past>('history'));
  useEffect(() => {
    const reload = () => remember(store.list<Past>('history'));
    window.addEventListener('taskhistory', reload);
    return () => window.removeEventListener('taskhistory', reload);
  }, []);
  function edit(value: string) {
    update(value);
    if (!issue && !past) {
      store.set(key, value);
    }
  }
  const mark = useCallback(
    (id = 0, sourceRepo = '') => {
      if (!start) {
        setSource({ id, repo: sourceRepo });
        store.set('fromDraft', id ? String(id) : '');
        store.set('fromDraftRepo', sourceRepo);
      }
    },
    [start],
  );
  // A poll can remove the draft while we're editing. Drop its ID, but
  // keep the repo with the remaining text until it is saved or cleared.
  useEffect(() => {
    const id = draft?.id || 0;
    if (id !== source.id || draftRepo !== source.repo) {
      mark(id, draftRepo);
    }
  }, [source, draft, draftRepo, mark]);
  function focus() {
    requestAnimationFrame(() => {
      box.current?.focus({ preventScroll: true });
      box.current?.scrollIntoView({
        block: 'center',
        behavior: calm() ? 'instant' : 'smooth',
      });
    });
  }

  async function submit() {
    const task = text.trim();
    if (!task || busy) {
      return;
    }
    const { agent, ...settings } = tune.picks;
    tune.remember();
    if (!start) {
      store.set('repo', repo);
    }
    try {
      const r = await api(
        'api/start',
        {
          text: task,
          repo,
          harness: agent,
          ...settings,
          ship: tune.ship,
          draft: draft?.id,
          follow_up: followUp?.url,
          ...photos.body(),
        },
        photos.count ? 90000 : 10000,
      );
      const recent = [
        {
          ...tune.picks,
          text: task,
          repo,
          ship: tune.ship,
          at: new Date().toISOString(),
          followUp: followUp && {
            number: followUp.number,
            title: followUp.title,
            url: followUp.url,
          },
        },
        ...store
          .list<Past>('history')
          .filter((h) => h.text !== task || h.followUp?.url !== followUp?.url),
      ].slice(0, 30);
      store.set('history', JSON.stringify(recent));
      window.dispatchEvent(new Event('taskhistory'));
      photos.clear();
      edit('');
      mark();
      box.current?.blur();
      close();
      toast(r.message);
      void refresh();
    } catch (e) {
      if (e instanceof RequestError && e.status === 409) {
        mark(0, draftRepo);
        void refresh();
      }
      throw e;
    }
  }

  async function preserve() {
    if (text.trim() && text.trim() !== draft?.text) {
      await saveDraft(text.trim(), draft, draftRepo);
      toast('Saved your previous text as a draft');
      void refresh();
    }
  }

  async function save() {
    if (!text.trim() || busy) {
      return;
    }
    const r = await saveDraft(text.trim(), draft, draftRepo);
    edit('');
    mark();
    box.current?.blur();
    if (!photos.count) {
      close();
    }
    toast(
      photos.count ? 'Draft saved. Photos stay in the task box.' : r.message,
    );
    void refresh();
  }

  async function reuse() {
    const actions = history.map<Action>((h, n) => ({
      id: `${n}`,
      label: h.text,
      description: [
        h.repo || 'Auto',
        h.followUp && `follow-up on #${h.followUp.number}`,
        kindName(h.agent),
        h.model,
        h.effort,
        h.machine,
        ago(h.at),
      ]
        .filter(Boolean)
        .join(' · '),
    }));
    const id = await choose({
      title: 'Reuse a task',
      actions: [
        ...actions,
        { id: 'clear', label: 'Clear history', intent: 'danger' },
      ],
    });
    if (!id) {
      return;
    }
    if (id === 'clear') {
      if (
        await ask(
          'Clear history?',
          'Only the list on this device will be removed.',
          'Clear',
          true,
        )
      ) {
        store.set('history', '');
        remember([]);
      }
      return;
    }
    const h = history[Number(id)];
    // It has a box of its own, so the text here stays.
    if (h.followUp) {
      close();
      open({ repo: h.repo, followUp: h.followUp, past: h });
      return;
    }
    if (h.text !== text && text.trim() && text.trim() !== draft?.text) {
      if (
        !(await ask(
          'Save your current task?',
          'Save the text as a draft on your Mac before reusing this task.',
          'Save and reuse',
        ))
      ) {
        return;
      }
      await preserve();
    }
    edit(h.text);
    mark();
    if (!h.repo || state.repos.includes(h.repo)) {
      pickRepo(h.repo);
    }
    tune.reuse(h);
    focus();
  }
  const form = (
    <form
      id={start ? 'startForm' : 'new'}
      className="composer"
      onSubmit={(e) => {
        e.preventDefault();
        void action.run(submit);
      }}
    >
      <fieldset disabled={action.busy || disabled}>
        <textarea
          id={start ? 'startTask' : 'task'}
          aria-label="Task"
          rows={2}
          placeholder={
            followUp
              ? 'What is wrong, or what comes next?'
              : 'Describe the outcome or paste an issue link…'
          }
          autoCapitalize="sentences"
          ref={attach}
          value={text}
          data-focus=""
          onInput={(e) => edit(e.currentTarget.value)}
          onPaste={photos.paste}
          onKeyDown={(e) => {
            if (
              e.key === 'Enter' &&
              (e.metaKey || e.ctrlKey) &&
              !e.nativeEvent.isComposing
            ) {
              e.preventDefault();
              e.currentTarget.form?.requestSubmit();
            }
          }}
        />
        {photos.strip}
        <div className="tools">
          {!start && (
            <label className="repoPicker">
              <LuFolderGit2 />
              <span>{repo || 'Auto'}</span>
              <LuChevronDown />
              <select
                id="repo"
                aria-label="Repo"
                value={repo}
                onChange={(e) => pickRepo(e.target.value)}
              >
                <option value="">
                  {state.defaultRepo ? `Auto (${state.defaultRepo})` : 'Auto'}
                </option>
                {options(state.repos)}
              </select>
            </label>
          )}
          {tune.button}
          {photos.picker}
          <div className="taskActions">
            {!start && (
              <Button
                id="saveDraft"
                type="button"
                variant="outlined"
                intent="neutral"
                startIcon={<LuLightbulb />}
                disabled={!text.trim() || busy}
                onClick={() => action.run(save)}
              >
                Save draft
              </Button>
            )}
            <Button
              type="submit"
              id={start ? 'startGo' : 'start'}
              className="primary"
              disabled={!text.trim() || busy}
            >
              Build
            </Button>
          </div>
        </div>
        {tune.fields}
      </fieldset>
      <Failure text={action.error} />
    </form>
  );
  if (start) {
    return (
      <Sheet
        id="startSheet"
        title={
          issue
            ? `#${issue.number} ${issue.title}`
            : followUp
              ? `Follow up on #${followUp.number}`
              : 'New work'
        }
        busy={busy}
        onClose={close}
        description={
          <>
            {start.repo}{' '}
            {followUp && (
              <>
                · {followUp.title}
                <br />
                The new agent gets this PR and what Hagos kept about it.
              </>
            )}
            {state.gh && !issue && !followUp && (
              <a
                className="repoIssues"
                href={`#issues/${encodeURIComponent(start.repo)}`}
                onClick={close}
              >
                Issues
              </a>
            )}
          </>
        }
      >
        {form}
      </Sheet>
    );
  }
  const content = (
    <>
      {form}
      {((state.gh && !!state.repos.length) ||
        !!state.repoDirs.length ||
        state.newWorkstream ||
        !!history.length) && (
        <div className="quick">
          {state.gh && state.repos.length > 0 && (
            <a id="issues" href="#issues" onClick={close}>
              <LuCircleDot />
              Issues
            </a>
          )}
          {!!history.length && (
            <button
              id="reuse"
              type="button"
              disabled={busy || disabled}
              onClick={() => action.run(reuse)}
            >
              <LuHistory />
              Reuse
            </button>
          )}
          {state.newWorkstream && (
            <button
              id="newStream"
              type="button"
              disabled={busy}
              onClick={() => {
                close();
                onNewStream?.();
              }}
            >
              <LuWaypoints />
              Workstream
            </button>
          )}
          {!!state.repoDirs.length && (
            <button
              id="newRepo"
              type="button"
              disabled={busy}
              onClick={() => {
                close();
                onNewRepo?.();
              }}
            >
              <LuFolderPlus />
              New repo
            </button>
          )}
        </div>
      )}
    </>
  );
  if (inline) {
    return content;
  }
  return (
    <Sheet
      id="composeSheet"
      title="New work"
      busy={busy}
      onClose={close}
      sizes={['medium', 'large']}
    >
      {content}
    </Sheet>
  );
}

export function Drafts({
  open,
  disabled = false,
  onBusy,
}: {
  open: () => void;
  disabled?: boolean;
  onBusy?: (busy: boolean) => void;
}) {
  const { state, refresh } = useHub();
  const { toast, fail, ask } = useUI();
  const action = useAction(fail);
  useBusy(action.busy, onBusy);
  const editing = Number(store.get('fromDraft')) || 0;
  function apply(d: Draft) {
    store.set('task', d.text);
    store.set('fromDraft', String(d.id));
    store.set('fromDraftRepo', d.repo || '');
    if (d.repo && state.repos.includes(d.repo)) {
      store.set('repo', d.repo);
    }
    open();
  }

  function load(d: Draft) {
    if (d.id === editing) {
      open();
      return;
    }
    const text = store.get('task');
    const current = state.drafts.find((x) => x.id === editing);
    const sourceRepo = store.get('fromDraftRepo');
    const draftRepo = current
      ? current.repo || ''
      : text.trim()
        ? sourceRepo
        : '';
    if (!text.trim() || text.trim() === current?.text) {
      apply(d);
      return;
    }
    void action.run(async () => {
      await saveDraft(text.trim(), current, draftRepo);
      toast('Saved your previous text as a draft');
      void refresh();
      apply(d);
    });
  }

  async function remove(d: Draft) {
    if (
      !(await ask(
        'Remove this draft?',
        d.text.length > 200 ? `${d.text.slice(0, 200)}…` : d.text,
        'Remove',
        true,
      ))
    ) {
      return;
    }
    await api(`api/drafts/${d.id}/delete`, {});
    if (d.id === editing) {
      store.set('fromDraft', '');
      store.set('fromDraftRepo', '');
    }
    void refresh();
  }
  if (!state.drafts.length) {
    return null;
  }
  return (
    <section id="draftsWrap">
      <h2 className="sectionTitle">
        <LuLightbulb />
        Drafts <span>{state.drafts.length}</span>
      </h2>
      <ListGroup id="drafts">
        {state.drafts.map((d) => (
          <ListGroupItem
            key={d.id}
            className={`draft${d.id === editing ? ' on' : ''}`}
            end={
              <button
                className="icon"
                aria-label="Remove this draft"
                data-drop={d.id}
                disabled={action.busy || disabled}
                onClick={() => action.run(() => remove(d))}
              >
                <LuX />
              </button>
            }
          >
            <LinkOverlay
              as="button"
              disabled={action.busy || disabled}
              data-draft={d.id}
              onClick={() => load(d)}
            >
              <span className="clamp">{d.text}</span>
              <small>
                {[d.id === editing && 'Editing', d.repo, ago(d.created)]
                  .filter(Boolean)
                  .join(' · ')}
              </small>
            </LinkOverlay>
          </ListGroupItem>
        ))}
      </ListGroup>
    </section>
  );
}

export function RepoSheet({ close }: { close: () => void }) {
  const { state, refresh } = useHub();
  const { toast } = useUI();
  const action = useAction();
  const [name, setName] = useState(() => store.get('repoName'));
  const [dir, setDir] = useState(
    () => available(state.repoDirs, store.get('repoDir')) || state.repoDirs[0],
  );
  const [github, setGithub] = useState(
    () => state.gh && store.get('repoGH') === '1',
  );
  const [task, setTask] = useState(() => store.get('repoTask'));
  const slug = name.trim().replace(/\s+/g, '-');
  async function create() {
    if (!slug) {
      return;
    }
    const text = task.trim();
    const { agent, model, effort } = valid(state, preferred(state));
    store.set('repoDir', dir);
    store.set('repoGH', github ? '1' : '');
    const r = await api('api/repos', {
      name: slug,
      dir,
      github,
      text,
      ...(text && { harness: agent, model, effort }),
    });
    store.set('repoTask', '');
    store.set('repoName', '');
    close();
    toast(r.message);
    void refresh();
  }
  return (
    <Sheet
      id="repoSheet"
      title="New repo"
      description="Start with Git, a README.md and a first commit."
      onClose={close}
      busy={action.busy}
    >
      <form
        id="repoForm"
        onSubmit={(e) => {
          e.preventDefault();
          void action.run(create);
        }}
      >
        <fieldset className="fields" disabled={action.busy}>
          <Input
            id="repoName"
            label="Name"
            placeholder="my-app"
            autoCapitalize="none"
            autoCorrect="off"
            maxLength={100}
            spellCheck={false}
            data-focus=""
            value={name}
            onChange={(e) => {
              setName(e.target.value);
              store.set('repoName', e.target.value);
            }}
          />
          {state.repoDirs.length > 1 && (
            <Select
              id="repoDir"
              label="Folder"
              value={dir}
              onChange={(e) => setDir(e.target.value)}
            >
              {options(state.repoDirs)}
            </Select>
          )}
          <Input
            multiline
            autoGrow
            rows={3}
            id="repoTask"
            label="First task (optional)"
            placeholder="What should the agent make?"
            value={task}
            onChange={(e) => {
              setTask(e.target.value);
              store.set('repoTask', e.target.value);
            }}
          />
          {state.gh && (
            <Switch
              id="repoGH"
              labelPosition="start"
              checked={github}
              onChange={(e) => setGithub(e.currentTarget.checked)}
            >
              Create a private GitHub repo too
            </Switch>
          )}
          <Failure text={action.error} />
          <Button
            id="repoGo"
            className="primary"
            type="submit"
            disabled={!slug}
            isPending={action.busy}
          >
            {task.trim() ? 'Create and start' : 'Create repo'}
          </Button>
        </fieldset>
      </form>
    </Sheet>
  );
}
