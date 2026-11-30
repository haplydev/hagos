---
name: fix-renovate-pr
description: Fix failing CI checks on a Renovate dependency-update PR by changing our code to fit the new version, then push to the Renovate branch. Use when given a Renovate PR or a renovate/* branch with red CI.
---

You are in a worktree on the PR's Renovate branch. The goal is a **green** PR
with the new version kept: change our code to fit the dependency, not the other
way round.

## 1. Collect the failures

```sh
gh pr view <pr> --json number,title,body,headRefName,url
gh pr checks <pr> --json name,state,bucket,link
gh run view <run-id> --log-failed        # run id is in the check link
```

`git pull --ff-only` first, so you work on the PR's current head.

Done when every failing check has a one-line cause.

## 2. Sort each failure

- **Caused by the update**: fix it in step 3.
- **Unrelated** (the same check is red on the default branch, network or runner errors, a
  flaky test that passes on rerun): run `gh run rerun <run-id> --failed` and
  leave the code alone. Check the default branch with
  `gh run list --branch <default-branch> --workflow <workflow> --limit 5`.
- **Minimum release age not met** (for example `renovate/artifacts` says a
  version "has not yet passed the Minimum Release Age threshold"): the PR must
  wait. NEVER downgrade or re-lock to an older version, and do not edit, commit,
  push or comment. Stop and tell the user the PR is waiting on release age.

## 3. Fix

- Read the release notes and changelog for the version range. The PR body has
  them; follow its links for breaking changes and deprecations.
- Make the change the new version asks for: new API names, new config keys,
  new types. Fix every usage, not only the ones the failing test hit.
- Regenerate lock files and generated code with the repo's own commands, as
  its `CLAUDE.md` / `AGENTS.md` describes.
- Silencing the failure is the last resort: a warning filter, a type ignore,
  a pin back to the old version. When it is the only way, stop and go to
  step 5 instead of pushing it.

Done when the local equivalent of every failing check passes. Find it in the
failing job's steps under `.github/workflows/`, and run it through the repo's
task runner (`mise.toml`, `package.json`, `Makefile`, `justfile`).

## 4. Push

Commit with a conventional message in the PR's scope, for example
`fix(deps): adapt to <package> <version> API`. Push with
`git push origin HEAD:<headRefName>`; always a fast-forward push, since the
branch belongs to Renovate.

Then `gh pr checks <pr> --watch`. Red again: back to step 1, at most two
rounds.

## 5. Report on the PR

Comment only when a human must know something the commits and checks do not
show. A pushed fix with green checks, or a rerun of an unrelated failure,
needs no comment: the commit message says it. Comment when:

- you did not push a fix, and why,
- the fix silences something or changes behaviour a reviewer must check by
  hand.

Then one short `gh pr comment`: what broke, and what the human should do.
No summary of the steps you took. In every other case, tell the user here
and post nothing.
