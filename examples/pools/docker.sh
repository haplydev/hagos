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
# Needs TS_AUTHKEY: a reusable, ephemeral, tagged Tailscale auth key with a
# short expiry (a container's env can be read by what runs in it), or make
# one per container as hetzner.sh does. container-boot.sh must be next to
# this script.
set -eu
here=$(cd "$(dirname "$0")" && pwd)

case "${1:-}" in
create)
	: "${TS_AUTHKEY:?put a Tailscale auth key in TS_AUTHKEY}"
	docker run -d --name "$AGENTCTL_NAME" --hostname "$AGENTCTL_NAME" \
		--label agentctl-pool="${AGENTCTL_POOL:-docker}" \
		--cap-add NET_ADMIN --device /dev/net/tun \
		-e TS_AUTHKEY -e AGENTCTL_HUB -e AGENTCTL_JOIN_TOKEN -e AGENTCTL_NAME \
		-v "$here/container-boot.sh:/boot.sh:ro" \
		ubuntu:24.04 sh /boot.sh
	;;
destroy)
	# rm -f of a container that is not there fails: that counts as done.
	if ! docker inspect "$AGENTCTL_NAME" >/dev/null 2>&1; then
		exit 0
	fi
	docker rm -f "$AGENTCTL_NAME"
	;;
*)
	echo "usage: $0 create|destroy (agentctl runs it, with AGENTCTL_NAME set)" >&2
	exit 2
	;;
esac
