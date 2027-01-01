export interface Agent {
  pane: string;
  name: string;
  repo: string;
  kind: string;
  status: string;
  description?: string;
  branch?: string;
  machine?: string;
  review?: string;
  pr?: string;
  prNumber?: number;
  prStatus?: string;
  mergeWait?: { reason: string; next: string; since: string };
  url?: string;
  // Open app works here. An older hub does not send it.
  canOpen?: boolean;
  main?: boolean;
  started?: string;
  issue?: string;
  // The workstream it works in, also one that ended, and whether it leads it.
  workstream?: string;
  lead?: boolean;
}
// A workstream (hagos workstream): one goal, a lead agent, and a piece of the
// work in each repo.
export interface Workstream {
  name: string;
  goal: string;
  status: string;
  waits?: string;
  // It waits for your go to the plan.
  go?: boolean;
  done: number;
  pieces: Piece[];
  repos: string[];
  // Starts its lead again, in a terminal. An older hub does not send it.
  leadCommand?: string;
  // Hagos starts one by itself when something happens to a piece.
  leadReturns?: boolean;
  // Something has happened, and a new lead waits for room on the machine.
  leadFull?: boolean;
}
export interface Piece {
  // Its worktree. None while it is queued.
  name?: string;
  repo: string;
  machine?: string;
  pane?: string;
  task?: string;
  // The agent's status, queued, failed, merged, closed or removed.
  status: string;
  queue?: number;
  waits?: string;
  pr?: string;
  prState?: string;
}
// What the lead wrote (GET workstreams/{name}).
export interface WorkstreamPlan {
  status: string;
  plan?: string;
  truncated?: boolean;
  at?: string;
  notes?: string;
}
export function needsYou(a: Agent) {
  return a.status === 'blocked' || !!a.mergeWait;
}
export interface Loop {
  key: string;
  name: string;
  repo: string;
  owner?: string;
  schedule: string;
  next: string;
  skipped?: string;
  machine?: string;
  on: boolean;
  paused: boolean;
  can_run: boolean;
  busy: number;
  prs: number;
  unread: number;
  today: string;
  week: string;
  last_kind?: string;
  last?: { text: string; started: string; pr?: string };
  harness?: string;
  model?: string;
  effort?: string;
}
// LoopSettings is what the loop editor gets for a repo's loop (your
// keys and what it has without them) or a template (its keys and prompt).
export interface LoopSettings {
  file: string;
  mine: Record<string, unknown>;
  inherited?: Record<string, unknown>;
  on?: boolean;
  template?: string;
  prompt_file?: string;
  repo_harness?: string;
  default_machine?: string;
  prompt?: string;
  used_by?: string[];
  read_only?: string;
}
// Once is a loop to run once: a configured loop (loop), a template
// (template), or the draft of a new template, saved first (draft).
export interface Once {
  repo: string;
  name: string;
  template?: boolean;
  loop?: Loop;
  draft?: string;
}
export interface Job {
  id: string;
  text: string;
  repo: string;
  name?: string;
  status: string;
  log: string;
  started: string;
  warnings?: string[];
  repoOnly?: boolean;
  loop?: string;
  draft?: string;
  saved?: boolean;
  queue?: number;
}
// How a status reads on a start and in the queue.
export const statusLabels: Record<string, string> = {
  waiting: 'Waiting',
  starting: 'Starting',
  queued: 'Queued',
  failed: 'Failed',
};

