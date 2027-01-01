package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/workstream"
)

// completion prints the shell completion script: hagos completion zsh.
func completion(args []string) error {
	if len(args) != 1 || args[0] != "zsh" {
		return errors.New("usage: hagos completion zsh")
	}
	fmt.Print(zshCompletion)
	return nil
}

// complete is the hidden helper the completion script calls. It prints one
// "value:description" per line. It must be fast and never fail loudly.
func (a *app) complete(args []string) error {
	if len(args) != 1 {
		return nil
	}
	switch args[0] {
	case "harnesses":
		for _, name := range harness.Names() {
			fmt.Println(name)
		}
	case "names":
		for _, line := range a.completeNames() {
			fmt.Println(line)
		}
	case "repos":
		for _, kr := range config.WorkRepos(a.cfg) {
			fmt.Printf("%s:%s\n", kr.Name, config.Tilde(kr.Path))
		}
	case "workstreams", "all-workstreams":
		db, err := workstream.DB()
		if err != nil {
			return nil // completion shows no errors
		}
		all, _ := workstream.List(db, args[0] == "all-workstreams")
		for _, w := range all {
			fmt.Printf("%s:%s\n", w.Name, strings.ReplaceAll(termSafe(config.Truncate(oneLine(w.Goal), 60)), ":", `\:`))
		}
	case "machines":
		groups := map[string]bool{}
		for _, m := range fleet.Machines(a.cfg) {
			desc := m.Target
			switch {
			case m.Local:
				desc = "this machine"
			case m.Tunnel:
				desc = "tunnel"
			}
			fmt.Printf("%s:%s\n", m.Name, strings.ReplaceAll(desc, ":", `\:`))
			if g := m.Cfg.Group; g != "" && !groups[g] {
				groups[g] = true
				fmt.Printf("%s:group\n", g)
			}
		}
		fmt.Println("any:the least busy machine")
		fmt.Println("local:this machine")
	case "models", "efforts":
		// For the harness of -H, or the configured one.
		var list []string
		if args[0] == "efforts" {
			list, _ = harness.EffortsFor(a.cfg.Kind())
		} else {
			c, _ := harness.ChoicesFor(a.cfg.Kind())
			list = c.Models
		}
		for _, v := range list {
			fmt.Println(v)
		}
	}
	return nil
}

// completeNames lists worktrees that go/dev/review/prompt/destroy take, with
// repo, status and what goes on there as the description.
func (a *app) completeNames() []string {
	type entry struct{ repo, status, desc string }
	found := map[string]entry{}
	wss, _ := a.h.Workspaces()
	agents, _ := a.h.Agents()
	for _, w := range wss {
		if w.Worktree == nil || !w.Worktree.IsLinked {
			continue
		}
		path := w.Worktree.CheckoutPath
		e := entry{repo: filepath.Base(w.Worktree.RepoRoot), status: "no agent"}
		for _, ag := range agents {
			if ag.WorkspaceID == w.WorkspaceID {
				e.status, e.desc = ag.AgentStatus, describeWork(ag.Kind, ag.Title, path)
				break
			}
		}
		if e.desc == "" {
			e.desc = describeWork("", "", path)
		}
		found[filepath.Base(path)+"\x00"+e.repo] = e
	}
	// Closed worktrees of the repo we are in.
	if a.r != nil {
		wts, _ := a.r.Worktrees()
		for _, wt := range wts {
			key := filepath.Base(wt.Path) + "\x00" + a.r.Name
			if _, ok := found[key]; ok || wt.Path == a.r.Primary || strings.Contains(wt.Path, "/.git/") {
				continue
			}
			found[key] = entry{repo: a.r.Name, status: "stopped", desc: describeWork("", "", wt.Path)}
		}
	}
	// Names that exist in more than one repo complete as repo/name.
	count := map[string]int{}
	for name := range found {
		count[strings.SplitN(name, "\x00", 2)[0]]++
	}
	var lines []string
	for key, e := range found {
		name, _, _ := strings.Cut(key, "\x00")
		if count[name] > 1 {
			name = e.repo + "/" + name
		}
		desc := e.repo + " · " + e.status
		if e.desc != "" {
			desc += " · " + config.Truncate(e.desc, 60)
		}
		lines = append(lines, name+":"+strings.ReplaceAll(desc, ":", `\:`))
	}
	// What other machines had when last asked: no waiting for them here.
	if !fleet.IsNode() {
		for _, m := range fleet.RemoteMachines(a.cfg) {
			for _, r := range fleet.CachedRows(m.Name) {
				desc := r.Repo + " · " + r.Status + " on " + m.Name
				if r.Description != "" && r.Description != "-" {
					desc += " · " + config.Truncate(r.Description, 60)
				}
				lines = append(lines, r.Name+"@"+m.Name+":"+strings.ReplaceAll(desc, ":", `\:`))
			}
		}
	}
	sort.Strings(lines)
	return lines
}

