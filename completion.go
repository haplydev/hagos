package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// completion prints the shell completion script: agentctl completion zsh.
func completion(args []string) error {
	if len(args) != 1 || args[0] != "zsh" {
		return errors.New("usage: agentctl completion zsh")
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
	case "names":
		for _, line := range a.completeNames() {
			fmt.Println(line)
		}
	case "repos":
		for _, kr := range knownRepos(a.cfg) {
			fmt.Printf("%s:%s\n", kr.Name, tilde(kr.Path))
		}
	}
	return nil
}

// completeNames lists worktrees that go/dev/review/board/destroy take, with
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
		name := strings.SplitN(key, "\x00", 2)[0]
		if count[name] > 1 {
			name = e.repo + "/" + name
		}
		desc := e.repo + " · " + e.status
		if e.desc != "" {
			desc += " · " + truncate(e.desc, 60)
		}
		lines = append(lines, name+":"+strings.ReplaceAll(desc, ":", `\:`))
	}
	sort.Strings(lines)
	return lines
}

const zshCompletion = `#compdef agentctl
# zsh completion for agentctl. Install: agentctl completion zsh > <dir in $fpath>/_agentctl

_agentctl_names() {
  local -a names
  names=(${(f)"$(agentctl __complete names 2>/dev/null)"})
  _describe -t worktrees 'worktree' names
}

_agentctl_repos() {
  local -a repos
  repos=(${(f)"$(agentctl __complete repos 2>/dev/null)"})
  _describe -t repos 'repo' repos
}

_agentctl() {
  # Tab opens a menu right away: arrow keys pick, Enter takes the choice.
  zstyle ':completion:*:*:agentctl:*:*' menu yes select
  local curcontext="$curcontext" state line
  typeset -A opt_args
  local -a commands
  commands=(
    'list:running agents and worktrees'
    'go:focus a worktree in Herdr'
    'next:focus the next agent that needs you'
    'ship:push and open a draft PR'
    'gc:remove finished worktrees'
    'share:open the app to your tailnet'
    'unshare:stop sharing on the tailnet'
    'phone:the phone app on your tailnet'
    'dev:start the dev server and open the app'
    'review:review the branch with a second agent'
    'board:explain the change on Whiteboard'
    'destroy:stop the agent and remove the worktree'
    'config:show, edit or set up the config'
    'watch:notifications and local names'
    'doctor:check the setup'
    'completion:print the shell completion script'
    'help:show help'
  )
  local -a common
  common=(
    '(-r --repo)'{-r,--repo}'[repo to use]:repo:_agentctl_repos'
    '(-a --agent)'{-a,--agent}'[agent kind]:kind:(claude codex pi agy opencode cursor)'
    '(-f --focus)'{-f,--focus}'[focus the tab in Herdr]'
    '(-n --dry-run)'{-n,--dry-run}'[show what would happen]'
    '--session[herdr session]:session:'
    '(-h --help)'{-h,--help}'[show help]'
  )

  _arguments -C $common \
    '--here[use the current checkout and branch]' \
    '(-b --branch)'{-b,--branch}'[branch for the new worktree]:branch:' \
    '--base[base for a new branch]:ref:' \
    '--linear[the issue ID is Linear]' \
    '--sentry[the issue ID is Sentry]' \
    '--no-setup[skip setup commands]' \
    '1: :->command' \
    '*:: :->args' && return

  case $state in
    command)
      _describe -t commands 'command' commands
      ;;
    args)
      case $words[1] in
        go|open)
          _arguments $common '1:worktree:_agentctl_names' ;;
        dev)
          _arguments $common '--no-open[do not open the browser]' '1:worktree:_agentctl_names' ;;
        review)
          _arguments $common \
            '--fix[wait, then send the findings to the author]' \
            '--send[send an existing review to the author]' \
            '--show[print the review]' \
            '1:worktree:_agentctl_names' ;;
        board|share|unshare)
          _arguments $common '1:worktree:_agentctl_names' ;;
        ship)
          _arguments $common '--ready[open as ready for review, not a draft]' '1:worktree:_agentctl_names' ;;
        gc)
          _arguments $common '--all[all repos, not just this one]' '(-y --yes)'{-y,--yes}'[remove without asking]' ;;
        destroy|rm|remove)
          _arguments $common \
            '--force[also with uncommitted or unpushed work]' \
            '--keep-branch[keep the git branch]' \
            '1:worktree:_agentctl_names' ;;
        list|ls)
          _arguments $common '(-o --output)'{-o,--output}'[output format]:format:((wide\:"all columns"))' ;;
        config)
          _arguments $common \
            '--local[write <repo>/.agentctl.toml]' \
            '(-y --yes)'{-y,--yes}'[write without asking]' \
            '1:action:((edit\:"open the home config" init\:"let Claude draft the config"))' ;;
        watch)
          _arguments '--install[run at login]' '--uninstall[stop and remove]' '--trust[trust the https CA in your keychain]' '--untrust[remove the https CA from your keychain]' ;;
        completion)
          _arguments '1:shell:(zsh)' ;;
        phone)
          _arguments '1:action:((off\:"take the phone app off the tailnet"))' ;;
      esac
      ;;
  esac
}

_agentctl "$@"
`
