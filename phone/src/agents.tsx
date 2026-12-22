import { Segment, SegmentedControl, useHotkeys } from '@devmoods/ui';
import { useRef, useState } from 'react';
import { flushSync } from 'react-dom';
import {
  LuCheck,
  LuChevronDown,
  LuChevronRight,
  LuCircleCheck,
  LuCircleDashed,
  LuCirclePause,
  LuCircleX,
  LuClock,
  LuFolderGit2,
  LuGitBranch,
  LuGitMerge,
  LuGitPullRequest,
  LuHardDrive,
  LuHourglass,
  LuLoaderCircle,
  LuMessageCircleMore,
  LuPlus,
  LuRepeat2,
  LuSearch,
  LuSparkles,
  LuTerminal,
  LuX,
} from 'react-icons/lu';

import { api, useAction } from './api';
import { kindIcons } from './icons';
import { AddLoop, LoopRow, LoopTemplates } from './loops';
import {
  ago,
  agentLink,
  int,
  needsYou,
  statuses,
  statusOf,
  store,
  type Agent,
  type Loop,
} from './model';
import { haptic } from './platform';
import { Search, useHub, useUI } from './ui';

const prStates = new Map([
  ['approved', ['Approved', LuCheck] as const],
  ['waiting', ['Waiting for review', LuClock] as const],
  ['changes', ['Changes requested', LuCircleX] as const],
  ['merged', ['Merged', LuGitMerge] as const],
  ['closed', ['Closed', LuCircleX] as const],
  ['open', ['Open', LuGitPullRequest] as const],
]);
export function PRTag({
  number,
  status,
}: {
  number?: number;
  status?: string;
}) {
  if (!number) {
    return null;
  }
  const [title, Icon] = prStates.get(status || '') || prStates.get('open')!;
  return (
    <span
      title={title}
      className={`tag ${prStates.has(status || '') ? status : ''}`}
      aria-label={`Pull request ${int(number)}, ${title}`}
    >
      <Icon />#{int(number)}
    </span>
  );
}

export function Review({ agent: a }: { agent: Agent }) {
  return a.review && a.review !== '-' ? (
    <span
      className={`tag ${a.review.includes('finding') ? 'changes' : a.review === 'clean' ? 'approved' : ''}`}
    >
      {a.review}
    </span>
  ) : null;
}
// Harness names, as the composer uses them, to their Herdr kinds.
const kindOfName: Record<string, string> = {
  'claude-code': 'claude',
  antigravity: 'agy',
  'pi-coding-agent': 'pi',
};
export function Kind({ kind }: { kind: string }) {
  const key = Object.hasOwn(kindOfName, kind) ? kindOfName[kind] : kind;
  return Object.hasOwn(kindIcons, key) ? (
    <svg
      className={`kind ${key}`}
      viewBox="0 0 24 24"
      aria-label={kind}
      role="img"
    >
      <title>{kind}</title>
      <path fillRule="evenodd" d={kindIcons[key]} />
    </svg>
  ) : kind ? (
    <span className="tag">{kind}</span>
  ) : null;
}

function StatusIcon({ status: key }: { status: string }) {
  const { eink } = useHub();
  if (eink && key === 'working') {
    return <LuHourglass />;
  }
  const Icon =
    key === 'blocked'
      ? LuMessageCircleMore
      : key === 'working'
        ? LuLoaderCircle
        : key === 'done'
          ? LuCircleCheck
          : key === 'idle'
            ? LuCirclePause
            : LuCircleDashed;
  return <Icon className={key === 'working' ? 'spin' : ''} />;
}

export function Status({ status }: { status: string }) {
  const key = statusOf(status);
  return (
    <span className={`status ${key}`}>
      <StatusIcon status={key} />
      {statuses.get(key)}
    </span>
  );
}

