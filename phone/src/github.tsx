import {
  Button,
  LinkOverlay,
  ListGroup,
  ListGroupItem,
  MobilePage,
  Skeleton,
} from '@devmoods/ui';
import { useEffect, useMemo, useRef, useState } from 'react';
import {
  LuArrowUpRight,
  LuChevronRight,
  LuCircleDot,
  LuGitMerge,
  LuLoaderCircle,
} from 'react-icons/lu';

import { api, usePoll } from './api';
import {
  ago,
  agentLink,
  webURL,
  type Merged,
  type Issue,
  type Agent,
  type Job,
  type Start,
} from './model';
import { useVisible } from './platform';
import { Failure, Search, Tag, useHub, usePage } from './ui';

interface Archive {
  prs: Merged[];
  next?: string;
  until?: string;
}
export function useArchive(active: boolean) {
  const last = useRef<Archive>({ prs: [] });
  const more = useRef(false);
  const paged = useRef(false);
  const { error, busy, refresh, data } = usePoll(active, async (signal) => {
    const after = more.current ? last.current.next : '';
    more.current = false;
    const page = await api<Archive>(
      `api/merged${after ? `?after=${encodeURIComponent(after)}` : ''}`,
      undefined,
      35000,
      signal,
    );
    const byURL = new Map(last.current.prs.map((p) => [p.url, p]));

    for (const p of page.prs || []) {
      byURL.set(p.url, p);
    }
    const prs = [...byURL.values()].sort(
      (a, b) => Date.parse(b.mergedAt) - Date.parse(a.mergedAt),
    );
    // Refreshing the first page must not reset the oldest loaded cursor.
    if (!signal.aborted) {
      if (after) {
        paged.current = true;
      }
      last.current = {
        ...(after || !paged.current ? page : last.current),
        prs,
      };
    }
    return last.current;
  });
  // GitHub orders by last update, not merge time. Older merges are safe
  // to show only once we have loaded the page where they belong.
  const list = useMemo(
    () =>
      data?.prs.filter(
        (p) =>
          !data.next ||
          !data.until ||
          Date.parse(p.mergedAt) >= Date.parse(data.until),
      ) || [],
    [data],
  );
  function loadMore() {
    if (!busy && data?.next) {
      more.current = true;
      void refresh();
    }
  }
  return { list, busy, error, next: data?.next, refresh, loadMore };
}
export type History = ReturnType<typeof useArchive>;

function dayName(iso: string) {
  const day = new Date(iso),
    today = new Date();
  day.setHours(0, 0, 0, 0);
  today.setHours(0, 0, 0, 0);
  const n = Math.round((+today - +day) / 864e5);
  if (n === 0) {
    return 'Today';
  }
  if (n === 1) {
    return 'Yesterday';
  }
  return day.toLocaleDateString('en-GB', {
    weekday: 'short',
    day: 'numeric',
    month: 'short',
    year: day.getFullYear() === today.getFullYear() ? undefined : 'numeric',
  });
}

function Merges({
  list,
  recent = false,
}: {
  list: Merged[];
  recent?: boolean;
}) {
  const { start } = useHub();
  return (
    <ListGroup>
      {list.map((p) => (
        <ListGroupItem
          className="merge"
          key={p.url}
          start={<LuGitMerge className="merged" />}
          title={
            <LinkOverlay
              href={webURL(p.url)}
              target="_blank"
              rel="noopener noreferrer"
            >
              <strong>{p.title}</strong>
            </LinkOverlay>
          }
          end={
            p.checkout && (
              <Button
                variant="outlined"
                intent="neutral"
                size="s"
                aria-label={`Follow up on #${p.number}`}
                data-follow={p.number}
                onClick={() => start({ repo: p.checkout!, followUp: p })}
              >
                Follow up
              </Button>
            )
          }
        >
          <div className="meta">
            <span className="truncate" title={p.repo}>
              {p.repo.split('/').at(-1)} #{p.number}
            </span>
            {Boolean(p.additions || p.deletions) && (
              <span>
                <span className="approved">+{p.additions}</span>{' '}
                <span className="danger">−{p.deletions}</span>
              </span>
            )}
            <time>
              {recent
                ? ago(p.mergedAt)
                : new Date(p.mergedAt).toLocaleTimeString('en-GB', {
                    hour: '2-digit',
                    minute: '2-digit',
                  })}
            </time>
          </div>
        </ListGroupItem>
      ))}
    </ListGroup>
  );
}

export function Recent({ archive }: { archive: History }) {
  if (!archive.list.length && !archive.next) {
    return null;
  }
  const midnight = new Date().setHours(0, 0, 0, 0);
  const today = archive.list.filter(
    (p) => Date.parse(p.mergedAt) >= midnight,
  ).length;
  return (
    <section id="mergedWrap">
      <div className="heading">
        <h2>Merged {today > 0 && <span>{today} today</span>}</h2>
        <a id="mergedAll" className="link" href="#merged">
          All
          <LuChevronRight />
        </a>
      </div>
      <Merges list={archive.list.slice(0, 5)} recent />
    </section>
  );
}

