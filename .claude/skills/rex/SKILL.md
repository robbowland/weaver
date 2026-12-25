---
name: rex
description: Use when changing, debugging or QA-ing weaver on Rex (the Superlogical terminal multiplexer): internal/rex, config/rex.lua (weaver's keys), anything that opens, shows, splits or focuses windows on Rex, test/rex.sh, or when a Rex behaviour "does nothing". Holds what Rex actually does (verified against a real app), the traps it sets, how to test against it, and references.
---

# weaver on Rex

Rex (Superlogical, beta; verified on Rex Beta 0.1.0 build 1696, API
revision 8; the control connection on build 1925, revision 12) is server >
session > window ("tab") > block (pane). weaver drives it over the
server's control connection (internal/rex/wire.go: the WebSocket the
server documents at `curl --unix-socket SOCK http://x/llms.txt`, ~0.2 ms a
call), else the `rex` CLI: `rex api call METHOD JSON` (~15-20 ms each),
`rex do` (a Lua snapshot, ~25 ms; app actions, which over the
connection are `client.perform`, as `rex do` sends them), and Lua
in the server's config (weaver.lua, written from config/rex.lua).
`WEAVER_REX_WIRE=0` forces the CLI (tests that count or fake `rex`
processes need it). Read docs/design.md's Rex section with this.

Control-connection traps (verified): a call naming a session needs the
connection attached to it first (`conflict` otherwise; wireBatch attaches);
a block a connection makes is owned by it, so its terminal takes no size
from the app until given up (wireCall disowns after every making call); a
connection that goes without a close message stays a client for 60 s
(`rex.Close()` before exit and exec).

## What Rex does that bit weaver (all verified; keep them true)

1. **The app shows its own tab, not the server's active window.**
   `session.focus_window` changes what the server calls active; the app
   neither follows it nor keeps it (it writes its own tab back when it next
   shows the session). Anything you should *see* goes through the app:
   `rex do session.select session_id=S window_id=W` (needs Remote Control
   on). `rex.Session.showInApp` does this; `Show`, `Focus`, and foreground
   `OpenWindow`/`BreakOut` use it, falling back to the server call when the
   app refuses. Pane focus *within* the shown window via
   `session.focus_block` does stick.
2. **The app evens out a window it shows when its panes change** (a split
   made, a block swapped in), within ~1.5 s, whatever ratio you asked for.
   A split made in a window it is *not* showing keeps its ratio, also once
   shown. So: build windows whole behind you, then show them (openThread);
   after changing a shown window's panes, put widths back late
   (`settleWidths` → `wvr _width AGENT`, detached, twice), unless the user
   moved the split meanwhile (`Moved`: the ratio is neither 0.5 nor the one
   weaver recorded in `split/`). `resize_pane` after the rebalance sticks. `Workspace.balancesSplitsOnCreation=false`
   did not stop it.
3. **The server reads its config only at start or `rex config reload`.**
   `pcall(require, "weaver")` in init.lua fails silently if weaver.lua was
   not there yet. Check what is loaded with `client.keymap` (bindings whose
   `source` starts `weaver.lua:`); `rex.KeysLoaded` / `rex.ReloadConfig`.
   `rex config check` loads the file itself and says nothing about the
   server.
4. **Key-bound Lua runs in the server with an app's environment**: PATH
   `/usr/bin:/bin:/usr/sbin:/sbin:/usr/local/bin`, no `REX_BIN_DIR`, no
   Homebrew. A `wvr` it starts finds no `rex` and does nothing, silently.
   weaver.lua carries the writer's rex dir (as REX_BIN_DIR; not its PATH,
   which would change with every shell that starts wvr and reload Rex's
   config each time); `rex.Bin` falls back to
   `~/Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex`;
   key commands' stderr goes to `rex.log` (see `rex server logs`). Their
   `cwd` defaults to Rex's own directory: pass the pane's (its reported
   pwd, else its program's from the terminal's `process` method).
5. **Rex's bindings take Alt keys whatever Option sends**: with
   `Workspace.terminalOptionKeyBehavior` `automatic`, `composesText` or
   `actsAsAlt` alike, a pressed ⌥j fired weaver's `alt+j`. The setting
   (`automatic | composesText | actsAsAlt | leftActsAsAlt | rightActsAsAlt`)
   matters for what reaches programs (nvim, fzf): composed, ⌥ is a consumed modifier (`consumed_mods`).
