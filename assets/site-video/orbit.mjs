// The fictional project in the film. Keep the plan, machine list and PRs
// consistent across the terminal, menu bar and the two sizes of the app.
import { now, state } from '../phone-shots/hub.mjs';

export const goal = 'Track satellites in 3D. Predict the next pass over Oslo.';
export const jobs = [
  { repo: 'orbit-api', name: 'feed', task: 'Import satellite data', machine: 'vm-1', pr: 93 },
  { repo: 'orbit-api', name: 'orbits', task: 'Calculate orbits', machine: 'vm-1', pr: 94 },
  { repo: 'orbit-api', name: 'passes', task: 'Predict the next pass', machine: 'vm-1', pr: 95 },
  { repo: 'orbit-web', name: 'globe', task: 'Draw the Earth in 3D', pr: 127 },
  { repo: 'orbit-web', name: 'oslo', task: 'Show the pass in Oslo time', pr: 128 },
];
export const repos = [...new Set(jobs.map((job) => job.repo))];

const plan = repos.map((repo) => {
  const tasks = jobs.filter((job) => job.repo === repo).map((job) => '- ' + job.task);
  return [`**${repo}**`, ...tasks].join('\n');
}).join('\n\n');

const pull = ({ repo, pr }) => `https://github.com/demo/${repo}/pull/${pr}`;
const lead = {
  name: 'orbit', lead: true, pane: 'w1:p1', kind: 'claude', workstream: 'orbit',
  repo: 'workstreams', status: 'idle', description: goal, branch: 'demo/orbit',
};
const last = jobs.at(-1);
const web = {
  name: last.name, pane: 'w6:p1', kind: 'codex', workstream: 'orbit', repo: last.repo,
  status: 'done', description: last.task, branch: 'demo/' + last.name, review: 'clean',
  prNumber: last.pr, pr: pull(last),
};

// Each shot has its own URL. Only the tab that taps the second button
// sees the PR change state.
export function orbitHub(preview, { path: file, patch }) {
  let merged = false;
  return (path, method) => {
    const [, scene, ...rest] = path.split('/');
    if (!['plan', 'review', 'confirm'].includes(scene)) return;
    const planning = scene === 'plan';
    const done = scene === 'confirm' && merged;
    const status = planning ? 'planning' : 'active';
    const json = (data) => ({ type: 'application/json', body: JSON.stringify(data) });

    switch (decodeURIComponent(rest.join('/'))) {
      case 'api/state': {
        const stream = {
          name: 'orbit', goal, status, repos, go: planning, done: planning ? 0 : done ? 5 : 4,
          waits: planning ? 'you: your go to the plan' : done ? '' : `the PR of ${web.name} (${web.repo})`,
          pieces: planning ? [] : jobs.map((job) => ({
            ...job, pr: pull(job), pane: job === last ? web.pane : undefined,
            status: job === last && !done ? 'done' : 'merged',
            prState: job === last && !done ? 'open' : 'merged',
          })),
        };
        const agents = planning ? [lead] : [lead, { ...web, prStatus: done ? 'merged' : 'approved' }];
        return json({
          ...state('before'), agents, repos, defaultRepo: web.repo, workstreams: [stream],
          queue: [], loops: [], pages: [], machines: ['local', 'vm-1'],
        });
      }
      case 'api/workstreams/orbit':
        return json({ status, at: now, plan: `${plan}\n\nrepos: ${repos.join(', ')}` });
      case 'api/agents/w6:p1/diff':
        return json({
          name: web.name, base: 'main',
          files: [{ path: file, added: 5, deleted: 1, patch }],
        });
      case 'api/agents/w6:p1/pr':
        return json({
          number: web.prNumber, url: web.pr, title: web.description, status: done ? 'merged' : 'approved',
          additions: 5, deletions: 1, changedFiles: 1,
          html: `<h2>Preview</h2><p><img alt="Next pass over Oslo" src="data:image/webp;base64,${preview}"></p>`,
        });
      case 'api/agents/w6:p1/merge':
        if (method === 'POST' && scene === 'confirm') {
          merged = true;
          return json({ merged, message: 'Merged PR #128.' });
        }
        return json({
          number: web.prNumber, state: done ? 'merged' : 'open', head: 'a'.repeat(40),
          base: 'main', method: 'squash', blocks: [],
        });
      case 'api/merged':
        return json({ prs: [] });
    }
  };
}