export function ArchivePage({ archive: a }: { archive: History }) {
  const groups = useMemo(() => {
    const days = new Map<string, Merged[]>();

    for (const p of a.list) {
      const key = dayName(p.mergedAt);
      if (!days.has(key)) {
        days.set(key, []);
      }
      days.get(key)!.push(p);
    }
    return [...days];
  }, [a.list]);
  return (
    <MobilePage
      {...usePage()}
      id="mergedView"
      title="Merged PRs"
      subtitle={
        <div className="sub">
          Yours on this Mac · {a.list.length}
          {a.next && '+'}
        </div>
      }
    >
      <div className="wrap" id="mergedBody">
        <Failure text={a.error?.message} retry={() => a.refresh()} />
        {!a.error &&
          !groups.length &&
          !a.next &&
          (a.busy ? (
            <Skeleton height={90} />
          ) : (
            <p className="empty">No merged PRs yet.</p>
          ))}
        {groups.map(([day, entries]) => (
          <section key={day}>
            <h2 className="sectionTitle">
              {day} <span>{entries.length}</span>
            </h2>
            <Merges list={entries} />
          </section>
        ))}
        {a.next && (
          <Button
            id="mergedMore"
            variant="outlined"
            intent="neutral"
            isPending={a.busy}
            onClick={a.loadMore}
          >
            Show more
          </Button>
        )}
      </div>
    </MobilePage>
  );
}

interface Count {
  repo: string;
  open: number;
  error?: string;
  off?: boolean;
}
interface Counts {
  repos: Count[];
  loading?: boolean;
}
interface Issues {
  issues: Issue[];
  github?: string;
  more?: boolean;
}
const cached = new Map<string, Issues>();
let overview: Counts | undefined;
const scroll = new Map<string, number>();

// Opens a page where you left it. It scrolls in the view it is in.
function usePosition(key: string) {
  const page = useRef<HTMLElement>(null);
  useEffect(() => {
    const el = page.current!.parentElement!;
    el.scrollTop = scroll.get(key) || 0;
    const remember = () => scroll.set(key, el.scrollTop);
    el.addEventListener('scroll', remember);
    return () => el.removeEventListener('scroll', remember);
  }, [key]);
  return page;
}

export function Overview({
  agents,
  active,
}: {
  agents: Agent[];
  active: boolean;
}) {
  const { data, error, refresh } = usePoll(
    useVisible() && active,
    async (signal) => {
      const counts = await api<Counts>(
        'api/issues/counts',
        undefined,
        10000,
        signal,
      );
      if (!signal.aborted) {
        overview = counts;
      }
      return counts;
    },
    (d) => (d?.loading ? 1500 : undefined),
    overview,
  );
  const [search, setSearch] = useState('');
  const all = data?.repos || [];
  const available = (c: Count) => !c.off && !c.error;
  const some = all.filter((c) => available(c) && c.open > 0);
  const none = [
    ...all.filter((c) => available(c) && !c.open),
    ...all.filter((c) => !available(c)),
  ];
  const working = new Map<string, number>();

  for (const a of agents) {
    if (!a.main && a.issue?.startsWith('#')) {
      working.set(a.repo, (working.get(a.repo) || 0) + 1);
    }
  }
  function rows(entries: Count[], id: string) {
    const matches = entries.filter((c) =>
      c.repo.toLowerCase().includes(search.trim().toLowerCase()),
    );
    if (!matches.length) {
      return null;
    }
    return (
      <section>
        {id === 'issuesNone' && (
          <h2 className="sectionTitle">No open issues</h2>
        )}
        <ListGroup as="div" id={id}>
          {matches.map((c) => {
            const n = working.get(c.repo);
            if (!available(c)) {
              return (
                <ListGroupItem as="div" className="unavailable" key={c.repo}>
                  {c.repo}
                  <small>
                    {c.off ? 'Issues are turned off on GitHub' : c.error}
                  </small>
                </ListGroupItem>
              );
            }
            return (
              <ListGroupItem
                as="a"
                key={c.repo}
                href={`#issues/${encodeURIComponent(c.repo)}`}
                chevron
                end={!!c.open && <Tag className="approved">{c.open} open</Tag>}
              >
                {c.repo}
                {!!n && (
                  <small>
                    {n} agent{n === 1 ? '' : 's'} on issues
                  </small>
                )}
              </ListGroupItem>
            );
          })}
        </ListGroup>
      </section>
    );
  }
  const withIssues = rows(some, 'issuesRepos');
  const withNone = rows(none, 'issuesNone');

  return (
    <MobilePage
      {...usePage()}
      ref={usePosition('')}
      id="issuesView"
      title="Issues"
      subtitle={
        data && (
          <div className="sub">
            {some.length} of {all.length} repos with open issues
          </div>
        )
      }
      end={data?.loading && <LuLoaderCircle className="spin" />}
    >
      <div className="wrap" id="issuesBody">
        <Failure text={error?.message} retry={() => refresh()} />
        {all.length > 5 && (
          <Search placeholder="Search repos" value={search} set={setSearch} />
        )}
        {withIssues}
        {withNone}
        {!error && !withIssues && !withNone && (
          <p className="empty">
            {/* The hub sends the repos it has counted so far. */}
            {!data || data.loading
              ? 'Counting…'
              : all.length
                ? 'No matches'
                : 'No repos found on your Mac.'}
          </p>
        )}
      </div>
    </MobilePage>
  );
}

