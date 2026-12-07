# Plan: know when a repo was deployed

Built in #154 (2026-12-07): steps 1 and 2 of "Order". Code: `deploy.go`; the README's "Deploys" is the user's side. Written first to answer: should agentctl have a small deploy API, so it knows when a deploy happened? Pull, or other systems push (webhooks)?

Where the code went another way than the plan below:

- **The answer is `202 {"number": 12, "duplicate": false}`**, not the event id. An event id is also the cursor of `agentctl events`, so it is made when the event is sent, after the PRs are found. An id made at the answer could be older than events sent while git ran, and a program that reads the log would miss the deploy. `number` is in the event too, as `deploy.number`, and the sender's own id as `deploy.id`.
- **The watch follows the PRs also when no plugin wants `deployed`**, once the hook got a deploy in the last 30 days, so `agentctl events` has the PRs too.
- **A deploy waits for the PRs.** The watch asks GitHub about the PRs once a minute, so a PR merged right before the deploy may not be in the table yet, and the next deploy would compare with this commit: the PR would never be in an event. So the event waits until a look at the repo's PRs started after the deploy (the deploy asks for one at once), and a failed `git fetch` is tried again. After 5 minutes it goes out with what is known, and `prs_unknown` says why. A repo with no worktree has nothing left to look up, and does not wait.
- **The same `id` is one deploy per env and app**, not per repo: one CI run may deploy staging, then production.
- **The body may not have fields agentctl does not know** (`400`), so a typo like `previos` is not lost without a word.
- **Tailscale was tested** (1.102, with `serve`, the same mount as `funnel`): it cuts the mount path off and adds the rest to the target. So `--set-path /hooks/deploy http://127.0.0.1:8399/hooks/deploy` is right, and the request gets there as `/hooks/deploy`.

## Decided