6. **A floating layer is headed by its block's label**, over a one-row
   layer's only row: weaver's messages (Say) are labelled with their text.
   A popover's heading shows the terminal's title instead when the shell
   sets one.
7. **Every remote action shows a toast** ("rex: Go to Session"); there is no
   setting for it (`RemoteActionNotices`).
8. **An unviewed block is 80×24** until an app shows it; a client's size
   applies only when it owns the block or none does. `session.create`'s
   first block is owned by its (short-lived) caller. A block's `size` method
   says whether an app has drawn it: `desired` lists the sizes clients asked
   for, empty until then (and no `owner`). Right after a split, the blocks
   may still report their old sizes. Size an undrawn window from the active
   one (`snapshot.size`, `drawnCols`); without an app (a throwaway server)
   every terminal reports 80 columns whatever the split, so a check there
   reads the layout's ratio, not sizes.
   **More than one app client** (`rex client ls`, KIND app): `rex do`
   without `-C`/`REX_CLIENT` refuses to choose; `-C client:<id>` with the
   full id works.
9. **A server restart at the same endpoint restores sessions** with the same
   session/window/block ids but a fresh shell in every block (husks).
   weaver records the server pid per session (`sessions/<id>` line 3) and
   remakes a restored one (`Restored`, `Ensure`). Saved sessions are kept
   per endpoint: a server on another socket restores nothing.
10. `rex.client.queue` works only inside `rex.action`s, not in functions
    bound with `rex.bind`; `client.perform` from a key handler waits on the
    app that is waiting on it. Prefer running `wvr`.
11. `session.swap_blocks` refuses a detached block (`session.new_block`):
    "not found in any window".
