# Deploys

Hagos knows no deploy tool. Your deploy tool (a CI job, a script, your own tool) tells the watch service when a deploy ends, and Hagos sends a `deployed` event with the PRs that are live now. Plugins act on it: Slack can say "live" in the thread, and [smoke](plugins.md#smoke) checks the app when the PR is live, not a guess after the merge.

```sh
curl -X POST http://127.0.0.1:8399/hooks/deploy \
  -H "Authorization: Bearer $HAGOS_HOOK_TOKEN" -H "Content-Type: application/json" \
  -d '{"repo":"acme/shop","commit":"3f2a…","env":"production","url":"https://shop.example.com"}'
```

`hagos hooks token` prints the token, and makes one the first time (32 random bytes in `~/.local/state/hagos/hook-token`, mode 0600). `hagos hooks token --new` makes a new one; the old one stops working. The token is always needed, also on localhost.

## Request fields

| field | | |
|---|---|---|
| `repo` | needed | GitHub owner/name. Must be a repo Hagos finds here (`hagos repos`). |
| `commit` | needed | The full SHA that is live now. |
| `env` | | Default `production`. |
| `app` | | When one repo is more than one deployed app. Default empty. |
| `url` | | Where it runs. Must be `https://`. Nothing checks it. |
| `previous` | | The commit that was live before. Without it, Hagos uses the last *succeeded* deploy it got for the same repo, env and app. |
| `status` | | `succeeded` (default) or `failed`. |
| `error` | | With `failed`: why, at most 4000 bytes. |
| `id` | | Your own id for this deploy. The same id twice for the same env and app is one deploy (ids are kept 30 days). A CI run id that deploys staging and then production is two deploys. |

Answers: `202 {"number": 12, "duplicate": false}` when it is taken (Hagos finds the PRs after it answers, so you never wait on git), `400` with what is wrong (do not try again), `401` without the right token. No answer means the watch service is down: try again later. Hagos does not keep deploys it never got.

## The event

```json
{
  "type": "deployed",
  "repo": "acme/shop",
  "deploy": {"number": 12, "commit": "3f2a…", "previous": "9b1d…", "env": "production", "app": "", "url": "https://shop.example.com", "rollback": false},
  "prs": [{"number": 88, "url": "https://github.com/acme/shop/pull/88", "title": "Fix login", "commit": "9c1e…"}]
}
```

- `prs` are the agent PRs the watch saw merged in the last 30 days (with their merge commit) that are in `commit` and not in `previous`. They come from Hagos' own table, never from the body. A commit the repo does not have yet costs one `git fetch`.
- A PR merged right before the deploy may not be in the table yet. So the event waits until the watch has asked GitHub about the repo's PRs after the deploy came (the deploy asks for that at once, so it is seconds). A `git fetch` that fails is tried again. After 5 minutes the event goes out with the PRs it knows, and `prs_unknown` says why some may be missing. Without `prs_unknown`, `prs` is all of them.
- The first deploy of a repo, env and app with no `previous` only notes the commit: `prs: []`. Else 30 days of PRs would all be news.
- Back to an older commit is `rollback: true`, with `prs: []`. The same commit again is a redeploy: `prs: []`.
- A retry is one deploy: with `id`, the same id; without, the same commit and status as the last deploy of that app.
- `status: failed` gives a `deploy_failed` event with `error` and no `prs`. A failed deploy does not change what is live.
- Both go to the event log (`hagos events`). The watch service must run; deploys it got but had not sent when it stopped are sent when it starts again.

## From another machine

The hook listens on 127.0.0.1 only. For a deploy tool on your tailnet, serve only this path:

```sh
tailscale serve --bg --https=8401 --set-path /hooks/deploy http://127.0.0.1:8399/hooks/deploy
```

and post to `https://<mac>.<tailnet>.ts.net:8401/hooks/deploy`. For a deploy service on the internet, `tailscale funnel` takes the same `--set-path` (funnel only uses ports 443, 8443 and 10000); then only the token keeps others out. Tailscale cuts the mount path off and adds the rest to the target, so the target must end in `/hooks/deploy`. Your own proxy must send `Host: localhost`. The phone app on the same port still needs your Tailscale login.

Agents run as you, so they can read the token and post a deploy too. So nothing trusts the body more than it must: a fake deploy can at most make a plugin check the app once more, or say "live" too early.
