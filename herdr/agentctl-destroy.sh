#!/bin/sh
# Destroys the focused pane's worktree with agentctl destroy, after you say
# yes. Herdr runs it in a popup (keys.command in config.toml), so you see
# what will happen first, and why when destroy refuses.
#
# make install copies this to ~/.config/herdr/agentctl-destroy.sh.

PATH="$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"

close() {
	printf '\nPress enter to close '
	read -r _
	exit "$1"
}

cd "${HERDR_ACTIVE_PANE_CWD:-$PWD}" 2>/dev/null || { echo "No folder for the focused pane."; close 1; }
if [ "$(git rev-parse --path-format=absolute --git-dir 2>/dev/null)" = "$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null)" ]; then
	echo "The focused pane is not in an agentctl worktree: $PWD"
	close 1
fi
# Named, so destroy never opens its picker, and both calls act on the same
# worktree. We are still inside it, so destroy waits 8 seconds as usual.
worktree=$(git rev-parse --show-toplevel) || close 1

# --dry-run says what destroy would do, or why it refuses.
agentctl destroy "$worktree" --dry-run || close 1
printf '\nDestroy it? [y/N] '
read -r answer
case $answer in
y | Y | yes) agentctl destroy "$worktree" || close 1 ;;
*) exit 0 ;;
esac
close 0
