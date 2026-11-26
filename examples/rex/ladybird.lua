-- Ladybird in Rex: command palette actions that open web pages in Ladybird's
-- terminal mode (--headless=terminal), which draws the page in a Rex pane.
--
-- Put this file next to ~/.config/rex/init.lua and add to init.lua:
--
--   require("ladybird")
--
-- Then run `rex config reload`. The actions are in the command palette under
-- "Ladybird". Get Ladybird from https://ladybird.org/download/ (see docs/ladybird.md).

local HOME = os.getenv("HOME")

-- Change these to your liking.
local SEARCH = "https://duckduckgo.com/?q="  -- Kagi: "https://kagi.com/search?q="
local START = "https://duckduckgo.com/"      -- what Open Ladybird suggests
local OTHER_BROWSER = "Google Chrome"        -- for Reopen Page in ...

local TERMINAL = "com.superlogical.terminal"
local LABEL = "ladybird"

local function exists(path)
  local f = io.open(path, "r")
  if f then f:close() end
  return f ~= nil
end

-- LADYBIRD_BINARY, a source build in one of the usual folders, the
-- downloaded app, then PATH. The same places agentctl looks.
local function binary()
  local env = os.getenv("LADYBIRD_BINARY")
  if env and env ~= "" then return env end
  for _, dir in ipairs({ "ladybird", "src/ladybird", "projects/ladybird", "dev/ladybird",
                         "dev/github.com/LadybirdBrowser/ladybird" }) do
    local p = HOME .. "/" .. dir .. "/Build/release/bin/Ladybird.app/Contents/MacOS/Ladybird"
    if exists(p) then return p end
  end
  for _, app in ipairs({ "/Applications/Ladybird.app", HOME .. "/Applications/Ladybird.app" }) do
    local p = app .. "/Contents/MacOS/Ladybird"
    if exists(p) then return p end
  end
  local r = rex.exec({ "/bin/sh", "-c", "command -v ladybird || command -v Ladybird" }, { timeout = 5 })
  local found = r and r.ok and r.stdout:match("^%s*(.-)%s*$")
  if found and found ~= "" then return found end
  error("found no Ladybird: download it from https://ladybird.org/download/ or set LADYBIRD_BINARY", 0)
end

-- The profile keeps cookies and history. agentctl uses the same one.
local function profile()
  local data = os.getenv("XDG_DATA_HOME")
  if not data or data == "" then data = HOME .. "/.local/share" end
  return data .. "/ladybird-terminal-profile"
end

-- A control character would end Ladybird's open command early and send
-- the rest to the page as keys, and a leading dash would be an option.
local function check(url)
  if url:find("[%c\127]") or url:find("^%-") then error("not a URL for Ladybird", 0) end
  return url
end

local function pane(url)
  check(url)
  return rex.layout.block{
    flavor = TERMINAL .. ".shell",
    label = LABEL,
    options = {
      shell = "none",
      login = false,
      command = { binary(), "--headless=terminal", "--device-pixel-ratio=2",
                  "--profile-path=" .. profile(), url },
    },
  }
end

local function search_url(words)
  return SEARCH .. (words:gsub("[^%w%-_.~]", function(c)
    return string.format("%%%02X", string.byte(c))
  end))
end

-- What the user typed: a URL, a host name, or words to search for.
local function to_url(text)
  text = text:match("^%s*(.-)%s*$")
  if text == "" then return nil end
  if text:match("^%a[%w+.-]*://") or text:match("^about:") then return text end
  if not text:find("%s") and text:find("%.") then return "https://" .. text end
  return search_url(text)
end

-- Whether a block runs Ladybird. The app's Ladybird starts Hub, which is
-- what then runs in the pane.
local function is_ladybird(block_id)
  if not block_id then return false end
  local p = rex.block.call(TERMINAL, "process", { block_id = block_id })
  local fg = p and p.foreground
  if not fg then return false end
  if (fg.path or ""):find("/Ladybird.app/", 1, true) then return true end
  return (fg.name or ""):gsub("^%-", ""):lower() == "ladybird"
end

-- Loads url in the focused Ladybird, or opens Ladybird in a new tab.
local function show(ctx, url)
  if is_ladybird(ctx.block_id) then
    local ok, err = rex.block.call(TERMINAL, "write", {
      block_id = ctx.block_id,
      data = "\27_ladybird;open;" .. check(url) .. "\27\\",
    })
    if not ok then error(err, 0) end
    return
  end
  local w, err = rex.session.new_window{ window_label = "Ladybird", layout = pane(url) }
  if not w then error(err, 0) end
end

local function ask(title, value)
  local text = rex.ui.input{ title = title, value = value, placeholder = "Address or search" }
  return text and to_url(text)
end

rex.action{
  name = "ladybird_open",
  title = "Open Ladybird",
  category = "Ladybird",
  keywords = "browser web",
  args = { url = "string?" },
  run = function(ctx, args)
    local url = args.url or ask("Open in Ladybird", START)
    if url then show(ctx, url) end
  end,
}

rex.action{
  name = "ladybird_split",
  title = "Open Ladybird in Split",
  category = "Ladybird",
  keywords = "browser web",
  args = { url = "string?" },
  run = function(ctx, args)
    local url = args.url or ask("Open in Ladybird beside this pane", START)
    if not url then return end
    local s, err = rex.session.new_split{
      anchor_id = ctx.block_id,
      direction = "horizontal",
      side = "after",
      ratio = 0.6,
      focus = true,
      layout = pane(url),
    }
    if not s then error(err, 0) end
  end,
}

rex.action{
  name = "ladybird_search",
  title = "Search the Web in Ladybird…",
  category = "Ladybird",
  keywords = "browser kagi google duckduckgo",
  run = function(ctx)
    local q = rex.ui.input{ title = "Search", placeholder = "Search the web" }
    q = q and q:match("^%s*(.-)%s*$")
    if q and q ~= "" then show(ctx, search_url(q)) end
  end,
}

rex.action{
  name = "ladybird_clipboard",
  title = "Open Clipboard Link in Ladybird",
  category = "Ladybird",
  keywords = "browser paste url",
  run = function(ctx)
    local r = rex.exec({ "pbpaste" }, { timeout = 5 })
    local url = r and r.ok and to_url(r.stdout)
    if not url then error("the clipboard has no link", 0) end
    show(ctx, url)
  end,
}

-- The address is read from Ladybird's status line, the last line of the
-- pane: "● Title — https://... ctrl-l url ...". A long address is cut at
-- the pane's width.
rex.action{
  name = "ladybird_reopen",
  title = "Reopen Ladybird Page in " .. OTHER_BROWSER,
  category = "Ladybird",
  keywords = "browser chrome safari",
  run = function(ctx)
    if not is_ladybird(ctx.block_id) then error("focus a Ladybird pane first", 0) end
    local s, err = rex.block.call(TERMINAL, "format", { block_id = ctx.block_id, trim = true })
    if not s then error(err, 0) end
    local last = ""
    for line in (s.content or ""):gmatch("[^\n]+") do last = line end
    local url = last:match(".*— (%S+)")
    if not url then error("found no address in Ladybird's status line", 0) end
    local r = rex.exec({ "open", "-a", OTHER_BROWSER, url }, { timeout = 10 })
    if not (r and r.ok) then error("could not open " .. OTHER_BROWSER, 0) end
  end,
}
