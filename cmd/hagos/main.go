package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/sent"
	"github.com/haplydev/hagos/internal/usage"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

var subcommands = map[string]bool{
	"list": true, "ls": true, "go": true, "open": true, "destroy": true, "rm": true,
	"remove": true, "watch": true, "dev": true, "review": true, "config": true, "board": true, "ship": true,
	"share": true, "unshare": true, "next": true, "gc": true, "phone": true, "doctor": true, "completion": true, "help": true,
	"machine": true, "machines": true, "node": true, "feedback": true, "comments": true, "loop": true, "loops": true, "repos": true, "upload": true,
	"queue": true, "digest": true, "ask": true, "plugin": true, "plugins": true, "prompt": true, "info": true, "show": true, "events": true, "usage": true, "stats": true,
	"notify": true, "archive": true, "transcripts": true, "hooks": true, "resume": true, "wait": true, "setup": true, "logs": true,
	"draft": true, "drafts": true, "fanout": true, "variants": true, "workstream": true, "ws": true, "todo": true, "connect": true,
}

const cliUsage = `hagos - manage coding agents from task to pull request

Usage:
  hagos [options] [ISSUE | URL | PROMPT...]
  hagos list [-o wide]          running agents, and this repo's worktrees
                                   (-o json: for programs; with --fleet also
                                   the other machines' rows)
  hagos repos                   the repos Hagos finds: agents, worktrees,
                                   autonomy and config of each
                                   (-o json: name, path and autonomy, for programs)
  hagos go <agent|branch>       focus an agent's Herdr workspace
  hagos next                    focus the next agent that needs you
  hagos ship [name]             push and open a PR (--draft: as a draft), and
                                   post the agent's replies to PR comments.
                                   On an open PR it also puts a changed
                                   .hagos/pr.md in the title and body
  hagos feedback [name]         hand new PR comments and merge conflicts to
                                   the agent; not while a review goes first
                                   (--show: only print them, --all: also the
                                   ones it had)
                                   (auto_pr_feedback = true: automatic)
  hagos comments [name]         send what you wrote on lines in the diff tab
                                   (hunk) to the agent, and take it out of
                                   the tab (--show: only print it)
  hagos upload <file>...        put screenshots or videos on GitHub as
                                   attachments; prints Markdown for a PR
  hagos gc [--all]              remove worktrees whose PR merged or closed
                                   (auto_gc = true: by itself, right after
                                   a merge, and every hour)
  hagos resume [name]           work from machines that are gone, pushed
                                   to origin: list it, or start it again
  hagos destroy [name]          stop the agent, run teardown, remove the
                                   worktree and its branch
  hagos archive [--all]         what removed worktrees did: task, commits,
                                   PR, cost, reviews, last reply, your
                                   messages; destroy and gc save it
                                   (archive show <name>[@machine]: one;
                                   archive search <words>: the work that
                                   mentions them, with --transcripts: what
                                   you and the agents wrote in every session;
                                   -o json)
  hagos transcripts            every agent session log, kept for good: how
                                   many and how big, per machine and harness;
                                   sync copies what is new now, path prints
                                   the folder (-o json)
  hagos share [name]            open the worktree's app to your tailnet
                                   (tailscale serve), and start its dev server
                                   when none runs (--stop-idle: stop both when
                                   nobody has it open); unshare turns it off
  hagos phone [off]             put the phone app on your tailnet: list agents,
                                   reply, start new work, edit settings
  hagos phone apns              set up iOS notifications (phone apns --help)
  hagos phone voice [key|off]   talk with Hagos in a call: save the OpenAI key,
                                   see if it works, or turn calls off
  hagos show <picture>...       draw pictures in the terminal (--blocks: with
                                   colored blocks, for a terminal without graphics)
  hagos dev [agent|branch]      start the dev server in a "dev" tab and open
                                   http://<agent>.<repo>.local (--no-open)
  hagos review [name]           a second agent (codex if installed, claude
                                   when codex is your harness) reviews the
                                   branch; --fix then sends the findings to the
                                   author, --send sends an existing review,
                                   --show prints it (-o json: the findings as
                                   fields)
  hagos loop [list]             prompts the watch service runs on a timer, each
                                   run in a new worktree; show <loop> prints the
                                   unread reports, else the last result (--all:
                                   every one, -o json: every run with its
                                   result and cost), run <loop> starts one now (a
                                   loop that is off, or a template, runs once
                                   and stays off; -H, -m and -e pick its
                                   harness, model and effort), run <loop> <n>
                                   starts n now,
                                   also when the loop is full, pause / resume <loop>,
                                   claim <what> (from a run: what it works on,
                                   shown in hagos list and the phone app),
                                   add / remove <loop> turns on or off a loop
                                   of the repo's hagos.toml or a template
                                   in ~/.config/hagos/loops, suggest lists the
                                   prompts you started again this week, and
                                   suggest <id> makes one a loop
  hagos queue [list]            new work that waits for room (max_agents,
                                   max_working, max_load). The watch service
                                   tries it in queue order (change it in the
                                   phone app). start <n> starts one now,
                                   rm <n> drops it (rm --all: all of them)
  hagos draft <text>            write down an idea for later: no agent, no
                                   queue, no repo unless --repo (or pipe it in)
  hagos drafts [list]           the drafts, newest first (-o json); show <n>
                                   prints one, start <n> [options] starts it
                                   like hagos <text>, rm <n> (or --all)
  hagos todo [list]             the steps only you can do, which agents left for
                                   you: make a key, change a setting. They stay
                                   when the worktree is gone (--all: also the
                                   ones you ticked off in the last 30 days;
                                   -o json). done <n>... ticks them off, reopen
                                   <n>... takes that back, add "<step>" adds
                                   one: in a worktree with --before-merge (Hagos
                                   does not merge its PR until you tick it off)
                                   or --after-merge
  hagos digest [send|open]      the last morning summary of what changed in
                                   your repos (the digest plugin,
                                   [plugins.digest]); send makes and sends one
                                   now (--dry-run: only print it), open shows
                                   its page with the pictures from the PRs,
                                   list the saved ones, show <id> one of them
                                   (-o json)
  hagos ask <question>          answer a question about your code: picks the
                                   repos from their wikis, a read-only agent
                                   reads them (no worktree), and prints the
                                   answer with links to the files (the ask
                                   plugin, [plugins.ask]; --repo a,b: look
                                   there, -o json)
  hagos events                  what happened to the work, as the watch
                                   service wrote it down: started, blocked,
                                   done, review, pr, merged, closed, destroyed,
                                   failed, loop_run, deployed, deploy_failed
                                   (the last 30 days; --since <cursor>: only
                                   what came after; --label key=value: only that work; -o json)
  hagos stats                   did the work hold: per repo, the merged PRs
                                   by loop, plugin or you, and by agent, and
                                   how many a later fix named (Caused by #241
                                   in its PR text) (the last 30 days; --since
                                   7d, --repo a,b, -o json)
  hagos wait --label key=value  wait until no agent with the label works
                                   (each is done, waits, or is gone), then
                                   list them; for an agent that started
                                   children (--timeout 2h; -o json)
  hagos fanout [name] --repos a,b
                                   the same change in other repos: each gets
                                   new work with the worktree's task and its
                                   diff as the example, as its children, from
                                   the queue (name: also a removed worktree
                                   with a PR; -n: only show it)
  hagos variants N "task"       the same task to N agents (2 to 5), each
                                   told to take another direction; when all
                                   are done, their apps side by side on
                                   variants.<repo>.local, to pick one.
                                   variants [list] | open [set] |
                                   pick <set> <n> ["note"]
  hagos workstream "goal" [--repos a,b]
                                   one goal in more repos (ws for short): a
                                   lead agent writes a plan, and starts an
                                   agent in each repo once you say go to it
                                   (--go: at once; -c autonomy=pr: the most
                                   its work may do). Without --repos you get
                                   a list with the likely repos ticked;
                                   --like NAME takes the repos of another
                                   workstream, and --from WORKTREE makes work
                                   that runs already the first piece
  hagos workstream [list]       the workstreams: how many pieces are done,
                                   the cost, and what each waits for (--all:
                                   also the ones that ended; -o json).
                                   show [name] has the plan, the pieces with
                                   their PRs, and the repos; go [name] is your
                                   yes to the plan; add / rm <repo> changes
                                   the repos it may work in; adopt <worktree>
                                   takes work that runs already in; pause /
                                   resume [name] stops new work, and end
                                   [name] ends it (--force: also with work
                                   still open). add, rm and adopt take
                                   --workstream NAME when more than one runs.
                                   after <piece> <other>=merged (=released,
                                   =deployed) changes what a piece waits for,
                                   and after <piece> --now lets its PR go.
                                   dev [name] runs the pieces on this machine
                                   together before the merge, each with the
                                   address and the packages of the others
                                   (--pieces A,B: only these; --stop puts all
                                   back).
                                   forget <name>: suggest no repos from it,
                                   and tell no new lead to read it
  hagos hooks token             the token a deploy tool sends to the watch
                                   service's POST /hooks/deploy; made the
                                   first time (--new: a new one)
  hagos plugin [list]           the plugins: the ones that come with
                                   Hagos, installed or not, and the ones
                                   in the config ([plugins.<name>]); -o json.
                                   plugin <name> ... runs the plugin's own
                                   commands (hagos plugin slack setup)
  hagos connect [--show|off]    get mentions of the GitHub App @hagos-bot on
                                   this hub, through a small server of ours
                                   (not open for all yet). It logs in with
                                   GitHub and turns on connect in
                                   [plugins.bot]; off takes it all back
  hagos notify                  show a notification here and on the phone,
                                   from JSON on stdin: title, body, and page
                                   (for plugins)
  hagos prompt [name] "<text>"  send a prompt to the agent in a worktree;
                                   --wait waits until it is done and prints
                                   its reply ("-": the text from stdin)
  hagos info [name]             a worktree's path, branch, base, issue and
                                   agent (-o json: also its commits and diff
                                   size, cost, prompts and placeholders, PR
                                   feedback and review settings, whether a
                                   review runs or waits, and the agent's last
                                   reply)
  hagos config [edit]           show the config in use here (merged, with its
                                   files), or open the home config
  hagos config init             let Claude (or Antigravity) study the repo and
                                   draft its config (--local:
                                   <repo>/hagos.toml, --yes); copies
                                   an existing home or local config the other way
  hagos usage                   tokens and cost of Claude Code, Codex, Pi,
                                   Antigravity and Grok Build on this machine,
                                   plus available plan limits. All sessions,
                                   per day for 7 days (-o wide: 30 days,
                                   -o json); --install sets it up for
                                   the installed agents (hagos setup does),
                                   --uninstall turns plan-limit tracking off
  hagos setup                   put the agent skill, Herdr scripts and Claude
                                   Code mods in place, and start the services
                                   again with this build; after brew install
                                   and brew upgrade (make install runs it)
  hagos doctor                  check the setup and say how to fix problems
  hagos logs [watch|usage|destroy]
                                   the last 50 lines of the log of the watch
                                   service (the default), the usage proxy or
                                   destroys run in the background (-f: follow
                                   it, --all: the whole log)
  hagos completion zsh          print the zsh completion script
  hagos version                 print the hagos version (also --version)
  hagos machine [list|add|invite|sync|remove|tokens|test]
                                   your other machines: start work there with
                                   --on, and see it all here (docs/machines.md)
  hagos watch [--install]       notify when an agent needs you or is done,
                                   and serve the local names; --install runs it
                                   at login (--uninstall); --trust trusts its
                                   https CA in your keychain (--untrust)
                                   With auto_fix_checks = true, send failed
                                   PR checks to the authoring agent. Tells you
                                   when a merge breaks the default branch, and
                                   with auto_fix_main = true starts an agent

Inside a worktree, [name] can be left out: the command uses that worktree.
Elsewhere, leaving it out opens a picker.

Examples:
  hagos -b my-idea              new worktree, agent without a task
  hagos ENG-123                 Linear or Sentry issue (the agent looks it up)
  hagos MYAPP-JS-19E            Sentry issue
  hagos github 30               GitHub issue of this repo (also #30, gh-30,
                                   issue-30, owner/repo#30, an issue URL)
  hagos https://linear.app/...  issue by URL
  hagos "fix the flaky test"    free text prompt
  hagos --follow-up 399 "the comments are lost when I switch agent"
                                new work, with what PR #399 did as background
  hagos "is X still used?"      a question: answered from the code, no
                                   worktree; then d starts work on it
  hagos --here ENG-123          work in the current checkout, no worktree

Options:
  --here              use the current checkout and branch, no new worktree
  -r, --repo NAME     repo for new work (outside a repo, Hagos checks the issue,
                      plugin hint and [repo_routes] before asking)
  -b, --branch NAME   branch for the new worktree (default: from the task); one
                      only origin has is fetched and started from there
  --base REF          base for a new branch (default: origin's default branch);
                      -b fix-x --base origin/fix-x works on origin's fix-x,
                      with no branch_prefix
  --linear, --sentry, --github
                      treat the issue ID as Linear / Sentry / GitHub
  -H, --harness NAME  {harness}
  -m, --model MODEL   {model}
  -e, --effort LEVEL  how hard the model thinks (claude-code and antigravity:
                      low, medium, high, xhigh, max; codex: low ... xhigh;
                      pi-coding-agent: off ... max;
                      grok-build: low, medium, high, xhigh, max by model)
  -f, --focus         focus the new tab in Herdr
  --attach FILE       give the agent a file with the task, like a screenshot
                      (copied to .hagos/uploads in the worktree; repeat
                      for more files)
  --follow-up WORK    new work that goes on from finished work: a PR (399 or
                      its link) or a name from hagos archive. The agent gets
                      the PR, its diff, and the earlier task, your messages,
                      last reply and notes, as background
  --ship              tell the agent to run hagos ship when it is done
                      (with --draft: as a draft); --no-ship turns off auto_ship
  --detach            do not wait for the worktree's setup: the work goes in
                      the queue and the watch service starts it within
                      seconds. -o json prints its id; a started or failed
                      event with that id (task.job) says how it went
  -c KEY=VALUE        a config option for this worktree only, as TOML:
                      -c auto_pr_feedback=false -c 'copy=[".env"]' (repeat for
                      more). Saved, so later commands there follow it too
  --start-after PIECE=merged
                      (the lead of a workstream) keep the work in the queue
                      until another piece is merged, or =released: on npm or
                      in a tag on GitHub, or =deployed: live in production.
                      PIECE is its name or queue number in
                      hagos workstream show (repeat for more)
  --merge-after PIECE=merged
                      (the lead of a workstream) start the work now, but let
                      Hagos merge its PR only when another piece is merged,
                      =released or =deployed. It runs on this machine
  --label KEY=VALUE   a mark of your own on the work, which list -o json and
                      the events give back (repeat for more)
  --no-setup          skip the configured setup commands
  --ask, --work       answer the prompt as a question (no worktree), or start
                      work on it. Without them, a question you type (one
                      sentence ending in ?, starting with does, is, what,
                      where ...; not can, should, why, how) is answered,
                      and 1 to 3 words without quotes, which may be a wrong
                      command, are asked about first (an error for agents
                      and scripts)
  -n, --dry-run       show what would happen
  --force             (destroy) also when there are uncommitted or unpushed changes (saved in a ref first);
                      (ship) replace a PR text that was edited on GitHub with .hagos/pr.md
  --keep-branch       (destroy) keep the git branch
  --session NAME      herdr session to use (or HAGOS_HERDR_SESSION)
  --now               start even when the machine is full (max_agents,
                      max_working) or busy (max_load), instead of putting
                      the work in the queue
  --on MACHINE        run on one machine (or local), even when full or busy.
                      For new work, a group, pool or any lets Hagos pick
                      a machine with room. Without --on, new work tries
                      default_machine first (default local).
                      To pick a worktree by machine, use hagos go eng-123@vm-1

Config: ~/.config/hagos/config.toml, <repo>/hagos.toml (or .hagos.toml), and -c
for one worktree (see https://github.com/haplydev/hagos/blob/main/docs/configuration.md).
`

