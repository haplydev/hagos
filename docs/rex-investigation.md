# Investigation: Rex instead of Herdr

Can agentctl run on [Rex](https://www.superlogical.com/rex/docs/installation) (Superlogical's terminal and multiplexer) instead of [Herdr](https://herdr.dev)?

Tested 2026-11-06 on macOS with Rex server 0.0.1793645657 (app 0.1.0 build 1758), Herdr 0.9.4, Claude Code 2.1.318 and Codex 0.162.1, in a throwaway Rex session. No agentctl code was changed.

Looked at again 2026-11-10 with Codex 0.167.0 on the same Rex server. See [What changed since the first look](#what-changed-since-the-first-look).

Looked at a third time 2026-12-06, for layouts, with Rex 0.1.0-preview.27 (API revision 31). See [Third look: can Rex give Herdr's layout?](#third-look-can-rex-give-herdrs-layout).

## Answer

**Possible, but do not switch yet.** Rex fits agentctl's model well, and for Claude Code and Codex it is better than Herdr in some ways. Two things stop a full switch today:

- **Rex has no stable API promise.** Since 2026-12-03 anyone can install it, free, with no waitlist. It still states no license, and the docs promise no stable API. Before that it was an invite-only beta.
- **Rex cannot give Herdr's layout.** It has one level less, so we lose either Herdr's tab row or its project level (see the third look). The proof of concept works without the tab row, so this is a loss, not a hard stop.

The first look had a second blocker: Codex reported no status. That is gone. Codex 0.163.0 and newer report status to Rex themselves.

**Suggestion:** keep Herdr as the default. Look again when Rex promises a stable API or gets a fourth layout level. If you want Rex earlier for your own use, a second backend now covers both Claude Code and Codex (see [If we build it](#if-we-build-it)). It needs Codex 0.163.0 or newer; this machine has 0.162.1.

## What changed since the first look

| | 2026-11-06 | 2026-11-10 |
|---|---|---|
| Codex status in Rex | none | works from Codex 0.163.0 ([#52725](https://github.com/openai/codex/pull/52725)), tested with 0.167.0 |
| Rex release | invite-only beta, no license, no API promise | the same |
| Rex build | 1758, API revision 10 | 1853 is downloaded (API revision 11), the server still runs 1758 |
| Herdr | 0.9.4 | 0.9.5 is out: Codex status comes from the screen again, turn hooks are removed |

Codex 0.167.0 in a throwaway Rex session:

```
start, trust dialog          no record
after trust                  idle
prompt sent                  working
approval prompt              blocked  kind=permission  (no msg)
approved                     working
turn ended                   done
next prompt typed            idle, then working
kill -9                      done stays
```

Build 1853 was then run as a second server on its own socket and state folder, next to the running one:

- `rex new` and `rex run` have `--interactive`, which reads `~/.zshrc`. It worked.
- After a server stop and start, sessions, windows, labels and folders came back as new shells. The programs in them were gone, and so was the scrollback. So agents do not survive a Rex restart. agentctl would have to start them again, for example with `claude --continue`.
- `rex hosts` and `rex -S HOST ...` run commands on other machines. This could replace part of `herdr machine`. Not tested, it needs a second machine.
- Still no env option, no attach command and no way to set a status from outside.

## Third look: can Rex give Herdr's layout?

**No, not one to one.** Rex still has three levels, Herdr has four:

```
Herdr                         Rex
project       (sidebar)       session  (sidebar)
worktree      (sidebar)       window   (sidebar, and the tab row)
tab           (tab row)       block    (pane in the window)
pane          (in the tab)    -
```

So we must drop one level. Today's proof of concept drops the tab row: claude, shell and diff sit side by side in the worktree's window.

What is new since 2026-11-10, and what it means for layout:

| New in Rex | Helps with layout? |
|---|---|
| Open to everyone since 2026-12-03, free, no waitlist. Still no license and no API promise | no, but it removes the install blocker |
| The app sidebar can collapse and expand a session's tabs (`session.collapse`, `session.expand`, `session.collapse_others`) | a little: a session per project with its worktree windows folds like Herdr's project |
| Floating layers (`session.new_layer`, `float_block`, minimize) and detached blocks (`new_block`, `detach_block`, `move_block`) | could fake hidden tabs, but no tab row shows them |
| `zoom` a block to fill its window | one pane at a time full size, no row to pick another |
| `--env` on `split`, `run` and `new` (not `window new`). Rex saves the values with the terminal, so not for secrets | no, but it can replace the `/usr/bin/env` wrapper |
| Session restore: sessions, tabs and panes come back after a server restart, Claude Code resumes | no, but it fixes "agents do not survive a Rex restart" |
| Mark as Unread and Mute Tab, per tab, in the app | no; the unread state stays in the app, the server does not report it, so `done` to `idle` when seen is still not possible |
| Custom UI (`rex.ui.input`, `rex.ui.pick`) | no, it is prompts in the command palette only |

Checked in `rex api list`, `rex api describe session.new_window` and `session.view`: a window's layout is still only `block` and `split` nodes, plus floating layers. There is no tab or stack node, and no group of sessions.

The two ways to map it:

| | A: session per project (today) | B: session per worktree |
|---|---|---|
| Sidebar | project, then its worktrees | worktrees only, flat. Order can keep a project's worktrees together (`session.move`), label like `repo/branch` |
| Inside a worktree | claude, shell, diff side by side | claude, shell, diff, review as tabs, each full size, like Herdr |
| Lost | Herdr's tab row | Herdr's project level |

Neither matches Herdr. A is closer to the sidebar; B is closer to working in one worktree. #36 tried a form of B (worktree sessions under a project session, `└` in the label), and #37 replaced it with A.

**Suggestion:** keep A. Ask Superlogical for tabs inside a window, or folders of sessions in the sidebar. Either would give Herdr's layout. Look again when one of them ships.

The snapshot Lua script in `rex.go` still works on API revision 31.

## Proof of concept

agentctl can now run on Rex: set `backend = "rex"` in the config, or `AGENTCTL_BACKEND=rex`. Herdr is still the default and works as before. The code is `mux.go` (the interface both backends fill) and `rex.go`.

Tested on the running Rex server with a real Claude Code agent in a throwaway repo:

```
agentctl "prompt"    session with claude, shell and diff tabs, env set, agent started
trust dialog         list shows unknown; the start job reports it after 15 s with no record
agentctl list        working, then done
prompt to the agent  two lines pasted as one prompt, then enter
wait for the agent   working, then done
read the screen      plain and with colors (what the phone app shows)
rename a tab         works
agentctl go          the tab becomes active; the app says "Turn on Remote Control"
agentctl destroy     window closed, worktree removed
```

How it works:

- One Lua script reads all sessions, windows and terminals in about 50 ms. An agent is a terminal whose foreground program is `claude`, `codex`, `pi` or `agy`.
- The layout follows Herdr's sidebar: a project is a Rex session, a worktree is a window in it (the app calls it a tab), and claude, shell and diff are terminals side by side in that window. The agent gets the left 60%. Rex has no tabs inside a window, so there is no tab row.
- A new session starts with a `main` window in the project's own folder.
- Rex does not know worktrees, so the folder of each window is kept in `rex-windows.json` in the state folder. The agent's name is kept in `rex-agents/`, because the terminal's label is the tab label (`claude`, `review`).
- Terminals are started as `/usr/bin/env K=V $SHELL -l`, also with `AGENTCTL_BACKEND=rex`, so plain `agentctl` inside them talks to Rex.
- The agent is typed into the shell like with Herdr, so the same prompt limits apply. Starting it directly is the next step.

Not done yet:

- **Focused agent:** unknown, so a notification also comes for the agent you look at. The app attaches to every session, so the client list does not tell which one is shown.
- **`done` to `idle` when seen:** not done. `done` stays until the next prompt. So auto gc cannot tell if you have read the agent's last reply. With Herdr it keeps such a worktree and removes it right after a merge once you have looked; with Rex it does not wait for you, and only removes once an hour, as before.
- **Startup dialogs in `list`:** show as `unknown`, not `blocked`.
- **Pi and Antigravity:** if they report no status, they are reported as blocked after 15 s.
- **PR state:** not shown in Rex yet.
- **Machines, the watch service starting the server:** still Herdr only. `doctor` checks Rex: that it is installed and answers. Herdr need not be installed to use Rex.
- **Codex through agentctl:** not tested, the installed Codex is 0.162.1.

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

- **Codex: status only from 0.163.0, and less detail.** Codex 0.162.1 reported nothing. Codex 0.167.0 reports `idle`, `working`, `blocked` and `done`, but `blocked` has no `msg`, so we cannot show what it asks for. Claude Code gives the text.
- **Pi and Antigravity: unknown.** Neither is installed here. Herdr has integrations for many more agents.
- **Nothing knows what an agent is.** Herdr gives name, kind, title, status, pane, tab and workspace in `agent list`. In Rex, agentctl must build this from blocks, status records and the foreground process.
- **Nothing knows what a worktree is.** Herdr's `worktree open` and `workspace.worktree` have no match. agentctl must link session to worktree by itself, for example by session label or `pwd`.
- **No status during startup dialogs.** Claude's and Codex's trust dialogs report nothing. To find them: the agent is the foreground process, there is no record after some seconds, then read the screen. Herdr returns `agent_not_ready`.
- **Env for new terminals: only from preview.27, and not on `window new`.** New terminals do not get the caller's env. `split`, `run` and `new` now take `--env`, which Rex saves with the terminal. Before that, `env` as a wrapper worked (above), with the ports visible in `ps`. The proof of concept still uses the wrapper.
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
| Env per tab | `--env` | `--env` on `split`, `run`, `new` from preview.27; `env` wrapper before | wrapper yes, `--env` no |
| Start agent | `agent start` | direct command (above) | Claude |
| Status | `agent list` | `program_status`, `rex events` | Claude yes, Codex yes from 0.163.0 |
| Wait for a state | `agent wait` | events, or poll | events seen |
| Prompt | `agent prompt` | `rex send` or paste, then `send-key enter` | yes |
| Read screen | `agent read`, `pane read` | `rex capture --format vt` | yes |
| Keys from the phone | `agent send-keys` | `rex send-key` | yes |
| Focus (`agentctl go`) | `workspace focus`, `tab focus` | `rex -C CLIENT do session.select` | **no**, it would move your view; needs Remote Control on |
| Focused pane (mute notifications) | `focused` | `focused_block_id`; the session a client shows is unknown | **no** |
| `done` becomes `idle` when seen | yes | unknown, needs the app. Codex itself sends `idle` when the next prompt is typed | **no** |
| Machines | `machine add/list/remove` | agentctl keeps the list, install script on Linux | **no** |
| Start server from watch | `herdr server` | `rex server start`, systemd on Linux | **no** |
| PR state in sidebar | `tab_bar_right`, tokens | a status record from a small program, or a label (see below) | data yes, the look in the app **no** |

PR state has no direct match, but two ways work on the data side:

- **A status record.** A small program in its own tab reports the PR as a program status. Rex shows these as dots, progress pies and attention marks on tabs, in the Activity popup and on the Dock icon. Tested with a script:
  ```
  working  app=agentctl  progress=40  title="PR #32"  msg="checks 2/5"
  error    app=agentctl               title="PR #32"  msg="checks failed: make check"
  done     app=agentctl               title="PR #32"  msg="checks passed, ready to merge"
  ```
- **A label.** `rex window rename` and `rex session rename` took `claude · PR #32 ✓`.

How either looks in the app is not seen yet. The server also has `--block-dir` for "executable block plugins", so a custom PR block may be possible. The public docs do not describe plugins, and this server lists only the terminal and onboarding block types.

Side note: you run Herdr inside a Rex terminal today. Rex reported no status on the block that runs Herdr while this agent worked in it, so Rex's indicators do not see agents inside Herdr.

## If we build it

The Herdr wrapper is small, but it is used widely: 15 methods in `herdr.go`, about 80 call sites, 10 direct `exec.Command("herdr", ...)` calls and a few `HERDR_` env reads. Status strings are the same in both (`working`, `blocked`, `done`, `idle`), so the watcher logic can stay. Rex's `error` state is new.

1. Put a small interface in front of the wrapper, with no change in behavior.
2. Rex backend for one Mac, with Claude Code and Codex: sessions, windows, direct start, status from one Lua read, `go`.
3. Test what the table marks **no** with your app. Focus and `done` to `idle` are the riskiest for `go`, `next` and notifications.
4. Machines, Linux, PR state in the sidebar, then README and site.

Steps 1 to 3 give a useful result for Claude Code and Codex. Step 4 is the larger part. Pi and Antigravity are still unknown.

Switch fully when all of these hold:

- Rex has a stable public release with a license.
- The CLI JSON or API has a stability promise.
- Rex has a fourth layout level (tabs inside a window, or folders of sessions), or we accept losing Herdr's tab row.

## Sources

- [Program Status Protocol](https://www.superlogical.com/rex/docs/build/program-status), [CLI](https://www.superlogical.com/rex/docs/automate/cli), [Lua scripts](https://www.superlogical.com/rex/docs/automate/lua-scripts.md), [Events](https://www.superlogical.com/rex/docs/reference/events.md)
- [Linux install](https://www.superlogical.com/rex/docs/linux/installation.md), [Upgrading](https://www.superlogical.com/rex/docs/linux/upgrading.md), [Public testing announcement](https://www.superlogical.com/updates/public-testing-beginning)
- `rex skill show`, `rex api describe`, `herdr --skill` on this machine
- [Codex 0.163.0 release notes](https://github.com/openai/codex/releases/tag/rust-v0.163.0), [Herdr 0.9.5 release notes](https://github.com/herdrdev/herdr/releases/tag/v0.9.5)
