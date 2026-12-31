# Where Hagos keeps its state

Status 2026-12-09. What is in SQLite, what is in files, and what should move.

## In SQLite today

One file, `~/.local/state/hagos/state.db` (WAL, `internal/store`). Every Hagos process on the machine shares it. Seven migrations so far:

| Table | What | Written by |
|---|---|---|
| `meta` | single values: last queue number, `queue.order` after a move, `queue.imported` | queue |
| `queue` | the work queue, one JSON item per row (`queue.go`) | CLI, watch, phone |
| `merged_prs` | PRs the watch saw merged, 30 days (`deploy.go`) | watch |
| `deploys` | what `POST /hooks/deploy` got, `done` once sent | watch |
| `events` | the event log, kept for good (`eventlog.go`) | watch, and a CLI start that fails |
| `drafts` | ideas kept for later, not started (`internal/draft`) | CLI, phone, Mac app |
| `workstreams` | workstreams: goal, repos, status, and the pieces once it ended (`internal/workstream`), how far in the event log its lead was told, the questions of pieces it has not answered yet, the starts of a new lead, and when a quiet one was closed. One that ended stays: its name is not used again, and its repos are suggested for the next one until `hagos ws forget` | CLI, watch |
| `todos` | steps only you can do, with the worktree and PR they come from (`internal/todo`). An open one stays until you tick it off. One that is done goes after 30 days, when the next one is added. When the worktree is removed, its steps lose the path and hold no merge | CLI, phone |
| `releases` | the merge commits Hagos saw in a release, for a piece of a workstream that waits for one (`=released`). Rows older than 30 days go when a new one is saved (`workstreamrelease.go`) | watch, and the CLI when a piece starts |

That is all. Everything else is files.

## In files today

`~/.local/state/hagos/` (sizes from one machine):