type options struct {
	here, focus, dryRun, noSetup, force, keepBranch, install, uninstall, noOpen, blocks, fix, send, show, local, yes, draft, all, trust, untrust, help, version, now, wait, detach, renew, ask, work, goNow, beforeMerge, afterMerge, stopIdle, transcripts, stop bool
	branch, base, harness, model, effort, session, forceKind, repo, repos, output, on, ship, since, job, claim, wip, timeout, workstream, streamInfo, mergeOrder, like, from, followUp, pieces                                                                    string
	fleet                                                                                                                                                                                                                                                         bool // list: the other machines' rows too
	args, attach, startAfter, mergeAfter                                                                                                                                                                                                                          []string
	labels                                                                                                                                                                                                                                                        map[string]string
	set                                                                                                                                                                                                                                                           map[string]any // -c
}

var labelKeyRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

func parseArgs(argv []string) (options, error) {
	return parseArgsKeepingFlags(argv, nil)
}

// When flags is given, keep the exact options and their values so a queued
// prompt can be replaced even when options follow some of its words.
func parseArgsKeepingFlags(argv []string, flags *[]string) (options, error) {
	o := options{session: config.Getenv("HAGOS_HERDR_SESSION")}
	for i := 0; i < len(argv); i++ {
		start := i
		a := argv[i]
		value := func() (string, error) {
			if k, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(k, "--") {
				return v, nil
			}
			if i+1 >= len(argv) {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return argv[i], nil
		}
		var err error
		// hagos machine and node have their own options (node join
		// --name, --no-watch).
		if len(o.args) == 0 && (a == "machine" || a == "machines" || a == "node") {
			o.args = append(o.args, argv[i:]...)
			return o, nil
		}
		if len(o.args) == 1 && o.args[0] == "phone" && (a == "apns" || a == "voice") {
			o.args = append(o.args, argv[i:]...)
			return o, nil
		}
		// Anything after hagos plugin <name> goes to the plugin, its
		// options too: hagos plugin lessons notes o/app -o json.
		if len(o.args) == 1 && (o.args[0] == "plugin" || o.args[0] == "plugins") && !strings.HasPrefix(a, "-") && a != "list" && a != "ls" {
			o.args = append(o.args, argv[i:]...)
			return o, nil
		}
		switch name, _, _ := strings.Cut(a, "="); name {
		case "--":
			o.args = append(o.args, argv[i+1:]...)
			return o, nil
		case "-h", "--help":
			o.help = true
		case "--version":
			o.version = true
		case "--here":
			o.here = true
		case "--now":
			o.now = true
		case "-f", "--focus", "--follow": // -f: --follow for hagos logs
			o.focus = true
		case "-n", "--dry-run":
			o.dryRun = true
		case "--no-setup":
			o.noSetup = true
		case "--force":
			o.force = true
		case "--keep-branch":
			o.keepBranch = true
		case "--draft":
			o.draft = true
		case "--ready": // the default now; kept so old commands still work
			o.draft = false
		case "--ship":
			o.ship = "true"
		case "--no-ship":
			o.ship = "false"
		case "--all":
			o.all = true
		case "--fleet": // hagos list -o json
			o.fleet = true
		case "--local":
			o.local = true
		case "-y", "--yes":
			o.yes = true
		case "--fix":
			o.fix = true
		case "--send":
			o.send = true
		case "--show":
			o.show = true
		case "--wait":
			o.wait = true
		case "--detach":
			o.detach = true
		case "--ask":
			o.ask = true
		case "--work":
			o.work = true
		case "--go": // hagos workstream
			o.goNow = true
		case "--workstream":
			o.workstream, err = value()
		case "--like": // hagos workstream
			o.like, err = value()
		case "--pieces": // hagos workstream dev
			if o.pieces, err = value(); err == nil && o.pieces == "" {
				err = errors.New("--pieces needs the names of pieces")
			}
		case "--stop": // hagos workstream dev
			o.stop = true
		case "--from": // hagos workstream
			if o.from, err = value(); err == nil && o.from == "" {
				err = errors.New("--from needs the name of a worktree")
			}
		case "--follow-up": // followup.go
			if o.followUp, err = value(); err == nil && strings.TrimSpace(o.followUp) == "" {
				err = errors.New("--follow-up needs a PR, or a name from hagos archive")
			}
		case "--workstream-info": // set for a workstream's piece: what it is told (streamInfo)
			o.streamInfo, err = value()
		case "--start-after": // a piece of a workstream (workstreamorder.go)
			var v string
			if v, err = value(); err == nil {
				o.startAfter = append(o.startAfter, v)
			}
		case "--merge-after": // a piece of a workstream (workstreammerge.go)
			var v string
			if v, err = value(); err == nil {
				o.mergeAfter = append(o.mergeAfter, v)
			}
		case "--before-merge": // hagos todo add
			o.beforeMerge = true
		case "--after-merge": // hagos todo add
			o.afterMerge = true
		case "--transcripts": // hagos archive search
			o.transcripts = true
		case "--todo": // set by a hub (forward): it does nothing, but an older Hagos stops at it
		case "--merge-order": // set for a workstream's piece: --merge-after, looked up (mergeOrder)
			o.mergeOrder, err = value()
		case "--new":
			o.renew = true
		case "--since":
			o.since, err = value()
		case "--timeout": // hagos wait
			o.timeout, err = value()
		case "--job": // set by the queue, for work started with --detach
			o.job, err = value()
		case "--claim": // set by a hub: the room this machine gave for the start (fleet.TakeRoom)
			o.claim, err = value()
		case "--label":
			var kv string
			if kv, err = value(); err == nil {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || !labelKeyRe.MatchString(k) {
					return o, fmt.Errorf("--label takes key=value, with a key of letters, digits, dots, dashes and underscores (got %q)", kv)
				}
				if o.labels == nil {
					o.labels = map[string]string{}
				}
				o.labels[k] = v
			}
		case "-c":
			var kv string
			if kv, err = value(); err == nil {
				if o.set == nil {
					o.set = map[string]any{}
				}
				err = config.ParseSetting(kv, o.set)
			}
		case "--no-open":
			o.noOpen = true
		case "--stop-idle": // hagos share
			o.stopIdle = true
		case "--blocks":
			o.blocks = true
		case "--trust":
			o.trust = true
		case "--untrust":
			o.untrust = true
		case "--install":
			o.install = true
		case "--uninstall":
			o.uninstall = true
		case "--linear":
			o.forceKind = "linear"
		case "--sentry":
			o.forceKind = "sentry"
		case "--github":
			o.forceKind = "github"
		case "-b", "--branch":
			o.branch, err = value()
		case "--base":
			o.base, err = value()
		case "--wip": // hagos resume: start from a wip ref on origin
			o.wip, err = value()
		case "-r", "--repo":
			o.repo, err = value()
		case "--repos": // hagos fanout
			o.repos, err = value()
		case "-H", "--harness", "-a", "--agent": // --agent is the old name
			o.harness, err = value()
			o.harness = harness.Name(o.harness)
		case "-m", "--model":
			o.model, err = value()
		case "-e", "--effort":
			o.effort, err = value()
		case "--session":
			o.session, err = value()
		case "-o", "--output":
			o.output, err = value()
		case "--on":
			o.on, err = value()
		case "--attach":
			var f string
			if f, err = value(); err == nil {
				// Absolute, as the work may start later, from the queue.
				if abs, aerr := filepath.Abs(f); aerr == nil {
					f = abs
				}
				o.attach = append(o.attach, f)
			}
		default:
			// kubectl style: -owide
			if strings.HasPrefix(a, "-o") && len(a) > 2 && !strings.HasPrefix(a, "--") {
				o.output = a[2:]
				break
			}
			if strings.HasPrefix(a, "-") && len(a) > 1 {
				return o, fmt.Errorf("unknown option %s (see --help)", a)
			}
			o.args = append(o.args, a)
			continue
		}
		if err != nil {
			return o, err
		}
		if flags != nil {
			*flags = append(*flags, argv[start:i+1]...)
		}
	}
	return o, nil
}

func main() {
	// Folders from when Hagos was agentctl move on the first run.
	for _, err := range config.MoveOldDirs() {
		if len(os.Args) < 2 || os.Args[1] != "__complete" {
			fmt.Fprintln(os.Stderr, "hagos:", err)
		}
	}
	err := run(os.Args[1:])
	if err != nil && err != fleet.ErrAlreadyShown {
		fmt.Fprintln(os.Stderr, "hagos:", err)
	}
	// Bound the wait even if a delivery is queued or retrying.
	if !phone.WaitForPushes(15 * time.Second) {
		fmt.Fprintln(os.Stderr, "hagos: timed out waiting for phone notifications, some may not have arrived")
	}
	if err != nil {
		os.Exit(1)
	}
}

// ignoredKeys says that hub.toml has keys this Hagos skips: the hub that
// wrote it has a newer Hagos.
func ignoredKeys(keys []string) string {
	return fmt.Sprintf("%s has keys this Hagos (%s) does not know, so they do nothing here: %s",
		config.Tilde(filepath.Join(config.ConfigHome(), config.HubConfigFile)), version, config.ShowKeys(keys))
}

// updateNode is how a machine gets the hub's Hagos.
const updateNode = "on the hub: hagos machine sync (it updates Hagos here too)"

// looseApp is the app for commands that must work when the config is broken:
// with the defaults then, and the error to show.
func looseApp(o options) (*app, error) {
	cwd, _ := os.Getwd()
	r, _ := git.Find(cwd)
	cfgRepo := r
	if cfgRepo == nil {
		cfgRepo = &git.Repo{}
	}
	cfg, err := config.Load(cfgRepo)
	if err != nil && !config.IsWorktreeConfigError(err) {
		cfg = config.Default()
	}
	return &app{o: o, r: r, cfg: cfg, h: mux.New(cfg.Backend, o.session)}, err
}

func run(argv []string) error {
	// A flag so an older Hagos rejects it instead of starting work.
	if len(argv) == 1 && argv[0] == "--herdr-prs" {
		return herdrPRs(os.Stdin, os.Stdout)
	}
	o, err := parseArgs(argv)
	if err != nil {
		return err
	}
	if err := o.checkWorkstreamFlags(); err != nil {
		return err
	}
	if err := o.checkOrder(); err != nil {
		return err
	}
	if err := o.checkFleet(); err != nil {
		return err
	}
	if err := o.checkFollowUp(); err != nil {
		return err
	}
	if err := o.checkTodo(); err != nil {
		return err
	}
	if err := o.checkShare(); err != nil {
		return err
	}
	if err := o.checkTranscripts(); err != nil {
		return err
	}
	// A question gets an answer, not a worktree (question.go).
	asking, err := o.answers()
	if err != nil {
		return err
	}
	// A few bare words may be a mistyped command (shortstart.go).
	if !asking {
		if argv, err = o.checkBareWords(argv, attended(), os.Stdin, os.Stderr); err != nil {
			return err
		}
	}
	// A start inside an agent's worktree is that agent's child.
	typed := argv
	if child, err := childArgs(argv, o); asking {
		// An answer is no child: it starts no agent.
	} else if err != nil {
		return err
	} else if len(child) != len(argv) {
		argv = child
		if o, err = parseArgs(argv); err != nil {
			return err
		}
	}
	loadSecrets()
	if err := fleet.CheckProtocol(version); err != nil {
		return err
	}
	if len(o.args) > 0 && o.args[0] == "completion" {
		return completion(o.args[1:])
	}
	if o.version || (len(o.args) > 0 && o.args[0] == "version") {
		fmt.Println(version)
		return nil
	}
	// A bare `hagos` is most likely a mistake, not a request for an agent.
	if len(argv) == 0 || o.help || (len(o.args) > 0 && o.args[0] == "help") {
		fmt.Print(usageText())
		return nil
	}
	if len(o.set) > 0 {
		if len(o.args) > 0 && !isWorkstreamCmd(o.args[0]) && (subcommands[o.args[0]] || strings.HasPrefix(o.args[0], "__")) {
			return fmt.Errorf("-c sets options of new work, not of hagos %s", o.args[0])
		}
		if o.here {
			return errors.New("-c is saved in the new worktree, and --here makes none; drop one of them")
		}
	}
	// These keys are always local to the hub.
	if len(o.args) >= 2 && o.args[0] == "phone" && (o.args[1] == "apns" || o.args[1] == "voice") {
		if o.on != "" {
			return fmt.Errorf("run hagos phone %s directly on the hub", o.args[1])
		}
		if o.args[1] == "voice" {
			return phoneVoice(o.args[2:])
		}
		return phoneAPNS(o.args[2:])
	}
	// show only draws: it needs no herdr, repo or config.
	if len(o.args) > 0 && o.args[0] == "show" {
		return show(o.args[1:], o.blocks)
	}
	// Nor does the hook token: a script or an agent may ask for it.
	if len(o.args) > 0 && o.args[0] == "hooks" {
		return hooksCmd(o.args[1:], o.renew)
	}
	// Nor do the logs: they are most useful when the rest is broken.
	if len(o.args) > 0 && o.args[0] == "logs" {
		if o.on != "" {
			a, _ := looseApp(o)
			if routed, err := a.route(argv); routed {
				return err
			}
		}
		return logsCmd(o.args[1:], o.focus, o.all)
	}
	// usage needs none of them either. Its proxy must start even when the
	// config is broken or herdr is missing: Claude Code reaches the API
	// through it.
	if len(o.args) > 0 && o.args[0] == "usage" {
		return usage.RunCommand(usage.CommandOptions{
			Install:   o.install,
			Uninstall: o.uninstall,
			Output:    o.output,
		}, o.args[1:], launchAgentAdapter{})
	}
	// setup neither: it is how a new install gets the rest.
	if len(o.args) > 0 && o.args[0] == "setup" {
		return setupCmd(o.args[1:])
	}
	if len(o.args) > 0 && o.args[0] == "__migrate" { // make install: agentctl's services and worktrees
		return migrateOldNames()
	}
	// doctor must run even when herdr is missing or the config is broken.
	if len(o.args) > 0 && o.args[0] == "doctor" {
		a, _ := looseApp(o)
		if routed, err := a.route(argv); routed {
			return err
		}
		return a.doctor()
	}
	// A hub sets machines up with node commands before herdr is on their
	// PATH, or while their config is not there yet.
	if len(o.args) > 0 && o.args[0] == "node" {
		a, _ := looseApp(o)
		return a.node(o.args[1:])
	}
	// So must config edit and init: they are how a broken config gets fixed.
	if len(o.args) > 1 && o.args[0] == "config" && (o.args[1] == "edit" || o.args[1] == "init") {
		a, err := looseApp(o)
		if err != nil && o.args[1] == "edit" {
			fmt.Fprintf(os.Stderr, "%v\n\n", err)
		}
		return a.configCmd(o.args[1:])
	}
	cwd, _ := os.Getwd()
	r, repoErr := git.Find(cwd)
	if r != nil && !(len(o.args) > 0 && o.args[0] == "__complete") {
		if _, err := migrateCheckout(r, r.Checkout); err != nil {
			fmt.Fprintln(os.Stderr, "hagos:", err)
		}
	}
	// Outside a repo only the global config applies.
	cfgRepo := r
	if cfgRepo == nil {
		cfgRepo = &git.Repo{}
	}
	cfg, err := config.Load(cfgRepo)
	if config.IsWorktreeConfigError(err) {
		// Commands for this worktree stop on it later. The rest need not.
		if !(len(o.args) > 0 && strings.HasPrefix(o.args[0], "__")) {
			fmt.Fprintf(os.Stderr, "warning: the options of this worktree do not load: %v\n", err)
		}
		err = nil
	}
	if err != nil {
		return fmt.Errorf("%w\n(hagos config edit and config init still work)", err)
	}
	// Internal commands (completion, previews) would show it in the wrong place.
	if !(len(o.args) > 0 && strings.HasPrefix(o.args[0], "__")) {
		if len(cfg.Sources) == 0 {
			fmt.Fprintf(os.Stderr, "warning: no config found in %s, using the defaults (hagos config init makes one)\n", config.Tilde(config.ConfigHome()))
		}
		if len(cfg.Ignored) > 0 {
			fmt.Fprintf(os.Stderr, "warning: %s\n  → %s\n", ignoredKeys(cfg.Ignored), updateNode)
		}
	}
	if err := o.applyTo(&cfg); err != nil {
		return err
	}
	a := &app{o: o, r: r, cfg: cfg, h: mux.New(cfg.Backend, o.session)}
	if asking {
		err := a.answerQuestion(os.Stdin, os.Stdout)
		if noPlugin := (errNoAskPlugin{}); errors.As(err, &noPlugin) && !o.ask {
			if !noPlugin.quiet {
				fmt.Fprintf(os.Stderr, "hagos: %v, so this starts work instead\n", err)
			}
			return startWork(append([]string{"--work"}, argv...))
		}
		return err
	}
	// Drafts are only written down: no herdr, no agent.
	if len(o.args) > 0 && o.args[0] == "draft" {
		return a.draftAdd(o.args[1:])
	}
	if len(o.args) > 0 && o.args[0] == "drafts" {
		return a.draftsCmd(argv, o.args[1:])
	}
	// Nor do the steps for you, on this machine or on another one.
	if len(o.args) > 0 && o.args[0] == "todo" {
		if routed, err := a.route(argv); routed {
			return err
		}
		return a.todoCmd(o.args[1:])
	}
	// Nor does the login for Connect.
	if len(o.args) > 0 && o.args[0] == "connect" {
		return a.connectCmd(o.args[1:])
	}
	if err := a.h.Installed(); err != nil {
		return fmt.Errorf("%w; hagos doctor checks the rest", err)
	}

	// A command for another machine goes there.
	if routed, err := a.route(argv); routed {
		return err
	}
	if err := a.checkChildren(argv); err != nil {
		return err
	}
	if o.followUp != "" {
		return a.startFollowUp(typed) // it comes back here without --follow-up
	}

	// These work from anywhere, not only inside a repo.
	if len(o.args) > 0 {
		switch o.args[0] {
		case "machine", "machines":
			return a.machineCmd(o.args[1:])
		case "list", "ls":
			return a.list()
		case "wait":
			return a.waitCmd(o.args[1:])
		case "fanout":
			return a.fanoutCmd(o.args[1:])
		case "variants":
			return a.variantsCmd(o.args[1:])
		case "workstream", "ws":
			return a.workstreamCmd(o.args[1:])
		case "repos":
			return a.reposCmd()
		case "go", "open":
			return a.goTo(o.args[1:])
		case "destroy", "rm", "remove":
			return a.destroy(o.args[1:])
		case "watch":
			return a.watch()
		case "dev":
			return a.dev(o.args[1:])
		case "review":
			return a.review(o.args[1:])
		case "config":
			return a.configCmd(o.args[1:])
		case "board":
			return errors.New("board moved to a plugin: hagos plugin whiteboard board [name] (it comes with Hagos: brew upgrade hagos, or make install)")
		case "prompt":
			return a.promptCmd(o.args[1:])
		case "info":
			return a.info(o.args[1:])
		case "ship":
			return a.ship(o.args[1:])
		case "feedback":
			return a.feedback(o.args[1:])
		case "comments":
			return a.commentsCmd(o.args[1:])
		case "loop", "loops":
			return a.loopCmd(o.args[1:])
		case "queue":
			return a.queueCmd(o.args[1:])
		case "digest":
			return a.digestCmd(o.args[1:])
		case "ask":
			return a.askCmd(o.args[1:])
		case "events":
			return a.eventsCmd(o.args[1:])
		case "stats":
			return a.statsCmd(o.args[1:])
		case "plugin", "plugins":
			return a.pluginCmd(o.args[1:])
		case "notify":
			return a.notifyCmd(o.args[1:])
		case "upload":
			return a.upload(o.args[1:])
		case "share":
			return a.share(o.args[1:], true)
		case "unshare":
			return a.share(o.args[1:], false)
		case "phone":
			return a.phone(o.args[1:])
		case "next":
			return a.next()
		case "gc":
			return a.gc()
		case "resume":
			return a.resume(argv)
		case "archive":
			return a.archiveCmd(o.args[1:])
		case "transcripts":
			return a.transcriptsCmd(o.args[1:])
		case "__complete":
			return a.complete(o.args[1:])
		case "__preview":
			return a.preview(o.args[1:])
		case "__start-agent":
			return a.startAgentJob()
		}
	}
	// A link Hagos does not know may be a plugin's (Slack, ...).
	res, err := resolveLink(o.args, o.forceKind, cfg)
	if err != nil {
		return err
	}
	a.resolved = res
	taskFor := func(cfg config.Config, here *git.Repo) Task {
		if res != nil {
			return res.task(strings.Join(o.args[1:], " "), cfg, here)
		}
		return parseTask(o.args, o.forceKind, cfg)
	}
	// Outside a repo (or with --repo), pick one: by flag, issue, plugin, text or picker.
	if repoErr != nil || o.repo != "" {
		task := taskFor(cfg, nil) // the repo is not chosen yet
		if res != nil && o.repo == "" {
			o.repo = res.repo(config.KnownRepos(cfg), task)
		}
		if r, err = pickRepo(cfg, o.repo, task); err != nil {
			// The repo may only be on another machine.
			if o.repo != "" && !fleet.IsNode() {
				argv, queued, err := a.pieceGate(argv, o.repo, "")
				if queued || err != nil {
					return err
				}
				if o.detach {
					return a.detach(argv, o.repo, "")
				}
				return a.startElsewhere(argv, o.repo)
			}
			return err
		}
	}
	if cfg, err = o.startConfig(r); err != nil {
		return err
	}
	a.r, a.cfg = r, cfg
	task := taskFor(cfg, r)
	task.Labels, task.Job = o.labels, o.job
	if o.streamInfo != "" {
		if err := json.Unmarshal([]byte(o.streamInfo), &task.Stream); err != nil {
			return fmt.Errorf("--workstream-info: %w", err)
		}
	}
	if err := a.onlyLeads(); err != nil {
		return err
	}
	argv, queued, err := a.pieceGate(argv, a.r.Name, a.r.Primary)
	if queued || err != nil {
		return err
	}
	if a.mergeOrder == nil && o.mergeOrder != "" { // from the queue
		if err := json.Unmarshal([]byte(o.mergeOrder), &a.mergeOrder); err != nil {
			return fmt.Errorf("--merge-order: %w", err)
		}
	}
	if o.detach {
		if o.here {
			return errors.New("--detach starts new work in a worktree; drop --here")
		}
		if err := a.checkDetach(); err != nil {
			return err
		}
		return a.detach(argv, a.r.Name, a.r.Primary)
	}
	// --here is this checkout, so this machine.
	if !fleet.IsNode() && (!o.here || o.on != "") {
		p, err := a.placeStart(&task)
		if nr := (*fleet.NoRoomError)(nil); errors.As(err, &nr) && !o.dryRun {
			return a.enqueue(argv, a.r.Name, a.r.Primary, nr)
		}
		if err != nil {
			return err
		}
		if !p.Machine.Local {
			if o.here {
				fleet.ReleaseClaim(p.Machine, p.Claim)
				return errors.New("--here works on this machine only")
			}
			return a.startOn(p, argv)
		}
		if p.Claim != "" {
			o.claim = p.Claim
		}
	}
	// The room this machine gave the start counts until the start is done.
	if o.claim != "" {
		defer fleet.AdoptClaim(o.claim)()
	}
	if o.here {
		if err := o.checkModel(a.cfg); err != nil {
			return err
		}
		if o.branch != "" {
			return errors.New("--here works on the current branch; drop --branch")
		}
		return a.launchHere(task)
	}
	return a.launch(task)
}

type app struct {
	prs    *prPoller // shared by the watch service
	o      options
	r      *git.Repo
	cfg    config.Config
	h      mux.Mux
	looker *mux.Snapshotter // shared by long-lived watch/phone handlers; nil for one-shot commands
	noPick bool             // resolvePath never asks which one

	anyOptions bool // resolve takes a worktree whose own options do not load

	resolved *resolved // what a plugin made of the link we start, if anything
	from     *target   // the work a new workstream starts from (--from), or nil

	// All that --start-after and --merge-after name, also what is so already.
	waitsFor []afterPiece

	// What --start-after waits for (readOrder), for the queue.
	after      []afterPiece
	afterRead  int64
	afterWaits string

	// What the PR of the work we start waits for (--merge-after), or nil,
	// and what of that is not so yet.
	mergeOrder *mergeOrder
	mergeWaits string

	maxChildren int // for a start from inside an agent: how many children that one may have open; else 0

	hereOnly bool // o.on is this machine as the work can run nowhere else, not as you named it
}

// branchName is the branch -b names, or "" without -b.
func (a *app) branchName() string {
	if a.o.branch == "" || strings.Contains(a.o.branch, "/") {
		return a.o.branch // names with a slash (someone/fix-x) are used as given
	}
	if a.o.base == "origin/"+a.o.branch {
		return a.o.branch // someone else's branch, as a PR has it (fix-login)
	}
	return a.cfg.BranchPrefix + a.o.branch
}

// branchFor is the branch a start of task gets: the one -b names, the one an
// earlier start of the same issue has, or a new one.
func (a *app) branchFor(task Task, now time.Time) string {
	if branch := a.branchName(); branch != "" {
		return branch
	}
	return a.freeBranch(a.cfg.BranchPrefix+task.Branch(now), a.cfg.WorktreeRoot(a.r), task.reopenBranch())
}

// launch creates (or reuses) a worktree for the task and starts the agent in it.
func (a *app) launch(task Task) error {
	task.lookupTitle(a.r.Primary)
	now := time.Now()
	root := a.cfg.WorktreeRoot(a.r)
	pick := func() (branch, slug, label string) {
		branch = a.branchFor(task, now)
		short := branch[strings.LastIndex(branch, "/")+1:]
		return branch, config.Slugify(short, 60), task.Label(short)
	}

	branch, slug, label := pick()
	wt := a.r.FindWorktree(branch)
	if wt != nil && !config.DirExists(wt.Path) {
		if a.o.dryRun {
			fmt.Printf("worktree for %s at %s is gone; would prune it and make it again\n", branch, config.Tilde(wt.Path))
			wt = nil
		}
	}
	if wt != nil && config.DirExists(wt.Path) {
		if wt.Path == a.r.Primary {
			return fmt.Errorf("branch %s is checked out in the primary checkout; use --here", branch)
		}
		if a.o.wip != "" {
			return fmt.Errorf("branch %s has a worktree here already (%s): the work from the old machine is not put in it. Remove it first (hagos destroy), or start it under another name", branch, config.Tilde(wt.Path))
		}
		return a.reuse(task, branch, label, wt.Path)
	}

	// Not before: a worktree that is there may have a harness of its own.
	if err := a.o.checkModel(a.cfg); err != nil {
		return err
	}
	path := filepath.Join(root, slug)
	if a.o.dryRun || a.o.branch != "" {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("%s already exists but is not a worktree for %s", path, branch)
		}
	}
	base, err := a.resolveBase(branch)
	if err != nil {
		return err
	}
	bases := a.cfg.Ports
	if !a.cfg.PortsSet {
		bases = devenv.DetectPorts(a.r, a.cfg)
	}

	if a.o.dryRun {
		extra, _ := harness.ModelArgs(a.cfg.Kind(), a.o.model, a.o.effort)
		h, _ := harness.For(a.cfg.Kind())
		agent := append(append([]string{a.cfg.Kind()}, h.OwnArgs()...), a.cfg.AgentArgs...)
		fmt.Printf("task      %s %s\nbranch    %s (base %s)\nworktree  %s\nports     %v\nagent     %s\nprepare   %q\nsetup     %q\n",
			config.OrDash(task.Kind), task.ID, branch, config.OrDash(base), path, bases,
			strings.Join(append(agent, extra...), " "), a.cfg.Prepare, a.cfg.Setup)
		a.showSettings()
		return nil
	}
	if err := checkHeld(a.cfg.Kind()); err != nil {
		return err
	}

	// One start at a time picks the final branch name and creates the worktree,
	// so two concurrent starts with the same prompt never collide on one
	// branch or folder.
	unlock, err := startLock()
	if err != nil {
		return err
	}
	branch, slug, label = pick()
	wt = a.r.FindWorktree(branch)
	if wt != nil && !config.DirExists(wt.Path) {
		// The folder is gone but git still lists the worktree, and herdr
		// will not open it ("worktree cannot be opened"). Forget it and
		// make the worktree again below; the branch is kept.
		if err := a.r.PruneWorktree(*wt); err != nil {
			unlock()
			return err
		}
		fmt.Printf("The worktree for %s at %s was gone; git still listed it, so it is pruned\n", branch, config.Tilde(wt.Path))
		wt = nil
	}
	if wt != nil {
		unlock()
		if wt.Path == a.r.Primary {
			return fmt.Errorf("branch %s is checked out in the primary checkout; use --here", branch)
		}
		if a.o.wip != "" {
			return fmt.Errorf("branch %s has a worktree here already (%s): the work from the old machine is not put in it. Remove it first (hagos destroy), or start it under another name", branch, config.Tilde(wt.Path))
		}
		return a.reuse(task, branch, label, wt.Path)
	}
	path = filepath.Join(root, slug)
	if _, err := os.Stat(path); err == nil {
		unlock()
		return fmt.Errorf("%s already exists but is not a worktree for %s", path, branch)
	}
	if err := clearLeftShare(path); err != nil {
		unlock()
		return err
	}
	if err := a.r.ExcludeDir(root); err != nil {
		unlock()
		return fmt.Errorf("add %s to .git/info/exclude: %w", root, err)
	}
	fmt.Printf("Creating worktree %s on branch %s\n", config.Tilde(path), branch)
	// git makes the worktree, not herdr: herdr would open a shell in it right
	// away, before env and prepare are done (a fresh shell can trip mise, for
	// example, into making a venv in a loop).
	// hagos resume: the branch from the commits of the wip ref; its
	// work that was not committed goes in once the worktree is there.
	wipCommit := ""
	if a.o.wip != "" {
		if wipCommit, err = wipBranch(a.r.Primary, branch, a.o.wip); err != nil {
			unlock()
			return err
		}
	}
	addArgs := []string{"worktree", "add"}
	_, noBranch := git.Run(a.r.Primary, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	switch {
	case noBranch == nil:
		addArgs = append(addArgs, path, branch)
	case base == "origin/"+branch:
		addArgs = append(addArgs, "--track", "-b", branch, path, base)
	case base == "":
		addArgs = append(addArgs, "-b", branch, path)
	default:
		addArgs = append(addArgs, "-b", branch, path, base)
	}
	_, addErr := git.Run(a.r.Primary, addArgs...)
	unlock()
	if addErr != nil {
		return addErr
	}
	// On a machine a hub runs, nobody answers Claude's trust question, and
	// the hub's user chose to run this repo here. On your own machine you
	// answer it yourself.
	if fleet.IsNode() || len(fleet.LoadHubs()) > 0 {
		trustRepoForAgents(a.r.Primary)
	}
	leftBehind := func(err error) error {
		// On a pool's machine nobody looks at a failed start, and a
		// worktree keeps the machine from being deleted. This one has no
		// work yet (not one with work put back from a wip ref), so it goes.
		if fleet.ThisPool() != "" && wipCommit == "" {
			t := &target{repo: a.r, cfg: a.cfg, path: path, branch: branch}
			rmErr := a.removeFiles(t, noBranch == nil)
			if rmErr == nil {
				return fmt.Errorf("%w\nThe worktree is removed: this machine is a pool's", err)
			}
			fmt.Fprintf(os.Stderr, "warning: could not remove the worktree: %v\n", rmErr)
		}
		return &leftBehindError{err, fmt.Sprintf("The worktree is left at %s; remove it with: hagos destroy %s", config.Tilde(path), fleet.HubName(slug))}
	}
	if wipCommit != "" {
		if err := git.ApplyWip(path, wipCommit); err != nil {
			return leftBehind(fmt.Errorf("the work that was not committed: %w", err))
		}
		fmt.Println("Put back the work that was not committed")
	}
	// What an older worktree here left, when Hagos did not remove it.
	releaseSteps(path)
	if err := a.pieceRemoved(path); err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
		_ = config.ForgetStreamDev(path) // it is not about this worktree
	}
	err = config.ForgetSettings(path)
	if err == nil {
		err = a.saveSettings(path)
	}
	if err == nil {
		err = a.mergeOrder.save(a.r, path)
	}
	if err != nil {
		return leftBehind(err)
	}
	saveTaskJSON(a.r, path, task)

	vars := config.TemplateVars(a.r, a.cfg, path, branch, slug)
	for _, f := range a.cfg.Copy {
		src, dst := filepath.Join(a.r.Primary, f), filepath.Join(path, f)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if _, err := os.Stat(src); err == nil {
			if err := copyFile(src, path, f); err != nil {
				return leftBehind(err)
			}
		}
	}

	env, portEnv := map[string]string{}, map[string]string{}
	if len(bases) > 0 || len(a.cfg.Env) > 0 {
		// One start at a time picks a slot: a slot counts as taken once its
		// env file is written, so the lock is held until then.
		unlock, err := startLock()
		if err != nil {
			return leftBehind(err)
		}
		n, ports, err := devenv.AllocatePorts(a.r, a.cfg, bases, path)
		if err != nil {
			unlock()
			return leftBehind(err)
		}
		vars["n"] = strconv.Itoa(n)
		for k, p := range ports {
			vars[k] = strconv.Itoa(p)
			portEnv[k] = strconv.Itoa(p)
			env[k] = strconv.Itoa(p)
		}
		env[devenv.SlotVar] = vars["n"]
		for k, v := range a.cfg.Env {
			env[k] = config.Expand(v, vars)
		}
		err = devenv.WriteEnv(path, a.cfg.EnvFile, env)
		unlock()
		if err != nil {
			return leftBehind(err)
		}
		// The env file is Hagos'; keep agents from committing it.
		_ = a.r.ExcludePath(path, a.cfg.EnvFile)
	}
	if err := config.WriteFiles(a.r, a.cfg, path, vars); err != nil {
		return leftBehind(err)
	}

	if !a.o.noSetup {
		cmdEnv := os.Environ()
		for _, k := range config.SortedKeys(env) {
			cmdEnv = append(cmdEnv, k+"="+env[k])
		}
		// The tools the repo lists come first: prepare may need them. Their
		// folders go first in PATH, for prepare and the agent's tabs.
		if a.cfg.Mise {
			paths, err := installTools(path, cmdEnv, os.Stdout)
			if err != nil {
				return leftBehind(err)
			}
			if toolsFirstInPath(env, paths) {
				cmdEnv = append(cmdEnv, "PATH="+env["PATH"])
			}
		}
		for _, c := range a.cfg.Prepare {
			c = config.Expand(c, vars)
			fmt.Println("$", c)
			cmd := exec.Command("sh", "-c", c)
			cmd.Dir, cmd.Stdout, cmd.Stderr = path, os.Stdout, os.Stderr
			cmd.Env = cmdEnv
			if err := cmd.Run(); err != nil {
				return leftBehind(fmt.Errorf("prepare failed: %s: %w", c, err))
			}
		}
	}

	name, start, err := a.prepareAgent(path, slug, a.resumeNote()+task.Prompt(a.cfg, vars, portEnv)+a.attachNote(path))
	if err != nil {
		return leftBehind(err)
	}
	opened, err := a.h.WorktreeOpen(a.r.Primary, path, label)
	if err != nil {
		return leftBehind(err)
	}
	ws := opened.Workspace.WorkspaceID

	env["HAGOS_WORKTREE"] = slug // lets the Hagos skill know where it runs, and turns on /hagos destroy (Pi: /destroy)
	a.childEnv(env, task)
	_, _ = ensureSkill()

	// The root tab herdr made has no port env. Replace it with our own tabs.
	agentTab, err := a.h.TabCreate(ws, path, a.cfg.Kind(), agentEnv(env))
	if err != nil {
		return leftBehind(err)
	}
	shellTab, err := a.h.TabCreate(ws, path, "shell", env)
	if err != nil {
		return leftBehind(err)
	}
	diffTab := false
	if task.Labels[workstreamLeadLabel] == "" && hasHunk() && setDiffBase(&target{repo: a.r, path: path, branch: branch}, true) == nil {
		if tab, err := a.h.TabCreate(ws, path, "diff", env); err == nil {
			diffTab = a.h.PaneRun(tab.RootPane.PaneID, diffCommand) == nil
		}
	}
	_ = a.h.TabClose(opened.Tab.TabID)

	setupRunning := false
	if len(a.cfg.Setup) > 0 && !a.o.noSetup {
		var cmds []string
		for _, c := range a.cfg.Setup {
			cmds = append(cmds, config.Expand(c, vars))
		}
		script := "set -e\n" + strings.Join(cmds, "\n")
		if err := a.h.PaneRun(shellTab.RootPane.PaneID, "sh -c "+config.ShellQuote(script)); err != nil {
			return leftBehind(err)
		}
		setupRunning = true
	}

	saveTask(a.r, path, task)
	if err := start(agentTab.RootPane.PaneID); err != nil {
		return leftBehind(err)
	}
	if a.o.wip != "" {
		// It runs here now, and this machine pushes its own. Only now: a
		// start that is queued, waits or fails still needs the old one.
		if err := git.DeleteWip(a.r.Primary, a.o.wip); err != nil {
			fmt.Fprintf(os.Stderr, "warning: the old work is still on origin at %s: %v\n", a.o.wip, err)
		}
	}
	if a.o.focus {
		_ = a.h.Focus(ws, agentTab.Tab.TabID)
	}

	fmt.Printf("\n%s is starting on %s\n", a.cfg.Kind(), describe(task, branch))
	fmt.Printf("  worktree   %s\n", config.Tilde(path))
	if len(portEnv) > 0 {
		fmt.Printf("  ports      %s\n", formatEnv(portEnv))
	}
	tabs := fmt.Sprintf("%s (agent %s), shell", a.cfg.Kind(), name)
	if setupRunning {
		tabs += " (running setup)"
	}
	if diffTab {
		tabs += ", diff"
	}
	fmt.Printf("  %-10s workspace %s %q: %s\n", a.h.Name(), ws, label, tabs)
	if !a.o.focus {
		fmt.Printf("\nJump in with: hagos go %s\n", fleet.HubName(slug))
	}
	return nil
}