function AgentRow({ agent: a }: { agent: Agent }) {
  const { pane } = useHub();
  const row = (
    <a
      href={agentLink(a.pane)}
      className={`agent row ${statusOf(a.status)}`}
      aria-current={a.pane === pane ? 'page' : undefined}
    >
      <div className="fill">
        <div className="line">
          <Kind kind={a.kind} />
          <strong className="agentName">{a.name}</strong>
        </div>
        {a.description && <div className="desc clamp">{a.description}</div>}
        <div className="meta">
          <Status status={a.status} />
          <PRTag number={a.prNumber} status={a.prStatus} />
          <Review agent={a} />
          {a.started && <time dateTime={a.started}>{ago(a.started)}</time>}
        </div>
        {(a.machine || (a.branch && a.branch !== a.name)) && (
          <small className="branch">
            {a.branch && a.branch !== a.name && (
              <span>
                <LuGitBranch />
                {a.branch}
              </span>
            )}
            {a.machine && (
              <span>
                <LuHardDrive />
                {a.machine}
              </span>
            )}
          </small>
        )}
      </div>
      <LuChevronRight className="chevron" />
    </a>
  );
  const wait = a.mergeWait;
  if (!wait) {
    return row;
  }
  return (
    <div>
      {row}
      <a className="mergeWait" href={`${agentLink(a.pane)}/pr`}>
        <strong className="line blocked">
          <LuGitMerge /> Auto-merge stalled
          <time dateTime={wait.since}>{ago(wait.since)}</time>
        </strong>
        <span>
          {wait.reason} {wait.next}
        </span>
        <b className="line">
          Open PR{a.prNumber ? ` #${int(a.prNumber)}` : ''} <LuChevronRight />
        </b>
      </a>
    </div>
  );
}

function Clean() {
  const { refresh } = useHub();
  const { ask, toast, fail } = useUI();
  const action = useAction(fail);
  async function clean() {
    interface Item {
      name: string;
      repo: string;
      why: string;
      path: string;
    }
    const plan = await api<{ remove: Item[]; keep: Item[] }>(
      'api/gc',
      undefined,
      90000,
    );
    const line = (i: Item) => `${i.name} (${i.repo}) · ${i.why}`;
    const kept = plan.keep.length
      ? `\n\nKept\n${plan.keep.map(line).join('\n')}`
      : '';
    const n = plan.remove.length;
    if (!n) {
      toast(
        plan.keep.length
          ? `Nothing to clean up. ${plan.keep.length} kept, still in use.`
          : 'Nothing to clean up.',
      );
      return;
    }
    if (
      !(await ask(
        `Remove ${n} worktree${n === 1 ? '' : 's'}?`,
        `${plan.remove.map(line).join('\n')}${kept}\n\nTheir agents stop, teardown runs and branches go.`,
        `Remove ${n}`,
        true,
      ))
    ) {
      return;
    }
    const r = await api(
      'api/gc',
      { paths: plan.remove.map((i) => i.path) },
      90000,
    );
    toast(r.message);
    setTimeout(refresh, 1500);
  }
  return (
    <button
      className="link"
      id="gc"
      disabled={action.busy}
      onClick={() => action.run(clean)}
    >
      {action.busy ? (
        <>
          <LuLoaderCircle className="spin" />
          Checking
        </>
      ) : (
        <>
          <LuSparkles />
          Clean up
        </>
      )}
    </button>
  );
}

