// Record the two Git worktrees on the Mac. The terminal, iPad diff and
// final pass time all come from the same change. withPhone removes tmp.
import { execFileSync } from 'node:child_process';
import { mkdirSync, realpathSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

import { jobs } from './orbit.mjs';

export function recordTerminal(tmp) {
  const { repo, name } = jobs.at(-1);
  const root = join(realpathSync(tmp), repo);
  const path = 'src/next-pass.js';
  const branch = (job) => '.worktrees/' + job.name;
  // Ignore the caller's Git environment, templates, hooks and signing
  // settings. Use a fixed date so the commit ID stays the same.
  const date = '2026-07-01T12:00:00Z';
  const env = {
    PATH: process.env.PATH, HOME: process.env.HOME, TMPDIR: process.env.TMPDIR,
    GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null',
    GIT_AUTHOR_DATE: date, GIT_COMMITTER_DATE: date, LANG: 'C',
  };
  const run = (cwd, program, ...args) => execFileSync(program, args, {
    cwd, env, encoding: 'utf8', timeout: 10000,
  });
  const git = (...args) => run(root, 'git', ...args);

  mkdirSync(join(root, 'src'), { recursive: true });
  git('init', '--quiet', '--template=', '-b', 'main');
  writeFileSync(join(root, path), `export function passTime(pass) {
  return pass.toISOString().slice(11, 16);
}
`);
  writeFileSync(join(root, 'preview.mjs'), `import { passTime } from './src/next-pass.js';

const pass = new Date('2026-07-01T17:42:00Z');
console.log('LYRA-7   Next pass over Oslo   ' + passTime(pass));
`);
  writeFileSync(join(root, 'package.json'), '{"type":"module"}\n');
  git('add', '.');
  git('-c', 'user.name=Orbit', '-c', 'user.email=orbit@example.org', 'commit', '-qm', 'Preview the next pass');
  for (const job of jobs.filter((job) => job.repo === repo)) {
    git('worktree', 'add', '-q', '-b', 'demo/' + job.name, branch(job));
  }

  const tree = join(root, '.worktrees', name);
  writeFileSync(join(tree, path), `export function passTime(pass) {
  return new Intl.DateTimeFormat('nb-NO', {
    timeZone: 'Europe/Oslo',
    hour: '2-digit',
    minute: '2-digit',
  }).format(pass);
}
`);
  const patch = run(tree, 'git', 'diff', '--', path);
  const preview = run(tree, process.execPath, 'preview.mjs').trim();
  const list = git('worktree', 'list').trimEnd().replaceAll(root, '/Users/ada/dev/' + repo);
  if (!preview.endsWith('19:42') || !patch || !list.includes('[demo/' + name + ']')) {
    throw new Error('Check the Orbit worktrees, diff and Oslo pass time before rendering.');
  }
  return { repo, name, list, preview, path, patch };
}