// leftBehindError is a start that failed after the worktree was made, with
// a note about that worktree.
type leftBehindError struct {
	err  error
	note string
}

func (e *leftBehindError) Error() string { return e.err.Error() + "\n" + e.note }
func (e *leftBehindError) Unwrap() error { return e.err }

// reuse opens an existing worktree. If an agent already runs there we just
// point at it, otherwise we start a new one.
func (a *app) reuse(task Task, branch, label, path string) error {
	cfg, err := a.reuseConfig(git.Worktree{Path: path, Branch: branch})
	if err != nil {
		return err
	}
	a.cfg = cfg
	if err := a.o.checkModel(cfg); err != nil {
		return err
	}
	if err := a.mergeOrder.sameAs(path); err != nil {
		return err
	}
	carryStream(&task, path)
	if a.o.dryRun {
		fmt.Printf("worktree for %s exists at %s; would reopen it\n", branch, path)
		a.showSettings()
		return nil
	}
	if err := a.saveSettings(path); err != nil {
		return err
	}
	opened, err := a.h.WorktreeOpen(a.r.Primary, path, label)
	if err != nil {
		return err
	}
	ws := opened.Workspace.WorkspaceID
	// Not a reviewer: its tab stays open after the author's is gone.
	if ag := a.authorAgent(&target{ws: ws}, ""); ag != nil {
		fmt.Printf("%s already has agent %s (%s) in workspace %s\n", branch, ag.Name, ag.AgentStatus, ws)
		if len(a.o.set) > 0 {
			fmt.Println("Saved the -c options for it")
		}
		if len(a.o.attach) > 0 {
			fmt.Printf("! it did not get the attached files, as it runs already. Write to it with: hagos prompt %s \"...\"\n", fleet.HubName(filepath.Base(path)))
		}
		if a.o.focus {
			return a.h.Focus(ws, ag.TabID)
		}
		fmt.Printf("Jump in with: hagos go %s\n", fleet.HubName(filepath.Base(path)))
		return nil
	}
	if err := checkHeld(a.cfg.Kind()); err != nil {
		return err
	}

	env, portEnv := worktreeEnv(a.r, a.cfg, path)
	vars := config.TemplateVars(a.r, a.cfg, path, branch, filepath.Base(path))
	if n, ok := env[devenv.SlotVar]; ok {
		devenv.SetNumber(vars, "n", n)
	}
	for k, v := range portEnv {
		devenv.SetNumber(vars, k, v)
	}
	if a.cfg.Mise {
		toolsFirstInPath(env, reusedToolPaths(path, os.Environ(), os.Stdout))
	}
	env["HAGOS_WORKTREE"] = filepath.Base(path)
	a.childEnv(env, task)
	_, _ = ensureSkill()
	name, start, err := a.prepareAgent(path, filepath.Base(path), task.Prompt(a.cfg, vars, portEnv)+a.attachNote(path))
	if err != nil {
		return err
	}
	tab, err := a.h.TabCreate(ws, path, a.cfg.Kind(), agentEnv(env))
	if err != nil {
		return err
	}
	saveTask(a.r, path, task)
	if err := start(tab.RootPane.PaneID); err != nil {
		return err
	}
	if a.o.focus {
		_ = a.h.Focus(ws, tab.Tab.TabID)
	}
	fmt.Printf("Starting %s (agent %s) in existing worktree %s, workspace %s\n", a.cfg.Kind(), name, config.Tilde(path), ws)
	return nil
}

