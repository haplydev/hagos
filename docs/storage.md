# Where Hagos keeps its state

What is in SQLite, what is in files, and what should move.

In the tables, "phone" is the phone app's API. It runs in the watch service, and the Mac app uses it too.

## In SQLite today

One file, `~/.local/state/hagos/state.db` (WAL, `internal/store`). Every Hagos process on the machine shares it. Seven migrations so far:

| Table | What | Written by |
|---|---|---|
| `meta` | single values: last queue number, `queue.order` after a move, and when the old files were taken in (`queue.imported`, `events.imported`) | queue, event log |
| `queue` | the work queue, one JSON item per row (`queue.go`) | CLI, watch, phone |
| `merged_prs` | PRs the watch saw merged, 30 days (`deploy.go`) | watch |
| `deploys` | what `POST /hooks/deploy` got, `done` once sent. Kept 30 days, but the last one and the last that succeeded of each app stay | watch |
| `events` | the event log, kept for good (`eventlog.go`) | watch, and a CLI start that fails |
| `drafts` | ideas kept for later, not started (`internal/draft`) | CLI, phone |
| `workstreams` | workstreams (`internal/workstream`): goal, repos, status, and the pieces once it ended. Also what the watch keeps about its lead: how far in the event log it was told, questions it has not answered, the starts of a new one, and when a quiet one was closed. One that ended stays: its name is not used again, and its repos are suggested for the next one until `hagos ws forget` | CLI, watch, phone |
| `todos` | steps only you can do, with the worktree and PR they come from (`internal/todo`). An open one stays until you tick it off. One that is done goes after 30 days, when the next one is added. When the worktree is removed, its steps lose the path and hold no merge | CLI, phone |
| `releases` | the merge commits Hagos saw in a release, for a piece of a workstream that waits for one (`=released`). Rows older than 30 days go when a new one is saved (`workstreamrelease.go`) | watch, and the CLI when a piece starts |

The index of the transcripts is a SQLite file of its own, `transcripts.db` (below). Everything else is files.

## In files today

`~/.local/state/hagos/` (sizes from one machine, 2026-12-31):