13. **Keys' commands run at once, side by side.** `rex.exec.start` in a
    bound function does not wait, so a second
    press's wvr runs while the first's is at work. A key that reads where you
    are and then moves must hold the session's UI lock (`uiLock`); `go
    window` does. `rex do session.select` changes the server's active
    window before it returns.
14. **Rex's keys fire inside floating layers** (weaver's popups).
    weaver.lua's `inPopup` lets them
    through. With no app attached, `session.new_layer{focus=true}` leaves
    focus on the tiled block (the app focuses the popup), so a test must
    `session.focus_block` the popup itself.
15. **No focus hook, but events:** `rex.on` does nothing in the config file
    (scripts only). `rex events --session S --json` streams
    `session_event`s; `active_window_changed` fires for weaver's moves and
    for the app's own tab changes (and every API call shows up as a
    `client_connected`/`client_disconnected`). Home's board follows it
    (`seeAsYouLook`) for a focus hook. The board re-execs
    itself as `wvr ls` when a newer weaver is installed: start anything it
    runs from `ls`, not only `Home`.
16. **Zoom is in the view:** a zoomed window has `zoomed_block_id`; the
    zoomed block's size is the window's and the others keep the sizes they
    had, so a size from a block's share of the layout is wrong while zoomed.
    `resize_pane` on a zoomed window keeps the zoom.
17. **`session.move_block`** makes the moved block's new window active when
    it had its window's focus (its docs say so): in the background, put the
    server's active window back.
18. The app's Cmd+digit and `client.tab.goto index=N` switch *sessions*
    (the sidebar), not windows.
19. The sidebar's colour is not configurable (a raised surface over the
    theme's background, rgb(19,20,19) on black); `interfaceStyle`
    (`system | useTheme | blendTheme`) does not change it.
20. **Rex sends shift+enter as `CSI 27;2;13~`** (xterm's modifyOtherKeys
    form) to a program that asked for nothing, alt+enter as ESC CR. fzf
    has no shift-enter or ctrl-enter and passes the CSI over in silence;
    weaver.lua types shift+enter into weaver's popups as ESC CR (the form's
    alt+enter) where fzf reads them. The `process` method's `foreground`
    is the foreground process group's leader (wvr in a popup, whether fzf
    or the editor fzf runs reads the keys): what reads is the group's
    newest process, `pgrep -l -n -g PID` (`rex.exec` is synchronous; Lua's
    io.popen and os.execute raise). A Lua binding that returns false gives the key back as Rex
    would have sent it. `rex.block.call(terminal, "write", {block_id=…,
    data=…})` types bytes into a block from a key's function.

21. **Rex gives its terminals no `$REX_SESSION`** (0.1.0-preview.25, API
    revision 24): only `$REX_BLOCK` and `$REX_SERVER`. weaver asks which
    session holds the block (`target.resolve`, kinds `session`, the block
    id as the query; `rex.sessionHere`) and passes the answer on as
    `$REX_SESSION` to what it runs. Without that, home's `wvr home` found
    no session and every new weaver session died at once ("not inside a
    weaver session"). The rex CLI's `-s` takes a block id for the session
    holding it (`-s "$REX_BLOCK"`).

## Testing against Rex

- Unit/integration: `rextest.Server(t, rex.Bin())` (a throwaway server),
  `rextest.ServerAt(t, bin, dir)` to restart one at the same endpoint (short
  /tmp dir: socket paths are ~100 bytes). `rextest.NoRex` for none.
- End to end: `test/rex.sh`. Its server runs with an app-like environment
  (no rex on PATH, no REX_BIN_DIR) and an init.lua that requires weaver
  from before wvr writes it, so the key path is the real one. Press a key as
  the app does with `client.key`:
  `{"session_id":S,"key":{"action":"press","key":"key_j","mods":"alt","text":"","unshifted_codepoint":106}}`
  → `{"handled":true}` when a Lua binding took it.
- There is no app in a throwaway server: app actions fail and the server
  fallback runs. Behaviour that depends on the app (what it shows, its
  rebalancing, toasts, headings) needs the real app.

## QA on the real app (when the user allows it)

- Use a separate weaver session (`WEAVER_SESSION=wqa`), a build of the
  working tree (`go build -o /tmp/wqa/bin/wvr ./cmd/wvr`), a fake agent in
  `WEAVER_CLAUDE`, and back up `~/.config/rex/weaver.lua` first (a QA start
  rewrites it); restore it and `rex config reload` after.
- **Set `WEAVER_SELF_SETUP=0`** in the QA shell: with the QA build first on
  PATH it counts as installed, and its start points the user's Claude Code
  hooks at the QA binary (restore from the `.bak.<time>` beside
  them if it happens).
- **A QA session destroyed with threads in it leaves them lost**, and the
  next start's boot (home's board, in Rex's environment, not the QA shell's)
  resumes them with the real `claude --resume`. Before starting the QA
  session again, remove its `rex-wqa_*` state files; if a real agent starts,
  end it by pid.
- See the app: `screencapture -x -o -l<windowid>` of the Rex window (window
  id via CGWindowListCopyWindowInfo, owner "Rex Beta"; needs Screen
  Recording). Without screenshots, a block's `size` method shows which
  blocks the app has drawn (`desired` from the app's client id).
- Press keys: `osascript` System Events `key code N using option down`
  (needs Accessibility). **Before every key, check the app is on the QA
  session**: `Workspace.lastFocusedSession` in com.superlogical.rex's prefs
  (`defaults export … | plutil -extract 'Workspace\.lastFocusedSession' raw
  -o - - | base64 -D`) — else keys land in whatever session the user has
  open (possibly the agent's own).
- A fake agent lives only in the QA shell's `WEAVER_CLAUDE`: a thread
  resumed from the board (a held or lost one) takes the board's agent
  command ("now's", by design), which in a Rex block is the real `claude`.
  Resume and restart fake threads from the QA shell (`wvr resume`, `wvr
  restart`), not the board; if a real agent starts, end it by the pid the
  block's `process` method gives, never by name.
- Clean up QA sessions (`session.destroy`) and put the app back where it was
  (`rex do session.select session_id=…`).

## Debugging

- `rex server logs -n 2000` (Lua `rex.log` output, Lua errors);
  `rex config check`; `rex api call client.keymap '{}'`;
  `rex api describe METHOD` for any method's schema; `rex api list`.
- `rex do client.…`/`session.select` fail with "Rex.app is not accepting
  actions" when Remote Control is off.

## References

- Docs index: https://www.superlogical.com/rex/docs/llms.txt (pages as .md:
  customize/config, keyboard-shortcuts, actions; automate/cli, lua-scripts,
  lua-events, server-api; reference/lua, reference/events;
  build/program-status).
- Lua availability table (what works at load / later / in scripts):
  https://www.superlogical.com/rex/docs/reference/lua.md
- Prior art: firstmate's Rex backend
  https://raw.githubusercontent.com/kunchenguid/firstmate/master/docs/rex-backend.md
  (CLI lookup order, background tabs, 80×24 unviewed blocks, a `rex do`
  event reader for program status).
