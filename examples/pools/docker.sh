#!/bin/sh
# A pool of Docker containers for Hagos
# (https://github.com/haplydev/hagos/blob/main/docs/machines.md), on any Docker
# host the hub can reach with the docker CLI (DOCKER_HOST, a context). In
# the hub's ~/.config/hagos/config.toml:
#
#   [pools.docker]
#   create  = "~/.config/hagos/pools/docker.sh create"
#   destroy = "~/.config/hagos/pools/docker.sh destroy"
#   max     = 3
#   max_agents = 1
#   account = "personal"
#
# container-boot.sh and tailscale-key.sh must be next to this script. Each
# container gets its own single-use Tailscale key from tailscale-key.sh (it
# says what to put in your env), as a container's env can be read by what
# runs in it. Or set TS_AUTHKEY to a reusable, ephemeral, tagged key with a
# short expiry, used for all of them.
#
# In a team (https://github.com/haplydev/hagos/blob/main/docs/machines.md#in-a-team):
# HAGOS_TAG=tag:agent-alice, and
# HAGOS_OWNER=alice when people share a Docker host: containers get the
# label hagos-owner=alice, and destroy refuses one without it.
#
# Each container gets the label hagos-pool=<pool> (HAGOS_POOL, the pool's
# name), and destroy removes only a container with that label, so it never
# removes one of yours that is not the pool's.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
OWNER="${HAGOS_OWNER:-}"
POOL="${HAGOS_POOL:-docker}"

case "${1:-}" in
create)
	if [ -z "${TS_AUTHKEY:-}" ]; then
		TS_AUTHKEY=$("$here/tailscale-key.sh")
		export TS_AUTHKEY
	fi
	set -- --label hagos-pool="$POOL"
	if [ -n "$OWNER" ]; then
		set -- "$@" --label hagos-owner="$OWNER"
	fi
	docker run -d --name "$HAGOS_NAME" --hostname "$HAGOS_NAME" "$@" \
		--cap-add NET_ADMIN --device /dev/net/tun \
		-e TS_AUTHKEY -e HAGOS_HUB -e HAGOS_JOIN_TOKEN -e HAGOS_NAME \
		-v "$here/container-boot.sh:/boot.sh:ro" \
		ubuntu:24.04 sh /boot.sh
	;;
destroy)
	# A container that is not there counts as done; Docker that does not
	# answer does not. Check its labels first, then remove it by ID, so it is
	# the container that was checked. stderr apart: a warning there must not
	# end up in info. agentctl-*: the labels of containers made before the
	# rename to Hagos.
	errfile=$(mktemp)
	trap 'rm -f "$errfile"' EXIT
	if ! info=$(docker inspect --type container \
		-f '{{.Id}}{{"\n"}}{{with index .Config.Labels "hagos-pool"}}{{.}}{{else}}{{index .Config.Labels "agentctl-pool"}}{{end}}{{"\n"}}{{with index .Config.Labels "hagos-owner"}}{{.}}{{else}}{{index .Config.Labels "agentctl-owner"}}{{end}}' \
		"$HAGOS_NAME" 2>"$errfile"); then
		err=$(cat "$errfile")
		case "$err" in
		*"No such"*) exit 0 ;;
		esac
		echo "$err" >&2
		exit 1
	fi
	id=$(printf '%s\n' "$info" | sed -n 1p)
	pool=$(printf '%s\n' "$info" | sed -n 2p)
	owner=$(printf '%s\n' "$info" | sed -n 3p)
	if [ "$pool" != "$POOL" ]; then
		echo "$HAGOS_NAME is not a container of pool $POOL (hagos-pool=\"$pool\"): not removing it" >&2
		exit 1
	fi
	if [ -n "$OWNER" ] && [ "$owner" != "$OWNER" ]; then
		echo "$HAGOS_NAME is not yours (hagos-owner=\"$owner\", you are $OWNER): not removing it" >&2
		exit 1
	fi
	if out=$(docker rm -f "$id" 2>&1); then
		exit 0
	fi
	case "$out" in
	*"No such"*) exit 0 ;; # removed in the meantime
	esac
	echo "$out" >&2
	exit 1
	;;
*)
	echo "usage: $0 create|destroy (Hagos runs it, with HAGOS_NAME set)" >&2
	exit 2
	;;
esac