interface Group {
  agents: Agent[];
  loops: Loop[];
}
function RepoGroup({
  repo,
  group,
  collapsed,
  toggle,
}: {
  repo: string;
  group: Group;
  collapsed: boolean;
  toggle: () => void;
}) {
  const { state, start, eink } = useHub();
  const unread = group.loops.reduce((sum, l) => sum + (l.unread || 0), 0);
  const active =
    group.agents.some((a) => a.status === 'working' || needsYou(a)) ||
    group.loops.some((l) => l.busy > 0) ||
    unread > 0;
  const totals = new Map<string, number>();

  for (const a of group.agents) {
    if (!a.main || a.status === 'blocked') {
      const k = needsYou(a) ? 'blocked' : statusOf(a.status);
      totals.set(k, (totals.get(k) || 0) + 1);
    }
  }
  return (
    <section className={active ? 'group' : 'group quiet'}>
      <div className="repoHead">
        <button
          className="toggle fill"
          aria-expanded={!collapsed}
          onClick={toggle}
        >
          <LuFolderGit2 />
          <span className="repoName">{repo || 'Other'}</span>
          <LuChevronDown className="chevron" />
          <span className="counts">
            {[...statuses].map(
              ([k, label]) =>
                totals.has(k) && (
                  <span
                    aria-label={`${totals.get(k)} ${label}`}
                    className={k}
                    key={k}
                  >
                    {eink && <StatusIcon status={k} />}
                    {totals.get(k)}
                  </span>
                ),
            )}
            {collapsed && unread > 0 && (
              <span className="unread">{unread} unread</span>
            )}
          </span>
        </button>
        {state.repos.includes(repo) && (
          <button
            className="icon add"
            aria-label={`New work in ${repo}`}
            onClick={() => start({ repo })}
          >
            <LuPlus />
          </button>
        )}
      </div>
      <div className="card list" hidden={collapsed}>
        {group.agents.map((a) => (
          <AgentRow key={a.pane} agent={a} />
        ))}
        {group.loops.map((l) => (
          <LoopRow key={l.key} loop={l} />
        ))}
      </div>
    </section>
  );
}