// herdrWorkspaceHere is the herdr workspace Hagos runs in, or "" outside
// herdr or when --session points at another session.
func (a *app) herdrWorkspaceHere() string {
	return a.h.Here()
}

// launchHere starts the agent in the current checkout, in a new tab of the
// herdr workspace that already shows this checkout (or a new workspace).
func (a *app) launchHere(task Task) error {
	ws := ""
	if a.o.repo == "" { // with --repo, the pane we run in shows another checkout
		ws = a.herdrWorkspaceHere()
	}
	if ws == "" {
		wss, err := a.h.Workspaces()
		if err != nil {
			return err
		}
		for _, w := range wss {
			if w.Worktree != nil && config.SamePath(w.Worktree.CheckoutPath, a.r.Checkout) {
				ws = w.WorkspaceID
				break
			}
		}
	}
	name := config.Slugify(a.r.Branch, 60)
	if name == "" {
		name = a.r.Name
	}
	if a.o.dryRun {
		fmt.Printf("task      %s %s\ncheckout  %s (%s)\nworkspace %s\n", config.OrDash(task.Kind), task.ID, a.r.Checkout, config.OrDash(a.r.Branch), config.OrDash(ws))
		return nil
	}
	if err := checkHeld(a.cfg.Kind()); err != nil {
		return err
	}

	vars := config.TemplateVars(a.r, a.cfg, a.r.Checkout, a.r.Branch, name)
	cfg := a.cfg
	if a.r.Checkout == a.r.Primary {
		cfg.AutoShip = "" // ship only works on a worktree branch
		// No plan there: git does not leave .hagos/ out in the main
		// checkout, and info shows no plan for it.
		cfg.PlanGate = config.PlanGateOff
	}
	agentName, start, err := a.prepareAgent(a.r.Checkout, name, task.Prompt(cfg, vars, nil)+a.attachNote(a.r.Checkout))
	if err != nil {
		return err
	}
	var pane, tab string
	if ws == "" {
		opened, err := a.h.WorkspaceCreate(a.r.Checkout, a.r.Name)
		if err != nil {
			return err
		}
		ws, pane, tab = opened.Workspace.WorkspaceID, opened.RootPane.PaneID, opened.Tab.TabID
		_ = a.h.TabRename(tab, a.cfg.Kind())
	} else {
		opened, err := a.h.TabCreate(ws, a.r.Checkout, a.cfg.Kind(), nil)
		if err != nil {
			return err
		}
		pane, tab = opened.RootPane.PaneID, opened.Tab.TabID
	}
	if err := start(pane); err != nil {
		return err
	}
	if a.o.focus {
		_ = a.h.Focus(ws, tab)
	}
	fmt.Printf("%s (agent %s) is starting on %s in %s, workspace %s\n",
		a.cfg.Kind(), agentName, describe(task, config.OrDash(a.r.Branch)), config.Tilde(a.r.Checkout), ws)
	return nil
}

