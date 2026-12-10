#!/bin/sh
# A pool of Fly Machines for Hagos
# (https://github.com/haplydev/hagos/blob/main/docs/machines.md). In the hub's
# ~/.config/hagos/config.toml:
#
#   [pools.fly]
#   create  = "FLY_APP=my-hagos-pool ~/.config/hagos/pools/fly.sh create"
#   destroy = "FLY_APP=my-hagos-pool ~/.config/hagos/pools/fly.sh destroy"
#   max     = 2
#   max_agents = 1
#   idle    = "15m"
#   account = "personal"    # its tokens go to the machine (hagos machine tokens personal)
#
# Needs flyctl (fly auth login), jq, and an app of its own for the machines
# (fly apps create my-hagos-pool), named in FLY_APP. container-boot.sh and
# tailscale-key.sh must be next to this script: each machine gets its own
# single-use Tailscale key, as in hetzner.sh.
#
# Set in your env or in the command, to change the defaults:
#   FLY_REGION=arn               where the machines run (fly platform regions)
#   FLY_VM_SIZE=performance-2x   2 CPUs and 4 GB (fly platform vm-sizes)
#   FLY_VM_MEMORY=4096           MB, when the size has too little (shared-cpu-4x
#                                has 1024; a new Fly org may get only those)
#   FLY_ROOTFS_SIZE=30           GB of disk, for the repos, tools and builds
#
# A machine costs only while it runs (performance-2x: about $0.10 an hour),
# and Hagos deletes it when it is idle. container-boot.sh installs everything
# on each start, so a new machine takes some minutes to join.
#
# In a team (https://github.com/haplydev/hagos/blob/main/docs/machines.md#in-a-team):
# HAGOS_TAG=tag:agent-alice, and an app of your own. HAGOS_OWNER=alice when
# people share an app: machines get the metadata hagos-owner=alice, and
# destroy refuses one without it.
#
# Each machine gets the metadata hagos-pool=<pool> (HAGOS_POOL, the pool's
# name), and destroy deletes only a machine with that, so it never deletes a
# machine of the app that is not the pool's.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
: "${FLY_APP:?put the Fly app for the machines in FLY_APP (fly apps create <name>)}"
OWNER="${HAGOS_OWNER:-}"
POOL="${HAGOS_POOL:-fly}"
# flyctl also reads FLY_APP; the commands below name it anyway.
export FLY_APP

create() {
	if [ -z "${TS_AUTHKEY:-}" ]; then
		TS_AUTHKEY=$("$here/tailscale-key.sh")
	fi
	set -- --metadata hagos-pool="$POOL"
	if [ -n "$OWNER" ]; then
		set -- "$@" --metadata hagos-owner="$OWNER"
	fi
	if [ -n "${FLY_VM_MEMORY:-}" ]; then
		set -- "$@" --vm-memory "$FLY_VM_MEMORY"
	fi
	# --restart no: when the watch service stops, the machine stops, and
	# Hagos deletes it. The secrets go in the machine's env: the Tailscale
	# key and the invite are single-use, and used up once it has joined.
	fly machine run --app "$FLY_APP" --name "$HAGOS_NAME" "$@" \
		--region "${FLY_REGION:-arn}" --vm-size "${FLY_VM_SIZE:-performance-2x}" \
		--rootfs-size "${FLY_ROOTFS_SIZE:-30}" --restart no --detach \
		--file-local "/boot.sh=$here/container-boot.sh" \
		-e TS_AUTHKEY="$TS_AUTHKEY" -e HAGOS_HUB="$HAGOS_HUB" \
		-e HAGOS_JOIN_TOKEN="$HAGOS_JOIN_TOKEN" -e HAGOS_NAME="$HAGOS_NAME" \
		ubuntu:24.04 sh /boot.sh
}

destroy() {
	# fly machine destroy takes IDs, not names, and a name is no proof:
	# check the machine's metadata first, then delete it by its ID. A machine
	# that is not there counts as done; Fly that does not answer does not.
	# stderr apart: a warning there must not end up in the JSON.
	errfile=$(mktemp)
	trap 'rm -f "$errfile"' EXIT
	if ! list=$(fly machine list --app "$FLY_APP" --json 2>"$errfile"); then
		cat "$errfile" >&2
		return 1
	fi
	# One line per machine of that name: "ok <id>", or "not <id> <why>".
	# Values from the metadata are JSON-quoted, so they stay on their line.
	found=$(printf '%s' "$list" | jq -r --arg n "$HAGOS_NAME" --arg pool "$POOL" --arg owner "$OWNER" '
		.[] | select(.name == $n) | (.config.metadata // {}) as $m |
		if ($m["hagos-pool"] // "") != $pool then
			"not \(.id) is not a machine of pool \($pool) (hagos-pool=\($m["hagos-pool"] // "" | @json))"
		elif $owner != "" and ($m["hagos-owner"] // "") != $owner then
			"not \(.id) is not yours (hagos-owner=\($m["hagos-owner"] // "" | @json), you are \($owner))"
		else "ok \(.id)" end')
	if [ -z "$found" ]; then
		return 0 # gone already, or never made
	fi
	# Check them all before deleting any.
	ids=""
	while read -r what id why; do
		if [ "$what" != ok ]; then
			# printf, not echo: some sh's echo turns \n into a newline.
			printf '%s (%s) %s: not deleting it\n' "$HAGOS_NAME" "$id" "$why" >&2
			return 1
		fi
		ids="$ids $id"
	done <<EOF
$found
EOF
	for id in $ids; do
		if out=$(fly machine destroy --app "$FLY_APP" --force "$id" 2>&1); then
			continue
		fi
		case "$out" in
		*"not found"* | *"not_found"*) continue ;; # deleted in the meantime
		esac
		echo "$out" >&2
		return 1
	done
}

case "${1:-}" in
create) create ;;
destroy) destroy ;;
*)
	echo "usage: $0 create|destroy (Hagos runs it, with HAGOS_NAME set)" >&2
	exit 2
	;;
esac
