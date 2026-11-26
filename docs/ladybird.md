# Ladybird in Rex

[Ladybird](https://ladybird.org) can show a web page inside a terminal: `--headless=terminal` draws the page with the Kitty graphics protocol and takes mouse, keys and pastes from the terminal. [Rex](https://www.superlogical.com/rex) draws those pictures, so a Rex pane can be a real browser. This is what [this post](https://x.com/ivandotcodes/status/2125589328017387779) shows.

You get two things here:

- `browser = "ladybird"` in the agentctl config: `agentctl dev` opens the app in a Ladybird pane in Rex, not in the Mac's browser.
- [`examples/rex/ladybird.lua`](../examples/rex/ladybird.lua): actions for the Rex command palette, like in the post.

## 1. Build Ladybird

Terminal mode came in November 2026 and is only in builds from source, not in a downloaded app. The build needs Xcode 26 or newer and takes a long time the first time, as it builds its dependencies too. See [Ladybird's build guide](https://github.com/LadybirdBrowser/ladybird/blob/master/Documentation/BuildInstructionsLadybird.md).

```sh
brew install autoconf autoconf-archive automake ccache cmake libtool make nasm ninja pkg-config
git clone https://github.com/LadybirdBrowser/ladybird ~/dev/github.com/LadybirdBrowser/ladybird
cd ~/dev/github.com/LadybirdBrowser/ladybird
./Meta/ladybird.py build
```

agentctl and the Rex actions look for `Build/release/bin/Ladybird.app/Contents/MacOS/Ladybird` in `~/ladybird`, `~/src/ladybird`, `~/projects/ladybird`, `~/dev/ladybird` and `~/dev/github.com/LadybirdBrowser/ladybird`, then for `ladybird` on `PATH`. Set `LADYBIRD_BINARY` to use another one.

Try it in a Rex terminal:

```sh
~/dev/github.com/LadybirdBrowser/ladybird/Build/release/bin/Ladybird.app/Contents/MacOS/Ladybird --headless=terminal https://ladybird.org
```

Keys: `ctrl-l` address, `ctrl-r` reload, `alt-←`/`alt-→` back and forward, `ctrl-q` quit.

## 2. The app of a worktree

```toml
# ~/.config/agentctl/config.toml, top level or in [repos.<name>]
browser = "ladybird"
```

`agentctl dev` then opens the app in a pane labeled `ladybird`:

- With Herdr in a Rex terminal, the pane opens to the right of that terminal and gets 40% of the width. All worktrees share it; `agentctl dev` loads its own app there.
- With `backend = "rex"`, each worktree's window gets its own pane, right of the agent.

Run `agentctl dev` again to load the app again. Outside Rex (the phone app, say), it opens the Mac's browser as before.

Ladybird keeps cookies and history in `~/.local/share/ladybird-terminal-profile`, so a login stays. The Rex actions below use the same profile. With `https = true`, agentctl gives Ladybird its CA (`--certificate`), as Ladybird does not read the keychain.

## 3. Rex palette actions

```sh
cp examples/rex/ladybird.lua ~/.config/rex/ladybird.lua
echo 'require("ladybird")' >> ~/.config/rex/init.lua
rex config reload
```

Type "ladybird" in the command palette:

| Action | What it does |
| --- | --- |
| Open Ladybird | Asks for an address or search, opens it in a new tab. In a Ladybird pane it loads it there. |
| Open Ladybird in Split | The same, in a pane right of the focused one. |
| Search the Web in Ladybird… | Asks for words to search for. |
| Open Clipboard Link in Ladybird | Opens the link you copied. |
| Reopen Ladybird Page in Google Chrome | Opens the page of the focused Ladybird pane in Chrome. It reads the address from Ladybird's status line, so a very long one is cut. |

Change `SEARCH` at the top of the file for another search engine (Kagi: `https://kagi.com/search?q=`), and `OTHER_BROWSER` for another browser. Bind a key in `init.lua`, for example `rex.bind("ctrl+b>w", "ladybird_open")`. From scripts: `rex do ladybird_open url=https://example.com`.

For more, such as tab pickers, link pickers and a CLI that reads the page through DevTools, see [huaxel/rex-ladybird](https://github.com/huaxel/rex-ladybird).

## How it works

Ladybird reads commands on its input as an escape sequence: `ESC _ ladybird;open;<url> ESC \` loads a URL. agentctl and the Rex actions send it with `rex send` or the terminal's `write` method. Nothing types into the page.

Not tested with a real Ladybird build yet, only with a stand-in program that records its arguments and input.