| File | What | Writers | How it is kept safe |
|---|---|---|---|
| `queue.json`, `events.jsonl` | the queue and the event log of an older Hagos | only an older Hagos | taken into the database once, then kept as `<name>.imported` |
| `events.json` | what the watch saw last | watch only | atomic write |
| `plugin-events/<name>.json` | each plugin's event queue | watch only | in-process mutex, atomic write |
| `loop-offers.json` | prompts you were asked to make a loop of (30 days), 0600 | watch only | one event tick at a time, atomic write |
| `plugin-started/<name>.json` | what a plugin's watch already started work for | watch | atomic write |
| `loops.json` | loop runs | watch, phone, destroy, `hagos loop`, `hagos queue` | `loops.lock` (flock) |
| `loops/<repo>/<loop>.json` | each loop's results: the last 20, all of the last 7 days, and 90 days when the PR was closed without a merge | same | `loops.lock`, plain write (not atomic) |
| `worktrees/*.toml` | `-c` options per worktree | CLI, watch | atomic write; one file per worktree. It goes when Hagos removes the worktree |
| `pr-checks/<sha256>.json` | commits sent for check fixes, last notified commit per reason, and the failed checks a workstream's lead is told of (worktree, branch, commit, reason, names of the checks), keyed by a hash of the PR URL. Also for a piece of a workstream with `auto_fix_checks` off | watch | atomic write, 0600. The failed checks go when they pass, at a new commit, or when the agent gets them. The watch (PR feedback, or the `merged` or `closed` event) or worktree archive removes the file on a confirmed merge or close. |
| `jobs-not-started.json` | GitHub accounts whose Actions jobs do not start: the reason you were told, when the newest job did not start and did start, and the repos it was in with their folders. Also the lost runs: the one that runs again now, the ones that ran again, and the ones that could not | watch | atomic write, 0600. The lost runs go when all are done. An account goes 14 days after its last job that did not start. The file goes with the last one. |
| `main-checks.json` | for each repo whose default branch is red: the failing checks you were told of with the commit, when you were told, and when `auto_fix_main` last started an agent there, for which checks | watch | atomic write, 0600. A check goes when it passes. A repo goes when all are green and the last agent was started over a day ago, two weeks after you were told when nothing merges there, or when its settings are off. The file goes with the last one. |
| `pr-relays/<sha256>.json` | bots' PR comments held as answers to strangers, so they stay held when the stranger deletes the call; keyed by a hash of the PR URL | watch, `hagos feedback`, `hagos ship` | `pr-relays.lock` (flock), atomic write, 0600. Removed with `pr-checks/` on a confirmed merge or close. |
| `cost-cache.json` | cost per agent log | CLI, watch | atomic write; last writer wins |
| `usage-cache.json` (24 MB) | tokens per agent log | `hagos usage` | read whole each time, and written whole when a log changed; atomic write |
| `repo-packages.json` | the npm packages each repo makes and uses, and the commit they were read at, for the list of `hagos ws` | watch, `hagos ws` | atomic write; last writer wins. A repo that is gone is left out at the next write |
| `claude-limits.json` | Claude's plan limits | usage proxy | atomic write |
| `agy-limits.json` | Antigravity's plan limits | the statusLine hook in Antigravity (`hagos usage agy-statusline`) | atomic write |
| `usage-off` | you turned the tracking of plan limits off, so `hagos setup` leaves it off | `hagos usage --uninstall` | empty file; `hagos usage --install` removes it |
| `rex-windows.json` | the folder of each Rex window | CLI, watch | `rex-windows.lock`, atomic write |
| `rex-agents/` | the name of the agent in each Rex terminal | CLI, watch | one small file per terminal; goes when the terminal is gone |
| `plain/` | the agents of `backend = "plain"`: `state.json`, and the output of each in `panes/` | CLI, watch | `plain/state.lock`; an output file goes when its tab closes |
| `resolved/*.json` | what a plugin made of a link, used for a day | CLI | atomic write, 0600; files older than 7 days go when a new one is saved |
| `claims/*.json` | room a machine gave for a start | the node API, the start that takes it, and the watch (for a new lead) | start lock; one file per claim. It goes when the start is done or the lead is there, or after 5 minutes when no start takes it |
| `fleet/pools.json`, `fleet/pool-tests.json`, `fleet/invites.json`, `fleet/members/` | the hub's fleet: machines the pools made, the pools' last self-tests, open invites, members | watch, CLI | `fleet/members.lock`, atomic write, 0600 |
| `fleet/<machine>.json`, `fleet/<machine>.api.json` | the last list of work on a machine, and where its API is | watch, CLI | atomic write; last writer wins. Both go when a member is removed. For a machine you added over ssh, the `.api.json` stays |
| `fleet/known_hosts` | ssh host keys of members | ssh | a member's key goes with it |
| `fleet/wip.json` | on a machine that can be deleted: the work it pushed to origin last, per worktree | watch, CLI | atomic write, no lock |
| `fleet/watch.sock` | the socket where the CLI asks the watch about the fleet | watch | made again when the watch starts |
| `ssh-%C` | shared ssh connections to machines | ssh | `%C` is a hash that ssh fills in. ssh removes a connection after 10 minutes without use |
| `shares/*.json` | each shared worktree's tailnet port and app port, set at share time, and whether share started the dev server | `hagos share`, unshare, dev, destroy, watch (idle shares) | `share.lock` for share, unshare and dev; atomic write; one file per worktree |
| `fleet-names.json` | which member owns each app name on the hub | watch | atomic write |
| `web-push.json`, `vapid.pem` | Home Screen Web Push: the devices, and the key that signs | phone; the CLI removes a device that is gone | in-process mutex, 0600; `web-push.json` is an atomic write |
| `apns-hub-id` | public random ID used to recognize one hub at different addresses | phone | created once, 0600 |
| `apns.json` | native push tokens, encryption keys, event choices, pauses and retired IDs | watch, CLI | `apns.json.lock`, atomic write, 0600 |
| `voice-minutes.json` | how long you talked with Hagos this month, for `monthly_minutes` | watch; one small count, which starts again each month | in-process mutex, atomic write, 0600 |
| `seen-replies.json` | agents' last replies you read in the phone app, by terminal (auto gc counts them as seen), 0600 | watch only (its phone app); gc reads | in-process mutex, atomic write; drops terminals that no longer run an agent |
| `hook-token`, `phone-key`, `mac-key`, `ca/` | secrets and the local CA | CLI; the watch makes `mac-key` and `ca/` | files; the secrets are 0600 |
| `workstreams/` | a git repo without origin; each workstream's lead has a worktree in its `.worktrees/` | `hagos workstream` | made whole beside its place, then moved there. `hagos workstream end` removes the lead's worktree and branch; the small repo stays |
| `archive/` (905 MB) | a record of each removed worktree, kept for good | gc, destroy | folders |
| `transcripts/` (12 GB) | a copy of every agent session log, kept for good; `machines/<name>/` on a hub | watch, gc, destroy, `hagos transcripts sync`, a hub's fetch | `transcripts/.lock` (flock), one fetch per machine (`machines/.<name>.lock`); only appended to |
| `transcripts.db` (30 MB) | the index of `hagos archive search --transcripts`: what you and the agents wrote in the logs in `transcripts/`, 0600 | watch, `hagos archive search --transcripts` | SQLite, one transaction per log; `transcripts/.index.lock` (flock). Can be deleted: it is built again. A log that goes from `transcripts/` goes out of it. |
| `phone-photos/` | files for work that has not started yet: photos from the phone, the diff of a `fanout`, the notes and diff of a `--follow-up` | phone, `fanout`, start | files; those older than 30 days go when a new one is saved |
| `variants/<repo>/<name>.json` | each set of `hagos variants` | `hagos variants`, watch | in-process mutex, atomic write, 0600. It goes when you pick one, or when all are gone or failed an hour after the set was made |
| `next-last` | the agent `hagos next` went to last | `hagos next` | one line |
| `herdr-config.toml` | the Herdr config to copy parts from | `hagos setup` | atomic write |
| `workstream-dev/*.json`, `workstream-dev/<workstream>/` | for each piece that runs together with others: the addresses and packages it got, and whether `hagos workstream dev` started its dev server. The folder has the packed packages | `hagos workstream dev`, destroy, watch (gc) | `workstream-dev.lock`; atomic write; one file per worktree. They go with `hagos workstream dev --stop`, `hagos workstream end`, and when the worktree goes |
| `workstream-dev.lock` | one `hagos workstream dev` at a time | | flock |
| `watch.lock`, `start.lock`, `share.lock` | one watch at a time, one start at a time, one share or unshare at a time | | flock |
| `plugins/<name>/` (116 MB, mostly digest pages) | each plugin's own state | the plugin's own binary | up to the plugin: some have a lock of their own |
| `plugins/bot/said.json` | hashes of the answers to questions that `@hagos-bot` posted for this machine, at most 5000, 0600. Without it, nothing starts on issues that have one | the bot plugin's watch; inbox reads it | atomic write |
| `hagos-destroy.log`, `herdr-server.log` | on Linux: the logs of destroys in the background, and of the Herdr server the watch started. On macOS the first is in `~/Library/Logs/`, and the watch does not start the server | CLI, watch | only appended to; nothing removes them |

