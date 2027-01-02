import {
  ListGroup,
  ListGroupItem,
  Segment,
  SegmentedControl,
  useHaptic,
  useHotkeys,
} from '@devmoods/ui';
import { useRef, useState, type ReactNode } from 'react';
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
  LuTerminal,
  LuWaypoints,
  LuX,
} from 'react-icons/lu';

import { useAgentActions } from './agentactions';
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
  workstreamLink,
  type Agent,
  type Loop,
  type Workstream,
} from './model';
import { Steps } from './steps';
import { Failure, Search, Tag, useHub } from './ui';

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
    <Tag
      title={title}
      className={prStates.has(status || '') ? status : ''}
      aria-label={`Pull request ${int(number)}, ${title}`}
    >
      <Icon />#{int(number)}
    </Tag>
  );
}

export function Review({ agent: a }: { agent: Agent }) {
  return a.review && a.review !== '-' ? (
    <Tag
      className={
        a.review.includes('finding')
          ? 'changes'
          : a.review === 'clean'
            ? 'approved'
            : ''
      }
    >
      {a.review}
    </Tag>
  ) : null;
}
// Harness names, as the composer uses them, to their Herdr kinds.
const kindOfName: Record<string, string> = {
  'claude-code': 'claude',
  antigravity: 'agy',
  'pi-coding-agent': 'pi',
  'grok-build': 'grok',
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
    <Tag>{kind}</Tag>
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

// An agent, for a ListGroup as="div". showRepo is for a list with agents of
// more repos, and inPage for a list in a page.
export function AgentRow({
  agent: a,
  showRepo = false,
  inPage = false,
}: {
  agent: Agent;
  showRepo?: boolean;
  inPage?: boolean;
}) {
  const { pane, wide } = useHub();
  const actions = useAgentActions(a, inPage);
  const wait = a.mergeWait;

  return (
    <>
      <ListGroupItem
        as="a"
        href={agentLink(a.pane)}
        className="agent"
        aria-current={a.pane === pane ? 'page' : undefined}
        marker={needsYou(a) ? 'warning' : undefined}
        // The page opens beside the list there.
        chevron={!wide || inPage}
        actions={actions}
        title={
          <div className="line">
            <Kind kind={a.kind} />
            <strong className="agentName">{a.name}</strong>
          </div>
        }
        description={
          a.description && <div className="desc clamp">{a.description}</div>
        }
      >
        <div className="meta">
          <Status status={a.status} />
          <PRTag number={a.prNumber} status={a.prStatus} />
          <Review agent={a} />
          {a.started && <time dateTime={a.started}>{ago(a.started)}</time>}
        </div>
        {(showRepo || a.machine || (a.branch && a.branch !== a.name)) && (
          <small className="branch">
            {showRepo && (
              <span>
                <LuFolderGit2 />
                {a.repo}
              </span>
            )}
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
      </ListGroupItem>
      {wait && (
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
      )}
    </>
  );
}

function Counts({
  agents,
  children,
}: {
  agents: Agent[];
  children?: ReactNode;
}) {
  const { eink } = useHub();
  const totals = new Map<string, number>();

  for (const a of agents) {
    if (!a.main || a.status === 'blocked') {
      const k = needsYou(a) ? 'blocked' : statusOf(a.status);
      totals.set(k, (totals.get(k) || 0) + 1);
    }
  }

  return (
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
      {children}
    </span>
  );
}

// How far a workstream is.
export function StreamStatus({ stream: w }: { stream: Workstream }) {
  return (
    <>
      <Tag className={w.go ? 'needsGo' : ''}>{w.status}</Tag>
      {w.pieces.length > 0 && (
        <span>
          {int(w.done)} of {w.pieces.length} done
        </span>
      )}
    </>
  );
}

// A workstream, with its agents folded under it.
function StreamGroup({
  stream: w,
  agents,
  open,
  toggle,
}: {
  stream: Workstream;
  agents: Agent[];
  open: boolean;
  toggle: () => void;
}) {
  const { workstream, wide } = useHub();
  return (
    <ListGroup as="div" className="stream" data-stream={w.name}>
      <ListGroupItem
        as="a"
        href={workstreamLink(w.name)}
        aria-current={w.name === workstream ? 'page' : undefined}
        chevron={!wide}
        title={
          <div className="line">
            <LuWaypoints />
            <strong className="agentName">{w.name}</strong>
          </div>
        }
        description={<div className="desc clamp">{w.goal}</div>}
      >
        <div className="meta">
          <StreamStatus stream={w} />
          {w.waits && <span className="clamp">Waits for {w.waits}</span>}
        </div>
      </ListGroupItem>
      {agents.length > 0 && (
        <ListGroupItem
          as="button"
          className="streamAgents"
          aria-expanded={open}
          onClick={toggle}
          title={
            <span className="line">
              <span className="repoName">
                {agents.length} {agents.length === 1 ? 'agent' : 'agents'}
              </span>
              <LuChevronDown className="chevron" />
            </span>
          }
          end={<Counts agents={agents} />}
        />
      )}
      {open && agents.map((a) => <AgentRow key={a.pane} agent={a} showRepo />)}
    </ListGroup>
  );
}

interface Group {
  agents: Agent[];
  loops: Loop[];
}

function RepoGroup({
  repo,
  group,
  showLoops,
  compactLoops,
  collapsed,
  toggle,
}: {
  repo: string;
  group: Group;
  showLoops: boolean;
  compactLoops: boolean;
  collapsed: boolean;
  toggle: () => void;
}) {
  const { state, start } = useHub();
  const unread = group.loops.reduce((sum, l) => sum + (l.unread || 0), 0);
  const active =
    group.agents.some((a) => a.status === 'working' || needsYou(a)) ||
    group.loops.some((l) => l.busy > 0) ||
    unread > 0;
  const loopView = collapsed ? 'hidden' : compactLoops ? 'compact' : 'full';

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
          {showLoops && (
            <span className="loopCount">({group.loops.length})</span>
          )}
          <LuChevronDown className="chevron" />
          <Counts agents={group.agents}>
            {collapsed && unread > 0 && (
              <span className="unread">{unread} unread</span>
            )}
          </Counts>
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
      <ListGroup as="div" hidden={collapsed}>
        {group.agents.map((a) => (
          <AgentRow key={a.pane} agent={a} />
        ))}
        {group.loops.map((l) => (
          <LoopRow key={l.key} loop={l} view={loopView} />
        ))}
      </ListGroup>
    </section>
  );
}

// The repo a loop is listed under. The hub sends no owner when the repo is
// only on another machine. The agents there have the full name, so take
// theirs, when only one can be it.
function loopRepo(l: Loop, agentRepos: string[]) {
  if (l.owner) {
    return l.owner;
  }
  const found = agentRepos.filter((repo) => repo.endsWith(`/${l.repo}`));
  return found.length === 1 ? found[0] : l.repo;
}

export function Agents() {
  const {
    state: {
      agents,
      loops,
      loopTemplates,
      repos,
      workstreams,
      streamsError,
      todos,
      todosError,
    },
    wide,
  } = useHub();
  const box = useRef<HTMLElement>(null);
  const haptic = useHaptic();
  const [filter, setFilter] = useState('all');
  const [search, setSearch] = useState<string | null>(null);
  const [collapsed, collapse] = useState(
    () => new Set(store.list<string>('collapsed')),
  );
  // Closed at first, so this has the open ones.
  const [openStreams, setOpenStreams] = useState(
    () => new Set(store.list<string>('openStreams')),
  );
  const [openLoopRepos, setOpenLoopRepos] = useState(new Set<string>());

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
  // By repo starts closed. A search leaves its open repos alone.
  const byRepo = showLoops && !term;

  const groups = new Map<string, Group>();
  function group(repo: string) {
    if (!groups.has(repo)) {
      groups.set(repo, { agents: [], loops: [] });
    }
    return groups.get(repo)!;
  }
  // An agent of a workstream is under it, and not also under its repo.
  const streams = new Map(
    workstreams.map((w) => [
      w.name,
      {
        stream: w,
        agents: [] as Agent[],
        found:
          !!term &&
          [w.name, w.goal, w.waits, ...w.repos]
            .join(' ')
            .toLowerCase()
            .includes(term),
      },
    ]),
  );

  for (const a of agents) {
    const stream = streams.get(a.workstream || '');
    if (
      filter === 'blocked'
        ? !needsYou(a)
        : filter !== 'all' && a.status !== filter
    ) {
      continue;
    }
    if (
      term &&
      !stream?.found &&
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
    (stream ?? group(a.repo || '')).agents.push(a);
  }
  const shownStreams = [...streams.values()].filter(
    ({ stream: w, agents: list, found }) =>
      list.length > 0 ||
      ((filter === 'all' || (filter === 'blocked' && w.go)) &&
        (!term || found)),
  );
  if (['all', 'loops'].includes(filter)) {
    const agentRepos = [...new Set(agents.map((a) => a.repo || ''))];

    for (const l of loops) {
      const repo = loopRepo(l, agentRepos);
      // Under All, a repo with no agents in the list only shows in a search.
      if (
        term
          ? [l.name, repo, l.last?.text].join(' ').toLowerCase().includes(term)
          : showLoops || groups.has(repo)
      ) {
        group(repo).loops.push(l);
      }
    }
  }
  const steps =
    filter === 'blocked'
      ? todos.filter(
          (s) =>
            !term ||
            [s.text, s.repo, s.name, s.pr]
              .join(' ')
              .toLowerCase()
              .includes(term),
        )
      : [];
  // With a filter or a search the matches show, as in a collapsed repo.
  const streamKey = (name: string) => `workstream:${name}`;

  const isOpen = (name: string) =>
    filtered ? !temporary.has(streamKey(name)) : openStreams.has(name);

  function toggleStream(name: string) {
    const key = filtered ? streamKey(name) : name;
    const next = new Set(filtered ? temporary : openStreams);
    if (!next.delete(key)) {
      next.add(key);
    }
    if (filtered) {
      setTemporary(next);
    } else {
      setOpenStreams(next);
      store.set('openStreams', JSON.stringify([...next]));
    }
    haptic('impact');
  }

  function toggle(repo: string) {
    const next = new Set(byRepo ? openLoopRepos : folded);
    if (!next.delete(repo)) {
      next.add(repo);
    }
    if (byRepo) {
      setOpenLoopRepos(next);
    } else if (filtered) {
      setTemporary(next);
    } else {
      collapse(next);
      store.set('collapsed', JSON.stringify([...next]));
    }
    haptic('impact');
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
    [
      'blocked',
      'Needs you',
      agents.filter(needsYou).length +
        workstreams.filter((w) => w.go).length +
        todos.length,
    ],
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
          setOpenLoopRepos(new Set());
          haptic('selection');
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
        {!showLoops && <Failure text={streamsError} />}
        {shownStreams.length > 0 && (
          <>
            <h2 className="sectionTitle">Workstreams</h2>
            {shownStreams.map(({ stream: w, agents: list }) => (
              <StreamGroup
                key={w.name}
                stream={w}
                agents={list.sort(
                  (a, b) =>
                    Number(!!b.lead) - Number(!!a.lead) ||
                    a.name.localeCompare(b.name),
                )}
                open={isOpen(w.name)}
                toggle={() => toggleStream(w.name)}
              />
            ))}
          </>
        )}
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
                showLoops={showLoops}
                compactLoops={!filtered}
                collapsed={byRepo ? !openLoopRepos.has(repo) : folded.has(repo)}
                toggle={() => toggle(repo)}
              />
            );
          })}
        {filter === 'blocked' && <Failure text={todosError} />}
        {!!steps.length && <Steps steps={steps} />}
        {!groups.size &&
          !templates.length &&
          !shownStreams.length &&
          !steps.length && (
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
    </section>
  );
}
