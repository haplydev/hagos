#!/bin/sh
# Shows the PR for a branch, with its state as an emoji (✅ approved,
# ⏳ waiting for review, ❌ changes requested, 🟣 merged, 🚫 closed).
#
#   hagos-pr-status.sh
#       Tab bar entry (tab_bar_right in config.toml, runs every second).
#       Prints the focused pane's PR URL. Also starts "sidebar" in the
#       background once a minute.
#   hagos-pr-status.sh sidebar
#       Looks up workspace branches together and reports "#42" as
#       workspace tokens for the sidebar: $pr_ok, $pr_wait, $pr_changes,
#       $pr_open, $pr_merged or $pr_closed.
#   hagos-pr-status.sh refresh DIR
#       Asks GitHub again about the branch checked out at DIR.
#
# GitHub answers are cached per repo+branch as "STATE DECISION NUMBER URL",
# so the tab bar never waits on GitHub except on the first visit to a branch.
#
# make install copies this to ~/.config/herdr/hagos-pr-status.sh;
# herdr/config.toml has the Herdr settings that use it.

PATH="/opt/homebrew/bin:/usr/local/bin:$PATH"
herdr="${HERDR_BIN_PATH:-herdr}"
cache_ttl=60
cache_dir="${TMPDIR:-/tmp}/hagos-pr-status"
mkdir -p "$cache_dir"

# The sidebar runs detached, outside Herdr's tab bar timeout. Keep
# the timer in the parent since gh can catch SIGALRM itself.
bounded() {
	perl -e '
		my $seconds = shift;
		my $pid = fork() // exit 1;
		if (!$pid) { exec @ARGV; exit 1 }
		$SIG{ALRM} = sub { kill "KILL", $pid };
		alarm $seconds;
		waitpid $pid, 0;
		exit($? ? 1 : 0);
	' "$@"
}

# lookup DIR: sets branch and cache for the git checkout at DIR.
lookup() {
	root=$(git -C "$1" rev-parse --show-toplevel 2>/dev/null) || return 1
	branch=$(git -C "$1" symbolic-ref --quiet --short HEAD 2>/dev/null) || return 1
	cache="$cache_dir/$(printf '%s@%s' "$root" "$branch" | tr '/ ' '__')"
}

# The sidebar has a batch of answers, including empty ones for branches
# without PRs. Fall back for a single refresh, an older Hagos or a repo
# where gh has to choose the remote.
batch=
fetch() {
	if [ -z "$batch" ] || ! pr=$(printf '%s\n' "$batch" | jq -er --arg dir "$dir" --arg branch "$branch" '.[$dir][$branch] // empty'); then
		pr=$(cd "$root" && bounded 8 gh pr view "$branch" --json state,reviewDecision,number,url \
			-q '[.state, (if .reviewDecision == "" then "-" else .reviewDecision end), .number, .url] | map(tostring) | join(" ")' 2>/dev/null)
	fi
	printf '%s\n' "$pr" >"$cache.tmp.$$" && mv "$cache.tmp.$$" "$cache"
}

# emoji STATE DECISION
emoji() {
	case $1/$2 in
	MERGED/*) printf '🟣 ' ;;
	CLOSED/*) printf '🚫 ' ;;
	*/APPROVED) printf '✅ ' ;;
	*/REVIEW_REQUIRED) printf '⏳ ' ;;
	*/CHANGES_REQUESTED) printf '❌ ' ;;
	esac
}

# is_stale FILE: true when FILE is missing or older than cache_ttl.
is_stale() {
	[ ! -f "$1" ] || [ $(($(date +%s) - $(date -r "$1" +%s))) -ge "$cache_ttl" ]
}

sidebar() {
	tokens="pr_ok pr_wait pr_changes pr_open pr_merged pr_closed"
	workspaces=$(bounded 10 "$herdr" workspace list) || return
	batch=$(printf '%s\n' "$workspaces" | PATH="$HOME/.local/bin:$PATH" hagos --herdr-prs 2>/dev/null) || batch=
	printf '%s\n' "$workspaces" | jq -r '.result.workspaces[] | select(.worktree) | .workspace_id + " " + .worktree.checkout_path' |
		while read -r ws dir; do
			set --
			if lookup "$dir"; then
				fetch
				read -r state decision number url <"$cache"
				case $state/$decision in
				MERGED/*) token=pr_merged ;;
				CLOSED/*) token=pr_closed ;;
				OPEN/APPROVED) token=pr_ok ;;
				OPEN/REVIEW_REQUIRED) token=pr_wait ;;
				OPEN/CHANGES_REQUESTED) token=pr_changes ;;
				OPEN/*) token=pr_open ;;
				esac
				[ -n "${token:-}" ] && set -- --token "$token=$(emoji "$state" "$decision")#$number"
			fi
			for t in $tokens; do
				[ "$t" = "${token:-}" ] && [ $# -gt 0 ] || set -- "$@" --clear-token "$t"
			done
			bounded 10 "$herdr" workspace report-metadata "$ws" --source hagos-pr-status "$@" >/dev/null
			token=
		done
}

# detach ARGS: runs this script with ARGS in the background. Herdr kills the
# tab bar command's process group when it exits, so it gets its own session.
detach() {
	perl -MPOSIX -e 'POSIX::setsid(); exec @ARGV' "$0" "$@" </dev/null >/dev/null 2>&1 &
}

case ${1:-} in
sidebar)
	sidebar
	exit 0
	;;
refresh)
	lookup "$2" && fetch
	exit 0
	;;
esac

stamp="$cache_dir/.sidebar"
if is_stale "$stamp"; then
	touch "$stamp"
	detach sidebar
fi

dir="${HERDR_ACTIVE_PANE_CWD:-$PWD}"
lookup "$dir" || exit 0

# First visit to this branch: nothing to show yet, so wait for GitHub once.
if [ ! -f "$cache" ]; then
	fetch
elif is_stale "$cache"; then
	# Touch first so the next runs don't start their own refresh.
	touch "$cache"
	detach refresh "$dir"
fi

read -r state decision number url <"$cache" 2>/dev/null
case $state in
OPEN | MERGED | CLOSED) printf '%s%s\n' "$(emoji "$state" "$decision")" "$url" ;;
esac
exit 0