var uniqueTail = regexp.MustCompile(`-[a-z]{2}[0-9]{2}$`)

// uniqueSuffix is "-" and 2 letters and 2 digits (-ab12). The shape is
// fixed so uniqueTail, agentBaseName and taskless know it from a word like -flow.
func uniqueSuffix() string {
	l := func() byte { return 'a' + byte(rand.IntN(26)) }
	d := func() byte { return '0' + byte(rand.IntN(10)) }
	return string([]byte{'-', l(), l(), d(), d()})
}

// freeBranch gives branch with a short unique string added (branch-ab12) when
// reopen is false, so two runs with the same prompt never share a name. With
// reopen it gives branch, or branch-2, branch-3 and so on when the name is
// taken: by a worktree in any known repo, by a folder under root, or (when
// reopen is false) by a local or origin branch in this repo. Two worktrees
// with one name make "hagos ship name" ask which.
func (a *app) freeBranch(branch, root string, reopen bool) string {
	hasBranch := func(b string) bool {
		for _, ref := range []string{"refs/heads/", "refs/remotes/origin/"} {
			if _, err := git.Run(a.r.Primary, "rev-parse", "--verify", "--quiet", ref+b); err == nil {
				return true
			}
		}
		return false
	}
	exists := !reopen || hasBranch(branch) // a fresh run always gets a unique string
	if reopen && exists {
		return branch // reopen the work on it
	}
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		taken = map[string]bool{}
	)
	for _, kr := range append(config.KnownRepos(a.cfg), config.KnownRepo{Path: a.r.Primary}) {
		wg.Go(func() {
			wts, _ := (&git.Repo{Primary: kr.Path}).Worktrees()
			mu.Lock()
			defer mu.Unlock()
			for _, wt := range wts {
				// Skip the primary, and worktrees whose folder is gone.
				if config.SamePath(wt.Path, kr.Path) || strings.Contains(wt.Path, "/.git/") || !config.DirExists(wt.Path) {
					continue
				}
				taken[filepath.Base(wt.Path)] = true
				if wt.Branch != "" {
					taken[config.Slugify(wt.Branch[strings.LastIndex(wt.Branch, "/")+1:], 60)] = true
				}
			}
		})
	}
	wg.Wait()
	free := func(b string) bool {
		slug := config.Slugify(b[strings.LastIndex(b, "/")+1:], 60)
		_, err := os.Stat(filepath.Join(root, slug))
		return !taken[slug] && err != nil
	}
	if !exists && free(branch) {
		return branch
	}
	// Keep branch_prefix as it is (HK_ stays HK_), and only slugify the rest.
	keep := branch[:strings.LastIndex(branch, "/")+1]
	if p := a.cfg.BranchPrefix; strings.HasPrefix(branch, p) && len(p) > len(keep) {
		keep = p
	}
	tail := keep[strings.LastIndex(keep, "/")+1:]
	// The limit only matters for a prefix so long that no -N fits.
	for i := 2; i < 100; i++ {
		// Shorten the name so the folder keeps the suffix. slugify never makes
		// a name longer, so tail + rest + suffix fits in 60.
		suffix := fmt.Sprintf("-%d", i)
		if !reopen {
			suffix = uniqueSuffix()
		}
		b := keep + config.Slugify(branch[len(keep):], max(60-len(tail)-len(suffix), 8)) + suffix
		// The task ran in this repo before and got this name: reopen it.
		if reopen && a.r.FindWorktree(b) != nil {
			return b
		}
		// An old branch with this name, here or on origin, has other work on it.
		if !hasBranch(b) && free(b) {
			return b
		}
	}
	return branch
}

