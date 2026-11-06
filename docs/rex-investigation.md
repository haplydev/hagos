# Investigation: Rex instead of Herdr

Can agentctl run on [Rex](https://www.superlogical.com/rex/docs/installation) (Superlogical's terminal and multiplexer) instead of [Herdr](https://herdr.dev)?

Tested 2026-11-06 on macOS with Rex server 0.0.1793645657 (app 0.1.0 build 1758), Herdr 0.9.4, Claude Code 2.1.318 and Codex 0.162.1, in a throwaway Rex session. No agentctl code was changed.

## Answer

**Possible, but do not switch yet.** Rex fits agentctl's model well, and for Claude Code it is better than Herdr in some ways. Two things stop a full switch today:

1. **Codex reports no status in Rex.** The watcher, auto review, loops, `next`, the phone app and notifications all depend on agent status. Herdr gives this for all agents. In Rex we would have to build it for each agent that does not report it.
2. **Rex is an invite-only beta.** It states no license, and the docs promise no stable API. The README and site tell people to install what agentctl runs on, and they cannot just install Rex.

**Suggestion:** keep Herdr. Look again when Rex has a stable public release and Codex reports status. If you want Rex earlier for your own use, add it as a second backend for Claude Code only (see [If we build it](#if-we-build-it)).

## What is better in Rex

- **Status from the agent itself.** Claude Code reports its state with an escape code ([OSC 7501](https://www.superlogical.com/rex/docs/build/program-status)), so no reading of the screen. It also says why it waits:
  ```
  working
  blocked  kind=question    msg="answer: Red or blue? (Red · Blue)"
  blocked  kind=permission  msg="approve Bash: sleep 20 && rm -f spike-file.txt"
  done
  idle                      (after Esc)
  ```
  Notifications and the phone could show that text.
- **Push instead of poll.** `rex events --all --json` streams `program_status_changed` for every block. The watcher polls Herdr today.
- **No typing into a shell.** A command can start the agent directly. Env, a prompt with newlines, quotes and `$HOME` all arrived unchanged, and a shell was left when the agent ended:
  ```sh
  rex window new -s $SESSION claude -c $WORKTREE --focus=false --shell=none --json -- \
    /usr/bin/env PORT=8110 /bin/zsh -lic 'claude "$1"; exec zsh -l' _ "$PROMPT"
  ```
  This could remove `readyProbe`, `waitShellPrompt` and the one-line prompt limits (`maxTypedPrompt`). `-i` keeps `.zshrc`, which is where agents get their tokens.
- **Paste into a running agent.** `block.event` with `type: paste` put two lines in Claude's input box.
- **Cheap reads.** One `rex do script.lua` read status, folder and process of 7 blocks in 33 ms. A plain `rex` call takes about 20 ms (Herdr about 5 ms, which does not matter here).
- **Crashes clean up.** After `kill -9` on a working Claude, the status went away at the next shell prompt.

## What is worse or missing

- **Codex: no status.** Records stayed empty through a whole turn and an approval prompt. Herdr's Codex hook only handles session start, so Herdr seems to read this from the screen. Ways around it:
  - Hooks fire (`UserPromptSubmit`, `PreToolUse`, `PermissionRequest`, `Stop`), and their input has `cwd`. They could write a state file for agentctl. Codex asks the user to trust new hooks once.
  - Hooks **cannot** send OSC 7501. They run in Codex's shared daemon with no terminal (`/dev/tty: Device not configured`). Rex has no API to set a status from outside.
  - The title shows a spinner while it works (`⠹ spike`). That gives working, not blocked.
- **Pi and Antigravity: unknown.** Neither is installed here. Herdr has integrations for many more agents.
- **Nothing knows what an agent is.** Herdr gives name, kind, title, status, pane, tab and workspace in `agent list`. In Rex, agentctl must build this from blocks, status records and the foreground process.
- **Nothing knows what a worktree is.** Herdr's `worktree open` and `workspace.worktree` have no match. agentctl must link session to worktree by itself, for example by session label or `pwd`.
- **No status during startup dialogs.** Claude's and Codex's trust dialogs report nothing. To find them: the agent is the foreground process, there is no record after some seconds, then read the screen. Herdr returns `agent_not_ready`.
- **No env option for new terminals.** New terminals do not get the caller's env either. `env` as a wrapper works (above), with the ports visible in `ps`.
- **Capture is not a big win for Claude.** `rex capture` gives up to 64 MiB of scrollback, also while an agent works. But Claude runs on the alternate screen here, which has no scrollback, so we get one screen. `scrollback.go` stays. Codex runs on the main screen, so it would gain.
- **No attach from a terminal.** The Mac app is the only client in general testing (iOS is in alpha), and `rex --help` has no attach command. Herdr's TUI runs anywhere, also over ssh on a VM.
- **Linux is "in testing".** The docs say install commands show after logging in with Discord. `herdr machine add` installs Herdr for you, and the machine list lives in Herdr; both need replacing.
- **Upgrades.** A shared Linux server ends all sessions on upgrade or restart. Account and personal servers keep them. The docs do not say what happens at reboot.
- **Noisy events.** Every `rex` call adds connect and disconnect events, and Codex's spinner adds a title event for every frame. We would have to filter them.
- **Small things.** Terminals start at 80x24 unless given a `size`. `rex` is not on `PATH` outside Rex terminals, so the watch service needs the full path.

## How Herdr maps to Rex

| agentctl needs | Herdr | Rex | Tested |
|---|---|---|---|
| Workspace per worktree | `workspace`, `worktree open` | session: `rex new`, `ls`, `kill` | yes |
| Tabs | `tab create/list/rename/close` | window: `rex window new/ls/rename/close` | `new` only |
| Env per tab | `--env` | `env` wrapper | yes |
| Start agent | `agent start` | direct command (above) | Claude |
| Status | `agent list` | `program_status`, `rex events` | Claude yes, Codex has none |
| Wait for a state | `agent wait` | events, or poll | events seen |
| Prompt | `agent prompt` | `rex send` or paste, then `send-key enter` | yes |
| Read screen | `agent read`, `pane read` | `rex capture --format vt` | yes |
| Keys from the phone | `agent send-keys` | `rex send-key` | yes |
| Focus (`agentctl go`) | `workspace focus`, `tab focus` | `rex -C CLIENT do session.select` | **no**, it would move your view; needs Remote Control on |
| Focused pane (mute notifications) | `focused` | `focused_block_id`; the session a client shows is unknown | **no** |
| `done` becomes `idle` when seen | yes | unknown, needs the app | **no** |
| Machines | `machine add/list/remove` | agentctl keeps the list, install script on Linux | **no** |
| Start server from watch | `herdr server` | `rex server start`, systemd on Linux | **no** |
| PR state in sidebar | `tab_bar_right`, tokens | none found; a session label maybe | **no** |

Side note: you run Herdr inside a Rex terminal today. Rex reported no status on the block that runs Herdr while this agent worked in it, so Rex's indicators do not see agents inside Herdr.

## If we build it

The Herdr wrapper is small, but it is used widely: 15 methods in `herdr.go`, about 80 call sites, 10 direct `exec.Command("herdr", ...)` calls and a few `HERDR_` env reads. Status strings are the same in both (`working`, `blocked`, `done`, `idle`), so the watcher logic can stay. Rex's `error` state is new.

1. Put a small interface in front of the wrapper, with no change in behavior.
2. Rex backend for one Mac and Claude Code: sessions, windows, direct start, status from one Lua read, `go`.
3. Test what the table marks **no** with your app. Focus and `done` to `idle` are the riskiest for `go`, `next` and notifications.
4. Codex status through a hook state file.
5. Machines, Linux, PR state in the sidebar, then README and site.

Steps 1 to 3 give a useful result for Claude only. Steps 4 and 5 are the larger part.

Switch fully when all of these hold:

- Rex has a stable public release with a license.
- Codex reports OSC 7501, or you stop using Codex.
- The CLI JSON or API has a stability promise.

## Sources

- [Program Status Protocol](https://www.superlogical.com/rex/docs/build/program-status), [CLI](https://www.superlogical.com/rex/docs/automate/cli), [Lua scripts](https://www.superlogical.com/rex/docs/automate/lua-scripts.md), [Events](https://www.superlogical.com/rex/docs/reference/events.md)
- [Linux install](https://www.superlogical.com/rex/docs/linux/installation.md), [Upgrading](https://www.superlogical.com/rex/docs/linux/upgrading.md), [Public testing announcement](https://www.superlogical.com/updates/public-testing-beginning)
- `rex skill show`, `rex api describe`, `herdr --skill` on this machine