const zshCompletion = `#compdef hagos
# zsh completion for hagos. Install: hagos completion zsh > <dir in $fpath>/_hagos

_hag_names() {
  local -a names
  names=(${(f)"$(hagos __complete names 2>/dev/null)"})
  _describe -t worktrees 'worktree' names
}

_hag_machines() {
  local -a machines
  machines=(${(f)"$(hagos __complete machines 2>/dev/null)"})
  _describe -t machines 'machine' machines
}

# Models and efforts depend on the harness: -H if given, else the config's.
_hag_choices() {
  local -a kind list
  local k=${opt_args[-H]:-${opt_args[--harness]:-${opt_args[-a]:-${opt_args[--agent]}}}}
  [[ -n $k ]] && kind=(--harness $k)
  list=(${(f)"$(hagos $kind __complete $1 2>/dev/null)"})
  _describe -t $1 $1 list
}

_hag_harnesses() {
  local -a harnesses
  harnesses=(${(f)"$(hagos __complete harnesses 2>/dev/null)"})
  _describe -t harnesses 'harness' harnesses
}

_hag_repos() {
  local -a repos
  repos=(${(f)"$(hagos __complete repos 2>/dev/null)"})
  _describe -t repos 'repo' repos
}

_hag_workstreams() {
  local -a workstreams
  workstreams=(${(f)"$(hagos __complete workstreams 2>/dev/null)"})
  _describe -t workstreams 'workstream' workstreams
}
_hag_all_workstreams() {
  local -a workstreams
  workstreams=(${(f)"$(hagos __complete all-workstreams 2>/dev/null)"})
  _describe -t workstreams 'workstream' workstreams
}

_hagos() {
  # Tab opens a menu right away: arrow keys pick, Enter takes the choice.
  zstyle ':completion:*:*:hagos:*:*' menu yes select
  local curcontext="$curcontext" state line
  typeset -A opt_args
  local -a commands
  commands=(
    'list:running agents and worktrees'
    'repos:the repos Hagos finds'
    'go:focus a worktree in Herdr'
    'show:draw pictures in the terminal'
    'next:focus the next agent that needs you'
    'ship:push and open a PR'
    'gc:remove finished worktrees'
    'usage:tokens, cost and plan limits of the agents'
    'share:open the app to your tailnet'
    'unshare:stop sharing on the tailnet'
    'phone:the phone app on your tailnet'
    'dev:start the dev server and open the app'
    'review:review the branch with a second agent'
    'feedback:hand new PR comments to the agent'
    'comments:send your comments in the diff tab to the agent'
    'upload:put screenshots or videos on GitHub for a PR'
    'loop:prompts that run on a timer'
    'queue:work that waits for room'
    'draft:write down an idea for later'
    'drafts:the ideas you wrote down'
    'todo:the steps only you can do'
    'digest:the morning summary of what changed (the digest plugin)'
    'ask:answer a question about your code (the ask plugin)'
    'events:what happened to the work'
    'stats:merged PRs and how many needed a fix later'
    'wait:wait for agents with a label (children)'
    'fanout:the same change in other repos'
    'variants:the same task a few ways, pick one side by side'
    'workstream:one goal in more repos, with a lead agent'
    'hooks:the token for the deploy hook'
    'plugin:plugins (Slack, ntfy, Whiteboard, digest, ask)'
    'connect:mentions of the GitHub App @hagos-bot (--show, off)'
    'notify:show a notification, from JSON on stdin (for plugins)'
    'prompt:send a prompt to the agent in a worktree'
    'info:a worktree and its agent'
    'destroy:stop the agent and remove the worktree'
    'archive:what removed worktrees did'
    'transcripts:every agent session log, kept for good'
    'config:show, edit or set up the config'
    'machine:your other machines'
    'watch:notifications and local names'
    'setup:skill, Herdr scripts, Claude Code mods; restart services'
    'doctor:check the setup'
    'logs:the log of the watch service, usage proxy or destroys'
    'completion:print the shell completion script'
    'version:print the hagos version'
    'help:show help'
  )
  local -a common
  common=(
    '(-r --repo)'{-r,--repo}'[repo to use]:repo:_hag_repos'
    '(-H --harness -a --agent)'{-H,--harness,-a,--agent}'[agent CLI to run]:harness:_hag_harnesses'
    '(-m --model)'{-m,--model}'[model the harness runs, as provider/model]:model:{_hag_choices models}'
    '(-e --effort)'{-e,--effort}'[how hard the agent thinks]:effort:{_hag_choices efforts}'
    '(-f --focus)'{-f,--focus}'[focus the tab in Herdr]'
    '(-n --dry-run)'{-n,--dry-run}'[show what would happen]'
    '--session[herdr session]:session:'
    '--on[run on another machine]:machine:_hag_machines'
    '(-h --help)'{-h,--help}'[show help]'
  )

  _arguments -C $common \
    '--here[use the current checkout and branch]' \
    '(-b --branch)'{-b,--branch}'[branch for the new worktree]:branch:' \
    '--base[base for a new branch]:ref:' \
    '--linear[the issue ID is Linear]' \
    '--sentry[the issue ID is Sentry]' \
    '--github[the issue is a GitHub issue]' \
    '--no-setup[skip setup commands]' \
    '(--no-ship)--ship[the agent ships when done]' \
    '*--attach[a file to give the agent with the task]:file:_files' \
    '--follow-up[go on from finished work]:PR number, link or name from hagos archive:' \
    '(--ship)--no-ship[turn off auto_ship]' \
    '--draft[ship as a draft]' \
    '--now[start even when full, not in the queue]' \
    '--detach[start it from the queue, without waiting]' \
    '(--work)--ask[answer it as a question, without a worktree]' \
    '(--ask)--work[start work, also for a question or one word]' \
    '*-c[a config option for this worktree]:key=value:' \
    '*--label[a mark of your own on the work]:key=value:' \
    '*--start-after[the lead of a workstream: wait in the queue for another piece]:piece=merged, piece=released or piece=deployed:' \
    '*--merge-after[the lead of a workstream: merge its PR only after another piece]:piece=merged, piece=released or piece=deployed:' \
    '1::->command' \
    '*:: :->args' && return

  case $state in
    command)
      _describe -t commands 'command' commands
      ;;
    args)
      case $words[1] in
        go|open)
          _arguments $common '1:worktree:_hag_names' ;;
        show)
          _arguments $common '--blocks[draw with colored blocks]' '*:picture:_files' ;;
        dev)
          _arguments $common '--no-open[do not open the browser]' '1:worktree:_hag_names' ;;
        review)
          _arguments $common \
            '--fix[wait, then send the findings to the author]' \
            '--send[send an existing review to the author]' \
            '--show[print the review]' \
            '(-o --output)'{-o,--output}'[output format, with --show]:format:((json\:"for scripts"))' \
            '1:worktree:_hag_names' ;;
        feedback)
          _arguments $common '--show[only print the comments]' '--all[also the ones it had]' '1:worktree:_hag_names' ;;
        comments)
          _arguments $common '--show[only print the comments]' '1:worktree:_hag_names' ;;
        upload)
          _arguments $common '*:file:_files' ;;
        loop|loops)
          _arguments $common '--all[every result]' '(-o --output)'{-o,--output}'[output format, with list, show and suggest]:format:((json\:"for scripts"))' '1:action:(list add remove show run pause resume suggest)' '2:loop:' ;;
        digest)
          _arguments $common '--dry-run[only print it]' '(-o --output)'{-o,--output}'[output format, with list and show]:format:((json\:"for scripts"))' '1:action:(show list send open)' '2:digest:' ;;
        ask)
          _arguments $common '(-o --output)'{-o,--output}'[output format]:format:((json\:"for scripts"))' '*:question:' ;;
        archive)
          _arguments $common '--all[every repo]' '--transcripts[(search) what you and the agents wrote in every session]' '(-o --output)'{-o,--output}'[output format]:format:((json\:"for scripts"))' '1:action:(list show search)' '*:name or words:' ;;
        transcripts)
          _arguments $common '(-o --output)'{-o,--output}'[output format]:format:((json\:"for scripts"))' '1:action:(list sync path)' ;;
        events)
          _arguments $common '--since[only what came after]:cursor, time or how long ago:' '*--label[only work with this label]:key=value:' '(-o --output)'{-o,--output}'[output format]:format:((json\:"for scripts"))' ;;
        stats)
          _arguments $common '--since[the PRs merged since]:time or how long ago:' '(-o --output)'{-o,--output}'[output format]:format:((json\:"for scripts"))' ;;
        wait)
          _arguments $common '*--label[the work to wait for]:key=value:' '--timeout[give up after]:duration (8m, 2h):' '(-o --output)'{-o,--output}'[output format]:format:((json\:"for scripts"))' ;;
        fanout)
          _arguments $common '--repos[the repos to make the change in]:repos (a,b):' '1:worktree:_hag_names' ;;
        variants)
          _arguments $common '1:action or how many:(list open pick 2 3 4 5)' '*:argument:' ;;
        workstream|ws)
          _arguments $common '--repos[the repos it may work in]:repos (a,b):' '--like[take the repos of another workstream]:workstream:_hag_all_workstreams' '--from[make work that runs already the first piece]:worktree:_hag_names' '--go[start work without asking you first]' '--workstream[which one]:workstream:_hag_workstreams' '--force[(go) without a plan, (end) with work still open]' '--now[(after) let its PR merge without the pieces it waits for, (new) start it when full too]' '--pieces[(dev) only these pieces]:pieces (a,b):' '--stop[(dev) put all pieces back]' '--all[(list) also the ones that ended]' '*-c[a config option for the lead, or autonomy for the work]:key=value:' '(-o --output)'{-o,--output}'[output format, with list and show]:format:((json\:"for scripts"))' '1:action or goal:(list show go add rm adopt after dev pause resume end forget)' '2:argument:->wsarg' '*:argument:_hag_repos'
          if [[ $state == wsarg ]]; then
            case $words[2] in
              add|rm|remove) _hag_repos ;;
              adopt|after) _hag_names ;;
              show|go|dev|pause|resume|end) _hag_workstreams ;;
              forget) _hag_all_workstreams ;;
            esac
          fi ;;
        plugin|plugins)
          _arguments $common '1:plugin:' '*:argument:' ;;
        queue)
          _arguments $common '--all[(rm) the whole queue]' '(-o --output)'{-o,--output}'[output format, with list]:format:((json\:"for scripts"))' '1:action:(list start rm)' '*:number:' ;;
        draft)
          _arguments $common '*:idea:' ;;
        drafts)
          _arguments $common '--all[(rm) every draft]' '(-o --output)'{-o,--output}'[output format, with list]:format:((json\:"for scripts"))' '1:action:(list show start rm)' '*:number:' ;;
        todo)
          _arguments $common '--all[(list) also the ones you ticked off]' '(--after-merge)--before-merge[(add) hold the merge of the PR until it is done]' '(--before-merge)--after-merge[(add) it can wait until after the merge]' '(-o --output)'{-o,--output}'[output format, with list]:format:((json\:"for scripts"))' '1:action:(list add done reopen)' '*:step:' ;;
        share)
          _arguments $common '--stop-idle[stop it when nobody has the app open]' '1:worktree:_hag_names' ;;
        unshare)
          _arguments $common '1:worktree:_hag_names' ;;
        info)
          _arguments $common '(-o --output)'{-o,--output}'[output format]:format:((json\:"for scripts"))' '1:worktree:_hag_names' ;;
        prompt)
          _arguments $common '--wait[wait until the agent is done and print its reply]' '1:worktree:_hag_names' '*:text:' ;;
        ship)
          _arguments $common '--draft[open as a draft]' '--force[replace a PR text edited on GitHub with .hagos/pr.md]' '1:worktree:_hag_names' ;;
        usage)
          _arguments $common '--install[set it up for the installed agents]' '--uninstall[turn off plan-limit tracking]' '(-o --output)'{-o,--output}'[output format]:format:((wide\:"each of 30 days" json\:"for scripts"))' ;;
        gc)
          _arguments $common '--all[all repos, not just this one]' '(-y --yes)'{-y,--yes}'[remove without asking]' ;;
        destroy|rm|remove)
          _arguments $common \
            '--force[also with uncommitted or unpushed work]' \
            '--keep-branch[keep the git branch]' \
            '1:worktree:_hag_names' ;;
        list|ls)
          _arguments $common '--all[worktrees of all repos]' '--fleet[(json) the other machines too]' '*--label[only work with this label]:key=value:' '(-o --output)'{-o,--output}'[output format]:format:((wide\:"all columns" json\:"for scripts"))' ;;
        machine|machines)
          _arguments '1:action:((list\:"the machines" add\:"set a machine up" invite\:"let machines join by themselves" sync\:"push Hagos, config and tokens" remove\:"take a machine out" tokens\:"tokens for an account" test\:"make, check and delete a pool machine"))' '*:machine:_hag_machines' ;;
        doctor)
          _arguments $common '--all[every machine]' ;;
        config)
          _arguments $common \
            '--local[write <repo>/hagos.toml]' \
            '(-y --yes)'{-y,--yes}'[write without asking]' \
            '1:action:((edit\:"open the home config" init\:"let Claude draft the config"))' ;;
        watch)
          _arguments '--install[run at login]' '--uninstall[stop and remove]' '--trust[trust the https CA in your keychain]' '--untrust[remove the https CA from your keychain]' ;;
        completion)
          _arguments '1:shell:(zsh)' ;;
        phone)
          if [[ $words[2] == apns && CURRENT -gt 2 ]]; then
            local -a apns
            apns=('--env[APNs environment]:environment:(production sandbox)')
            # Go stops parsing flags at the first positional argument after apns or off.
            if [[ $words[3] == off && CURRENT -gt 3 ]]; then
              compset -n 3
            else
              compset -n 2
              apns+=('--key-id[Apple key ID]:key ID:' '--team-id[Apple team ID]:team ID:' '--bundle-id[iOS app identifier]:bundle ID:')
              if (( CURRENT == 2 )); then
                apns+=('1:action:((off\:"stop native notifications for this environment"))')
              else
                apns+=('1:signing key:_files -g "*.p8"')
              fi
            fi
            _arguments -S -A '-*' $apns
          elif [[ $words[2] == voice && CURRENT -gt 2 ]]; then
            _arguments '2:action:((key\:"save the OpenAI key for calls" off\:"remove the key, so nobody can call"))'
          else
            _arguments '1:action:((off\:"take the phone app off the tailnet" apns\:"configure native iOS notifications" voice\:"talk with Hagos in a call"))'
          fi ;;
        logs)
          _arguments '--on[run on another machine]:machine:_hag_machines' '(-f --follow)'{-f,--follow}'[print new lines as they come]' '--all[the whole log]' '1:log:((watch\:"the watch service (the default)" usage\:"the usage proxy" destroy\:"destroys run in the background"))' ;;
        hooks)
          _arguments '--new[make a new token; the old one stops working]' '1:action:((token\:"print the token a deploy tool sends"))' ;;
      esac
      ;;
  esac
}

_hagos "$@"
`