// usageText is usage with the harnesses Hagos knows.
func usageText() string {
	return strings.NewReplacer(
		"{harness}", wrapFlagHelp("agent CLI to run (default: claude-code, or harness in the config): "+
			strings.Join(harness.Names(), ", ")+". Use grok for grok-build. Other herdr agent kinds start too, but without the Hagos skill (old name: -a, --agent)"),
		"{model}", wrapFlagHelp("model the harness runs, as provider/model: anthropic/opus, openai/gpt-5.2-codex, google/gemini-4-neon, xai/grok-5-beta. claude-code runs anthropic models, codex openai, antigravity google/anthropic/openai, grok-build xai, "+
			strings.Join(harness.AnyProvider(), ", ")+" any"),
	).Replace(cliUsage)
}

// wrapFlagHelp wraps the help of a flag to 80 columns, with the next lines
// under the first.
func wrapFlagHelp(s string) string {
	const indent, width = 22, 80 - 22
	var b strings.Builder
	line := 0
	for w := range strings.FieldsSeq(s) {
		switch {
		case line == 0:
		case line+1+len(w) > width:
			b.WriteString("\n")
			b.WriteString(strings.Repeat(" ", indent))
			line = 0
		default:
			b.WriteString(" ")
			line++
		}
		b.WriteString(w)
		line += len([]rune(w))
	}
	return b.String()
}

