Run `make check` before you push or run `hagos ship`. It runs the same checks as CI (gofmt, vet, go fix, gopls, tests). Fix everything it reports first.

## Rules

- When the user only asks a question, answer it. Do not change or rewrite anything.
- Do not post on GitHub yourself (no `gh pr comment`, no `gh api` replies). Write PR replies to `.hagos/pr-replies.json` and run `hagos ship`: it pushes and posts them.
- Never use the iOS Simulator: no `make ios-test`, no `simctl`, nothing that boots one. It crashes the user's Mac. Only compile, for the device SDK: `xcodebuild -project ios/Hagos.xcodeproj -scheme Hagos -derivedDataPath ios/build -destination 'generic/platform=iOS' CODE_SIGNING_ALLOWED=NO build-for-testing`. Leave running the app to the user.
- Releases start only by hand, as in Sillyfie: Run workflow in the Actions tab, a tag a person pushes, or a person merging the iOS Release PR. Do not add a trigger that publishes by itself (every push to main, a schedule).
- Every call to another program that can hang (network, git hooks, `gh`, `lsof`) needs a timeout: `git.RunCtx` for git, `exec.CommandContext` with `context.WithTimeout` for the rest. One hang in `watch`, `share` or `dev` stops all later work.
- When a step creates something (a temp file or dump, a worktree, a Herdr workspace, a process), remove it when it is done, and on failure undo all of it, not half. Example: end `pg_dump -f /tmp/x.sql ...` with `&& rm -f /tmp/x.sql`.
- When an error or hint prints a command for the user to run, check that the command works in the case that prints it (a branch name with no slash, Linux without systemd).
- Plugin pages are served from the app's own origin (`pluginpage.go`). An origin check does not tell the app from a plugin page: also check the exact URL path (`/`), and never open a second web view for a new window.

## Notes on this repo

- The website is https://hagos.dev. Its files are in `site/`.
- `internal/config/site_test.go` and `internal/harness/site_test.go` check text in `site/index.html` against the code (autonomy, harnesses). Change the site and the code together. Quick run: `go test ./internal/config ./internal/harness -run TestSite`.
- The terminal demos in `site/index.html` copy real output lines (from `ship.go`, `feedback.go`, `manage.go`, `loop.go`, `dev.go`, `gc.go`). Copy from the `fmt.Printf`, do not write your own.
- To look at the site: `python3 -m http.server $PORT` in `site/`. `/analytics.js` is not there locally; stub it in browser tests.
- `assets/og-image.html` (the share card) has its own copy of the site's colours. After you change it, run `make og-image` to draw `site/og-image.png` again.
- When you write a `prepare` example that copies a Postgres database: `CREATE DATABASE ... TEMPLATE` fails with TimescaleDB or a database in use. Use `createdb`, `pg_dump -f`, `psql -v ON_ERROR_STOP=1 -f` and `rm -f`, joined with `&&` (as in `configinit.go`).
- The pool scripts in `examples/pools/` are examples. The user's hub runs its own copies in `~/.config/hagos/pools/`, which do not change with the repo. When you change a script and test it on a real pool, copy it there (`cp examples/pools/<file> ~/.config/hagos/pools/`), and say so. Per-hub settings (which Hetzner project: `HCLOUD_CONTEXT`, `MODAL_REGION`, the pool's size) are in the hub's `~/.config/hagos/config.toml`, not in the scripts.
- Tests swap outside commands for fakes: `runOutput` in `ports.go`, `newFakePool` in `pool_test.go` (a new outside call in `poolRunner` needs a field there, or tests reach the network), `Server.hagosCmd` in `internal/phone`, fake CLIs on `PATH` in `examples_pools_test.go`.
- Tests run inside a Hagos worktree, where `HAGOS_WORKTREE`, `HAGOS_AGENT`, `HAGOS_SLOT` and more are set. A test that reads a `HAGOS_*` variable must clear it first (`t.Setenv`).
- `TestDeployWaitsForTheMergedPRs` (`deploy_test.go`) uses fixed sleeps and can fail when the Mac is busy, also on main. Run it again before you look for a bug.
- The phone browser tests (`internal/phone/*_browser_test.go`) run `phone/index.html` in headless Chrome with a fake API, and are skipped without Chrome.
- To look at the Mac app without agents, run it against a fake API: see `mac/README.md` (`HAGOS_MAC_API`, `HAGOS_MAC_SHOW`, and `HAGOS_MAC_DEBUG=1` for `screencapture -l`).
- Claude Code mods in `claude-plugin/` have their own tests, and `make check` does not run them: `claude plugin test claude-plugin/<name>`.
