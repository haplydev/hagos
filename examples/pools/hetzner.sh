#!/bin/sh
# A pool of Hetzner Cloud VMs for agentctl (README: Machines, Pools). In the hub's
# ~/.config/agentctl/config.toml:
#
#   [pools.hetzner]
#   create  = "~/.config/agentctl/pools/hetzner.sh create"
#   destroy = "~/.config/agentctl/pools/hetzner.sh destroy"
#   max     = 4             # what the account may run at once, not the budget
#   max_agents = 2          # per VM
#   idle    = "15m"
#   account = "personal"    # its tokens go to the VM (agentctl machine tokens personal)
#
# Needs hcloud (with a context: hcloud context create), jq, and a Tailscale
# API key in TAILSCALE_API_KEY (in ~/.zshrc or the like: the commands run in
# your login shell). Each VM gets its own single-use, ephemeral auth key,
# made here, so an agent that reads the VM's metadata finds a key that is
# used up, and Tailscale drops the node by itself when the VM is gone.
#
# Before the first VM: the Tailscale policy and the Hetzner firewall from
# examples/cloud-init.yaml (tag:agent-vm may reach the hub's port 8401, and
# nothing else on it).
#
# agentctl runs it with AGENTCTL_NAME (the VM's name), and for create also
# AGENTCTL_HUB (the hub's tailnet address and port) and AGENTCTL_JOIN_TOKEN
# (a one-use invite). destroy must also work for a VM that is not there:
# create may have failed halfway.
set -eu

# Hetzner often has no room for a type in a place: try them in turn.
TYPES="cx33 cx23 cpx32"
LOCATIONS="hel1 nbg1 fsn1"
IMAGE="ubuntu-24.04"
FIREWALL="agent-vm-no-inbound" # no inbound rules: Tailscale needs none
TAG="tag:agent-vm"

create() {
	: "${TAILSCALE_API_KEY:?put a Tailscale API key in TAILSCALE_API_KEY}"
	key=$(curl -fsS -u "$TAILSCALE_API_KEY:" -H 'Content-Type: application/json' \
		https://api.tailscale.com/api/v2/tailnet/-/keys \
		-d "{\"capabilities\":{\"devices\":{\"create\":{\"reusable\":false,\"ephemeral\":true,\"preauthorized\":true,\"tags\":[\"$TAG\"]}}},\"expirySeconds\":3600,\"description\":\"agentctl $AGENTCTL_NAME\"}" |
		jq -r .key)
	userdata=$(mktemp)
	trap 'rm -f "$userdata"' EXIT
	cat >"$userdata" <<EOF
#cloud-config
users:
  - name: dev
    shell: /bin/bash
    groups: [sudo]
    sudo: "ALL=(ALL) NOPASSWD:ALL"
package_update: true
packages: [git, gh, curl, jq, ripgrep, build-essential, unzip]
runcmd:
  - curl -fsSL https://tailscale.com/install.sh | sh
  - tailscale up --auth-key=$key --ssh --advertise-tags=$TAG --hostname=$AGENTCTL_NAME
  - loginctl enable-linger dev
  - su - dev -c 'curl -fsS http://$AGENTCTL_HUB/v1/join/install | AGENTCTL_JOIN_TOKEN=$AGENTCTL_JOIN_TOKEN sh -s -- --name $AGENTCTL_NAME'
EOF
	for location in $LOCATIONS; do
		for type in $TYPES; do
			if hcloud server create --name "$AGENTCTL_NAME" --type "$type" --location "$location" --image "$IMAGE" \
				--firewall "$FIREWALL" --label agentctl-pool="${AGENTCTL_POOL:-hetzner}" --user-data-from-file "$userdata"; then
				return 0
			fi
			echo "no $type in $location, trying the next" >&2
		done
	done
	echo "no room at Hetzner for any of: $TYPES in $LOCATIONS" >&2
	return 1
}

destroy() {
	if out=$(hcloud server delete "$AGENTCTL_NAME" 2>&1); then
		return 0
	fi
	case "$out" in
	*"not found"*) return 0 ;; # gone already, or never made
	esac
	echo "$out" >&2
	return 1
}

case "${1:-}" in
create) create ;;
destroy) destroy ;;
*)
	echo "usage: $0 create|destroy (agentctl runs it, with AGENTCTL_NAME set)" >&2
	exit 2
	;;
esac