Keep `apns-hub-id` and `apns.json` together when moving a hub to a new machine. When cloning a machine to run a second independent hub, exclude both files from the copy. Otherwise the app treats both machines as one hub and both may send the same alerts.

Retired APNs registrations keep only an ID so delayed requests cannot reactivate a removed phone. Updating a retired or unreadable ID returns HTTP 409. Turn notifications off and back on to register a new ID. Registering a replacement retires the previous ID for the same token, environment and app, even if its settings are unreadable. Other unreadable entries stay in the file. A malformed top-level file stops writes until it is restored.

When changing the `device` format in `internal/phone/apns.go`, account for rollbacks. Older builds skip any registration with unknown fields or event types because these may change when delivery is allowed. Adding a field to every record can stop all deliveries after a downgrade. Omit new fields when unused and check `hagos doctor` after rolling back.

The hub keeps the Apple signing keys and IDs in `~/.config/hagos/apns-production.json` and `apns-sandbox.json` (or under `$XDG_CONFIG_HOME/hagos`). `hagos phone apns` replaces each file atomically with mode 0600. These files stay out of configuration exports and fleet sync.

The OpenAI key for [calls](local-names-and-phone.md#call-hagos) is in `~/.config/hagos/voice-openai.key` (0600, atomic write). `hagos phone voice key` replaces it, and `hagos phone voice off` removes it. It stays out of configuration exports and fleet sync.

`hagos connect` keeps its login for Hagos Connect in `~/.config/hagos/connect.json` (0600, atomic write). The bot plugin makes the token in it new every 8 hours, and GitHub takes each refresh token once, so `connect.lock` lets one process do that at a time. `hagos connect off` removes both files. They stay out of configuration exports and fleet sync too.

Also files, and they should stay files:

- `~/.config/hagos/` (config TOML, loop prompts, `hubs.json`, `secrets.env`): people edit them. On a fleet member, `hub-secrets.json` lists which tokens in `secrets.env` the hub put there, so a new account's setup removes the old ones; `secrets.lock` keeps two writers apart. `.lock` lets one change of the config run at a time: from the phone, `hagos loop`, `hagos config init` and `hagos machine`.
- A worktree's `.hagos/` (task, prompts, reviews, PR comments, `auto.json`, `pr-feedback.json`, `pr-sent.json`, the output of `merge_command` in `merge-command.log`, photos from the phone in `uploads/`, notes from the element picker in `picks/`, your comments on the diff in `comments/`): the agent reads and writes them, and they go with the worktree. The archive keeps a copy of most of it.
- `.git/hagos-loop-<name>-seen` in a repo: the commit that a loop which runs after each merge saw last. `hagos loop remove` removes it.

## Should more go into SQLite?

Some, not all. SQLite is worth it where several processes change the same thing, where we read one part of a big file, or where we prune old rows. It is not worth it for files that people or other programs read, for blobs, or for state with one writer and few changes.

### Move (in this order)

1. **Loops (`loops.json` and `loops/`).** Many writers, two kinds of files, one flock. The history file is written with a plain `os.WriteFile`, so a crash in the middle leaves a broken file, and `LoadHistory` then reads it as empty: the next run forgets what earlier runs did. A `loop_runs` and a `loop_results` table make one change one transaction, and the flock can go. Smaller fix if we do not move it: write the history atomically.
2. **Plugin event queues (`plugin-events/`).** Each `done` reads and writes the whole queue. A table with one row per event is simpler, and it can share rows with the event log, which is in the database already. Only the watch writes the queues, so this is for tidiness, not safety.

### Maybe later

- **`usage-cache.json` and `cost-cache.json`.** Both are read and written whole. The usage cache is 24 MB and grows with every agent log. Rows per log file would write only what changed. They are caches, so a lost write costs only time. Do it if `hagos usage` or `list` gets slow.
- **Fleet state (`pools.json`, `wip.json`, `invites.json`, `members/`).** Few rows and few writes. Move it if it gets more writers.

### Keep as files

- Config and loop prompts: people edit them.
- The worktree's `.hagos/`: agents use it, and it goes with the worktree.
- `worktrees/*.toml`: `hagos config` lists the file, and people edit it by hand.
- `archive/`: for people and audit, read with normal tools.
- `transcripts/`: the harnesses' own files, read with their tools, `jq` and `grep`.
- `ca/`, `hook-token`, `vapid.pem`: other programs and env vars point at these paths (`NODE_EXTRA_CA_CERTS`).
- Pages and photos (digest, ask, phone): blobs served as files.
- `watch.lock`, `start.lock`: a flock goes away when the process dies. That is what we want for "only one".
- Plugins' own state: plugins are their own binaries, with their own folder. They should not share core's schema. A plugin can use its own SQLite file if it needs one.

## Rules when moving something

From `internal/store`: migrations only add, never change one that shipped, and an older Hagos must still work with a newer database. Take in the old file once in the same transaction that notes it in `meta`, and keep the file as `<name>.imported`, like the queue and the event log.
