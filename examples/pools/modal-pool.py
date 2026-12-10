#!/usr/bin/env -S uv run --quiet --script
# /// script
# requires-python = ">=3.10,<3.14"
# dependencies = ["modal>=1.7,<2"]
# ///
"""A pool of Modal Sandboxes for Hagos
(https://github.com/haplydev/hagos/blob/main/docs/machines.md). In the hub's
~/.config/hagos/config.toml:

  [pools.modal]
  create  = "~/.config/hagos/pools/modal-pool.py create"
  destroy = "~/.config/hagos/pools/modal-pool.py destroy"
  max     = 4
  max_agents = 2
  account = "personal"

Needs uv (it runs this script with the modal package), a Modal login
(modal setup, or MODAL_TOKEN_ID and MODAL_TOKEN_SECRET in your env), and
container-boot.sh and tailscale-key.sh next to this script. Each Sandbox gets
its own single-use Tailscale key from tailscale-key.sh (it says what to put
in your env), or set TS_AUTHKEY to a reusable, ephemeral, tagged key.

A Sandbox has no TUN device, so Tailscale runs in userspace mode there: the
machine joins with --tunnel and reaches the hub through tailscaled's HTTP
proxy (container-boot.sh does it). The tunnel needs the Tailscale policy to
let tag:agent-vm reach the hub's port 8401, as for other pools.

Costs (Sandboxes are billed per second at 3x Modal's list price): about
$0.14 per CPU core and $0.024 per GiB of memory each hour, for what is
asked for or used, whichever is more. The default here (1 core and 2 GiB
asked for, up to 4 cores and 8 GiB) is about $0.19 an hour when idle.
Modal's Starter plan has $30 of free use each month.

Settings, in your env:
  MODAL_APP      the Modal app the Sandboxes are in (default hagos-pool)
  MODAL_CPU      cores asked for and the most it may use (default 1,4)
  MODAL_MEMORY   MiB asked for and the most it may use (default 2048,8192)
  MODAL_REGION   where it runs: us, eu, ap or a narrower one like eu-west
                 (default: anywhere, mostly the US). A region costs more:
                 1.15x for us, eu or ap, 1.75x for a narrower one
  MODAL_TIMEOUT  seconds a Sandbox may live, up to 86400 (default 86400):
                 Modal stops it then, also with work in it
  HAGOS_TAG      your Tailscale tag in a team (tag:agent-alice)
  HAGOS_OWNER    when people share a Modal workspace: Sandboxes get the tag
                 hagos-owner=alice, and destroy refuses one without it

Hagos runs it with HAGOS_NAME (the machine's name) and HAGOS_POOL, and for
create also HAGOS_HUB and HAGOS_JOIN_TOKEN. destroy must also work for a
machine that is not there: create may have failed halfway.

Each Sandbox gets the tags hagos-pool=<pool> and hagos-name=<name>, and
destroy stops only a Sandbox with both, so it never stops one of yours that
is not the pool's, also in the same app.
"""

import os
import re
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
LABEL = re.compile(r"^[A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?$")


def fail(msg, code=1):
    print(msg, file=sys.stderr)
    sys.exit(code)


def env(name, default=""):
    return os.environ.get(name, "").strip() or default


def pair(name, default, kind):
    raw = env(name, default)
    try:
        parts = [kind(p) for p in raw.split(",")]
    except ValueError:
        fail(f'{name} must be a number, or two like "{default}", not "{raw}"', 2)
    if len(parts) == 1:
        return parts[0]
    if len(parts) != 2 or parts[0] <= 0 or parts[1] < parts[0]:
        fail(f'{name} must be a number, or two like "{default}" (asked for, most), not "{raw}"', 2)
    return tuple(parts)


POOL = env("HAGOS_POOL", "modal")
OWNER = env("HAGOS_OWNER")
NAME = env("HAGOS_NAME")
APP = env("MODAL_APP", "hagos-pool")

for what, value in (("HAGOS_OWNER", OWNER), ("HAGOS_POOL", POOL), ("HAGOS_NAME", NAME)):
    if value and not LABEL.match(value):
        fail(f'{what} must be letters, digits, - _ and . (like alice), not "{value}"', 2)


def tags():
    t = {"hagos-pool": POOL, "hagos-name": NAME}
    if OWNER:
        t["hagos-owner"] = OWNER
    return t


def modal_login_error(e):
    fail(f"Modal said no: {e}\nLog in on the hub with: modal setup (or put MODAL_TOKEN_ID and MODAL_TOKEN_SECRET in your env)")