export function Agents() {
  const {
    state: { agents, loops, loopTemplates, repos },
    wide,
  } = useHub();
  const box = useRef<HTMLElement>(null);
  const [filter, setFilter] = useState('all');
  const [search, setSearch] = useState<string | null>(null);
  const [collapsed, collapse] = useState(
    () => new Set(store.list<string>('collapsed')),
  );
  const term = search?.toLowerCase().trim();
  const showLoops = filter === 'loops';
  const templates =
    showLoops && repos.length
      ? loopTemplates.filter((name) => !term || name.includes(term))
      : [];
  // A search should reveal a match even inside a collapsed repo, and
  // leave the user's unfiltered dashboard exactly as it was.
  const [temporary, setTemporary] = useState(new Set<string>());
  const filtered = !!term || filter !== 'all';
  const folded = filtered ? temporary : collapsed;
  const groups = new Map<string, Group>();
  function group(repo: string) {
    if (!groups.has(repo)) {
      groups.set(repo, { agents: [], loops: [] });
    }
    return groups.get(repo)!;
  }
  for (const a of agents) {
    if (
      filter === 'blocked'
        ? !needsYou(a)
        : filter !== 'all' && a.status !== filter
    ) {
      continue;
    }
    if (
      term &&
      ![
        a.name,
        a.description,
        a.branch,
        a.machine,
        a.kind,
        a.repo,
        a.issue,
        a.mergeWait?.reason,
        a.mergeWait?.next,
        a.prNumber && `#${a.prNumber}`,
      ]
        .join(' ')
        .toLowerCase()
        .includes(term)
    ) {
      continue;
    }
    group(a.repo || '').agents.push(a);
  }
  if (['all', 'loops'].includes(filter)) {
    for (const l of loops) {
      const repo = l.owner || l.repo;
      if (
        !term ||
        [l.name, repo, l.last?.text].join(' ').toLowerCase().includes(term)
      ) {
        group(repo).loops.push(l);
      }
    }
  }
  function toggle(repo: string) {
    const next = new Set(folded);
    if (next.has(repo)) {
      next.delete(repo);
    } else {
      next.add(repo);
    }
    if (filtered) {
      setTemporary(next);
    } else {
      collapse(next);
      store.set('collapsed', JSON.stringify([...next]));
    }
    haptic();
  }

  useHotkeys(
    '/',
    () => {
      flushSync(() => setSearch((s) => s ?? ''));
      box.current?.querySelector<HTMLElement>('.search input')?.focus();
    },
    { enabled: wide },
  );

  // Only for keys pressed in the list, so Escape in a page still leaves it.
  useHotkeys('escape', () => setSearch(null), {
    enabled: wide && search !== null,
    target: box,
    ignoreInputs: false,
  });

  const n = agents.filter((a) => !a.main).length;
  const filters: [string, string, number?][] = [
    ['all', 'All'],
    ['blocked', 'Needs you', agents.filter(needsYou).length],
    [
      'working',
      'Working',
      agents.filter((a) => !a.main && a.status === 'working').length,
    ],
    ['loops', 'Loops', loops.length || undefined],
  ];
  return (
    <section ref={box}>
      <div className="heading">
        <h1 className="fill">
          {showLoops ? (
            'Loops'
          ) : (
            <>
              Agents <span id="agentCount">{n}</span>
            </>
          )}
        </h1>
        {!!repos.length && <AddLoop />}
        <button
          className="icon"
          title={wide && search === null ? 'Search (/)' : undefined}
          aria-label={
            search !== null
              ? 'Close search'
              : showLoops
                ? 'Search loops'
                : 'Search agents'
          }
          onClick={() => setSearch(search === null ? '' : null)}
        >
          {search === null ? <LuSearch /> : <LuX />}
        </button>
      </div>
      {search !== null && (
        <Search
          value={search}
          focus
          set={(s) => {
            setSearch(s);
            setTemporary(new Set());
          }}
          placeholder={
            showLoops
              ? 'Search templates, loops and repos'
              : 'Search agents, repos and PRs'
          }
        />
      )}
      <SegmentedControl
        className="filters"
        aria-label="Show work"
        size="s"
        fullWidth
        value={filter}
        onChange={(key) => {
          setFilter(key);
          setTemporary(new Set());
          haptic();
        }}
      >
        {filters.map(([key, title, count]) => (
          <Segment
            key={key}
            value={key}
            className={`filter ${key}Filter`}
            count={count}
            intent={key === 'blocked' && count ? 'warning' : undefined}
          >
            {title}
          </Segment>
        ))}
      </SegmentedControl>
      <div id="agents">
        {!!templates.length && <LoopTemplates names={templates} />}
        {showLoops && !!groups.size && (
          <h2 className="sectionTitle">By repo</h2>
        )}
        {[...groups.keys()]
          .sort((a, b) => a.localeCompare(b))
          .map((repo) => {
            const g = groups.get(repo)!;
            g.agents.sort((a, b) => a.name.localeCompare(b.name));
            g.loops.sort((a, b) => a.name.localeCompare(b.name));
            return (
              <RepoGroup
                key={repo}
                repo={repo}
                group={g}
                collapsed={folded.has(repo)}
                toggle={() => toggle(repo)}
              />
            );
          })}
        {!groups.size && !templates.length && (
          <div className="empty">
            {showLoops ? <LuRepeat2 /> : <LuTerminal />}
            <b>
              {term
                ? 'No matches'
                : filter === 'blocked'
                  ? 'All caught up'
                  : filter === 'loops'
                    ? 'No loops yet'
                    : filter === 'working'
                      ? 'No agents working'
                      : 'No agents running'}
            </b>
            {showLoops && !term ? (
              <span>
                {repos.length
                  ? 'Use Add loop to create your first template.'
                  : 'Add a repo to run a loop.'}
              </span>
            ) : term || filter !== 'all' ? (
              <button
                className="link"
                onClick={() => {
                  setFilter('all');
                  setSearch(null);
                }}
              >
                Show all work
              </button>
            ) : (
              <span>Start a task here or from your Mac.</span>
            )}
          </div>
        )}
      </div>
      {!showLoops && (
        <div className="manage">
          <Clean />
        </div>
      )}
    </section>
  );
}