var (
	agentNameRe     = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	numericSuffixRe = regexp.MustCompile(`-(?:[0-9]{1,3}|[a-z]{2}[0-9]{2})$`)
)

// agentBaseName trims base to a valid agent name prefix, keeping a trailing
// -2 / -3 or -ab12 suffix from freeBranch so concurrent starts of the same long prompt
// do not truncate to one agent name.
func agentBaseName(base string) string {
	s := config.Slugify(base, max(len(base), 60))
	if len(s) > 28 {
		if suf := numericSuffixRe.FindString(s); suf != "" {
			base = config.Slugify(strings.TrimSuffix(s, suf), 28-len(suf)) + suf
		} else {
			base = config.Slugify(s, 28)
		}
	} else {
		base = s
	}
	if base == "" || !agentNameRe.MatchString(base) {
		base = "a-" + base
	}
	return base
}

// prepareAgent saves the prompt before opening tabs, so a failed write
// leaves no terminal to clean up. Once the pane is ready, start records
// what the agent gets and launches it in the background.
func (a *app) prepareAgent(dir, base, prompt string) (name string, start func(pane string) error, err error) {
	kind := a.cfg.Kind()
	extra, err := harness.ModelArgs(kind, a.o.model, a.o.effort)
	if err != nil {
		return "", nil, err
	}
	name, args, typed, err := a.agentStart(kind, append(slices.Clip(a.cfg.AgentArgs), extra...), dir, base, prompt)
	if err != nil {
		return "", nil, err
	}
	return name, func(pane string) error {
		a.trustAgent(kind, dir)
		if dir != a.r.Primary { // nothing archives the main checkout: no sent.jsonl there
			_ = sent.Record(dir, sent.FromStart, typed)
		}
		return a.startInBackground(name, kind, pane, args)
	}, nil
}