| File | What | Writers | How it is kept safe |
|---|---|---|---|
| `events.jsonl` (4.7 MB) | the event log, 30 days | watch, and a CLI start that fails | append one line; prune rewrites the whole file |
| `events.json` | what the watch saw last | watch only | atomic write |
| `plugin-events/<name>.json` | each plugin's event queue | watch only | in-process mutex, atomic write |
| `loop-offers.json` | prompts you were asked to make a loop of (30 days), 0600 | watch only | one event tick at a time, atomic write |
| `plugin-started/<name>.json` | what a plugin's watch already started work for | watch | atomic write |
| `loops.json` | loop runs | watch, destroy, `hagos loop` | `loops.lock` (flock) |
| `loops/<repo>/<loop>.json` | each loop's last results | same | `loops.lock`, plain write (not atomic) |
| `worktrees/*.toml` | `-c` options per worktree | CLI | atomic write; one file per worktree |
| `pr-checks/<sha256>.json` | commits sent for check fixes, last notified commit per reason, and the failed checks a workstream's lead is told of (worktree, branch, commit, reason, names of the checks), keyed by a hash of the PR URL. Also for a piece of a workstream with `auto_fix_checks` off | watch | atomic write, 0600. The failed checks go when they pass, at a new commit, or when the agent gets them. The watch (PR feedback, or the `merged` or `closed` event) or worktree archive removes the file on a confirmed merge or close. |
| `jobs-not-started.json` | GitHub accounts whose Actions jobs do not start: the reason you were told, when the newest job did not start and did start, and the repos it was in with their folders. Also the lost runs: the one that runs again now, the ones that ran again, and the ones that could not | watch | atomic write, 0600. The lost runs go when all are done. An account goes 14 days after its last job that did not start. The file goes with the last one. |
| `main-checks.json` | for each repo whose default branch is red: the failing checks you were told of with the commit, when you were told, and when `auto_fix_main` last started an agent there, for which checks | watch | atomic write, 0600. A check goes when it passes. A repo goes when all are green and the last agent was started over a day ago, two weeks after you were told when nothing merges there, or when its settings are off. The file goes with the last one. |
| `pr-relays/<sha256>.json` | bots' PR comments held as answers to strangers, so they stay held when the stranger deletes the call; keyed by a hash of the PR URL | watch, `hagos feedback`, `hagos ship` | `pr-relays.lock` (flock), atomic write, 0600. Removed with `pr-checks/` on a confirmed merge or close. |
| `cost-cache.json` | cost per agent log | CLI, watch | atomic write; last writer wins |
| `usage-cache.json` (9.7 MB) | tokens per agent log | `hagos usage` | read and written whole each time |
| `repo-packages.json` | the npm packages each repo makes and uses, and the commit they were read at, for the list of `hagos ws` | watch, `hagos ws` | atomic write; last writer wins. A repo that is gone is left out at the next write |
| `claude-limits.json`, `agy-limits.json`, `usage-off` | usage limits | usage proxy | files |
| `rex-windows.json`, `rex-agents` | Rex panes | CLI, watch | `rex-windows.lock` |
| `resolved/*.json` | cached plugin resolves | CLI | atomic write |
| `claims/*.json` | room a machine gave for a start | API | start lock; one file per claim |
| `fleet/pools.json`, `fleet/wip.json`, `fleet/invites.json`, `fleet/members/` | fleet | watch, CLI | atomic write, `members.lock` |
| `shares/*.json` | each shared worktree's tailnet port and app port, set at share time, and whether share started the dev server | `hagos share`, unshare, dev, destroy, watch (idle shares) | `share.lock` for share, unshare and dev; atomic write; one file per worktree |
| `fleet-names.json` | which member owns each app name on the hub | watch | atomic write |
| `web-push.json`, `vapid.pem` | Home Screen Web Push | phone | files |
| `apns-hub-id` | public random ID used to recognize one hub at different addresses | phone | created once, 0600 |
| `apns.json` | native push tokens, encryption keys, event choices, pauses and retired IDs | watch, CLI | `apns.json.lock`, atomic write, 0600 |
| `seen-replies.json` | agents' last replies you read in the phone app, by terminal (auto gc counts them as seen), 0600 | watch only (its phone app); gc reads | in-process mutex, atomic write; drops terminals that no longer run an agent |
| `hook-token`, `phone-key`, `ca/` | secrets and the local CA | CLI | files, 0600 |
| `workstreams/` | a git repo without origin; each workstream's lead has a worktree in its `.worktrees/` | `hagos workstream` | made whole beside its place, then moved there. `hagos workstream end` removes the lead's worktree and branch; the small repo stays |
| `archive/` (370 MB) | a record of each removed worktree, kept for good | gc, destroy | folders |
| `transcripts/` (2.8 GB) | a copy of every agent session log, kept for good; `machines/<name>/` on a hub | watch, gc, destroy, `hagos transcripts sync`, a hub's fetch | `transcripts/.lock` (flock), one fetch per machine (`machines/.<name>.lock`); only appended to |
| `transcripts.db` (26 MB) | the index of `hagos archive search --transcripts`: what you and the agents wrote in the logs in `transcripts/`, 0600 | watch, `hagos archive search --transcripts` | SQLite, one transaction per log; `transcripts/.index.lock` (flock). Can be deleted: it is built again. A log that goes from `transcripts/` goes out of it. |
| `phone-photos/` | files for work that has not started yet: photos from the phone, the diff of a `fanout`, the notes and diff of a `--follow-up` | phone, `fanout`, start | files |
| `watch.lock`, `start.lock`, `share.lock` | one watch at a time, one start at a time, one share or unshare at a time | | flock |
| `plugins/<name>/` (88 MB, mostly digest pages) | each plugin's own state | the plugin's own binary | each plugin has its own lock |

Keep `apns-hub-id` and `apns.json` together when moving a hub to a new machine. When cloning a machine to run a second independent hub, exclude both files from the copy. Otherwise the app treats both machines as one hub and both may send the same alerts.

Retired APNs registrations keep only an ID so delayed requests cannot reactivate a removed phone. Updating a retired or unreadable ID returns HTTP 409. Turn notifications off and back on to register a new ID. Registering a replacement retires the previous ID for the same token, environment and app, even if its settings are unreadable. Other unreadable entries stay in the file. A malformed top-level file stops writes until it is restored.

