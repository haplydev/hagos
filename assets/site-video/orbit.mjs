// The fictional project in the film. Keep the plan, machine list and PRs
// consistent across the terminal, menu bar and the two sizes of the app.
import { now, state } from '../phone-shots/hub.mjs';

export const goal = 'Track satellites in 3D. Predict the next pass over Oslo.';
export const jobs = [
  { repo: 'feed', task: 'Import satellite data', machine: 'vm-1', pr: 86 },
  { repo: 'physics', task: 'Calculate orbits', machine: 'vm-1', pr: 27 },
  { repo: 'api', task: 'Predict the next pass', machine: 'vm-1', pr: 95 },
  { repo: 'globe', task: 'Draw the Earth in 3D', pr: 61 },
  { repo: 'web', task: 'Show the pass in Oslo time', pr: 128 },
];

const plan = jobs.map(({ repo, task }, i) => `${i + 1}. **${repo}** — ${task}`).join('\n');
const repos = jobs.map((j) => j.repo);
const lead = {
  name: 'orbit', lead: true, pane: 'w1:p1', kind: 'claude', workstream: 'orbit',
  repo: 'workstreams', status: 'idle', description: goal, branch: 'demo/orbit',
};
const web = {
  name: 'oslo', pane: 'w6:p1', kind: 'codex', workstream: 'orbit', repo: 'web',
  status: 'done', description: jobs.at(-1).task, branch: 'demo/oslo', review: 'clean',
  prNumber: 128, pr: 'https://github.com/demo/web/pull/128',
};

// Each shot has its own URL. Only the tab that taps the second button
// sees the PR change state.
export function orbitHub(preview) {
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
          waits: planning ? 'you: your go to the plan' : done ? '' : 'the PR of oslo (web)',
          pieces: planning ? [] : jobs.map(({ repo, task, machine, pr }) => ({
            repo, task, machine, name: repo === 'web' ? web.name : repo,
            pane: repo === 'web' ? web.pane : undefined,
            pr: `https://github.com/demo/${repo}/pull/${pr}`,
            status: repo === 'web' && !done ? 'done' : 'merged',
            prState: repo === 'web' && !done ? 'open' : 'merged',
          })),
        };
        const agents = planning ? [lead] : [lead, { ...web, prStatus: done ? 'merged' : 'approved' }];
        return json({
          ...state('before'), agents, repos, defaultRepo: 'web', workstreams: [stream],
          queue: [], loops: [], pages: [], machines: ['local', 'vm-1'],
        });
      }
      case 'api/workstreams/orbit':
        return json({ status, at: now, plan: `${plan}\n\nrepos: ${repos.join(', ')}` });
      case 'api/agents/w6:p1/diff':
        return json({
          name: web.name, base: 'main',
          files: [{
            path: 'src/next-pass.ts', added: 5, deleted: 1,
            patch: `diff --git a/src/next-pass.ts b/src/next-pass.ts
--- a/src/next-pass.ts
+++ b/src/next-pass.ts
@@ -1,3 +1,7 @@
 export function passTime(pass: Date) {
-  return pass.toISOString().slice(11, 16);
+  return new Intl.DateTimeFormat('nb-NO', {
+    timeZone: 'Europe/Oslo',
+    hour: '2-digit',
+    minute: '2-digit',
+  }).format(pass);
 }
`,
          }],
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
