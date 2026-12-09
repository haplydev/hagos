#!/bin/sh
# A pool of Docker containers for agentctl (README: Machines, Pools), on any Docker
# host the hub can reach with the docker CLI (DOCKER_HOST, a context). In
# the hub's ~/.config/agentctl/config.toml:
#
#   [pools.docker]
#   create  = "~/.config/agentctl/pools/docker.sh create"
#   destroy = "~/.config/agentctl/pools/docker.sh destroy"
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
# In a team (README: Machines, In a team): AGENTCTL_TAG=tag:agent-alice, and
# AGENTCTL_OWNER=alice when people share a Docker host: containers get the
# label agentctl-owner=alice, and destroy refuses one without it.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
OWNER="${AGENTCTL_OWNER:-}"

case "${1:-}" in
create)
	if [ -z "${TS_AUTHKEY:-}" ]; then
		TS_AUTHKEY=$("$here/tailscale-key.sh")
		export TS_AUTHKEY
	fi
	set -- --label agentctl-pool="${AGENTCTL_POOL:-docker}"
	if [ -n "$OWNER" ]; then
		set -- "$@" --label agentctl-owner="$OWNER"
	fi
	docker run -d --name "$AGENTCTL_NAME" --hostname "$AGENTCTL_NAME" "$@" \
		--cap-add NET_ADMIN --device /dev/net/tun \
		-e TS_AUTHKEY -e AGENTCTL_HUB -e AGENTCTL_JOIN_TOKEN -e AGENTCTL_NAME \
		-v "$here/container-boot.sh:/boot.sh:ro" \
		ubuntu:24.04 sh /boot.sh
	;;
destroy)
	# A container that is not there counts as done; Docker that does not
	# answer does not. stderr apart: a warning there must not end up in id.
	errfile=$(mktemp)
	if ! info=$(docker inspect --type container -f '{{.Id}} {{index .Config.Labels "agentctl-owner"}}' "$AGENTCTL_NAME" 2>"$errfile"); then
		err=$(cat "$errfile")
		rm -f "$errfile"
		case "$err" in
		*"No such"*) exit 0 ;;
		esac
		echo "$err" >&2
		exit 1
	fi
	rm -f "$errfile"
	id=${info%% *}
	if [ -n "$OWNER" ] && [ "${info#* }" != "$OWNER" ]; then
		echo "$AGENTCTL_NAME is not yours (agentctl-owner=\"${info#* }\", you are $OWNER): not removing it" >&2
		exit 1
	fi
	docker rm -f "$id"
	;;
*)
	echo "usage: $0 create|destroy (agentctl runs it, with AGENTCTL_NAME set)" >&2
	exit 2
	;;
esac
