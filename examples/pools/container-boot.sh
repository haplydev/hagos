#!/bin/sh
# Runs as root inside a fresh Ubuntu container (docker.sh, fly.sh): puts it
# on the tailnet, makes the user agents run as, joins the hub and runs the
# watch service in the front (there is no systemd). Needs in the
# environment: TS_AUTHKEY, HAGOS_HUB, HAGOS_JOIN_TOKEN, HAGOS_NAME.
#
# The tailnet needs a TUN device (docker: --cap-add NET_ADMIN --device
# /dev/net/tun; a Fly Machine has one): in userspace mode the node API
# cannot listen on the tailnet address, and the join fails.
#
# It installs everything on every start, which takes a few minutes. For
# pools that should start fast, build an image with this done up to the
# join, and start from that.
set -eu
export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get install -yq --no-install-recommends ca-certificates curl git jq ripgrep build-essential unzip sudo procps
# gh from GitHub's own apt repo: Ubuntu's is too old (gh pr edit fails).
install -d -m 755 /etc/apt/keyrings
curl -fsSL -o /etc/apt/keyrings/githubcli-archive-keyring.gpg https://cli.github.com/packages/githubcli-archive-keyring.gpg
chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" >/etc/apt/sources.list.d/github-cli.list
apt-get update -q
apt-get install -yq --no-install-recommends gh
curl -fsSL https://tailscale.com/install.sh | sh
# State in memory (the node is ephemeral), but a state dir all the same:
# without one, Tailscale SSH has nowhere for its host keys and is off, and
# the hub cannot reach the machine.
tailscaled --state=mem: --statedir=/var/lib/tailscale >/var/log/tailscaled.log 2>&1 &
# tailscale up fails when tailscaled has not made its socket yet.
i=0
until [ -S /var/run/tailscale/tailscaled.sock ] || [ $i -ge 30 ]; do
	sleep 1
	i=$((i + 1))
done
tailscale up --auth-key="$TS_AUTHKEY" --ssh --hostname="$HAGOS_NAME"
id dev >/dev/null 2>&1 || useradd -m -s /bin/bash -G sudo dev
echo "dev ALL=(ALL) NOPASSWD:ALL" >/etc/sudoers.d/dev
# Join without the service manager, then run the watch service here: when
# it stops, the container stops, and the hub forgets it after 10 minutes.
su - dev -c "curl -fsS http://$HAGOS_HUB/v1/join/install | HAGOS_JOIN_TOKEN=$HAGOS_JOIN_TOKEN sh -s -- --name $HAGOS_NAME --no-watch"
exec su - dev -c '~/.local/bin/hagos watch'