When changing the `device` format in `internal/phone/apns.go`, account for rollbacks. Older builds skip any registration with unknown fields or event types because these may change when delivery is allowed. Adding a field to every record can stop all deliveries after a downgrade. Omit new fields when unused and check `hagos doctor` after rolling back.

The hub keeps the Apple signing keys and IDs in `~/.config/hagos/apns-production.json` and `apns-sandbox.json` (or under `$XDG_CONFIG_HOME/hagos`). `hagos phone apns` replaces each file atomically with mode 0600. These files stay out of configuration exports and fleet sync.

Also files, and they should stay files:

- `~/.config/hagos/` (config TOML, loop prompts, `hubs.json`, `secrets.env`): people edit them. On a fleet member, `hub-secrets.json` lists which tokens in `secrets.env` the hub put there, so a new account's setup removes the old ones; `secrets.lock` keeps two writers apart. `.lock` lets one change of the config run at a time: the phone's loop editor, `hagos loop add` and `remove`, `config init` and `machine`.
- A worktree's `.hagos/` (task, prompts, reviews, PR comments, `auto.json`, `pr-feedback.json`, `pr-sent.json`, the output of `merge_command` in `merge-command.log`, photos from the phone in `uploads/`, notes from the element picker in `picks/`, your comments on the diff in `comments/`): the agent reads and writes them, and they go with the worktree.

## Should more go into SQLite?

Some, not all. SQLite is worth it where several processes change the same thing, where we read one part of a big file, or where we prune old rows. It is not worth it for files that people or other programs read, for blobs, or for state with one writer and few changes.

### Move (in this order)

1. **The event log (`events.jsonl`).** Biggest win.
   - Prune reads the whole file and writes it back. A line another process appends in between is lost. A `DELETE WHERE at < ?` has no such gap.
   - `hagos events --since` parses the whole 4.7 MB file to find a few new lines. With an index on the id it reads only those.
   - Same 30-day rule as `merged_prs` and `deploys`, which are already in the database.
   - Import once from the file, like `queue.json` was (`meta` key, keep the file as `.imported`).
2. **Loops (`loops.json` and `loops/`).** Three writers, two files, one flock. The history file is written with a plain `os.WriteFile`, so a crash in the middle leaves a broken file, and `LoadHistory` then reads it as empty: the next run forgets what earlier runs did. A `loop_runs` and a `loop_results` table make one change one transaction, and the flock can go. Smaller fix if we do not move it: write the history atomically.
3. **Plugin event queues (`plugin-events/`).** Each `done` reads and writes the whole queue. A table with one row per event is simpler, and the queue and the log can share rows. Only the watch writes it, so this is for tidiness, not safety. Do it together with 1.

### Maybe later

- **`usage-cache.json` and `cost-cache.json`.** Both are read and written whole. The usage cache is 9.7 MB and grows with every agent log. Rows per log file would write only what changed. They are caches, so a lost write costs only time. Do it if `hagos usage` or `list` gets slow.
- **Fleet state (`pools.json`, `wip.json`, `invites.json`, `members/`).** Few rows and few writes. The fleet is not in use yet. Move it if it gets more writers.

### Keep as files

- Config and loop prompts: people edit them.
- The worktree's `.hagos/`: agents use it, and it goes with the worktree.
- `worktrees/*.toml`: `hagos config` tells people to edit it by hand.
- `archive/`: for people and audit, read with normal tools.
- `transcripts/`: the harnesses' own files, read with their tools, `jq` and `grep`.
- `ca/`, `hook-token`, `vapid.pem`: other programs and env vars point at these paths (`NODE_EXTRA_CA_CERTS`).
- Pages and photos (digest, ask, phone): blobs served as files.
- `watch.lock`, `start.lock`: a flock goes away when the process dies. That is what we want for "only one".
- Plugins' own state: plugins are their own binaries, with their own folder. They should not share core's schema. A plugin can use its own SQLite file if it needs one.

## Rules when moving something

From `internal/store`: migrations only add, never change one that shipped, and an older Hagos must still work with a newer database. Take in the old file once in the same transaction that notes it in `meta`, and keep the file as `<name>.imported`, like the queue.