export function IssueList({
  active,
  repo,
  agents,
  jobs,
  start,
}: {
  active: boolean;
  repo: string;
  agents: Agent[];
  jobs: Job[];
  start: (s: Start) => void;
}) {
  const { data, error, refresh } = usePoll(
    useVisible() && active,
    async (signal) => {
      const issues = await api<Issues>(
        `api/issues?repo=${encodeURIComponent(repo)}`,
        undefined,
        35000,
        signal,
      );
      if (!signal.aborted) {
        cached.set(repo, issues);
      }
      return issues;
    },
    undefined,
    cached.get(repo),
  );
  const [search, setSearch] = useState('');
  const list = data?.issues || [];
  const matches = list.filter((i) =>
    [
      i.title,
      `#${i.number}`,
      i.author,
      i.assignees,
      i.labels?.map((l) => l.name),
    ]
      .join(' ')
      .toLowerCase()
      .includes(search.trim().toLowerCase()),
  );
  return (
    <MobilePage
      {...usePage()}
      ref={usePosition(repo)}
      id="projectView"
      title={repo}
      subtitle={
        <div className="sub">
          {data
            ? `${list.length}${data.more ? '+' : ''} open issues`
            : 'Issues'}
        </div>
      }
      end={
        data?.github && (
          <a
            className="link"
            href={`https://github.com/${data.github}/issues`}
            target="_blank"
            rel="noopener noreferrer"
          >
            GitHub
            <LuArrowUpRight />
          </a>
        )
      }
    >
      <div className="wrap" id="projectBody">
        <Failure text={error?.message} retry={() => refresh()} />
        {!error && !data && <Skeleton height={90} />}
        {data?.more && (
          <small className="newest">
            Showing the newest {list.length}. GitHub has the rest.
          </small>
        )}
        {list.length > 5 && (
          <Search
            placeholder="Search issues and labels"
            value={search}
            set={setSearch}
          />
        )}
        {data && !matches.length && (
          <div className="empty">
            {list.length ? 'No matches' : 'No open issues'}
          </div>
        )}
        {matches.length > 0 && (
          <ListGroup id="issuesList">
            {matches.map((i) => {
              const ref = `#${i.number}`;
              const agent = i.pane
                ? { pane: i.pane, name: i.agent }
                : agents.find(
                    (a) => !a.main && a.repo === repo && a.issue === ref,
                  );
              const job = jobs.find(
                (j) => j.repo === repo && j.text.split(/\s/, 1)[0] === ref,
              );
              const starting =
                job && ['waiting', 'running'].includes(job.status);
              const who = i.assignees?.length
                ? `→ ${i.assignees.join(', ')}`
                : i.author;
              return (
                <ListGroupItem
                  key={i.number}
                  title={
                    <LinkOverlay
                      href={webURL(i.url)}
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      <strong>{i.title || '(no title)'}</strong>
                    </LinkOverlay>
                  }
                  end={
                    agent ? (
                      <a
                        className="link"
                        href={agentLink(agent.pane)}
                        title={agent.name}
                      >
                        Agent
                        <LuChevronRight />
                      </a>
                    ) : (
                      <Button
                        variant="outlined"
                        intent="neutral"
                        size="s"
                        data-issue={i.number}
                        disabled={starting}
                        onClick={() => start({ repo, issue: i })}
                      >
                        {starting
                          ? 'Starting'
                          : job?.status === 'failed'
                            ? 'Try again'
                            : 'Start'}
                      </Button>
                    )
                  }
                >
                  <div className="meta">
                    <LuCircleDot className="approved" />
                    {ref} {who} · {ago(i.updatedAt)}
                  </div>
                  <div className="labels">
                    {i.labels?.slice(0, 4).map((l) => (
                      <Tag key={l.name}>
                        <i
                          style={{
                            backgroundColor: /^[0-9a-f]{6}$/i.test(
                              l.color || '',
                            )
                              ? `#${l.color}`
                              : undefined,
                          }}
                        />
                        {l.name}
                      </Tag>
                    ))}
                  </div>
                </ListGroupItem>
              );
            })}
          </ListGroup>
        )}
      </div>
    </MobilePage>
  );
}