def image(modal):
    # Built once and kept by Modal: a new Sandbox starts from it in seconds.
    # gh from GitHub's own apt repo: Ubuntu's is too old (gh pr edit fails).
    return modal.Image.from_registry("ubuntu:24.04").apt_install(
        "ca-certificates", "curl", "git", "jq", "ripgrep", "build-essential", "unzip", "sudo", "procps"
    ).run_commands(
        "install -d -m 755 /etc/apt/keyrings"
        " && curl -fsSL -o /etc/apt/keyrings/githubcli-archive-keyring.gpg https://cli.github.com/packages/githubcli-archive-keyring.gpg"
        " && chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg"
        ' && echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" >/etc/apt/sources.list.d/github-cli.list'
        " && apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -yq --no-install-recommends gh",
        "curl -fsSL https://tailscale.com/install.sh | sh",
    )


def create():
    import modal

    for what in ("HAGOS_NAME", "HAGOS_HUB", "HAGOS_JOIN_TOKEN"):
        if not env(what):
            fail(f"{what} is not set: Hagos runs this script, with it set", 2)
    timeout = pair("MODAL_TIMEOUT", "86400", int)
    if not isinstance(timeout, int) or not 60 <= timeout <= 86400:
        fail(f"MODAL_TIMEOUT must be seconds from 60 to 86400, not {env('MODAL_TIMEOUT')}", 2)
    cpu = pair("MODAL_CPU", "1,4", float)
    memory = pair("MODAL_MEMORY", "2048,8192", int)
    with open(os.path.join(HERE, "container-boot.sh")) as f:
        boot = f.read()
    key = env("TS_AUTHKEY")
    if not key:
        try:
            key = subprocess.run(
                [os.path.join(HERE, "tailscale-key.sh")], check=True, stdout=subprocess.PIPE, text=True
            ).stdout.strip()
        except subprocess.CalledProcessError:
            sys.exit(1)  # tailscale-key.sh said why
    try:
        app = modal.App.lookup(APP, create_if_missing=True)
        # The key and the invite in a secret: the Sandbox's command line and
        # env are in Modal's dashboard.
        secret = modal.Secret.from_dict(
            {
                "TS_AUTHKEY": key,
                "TS_USERSPACE": "1",
                "HAGOS_HUB": env("HAGOS_HUB"),
                "HAGOS_JOIN_TOKEN": env("HAGOS_JOIN_TOKEN"),
                "HAGOS_NAME": NAME,
            }
        )
        kw = {}
        if env("MODAL_REGION"):
            kw["region"] = env("MODAL_REGION")
        sb = modal.Sandbox.create(
            "sh", "-c", boot,
            app=app, name=NAME, tags=tags(), image=image(modal), secrets=[secret],
            timeout=timeout, cpu=cpu, memory=memory, **kw,
        )
    except modal.exception.AuthError as e:
        modal_login_error(e)
    print(f"made Sandbox {sb.object_id} ({NAME}) in app {APP}")


def destroy():
    import modal

    if not NAME:
        fail("HAGOS_NAME is not set: Hagos runs this script, with it set", 2)
    try:
        try:
            app = modal.App.lookup(APP)
        except modal.exception.NotFoundError:
            return  # no app: nothing was made
        # Only running Sandboxes are listed: one that stopped costs nothing.
        found = list(modal.Sandbox.list(app_id=app.app_id, tags={"hagos-pool": POOL, "hagos-name": NAME}))
        for sb in found:
            # The tags again: the list is filtered by Modal, the check is ours.
            t = sb.get_tags()
            if t.get("hagos-pool") != POOL or t.get("hagos-name") != NAME:
                fail(f"Sandbox {sb.object_id} is not {NAME} of pool {POOL} ({t}): not stopping it")
            if OWNER and t.get("hagos-owner") != OWNER:
                fail(f'{NAME} is not yours (hagos-owner="{t.get("hagos-owner", "")}", you are {OWNER}): not stopping it')
        for sb in found:
            sb.terminate()
            print(f"stopped Sandbox {sb.object_id} ({NAME})")
    except modal.exception.AuthError as e:
        modal_login_error(e)


if __name__ == "__main__":
    cmd = sys.argv[1] if len(sys.argv) > 1 else ""
    if cmd == "create":
        create()
    elif cmd == "destroy":
        destroy()
    else:
        fail(f"usage: {sys.argv[0]} create|destroy (Hagos runs it, with HAGOS_NAME set)", 2)
