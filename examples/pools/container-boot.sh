#!/bin/sh
# Runs as root inside a fresh Ubuntu container (docker.sh, fly.sh,
# modal-pool.py): puts it on the tailnet, makes the user agents run as,
# joins the hub and runs the watch service in the front (there is no
# systemd). Needs in the environment: TS_AUTHKEY, HAGOS_HUB,
# HAGOS_JOIN_TOKEN, HAGOS_NAME.
#
# With a TUN device (docker: --cap-add NET_ADMIN --device /dev/net/tun; a
# Fly Machine has one) the machine is a normal tailnet node. Without one
# (Modal), or with TS_USERSPACE=1, tailscaled runs in userspace mode: then
# nothing can listen on the tailnet address, so the machine joins with
# --tunnel and reaches the hub through tailscaled's HTTP proxy
# (HAGOS_TAILNET_PROXY).
#
# It installs what the image misses on every start, which takes a few
# minutes. For pools that should start fast, start from an image that has
# it (modal-pool.py builds one).
set -eu
export DEBIAN_FRONTEND=noninteractive
missing=""
for c in curl git jq rg make unzip sudo ps gh tailscale; do
	command -v "$c" >/dev/null 2>&1 || missing="$missing $c"
done
if [ -n "$missing" ]; then
	echo "installing what the image misses:$missing"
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
fi
# State in memory (the node is ephemeral), but a state dir all the same:
# without one, Tailscale SSH has nowhere for its host keys and is off, and
# the hub cannot reach the machine.
join_args=""
if [ "${TS_USERSPACE:-}" = 1 ] || [ ! -c /dev/net/tun ]; then
	proxy=http://localhost:1055
	tailscaled --tun=userspace-networking --outbound-http-proxy-listen=localhost:1055 --state=mem: --statedir=/var/lib/tailscale >/var/log/tailscaled.log 2>&1 &
	# For every login of the user too (su - reads it through pam_env): a
	# hagos there may call the hub.
	echo "HAGOS_TAILNET_PROXY=$proxy" >>/etc/environment
	join_args="--tunnel"
else
	tailscaled --state=mem: --statedir=/var/lib/tailscale >/var/log/tailscaled.log 2>&1 &
fi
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
if [ -n "$join_args" ]; then
	# curl reaches the hub through the proxy too.
	su - dev -c "export http_proxy=$proxy HAGOS_TAILNET_PROXY=$proxy; curl -fsS http://$HAGOS_HUB/v1/join/install | HAGOS_JOIN_TOKEN=$HAGOS_JOIN_TOKEN sh -s -- --name $HAGOS_NAME --no-watch $join_args"
	exec su - dev -c "HAGOS_TAILNET_PROXY=$proxy exec ~/.local/bin/hagos watch"
fi
su - dev -c "curl -fsS http://$HAGOS_HUB/v1/join/install | HAGOS_JOIN_TOKEN=$HAGOS_JOIN_TOKEN sh -s -- --name $HAGOS_NAME --no-watch"
exec su - dev -c '~/.local/bin/hagos watch'
