#!/bin/sh
# A pool of Hetzner Cloud VMs for Hagos
# (https://github.com/haplydev/hagos/blob/main/docs/machines.md). In the hub's
# ~/.config/hagos/config.toml:
#
#   [pools.hetzner]
#   create  = "~/.config/hagos/pools/hetzner.sh create"
#   destroy = "~/.config/hagos/pools/hetzner.sh destroy"
#   max     = 4             # what the account may run at once, not the budget
#   max_agents = 2          # per VM
#   idle    = "15m"
#   account = "personal"    # its tokens go to the VM (hagos machine tokens personal)
#
# Needs hcloud (with a context: hcloud context create), jq, and
# tailscale-key.sh next to this script, which makes each VM its own
# single-use, ephemeral auth key: it says which Tailscale key or OAuth client
# to put in your env (in ~/.zshrc or the like: the commands run in your
# login shell).
#
# Before the first VM: the Tailscale policy and the Hetzner firewall from
# examples/cloud-init.yaml (tag:agent-vm may reach the hub's port 8401, and
# nothing else on it).
#
# In a team, each person has their own hub and pools
# (https://github.com/haplydev/hagos/blob/main/docs/machines.md#in-a-team).
# Set in your env:
#   HAGOS_TAG=tag:agent-alice  your own tag, so others cannot reach your VMs
#   HAGOS_OWNER=alice          when people share a Hetzner project: the VMs
#                                 get the label hagos-owner=alice, and
#                                 destroy refuses a VM without your label
# A Hetzner project per person needs no HAGOS_OWNER: its hcloud token sees
# only your VMs, and the bill is yours.
#
# Hagos runs it with HAGOS_NAME (the VM's name), and for create also
# HAGOS_HUB (the hub's tailnet address and port) and HAGOS_JOIN_TOKEN
# (a one-use invite), and HAGOS_POOL (the pool's name). destroy must also
# work for a VM that is not there: create may have failed halfway.
#
# Each VM gets the label hagos-pool=<pool>, and destroy deletes only a VM
# with that label, so it never deletes a server of yours that is not the
# pool's, also when they are in the same Hetzner project.
set -eu
here=$(cd "$(dirname "$0")" && pwd)

# Hetzner often has no room for a type in a place: try them in turn.
TYPES="cx33 cx23 cpx32"
LOCATIONS="hel1 nbg1 fsn1"
IMAGE="ubuntu-24.04"
FIREWALL="agent-vm-no-inbound" # no inbound rules: Tailscale needs none
TAG="${HAGOS_TAG:-tag:agent-vm}"
OWNER="${HAGOS_OWNER:-}"
POOL="${HAGOS_POOL:-hetzner}"

# A Hetzner label value: up to 63 letters, digits, - _ and ., starting and
# ending with a letter or digit.
case "$OWNER" in
*[!A-Za-z0-9._-]* | [._-]* | *[._-])
	echo "HAGOS_OWNER must be letters, digits, - _ and . (like alice), not \"$OWNER\"" >&2
	exit 2
	;;
esac
if [ ${#OWNER} -gt 63 ]; then
	echo "HAGOS_OWNER is longer than 63 characters" >&2
	exit 2
fi

create() {
	key=$("$here/tailscale-key.sh")
	set -- --label hagos-pool="$POOL"
	if [ -n "$OWNER" ]; then
		set -- "$@" --label hagos-owner="$OWNER"
	fi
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
packages: [git, curl, jq, ripgrep, build-essential, unzip]
runcmd:
  # gh from GitHub's own apt repo: Ubuntu's is too old (gh pr edit fails).
  - |
    install -d -m 755 /etc/apt/keyrings &&
    curl -fsSL -o /etc/apt/keyrings/githubcli-archive-keyring.gpg https://cli.github.com/packages/githubcli-archive-keyring.gpg &&
    chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg &&
    echo "deb [arch=\$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" >/etc/apt/sources.list.d/github-cli.list &&
    apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -yq gh
  - curl -fsSL https://tailscale.com/install.sh | sh
  - tailscale up --auth-key=$key --ssh --advertise-tags=$TAG --hostname=$HAGOS_NAME
  - loginctl enable-linger dev
  - su - dev -c 'curl -fsS http://$HAGOS_HUB/v1/join/install | HAGOS_JOIN_TOKEN=$HAGOS_JOIN_TOKEN sh -s -- --name $HAGOS_NAME'
EOF
	for location in $LOCATIONS; do
		for type in $TYPES; do
			if hcloud server create --name "$HAGOS_NAME" --type "$type" --location "$location" --image "$IMAGE" \
				--firewall "$FIREWALL" "$@" --user-data-from-file "$userdata"; then
				return 0
			fi
			echo "no $type in $location, trying the next" >&2
		done
	done
	echo "no room at Hetzner for any of: $TYPES in $LOCATIONS" >&2
	return 1
}

destroy() {
	# Check the VM's labels first: a name is no proof. Then delete it by ID,
	# so it is the VM that was checked.
	# stderr apart: a warning there must not end up in the JSON.
	errfile=$(mktemp)
	trap 'rm -f "$errfile"' EXIT
	if ! info=$(hcloud server describe "$HAGOS_NAME" -o json 2>"$errfile"); then
		err=$(cat "$errfile")
		case "$err" in
		*"not found"*) return 0 ;; # gone already, or never made
		esac
		echo "$err" >&2
		return 1
	fi
	# agentctl-*: the labels of VMs made before the rename to Hagos.
	pool=$(printf '%s' "$info" | jq -r '.labels["hagos-pool"] // .labels["agentctl-pool"] // ""')
	if [ "$pool" != "$POOL" ]; then
		echo "$HAGOS_NAME is not a VM of pool $POOL (hagos-pool=\"$pool\"): not deleting it" >&2
		return 1
	fi
	if [ -n "$OWNER" ]; then
		owner=$(printf '%s' "$info" | jq -r '.labels["hagos-owner"] // .labels["agentctl-owner"] // ""')
		if [ "$owner" != "$OWNER" ]; then
			echo "$HAGOS_NAME is not yours (hagos-owner=\"$owner\", you are $OWNER): not deleting it" >&2
			return 1
		fi
	fi
	id=$(printf '%s' "$info" | jq -r .id)
	if out=$(hcloud server delete "$id" 2>&1); then
		return 0
	fi
	case "$out" in
	*"not found"*) return 0 ;; # deleted in the meantime
	esac
	echo "$out" >&2
	return 1
}

case "${1:-}" in
create) create ;;
destroy) destroy ;;
*)
	echo "usage: $0 create|destroy (Hagos runs it, with HAGOS_NAME set)" >&2
	exit 2
	;;
esac