// Work that waits in the queue (hagos queue) for room on a machine, or a
// due loop run that waits for its turn.
export interface QueueItem {
  id: number;
  added: string;
  repo: string;
  on?: string;
  task: string;
  status: string;
  waits?: string;
  failed?: string;
  version?: string;
  editable?: boolean;
  loop?: boolean;
  needed?: boolean;
}
export interface Draft {
  id: number;
  text: string;
  repo?: string;
  created: string;
}
// A step only you can do (hagos todo), which an agent left for you.
export interface Step {
  id: number;
  text: string;
  repo?: string;
  name?: string;
  // The worktree it comes from, while that is there.
  path?: string;
  pr?: string;
  // Hagos does not merge the PR before you tick it off.
  before_merge: boolean;
  created: string;
}
export interface Hub {
  // The hub is busy: something in here is from its last look, or not there
  // yet. Ask again soon.
  old?: boolean;
  agents: Agent[];
  loops: Loop[];
  loopTemplates: string[];
  // Older hubs ignore the body of Run now.
  loopRunAgent?: boolean;
  jobs: Job[];
  queue: QueueItem[];
  manageQueue?: boolean;
  queueError?: string;
  workstreams: Workstream[];
  streamsError?: string;
  // The app can start one. An older hub cannot.
  newWorkstream?: boolean;
  // The app can change the repos of a workstream. An older hub cannot.
  changeRepos?: boolean;
  drafts: Draft[];
  todos: Step[];
  todosError?: string;
  pages: { plugin: string; title: string; href: string }[];
  repos: string[];
  repoDirs: string[];
  defaultRepo?: string;
  /** You can call Hagos on this hub. An older hub does not say. */
  call?: boolean;
  editConfig?: boolean;
  editPlugins?: boolean;
  kinds: string[];
  harness: string;
  choices: Record<string, { models?: string[]; efforts?: string[] }>;
  machines: string[];
  gh: boolean;
}
export interface Start {
  repo: string;
  issue?: { number: number; title: string };
  // The finished PR it goes on from.
  followUp?: FollowUp;
  // The earlier start it does again.
  past?: Past;
}
export type FollowUp = Pick<PR, 'number' | 'title' | 'url'>;
export interface Picks {
  agent: string;
  model: string;
  effort: string;
  machine: string;
}
// A task you started on this device, for Reuse.
export interface Past extends Picks {
  repo: string;
  text: string;
  at: string;
  ship?: boolean;
  followUp?: FollowUp;
}
export interface Repeat {
  repo: string;
  prompt?: string;
  name?: string;
  at?: string;
}
export interface PR {
  head?: string;
  number: number;
  title: string;
  status: string;
  draft?: boolean;
  url: string;
  html: string;
  additions: number;
  deletions: number;
  changedFiles: number;
}
// Whether the PR can merge now (GET merge). It can when it is open and
// nothing blocks it. notes do not stop it.
export interface MergeState {
  number: number;
  state: string;
  head: string;
  base: string;
  method: string;
  blocks: { reason: string; next?: string; needsReview?: boolean }[];
  notes?: string[];
}
export interface Merged extends Pick<
  PR,
  'title' | 'number' | 'url' | 'additions' | 'deletions'
> {
  // Its name on GitHub.
  repo: string;
  mergedAt: string;
  // The repo on the hub, as in repos: where a follow-up starts. An older hub
  // does not send it.
  checkout?: string;
}
export interface Issue {
  number: number;
  url: string;
  title: string;
  updatedAt: string;
  pane?: string;
  agent?: string;
  author?: string;
  assignees?: string[];
  labels?: { name: string; color?: string }[];
}
export const statuses = new Map([
  ['blocked', 'Needs you'],
  ['working', 'Working'],
  ['done', 'Done'],
  ['idle', 'Idle'],
  ['unknown', 'Unknown'],
]);
export function statusOf(status: string) {
  return statuses.has(status) ? status : 'unknown';
}

export function ago(iso?: string) {
  const s = Math.max(0, (Date.now() - Date.parse(iso || '')) / 1000);
  if (!Number.isFinite(s)) {
    return '';
  }
  if (s < 45) {
    return 'Just now';
  }
  if (s < 3600) {
    return `${Math.round(s / 60)}m ago`;
  }
  if (s < 86400) {
    return `${Math.round(s / 3600)}h ago`;
  }
  return `${Math.round(s / 86400)}d ago`;
}

// A picture in an agent's uploads folder, as the hub names it.
export const uploadName = /^[\w.-]+\.(?:jpe?g|png|gif|webp)$/i;

export const webURL = (url?: string) =>
  typeof url === 'string' && /^https?:\/\/\S+$/i.test(url) ? url : undefined;

export const int = (n: number) => (Number.isSafeInteger(n) ? n : 0);

export const agentPath = (pane: string) =>
  `api/agents/${encodeURIComponent(pane)}`;

export const agentLink = (pane: string) => `#a/${encodeURIComponent(pane)}`;

export const diffLink = (pane: string) => `${agentLink(pane)}/diff`;

export const workstreamLink = (name: string) =>
  `#w/${encodeURIComponent(name)}`;

export const store = {
  get(key: string) {
    try {
      return localStorage.getItem(key) ?? '';
    } catch {
      return '';
    }
  },
  set(key: string, value: string) {
    try {
      if (value) {
        localStorage.setItem(key, value);
      } else {
        localStorage.removeItem(key);
      }
    } catch {}
  },
  list<T>(key: string): T[] {
    try {
      const l = JSON.parse(this.get(key));
      if (Array.isArray(l)) {
        return l;
      }
    } catch {}
    return [];
  },
};
