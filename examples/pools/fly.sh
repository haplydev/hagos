#!/bin/sh
# A pool of Fly Machines for agentctl (README: Machines, Pools). In the hub's
# ~/.config/agentctl/config.toml:
#
#   [pools.fly]
#   create  = "~/.config/agentctl/pools/fly.sh create"
#   destroy = "~/.config/agentctl/pools/fly.sh destroy"
#   max     = 4
#   max_agents = 1
#   account = "personal"
#
# Needs flyctl (fly auth login), jq, an app for the machines in FLY_APP
# (fly apps create), and a Tailscale key as in docker.sh. container-boot.sh
# and tailscale-key.sh must be next to this script.
#
# In a team (README: Machines, In a team): AGENTCTL_TAG=tag:agent-alice, and
# an app of your own in FLY_APP. destroy deletes any machine of that name in
# the app, so do not share it.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
: "${FLY_APP:?put the Fly app for the machines in FLY_APP}"

case "${1:-}" in
create)
	if [ -z "${TS_AUTHKEY:-}" ]; then
		TS_AUTHKEY=$("$here/tailscale-key.sh")
	fi
	fly machine run --app "$FLY_APP" --name "$AGENTCTL_NAME" \
		--region "${FLY_REGION:-arn}" --vm-size "${FLY_VM_SIZE:-performance-2x}" --restart no --detach \
		--file-local "/boot.sh=$here/container-boot.sh" \
		-e TS_AUTHKEY="$TS_AUTHKEY" -e AGENTCTL_HUB="$AGENTCTL_HUB" \
		-e AGENTCTL_JOIN_TOKEN="$AGENTCTL_JOIN_TOKEN" -e AGENTCTL_NAME="$AGENTCTL_NAME" \
		ubuntu:24.04 sh /boot.sh
	;;
destroy)
	# fly machine destroy takes IDs, not names.
	id=$(fly machine list --app "$FLY_APP" --json | jq -r --arg n "$AGENTCTL_NAME" '.[] | select(.name == $n) | .id')
	if [ -z "$id" ]; then
		exit 0 # gone already, or never made
	fi
	fly machine destroy --app "$FLY_APP" --force $id
	;;
*)
	echo "usage: $0 create|destroy (agentctl runs it, with AGENTCTL_NAME set)" >&2
	exit 2
	;;
esac