// startAgentKind starts a reviewer. The prompt it types goes in dir's
// sent.jsonl, as for prepareAgent.
func (a *app) startAgentKind(dir, kind string, extra []string, pane, base, prompt string) (blocked bool, name string, err error) {
	name, args, typed, err := a.agentStart(kind, extra, dir, base, prompt)
	if err != nil {
		return false, "", err
	}
	a.trustAgent(kind, dir)
	_ = sent.Record(dir, sent.FromReviewer, typed)
	blocked, err = a.h.AgentStart(name, kind, pane, args)
	return blocked, name, err
}

// agentStart picks a free agent name and builds the agent's arguments.
// typed is the prompt as the agent gets it: one line, or the short line
// that names the prompt file.
func (a *app) agentStart(kind string, extra []string, dir, base, prompt string) (name string, args []string, typed string, err error) {
	base = agentBaseName(base)
	taken := map[string]bool{}
	agents, _ := a.h.Agents()
	for _, ag := range agents {
		taken[ag.Name] = true
	}
	name = base
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	h, _ := harness.For(kind)
	args = append(h.OwnArgs(), extra...)
	if line := strings.TrimSpace(prompt); line != "" {
		// Herdr types a single line into the shell. Send multiline text
		// and tabs through the same file as a long prompt.
		if len(line) > maxTypedPrompt || strings.ContainsFunc(line, unicode.IsControl) {
			line, err = promptFile(dir, name, line)
			if err != nil {
				return "", nil, "", fmt.Errorf("could not save the prompt in .hagos: %w", err)
			}
		}
		args = append(args, h.PromptArgs(line)...)
		typed = line
	}
	return name, args, typed, nil
}

// Wait until the pane is ready before changing the harness's settings.
func (a *app) trustAgent(kind, dir string) {
	if hooks := hooksFor(kind); hooks.trust != nil && a.r != nil {
		hooks.trust(a.r.Primary, dir, true)
	}
}

// maxTypedPrompt is the longest prompt typed into the shell as it is. herdr
// types the agent command into the pane, and a shell that is not reading its
// input yet (still drawing its prompt: mise, git status) leaves it to the
// terminal, which keeps 1024 bytes of a line and drops the rest, closing
// quote and all. A longer prompt goes in a file.
const maxTypedPrompt = 600

// promptFile writes a long or multiline prompt to .hagos/prompt-<agent>-<hash>.md in
// the pane's folder (line breaks kept) and returns the short prompt to type.
// The hash keeps each prompt in its own file, so a later prompt never changes
// what an earlier one pointed at (the hagos-review mod shows the file
// where the short prompt is).
func promptFile(dir, agent, prompt string) (string, error) {
	data := []byte(prompt + "\n")
	sum := sha256.Sum256(data)
	rel := ".hagos/prompt-" + agent + "-" + hex.EncodeToString(sum[:4]) + ".md"
	if err := git.WriteIn(dir, rel, data, 0o644); err != nil {
		return "", err
	}
	if r, err := git.Find(dir); err == nil {
		_ = r.ExcludePath(dir, ".hagos/")
	}
	return "Your task is in " + rel + ". Read it and do what it says.", nil
}

// resolveBase picks what a new branch starts from. Existing branches need no
// base. Otherwise --base, then config, then a fresh fetch of origin's default
// branch (as a commit, so the new branch does not track main).
func (a *app) resolveBase(branch string) (string, error) {
	if _, err := git.Run(a.r.Primary, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		return "", nil
	}
	if a.o.branch != "" {
		fetchBranch(a.r.Primary, branch)
	}
	if _, err := git.Run(a.r.Primary, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err == nil {
		return "origin/" + branch, nil
	}
	if b := config.FirstNonEmpty(a.o.base, a.cfg.Base); b != "" {
		return b, nil
	}
	head, err := git.Run(a.r.Primary, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return "", nil // no origin: let git use HEAD
	}
	remoteBranch := strings.TrimPrefix(head, "origin/")
	fetch := exec.Command("git", "-C", a.r.Primary, "fetch", "--quiet", "origin", remoteBranch)
	fetch.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if err := fetch.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not fetch origin/%s, using the local copy\n", remoteBranch)
	}
	return git.Run(a.r.Primary, "rev-parse", head)
}

// fetchBranch brings origin's copy of a branch -b names, so a branch someone
// else pushed (a bot, a colleague, another machine) starts where origin has
// it, not as a new branch from the default one. A branch origin does not
// have is a new one, and says nothing.
func fetchBranch(dir, branch string) {
	if _, err := git.Run(dir, "remote", "get-url", "origin"); err != nil {
		return // no origin
	}
	// The whole refspec, so the branch is never read as an option, and +
	// since bots rewrite their branches.
	fetch := exec.Command("git", "-C", dir, "fetch", "--quiet", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch)
	fetch.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := fetch.CombinedOutput()
	if err != nil && !strings.Contains(string(out), "couldn't find remote ref") {
		fmt.Fprintf(os.Stderr, "warning: could not fetch %s from origin: %s\n", branch, strings.TrimSpace(string(out)))
	}
}

func describe(t Task, branch string) string {
	switch t.Kind {
	case "linear":
		return fmt.Sprintf("Linear %s (branch %s)", t.ID, branch)
	case "sentry":
		return fmt.Sprintf("Sentry %s (branch %s)", t.ID, branch)
	case "issue":
		return fmt.Sprintf("%s (branch %s)", t.ID, branch)
	case "github":
		return fmt.Sprintf("GitHub issue %s (branch %s)", t.ID, branch)
	}
	return "branch " + branch
}

// copyFile copies src to name in a worktree.
func copyFile(src, worktree, name string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	info, _ := os.Stat(src)
	return git.WriteIn(worktree, name, data, info.Mode().Perm())
}

func formatEnv(env map[string]string) string {
	var parts []string
	for _, k := range config.SortedKeys(env) {
		parts = append(parts, k+"="+env[k])
	}
	return strings.Join(parts, " ")
}
