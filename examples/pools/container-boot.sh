#!/bin/sh
# Runs as root inside a fresh Ubuntu container (docker.sh, fly.sh): puts it
# on the tailnet, makes the user agents run as, joins the hub and runs the
# watch service in the front (there is no systemd). Needs in the
# environment: TS_AUTHKEY, AGENTCTL_HUB, AGENTCTL_JOIN_TOKEN, AGENTCTL_NAME.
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
apt-get install -yq --no-install-recommends ca-certificates curl git gh jq ripgrep build-essential unzip sudo procps
curl -fsSL https://tailscale.com/install.sh | sh
tailscaled --state=mem: >/var/log/tailscaled.log 2>&1 &
tailscale up --auth-key="$TS_AUTHKEY" --ssh --hostname="$AGENTCTL_NAME"
id dev >/dev/null 2>&1 || useradd -m -s /bin/bash -G sudo dev
echo "dev ALL=(ALL) NOPASSWD:ALL" >/etc/sudoers.d/dev
# Else bash greets dev with how to use sudo, in what the hub reads over ssh.
install -o dev -g dev -m 644 /dev/null /home/dev/.sudo_as_admin_successful
# Join without the service manager, then run the watch service here: when
# it stops, the container stops, and the hub forgets it after 10 minutes.
su - dev -c "curl -fsS http://$AGENTCTL_HUB/v1/join/install | AGENTCTL_JOIN_TOKEN=$AGENTCTL_JOIN_TOKEN sh -s -- --name $AGENTCTL_NAME --no-watch"
exec su - dev -c '~/.local/bin/agentctl watch'
