# Plan: know when a repo was deployed

Not built. Written 2026-12-07 to answer: should agentctl have a small deploy API, so it knows when a deploy happened? Pull, or other systems push (webhooks)?

## Short answer

Yes, but small, and only if smoke (#83) or a "live now" reply is built in agentctl. If smoke goes to control-plane (option 1 in #83), agentctl does not need this.

The small version: one new event, `deployed`. Core does not know any deploy tool. A deploy comes in one of two ways, and both end in the same place:

- **Push:** `agentctl deployed <repo> <commit>`. Anything on the machine can run it: the deploy tool after a deploy, a script, a CI job over SSH.
- **Pull:** a plugin's `watch` prints a `{"deployed": {...}}` line, like `notify` lines today. The plugin polls the deploy tool, GitHub deployments, or what you have.

No public webhooks. The Mac is not on the internet, and an open endpoint needs a secret per sender and must stay up. Anything a webhook says can be polled by a plugin instead, and a plugin also catches up after the Mac was off.

## What it gives

- **smoke (#83)** waits for `deployed` with the PR in it, not a guess after the merge.
- **Slack plugin:** "live in production" in the thread, next to the PR link and ✅.
- **digest:** "5 PRs went live in 3 repos".
- **sentry plugin:** a new error right after a deploy can say which PRs came with it.

## The event

```json
{
  "type": "deployed",
  "repo": "hanse/myapp",
  "deploy": {"commit": "3f2a…", "env": "production", "url": "https://myapp.no", "source": "deploytool", "rollback": false},
  "prs": [{"number": 88, "url": "https://github.com/hanse/myapp/pull/88", "title": "Fix login", "commit": "9c1e…"}]
}
```

- `env` is `production` when not given.
- `prs`: PRs from agentctl's worktrees in the repo, merged in the last 30 days, whose merge commit is in `commit` and was not in the last deploy to the same `env`. Found with `git merge-base --is-ancestor`, after one `git fetch` when the commit is not known. Can be empty: a deploy of a PR you made by hand is still a deploy.
- `rollback`: `commit` is older than the last deploy to the same `env` (it is an ancestor of it). Then `prs` is empty.
- The same repo, `env` and commit twice is one event. So the deploy tool and a plugin can both report it, and a retry does no harm.
- The event goes to the event log too, so `agentctl events` shows deploys.

## Core changes

1. **`merged` gets the merge commit** (`pr.commit`). Add `mergeCommit { oid }` to the GraphQL query in `lookupPRs`; no new calls. #83 found this missing, and smoke needs it even without the rest.
2. **`agentctl deployed <repo> <commit> [--env e] [--url u] [--source s]`.** `<repo>` is a name as in `--repo`, or GitHub's owner/name. It checks the repo is known and the commit looks like a SHA, and refuses with a clear error if not. It writes one JSON file to `~/.local/state/agentctl/deploys-in/` (to a temp name, then renamed, so the watch never reads half a file) and returns at once. `--url` must be `https://`, and `--source` one line of at most 200 bytes, as labels: plugins put them in Slack and on pages. Events reach plugins only from the watch service, so the command does not send them itself.
3. **The watch service** reads `deploys-in/` each tick: finds the PRs, sends `deployed`, keeps the last commit per repo and `env` in the state database, then removes the file. A file it cannot use (unknown repo, bad JSON) is moved to `deploys-in/bad/` with a line in the watch log, not tried forever.
4. **Plugin watch lines:** `{"deployed": {"repo": …, "commit": …, "env": …, "url": …}}` goes the same way; `source` is the plugin's name.
5. **Later, if needed:** `POST /v1/deploys` on the node API, so a machine on the tailnet can report without SSH. Same body, same checks.

## Sources (plugins, not core)

- **The deploy tool.** From #83: it has a local API with the deployed commit per app and server, and control-plane already reads it. Easiest is that the deploy tool runs `agentctl deployed` after each deploy. If it cannot, a small `deploytool` plugin polls the API once a minute, with a map from app to repo in its config.
- **GitHub deployments.** For repos on Vercel, Netlify or GitHub Actions environments, which make them by themselves. One GraphQL call a minute for the repos with worktrees, as the PR events do. None of your apps use them today, so build it only when one does.

## Not now

- Public webhooks (GitHub, Vercel). See above. If one is needed, a plugin with Tailscale Funnel can receive it and print a `deployed` line.
- Deploy status (started, failed). Only "this commit is live" for now; a failed deploy is the deploy tool's business.
- `agentctl deploys` as its own list. `agentctl events` is enough to start.

## Questions for you

1. Does smoke live in agentctl or in control-plane? This plan only pays off with the first.
2. Can the deploy tool run a command after a deploy (push), or must a plugin poll its API (pull)?
3. Is `production` the only `env` you care about, or also staging/preview?