- **agentctl does the work** after a deploy (smoke checks, fixes, replies), so smoke (#83) is built in agentctl as a plugin. A dashboard like control-plane is only a view on top.
- **agentctl knows no deploy tool.** It will be public, and people deploy with many things. So core gets one small, generic webhook, and the deploy tool calls it. The deploy tool you use is your business, not agentctl's.

## The shape

```mermaid
flowchart LR
  D["any deploy tool<br/>(a CI job, a script, your own tool)"] -->|"POST /hooks/deploy"| W[watch service]
  W -->|"deployed + PRs now live"| E[plugins: smoke, slack, digest, sentry]
```

The watch service already serves the phone app on `127.0.0.1:8399`. The webhook is one more route there, with its own check (a token), since the phone app's check needs a Tailscale login a deploy tool does not have.

## The webhook

```sh
curl -X POST http://127.0.0.1:8399/hooks/deploy \
  -H "Authorization: Bearer $AGENTCTL_HOOK_TOKEN" -H "Content-Type: application/json" \
  -d '{"repo":"hanse/faktura","commit":"3f2a…","env":"production","url":"https://faktura.no"}'
```

The body:

| field | | |
|---|---|---|
| `repo` | needed | GitHub owner/name. Must be a repo agentctl finds (`agentctl repos`). |
| `commit` | needed | The full SHA that is live now. |
| `env` | | Default `production`. |
| `app` | | When one repo is more than one deployed app. Default empty. |
| `url` | | Where it runs. Must be `https://`. |
| `previous` | | The commit that was live before. Without it, agentctl uses the last *succeeded* deploy it got for the same repo, env and app; a failed deploy never changes what is live. |
| `status` | | `succeeded` (default) or `failed`. |
| `error` | | With `failed`: why, at most 4000 bytes. |
| `id` | | The sender's own id for this deploy. |

Answers:

- `202 {"id": "<event id>"}`: taken. agentctl finds the PRs after it answers (that can need a `git fetch`), so the sender never waits on git.
- `400` with what is wrong: unknown repo, no SHA, a URL that is not https, a field too long. The sender should not try again.
- `401`: no token, or the wrong one.
- No answer (the watch service is down): the sender tries again later. agentctl does not keep deploys it never got.

The token: `agentctl hooks token` prints it, and makes one the first time (32 random bytes, in `~/.local/state/agentctl/hook-token`, mode 0600). `agentctl hooks token --new` makes a new one. The phone app's checks against DNS rebinding and other sites stay: `Host` must be `localhost`, `127.0.0.1` or a `.ts.net` name, and the body must be JSON.

**From another machine.** The route listens on 127.0.0.1 only. To reach it from the tailnet, `tailscale serve` it, as `agentctl phone` does for the app. From the internet (a SaaS deploy service), funnel only this path, not the whole port. The phone app would still refuse those requests (funnel sends no `Tailscale-User-Login`), but nothing else on it needs to be public: `tailscale funnel --set-path /hooks/deploy http://127.0.0.1:8399/hooks/deploy`. Test it once with a real request before the README gives the command: if Tailscale does not strip the mount path, the request ends up at `/hooks/deploy/hooks/deploy`, and the target must be `http://127.0.0.1:8399` instead. Your own proxy must also send `Host: localhost`, or the Host check refuses it. agentctl opens nothing to the internet by itself; the token is what keeps others out then, so it is always needed, also on localhost.

**Agents can call it too.** The agents run as you, so they can run `agentctl hooks token` and `curl` the route. agentctl cannot stop a process that runs as you. So nothing that acts on a deploy trusts what the sender says more than it must: `prs` come from agentctl's own table, never from the body, and smoke checks the URL in its own config, never `url` from the event. A fake deploy can then at most make smoke check the app once more, or Slack say "live" too early.

## The event

```json
{
  "type": "deployed",
  "repo": "hanse/faktura",
  "deploy": {"commit": "3f2a…", "previous": "9b1d…", "env": "production", "app": "", "url": "https://faktura.no", "rollback": false},
  "prs": [{"number": 88, "url": "https://github.com/hanse/faktura/pull/88", "title": "Fix login", "commit": "9c1e…"}]
}
```

- `prs`: PRs from the merged-PR table (see "Core changes", step 2) whose merge commit is in `commit` and not in `previous`. Found with `git merge-base --is-ancestor`, after one `git fetch` when a commit is not known locally. Can be empty: a deploy of work done by hand is still a deploy.
- **The first deploy** of a repo, env and app with no `previous` from the sender: agentctl has nothing to compare with, so it only notes the commit and sends the event with `prs: []`. Else 30 days of old PRs would all be "live now", and Slack would post in old threads.
- `rollback`: `commit` is an ancestor of `previous` and not the same commit. Then `prs` is empty.
- `commit` equal to `previous` is a redeploy: no rollback, `prs: []`.
- `commit` and `previous` that went apart (a force push, a deploy from another branch): `prs` are the PRs in `commit` and not in their merge base.
- `status: failed` gives a `deploy_failed` event instead, with `error` and no `prs`.
- A retry is one event. With `id`, the same `id` twice is one event (seen ids are kept 30 days in the state database, like the event log), so a redeploy of the same commit on purpose (a config change) still gives one. Without `id`, the same as the **last** deploy of the same repo, env and app (same commit and status) is one event. A deploy back to an older commit is not the last one, so a real rollback is not lost.
- Both go to the event log, so `agentctl events` shows deploys.

## What it gives

- **smoke (#83)** checks the pages when the PR is live, not a guess after the merge.
- **Slack plugin:** "live" in the thread, next to the PR link and ✅.
- **digest:** "5 PRs went live in 3 repos".
- **sentry plugin:** a new error right after a deploy can say which PRs came with it.
- **Later, a plugin on `deploy_failed`** starts an agent in the repo with the error as `context.md`. The error is text from a build log, so the prompt reads it as data. Autonomy decides if it may ship.

## Core changes

1. **`merged` gets the merge commit** (`pr.commit`). Add `mergeCommit { oid }` to the GraphQL query in `lookupPRs`; no new calls. #83 found this missing.
2. **A table of merged PRs.** The watch's state (`events.json`) only holds the worktrees there are now, and auto gc removes a worktree about a minute after the merge, so the PR is gone long before the deploy. Where the watch sees that a PR was merged (not in `emitEvent`, which only queues events for plugins that asked), keep repo, number, URL, title, merge commit and time in the state database, for 30 days. The PR lookups only run while a plugin wants `pr`, `merged` or `closed` (`events.wanted` in `events.go`); add `deployed` there.
3. **`POST /hooks/deploy`** on the watch service, and `agentctl hooks token`. The handler checks the body, writes the deploy to the state database, and answers. A goroutine finds the PRs and sends the event, then marks the row done. Rows not done when the watch service stopped are done when it starts again. One `git fetch` per deploy, not per PR, and one fetch at a time per repo.
4. **Docs and the usual places.** The README gets a "Deploys" part: the curl line above, the fields, and how to `tailscale serve` it. `deployed` and `deploy_failed` go in the event table in `docs/plugins-plan.md` and the README, and in the comment on `pluginEvent.Type`. `agentctl hooks token` needs usage, completion, the skill and a line in `route.go`.
5. **`error` is text from a build log.** `agentctl events` passes it through `termSafe` before it prints it, as sentry and archive do with other people's text.

## Not now

- **Pull.** A plugin's `watch` could print `{"deployed": {...}}` lines with the same fields, for a deploy tool that has a feed but cannot call out. Add it when someone needs it; it uses the same code after the check.
- **GitHub's own `deployment_status` webhook** (Vercel, Netlify and GitHub Actions environments send it). It has its own body and an HMAC signature. A second route can take it later.
- **`agentctl deployed <repo> <commit>`**, a CLI that posts to the webhook, for scripts. Small, when wanted.

## For a deploy tool (not in this repo)

The deploy tool calls the webhook when a deploy ends, with the GitHub owner/name of the app's repo as `repo`, the commit it deployed, the one that was live before as `previous` (when it knows it), and its own name of the app as `app`. The URL and token come from its own config.

## Order

1. `merged` with the merge commit, and the table of merged PRs.
2. The webhook, the token and the `deployed` event.
3. Your deploy tool calls it.
4. smoke (#83) hears `deployed`. Built: `plugins/smoke/`.
