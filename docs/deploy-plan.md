# Plan: know when a repo was deployed

Not built. Written 2026-12-07 to answer: should agentctl have a small deploy API, so it knows when a deploy happened? Pull, or other systems push (webhooks)?

## Decided

- **agentctl does the work** after a deploy (smoke checks, fixes, replies), so smoke (#83) is built in agentctl as a plugin. A dashboard like control-plane is only a view on top.
- **agentctl knows no deploy tool.** It will be public, and people deploy with many things. So core gets one small, generic webhook, and the deploy tool calls it. The deploy tool you use is your business, not agentctl's.

## The shape

```mermaid
flowchart LR
  D["any deploy tool<br/>(sherpa, a CI job, a script)"] -->|"POST /hooks/deploy"| W[watch service]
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
| `previous` | | The commit that was live before. Without it, agentctl uses the last one it got for the same repo, env and app. |
| `status` | | `succeeded` (default) or `failed`. |
| `error` | | With `failed`: why, at most 4000 bytes. |
| `id` | | The sender's own id for this deploy. |

Answers:

- `202 {"id": "<event id>"}`: taken. agentctl finds the PRs after it answers (that can need a `git fetch`), so the sender never waits on git.
- `400` with what is wrong: unknown repo, no SHA, a URL that is not https, a field too long. The sender should not try again.
- `401`: no token, or the wrong one.
- No answer (the watch service is down): the sender tries again later. agentctl does not keep deploys it never got.

The token: `agentctl hooks token` prints it, and makes one the first time (32 random bytes, in `~/.local/state/agentctl/hook-token`, mode 0600). `agentctl hooks token --new` makes a new one. The phone app's checks against DNS rebinding and other sites stay: `Host` must be `localhost`, `127.0.0.1` or a `.ts.net` name, and the body must be JSON.

**From another machine.** The route listens on 127.0.0.1 only. To reach it from the tailnet, `tailscale serve` it, as `agentctl phone` does for the app. From the internet (a SaaS deploy service), `tailscale funnel` or your own proxy. agentctl opens nothing to the internet by itself; the token is what keeps others out then, so it is always needed, also on localhost.

## The event

```json
{
  "type": "deployed",
  "repo": "hanse/faktura",
  "deploy": {"commit": "3f2a…", "previous": "9b1d…", "env": "production", "app": "", "url": "https://faktura.no", "rollback": false},
  "prs": [{"number": 88, "url": "https://github.com/hanse/faktura/pull/88", "title": "Fix login", "commit": "9c1e…"}]
}
```

- `prs`: PRs from agentctl's worktrees in the repo, merged in the last 30 days, whose merge commit is in `commit` and not in `previous`. Found with `git merge-base --is-ancestor`, after one `git fetch` when a commit is not known locally. Can be empty: a deploy of work done by hand is still a deploy.
- `rollback`: `commit` is an ancestor of `previous`. Then `prs` is empty.
- `status: failed` gives a `deploy_failed` event instead, with `error` and no `prs`.
- The same repo, env, app, commit and status twice is one event, so a sender that retries does no harm.
- Both go to the event log, so `agentctl events` shows deploys.

## What it gives

- **smoke (#83)** checks the pages when the PR is live, not a guess after the merge.
- **Slack plugin:** "live" in the thread, next to the PR link and ✅.
- **digest:** "5 PRs went live in 3 repos".
- **sentry plugin:** a new error right after a deploy can say which PRs came with it.
- **Later, a plugin on `deploy_failed`** starts an agent in the repo with the error as `context.md`. The error is text from a build log, so the prompt reads it as data. Autonomy decides if it may ship.

## Core changes

1. **`merged` gets the merge commit** (`pr.commit`). Add `mergeCommit { oid }` to the GraphQL query in `lookupPRs`; no new calls. #83 found this missing.
2. **`POST /hooks/deploy`** on the watch service, and `agentctl hooks token`. The handler checks the body, writes the deploy to the state database, and answers. A goroutine finds the PRs and sends the event, then marks the row done. Rows not done when the watch service stopped are done when it starts again. One `git fetch` per deploy, not per PR, and one fetch at a time per repo.
3. **The README** gets a "Deploys" part: the curl line above, the fields, and how to `tailscale serve` it.

## Not now

- **Pull.** A plugin's `watch` could print `{"deployed": {...}}` lines with the same fields, for a deploy tool that has a feed but cannot call out. Add it when someone needs it; it uses the same code after the check.
- **GitHub's own `deployment_status` webhook** (Vercel, Netlify and GitHub Actions environments send it). It has its own body and an HMAC signature. A second route can take it later.
- **`agentctl deployed <repo> <commit>`**, a CLI that posts to the webhook, for scripts. Small, when wanted.

## For sherpa (not in this repo)

sherpa calls the webhook after `deploy.succeeded` and `deploy.failed`, with the app's `github` as `repo`, the rollout's `commit` and `previousCommit`, and the app name as `app`. The URL and token come from sherpa's own config. agentctl does not know it is sherpa.

## Order

1. `merged` with the merge commit.
2. The webhook, the token and the `deployed` event.
3. sherpa calls it.
4. smoke (#83) hears `deployed`.
