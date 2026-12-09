#!/bin/sh
# Prints a new Tailscale auth key for one pool machine (hetzner.sh, docker.sh,
# fly.sh): single-use, ephemeral, pre-approved, with the tag AGENTCTL_TAG
# (default tag:agent-vm), good for one hour. An agent that reads the
# machine's metadata or env then finds a key that is used up, and Tailscale
# drops the node by itself when the machine is gone.
#
# Give it one of (in ~/.zshrc or the like: pools run in your login shell):
#
# - TAILSCALE_OAUTH_CLIENT_ID and TAILSCALE_OAUTH_CLIENT_SECRET: an OAuth
#   client with the auth_keys scope and your tag only. Use this in a team:
#   only admins may make auth keys, and such a client can only make keys
#   with your tag, so it cannot put machines in anyone else's fleet. An admin
#   makes it for you (Settings, OAuth clients).
# - TAILSCALE_API_KEY: an API key, when the tailnet is yours alone. It can do
#   all that you can do in the tailnet.
set -eu
TAG="${AGENTCTL_TAG:-tag:agent-vm}"
case "$TAG" in
tag:*) ;;
*)
	echo "AGENTCTL_TAG must be a Tailscale tag, like tag:agent-alice (it is \"$TAG\")" >&2
	exit 1
	;;
esac

if [ -n "${TAILSCALE_OAUTH_CLIENT_ID:-}" ] || [ -n "${TAILSCALE_OAUTH_CLIENT_SECRET:-}" ]; then
	: "${TAILSCALE_OAUTH_CLIENT_ID:?set TAILSCALE_OAUTH_CLIENT_ID too}"
	: "${TAILSCALE_OAUTH_CLIENT_SECRET:?set TAILSCALE_OAUTH_CLIENT_SECRET too}"
	# The access token lives one hour; one per key is fine, pools make few.
	token=$(curl -fsS --data-urlencode "client_id=$TAILSCALE_OAUTH_CLIENT_ID" \
		--data-urlencode "client_secret=$TAILSCALE_OAUTH_CLIENT_SECRET" \
		https://api.tailscale.com/api/v2/oauth/token | jq -r '.access_token // empty')
	if [ -z "$token" ]; then
		echo "Tailscale gave no access token for the OAuth client: check its ID and secret" >&2
		exit 1
	fi
	set -- -H "Authorization: Bearer $token"
elif [ -n "${TAILSCALE_API_KEY:-}" ]; then
	set -- -u "$TAILSCALE_API_KEY:"
else
	echo "set TAILSCALE_OAUTH_CLIENT_ID and TAILSCALE_OAUTH_CLIENT_SECRET (in a team), or TAILSCALE_API_KEY" >&2
	exit 1
fi

body=$(jq -cn --arg tag "$TAG" --arg desc "agentctl ${AGENTCTL_NAME:-pool}" \
	'{capabilities: {devices: {create: {reusable: false, ephemeral: true, preauthorized: true, tags: [$tag]}}},
	  expirySeconds: 3600, description: $desc}')
if ! out=$(curl -sS "$@" -H 'Content-Type: application/json' -d "$body" \
	https://api.tailscale.com/api/v2/tailnet/-/keys); then
	exit 1
fi
key=$(printf '%s' "$out" | jq -r '.key // empty' 2>/dev/null || true)
if [ -z "$key" ]; then
	# Most often the tag: the OAuth client was not given it, or the tag is
	# not in the policy's tagOwners.
	echo "Tailscale made no key with $TAG: $out" >&2
	exit 1
fi
printf '%s\n' "$key"
