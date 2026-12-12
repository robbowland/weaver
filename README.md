# weaver

**Run several coding agents side by side in Rex, and always know which one
needs you.**

weaver gives each task its own Rex session, called a *thread*: the agent
(Claude Code or Codex) on the right and a review of its work
([tuicr](https://github.com/agavra/tuicr)) on the left, in a git worktree of
its own. One board shows every thread and what it
is doing. One key jumps to the agent that has waited on you longest. And your
threads come back after Rex restarts or the machine does.

```
┌─ [ WEAVER :: THREADS ] 5 ─────────────────── [!] 2  [x] 1  [/] 1 ─┐
│                                                                      │
│   NEEDS YOU · 3                                                      │
│   01 [!]  Add a CLI flag          Bash: python app.py --name … 11m  │
│   02 [!]  Tidy the fish config    question: Which config file…  8m  │
│   03 [x]  Add a README            Wrote README.md and CONTRIB…  8m  │
│                                                                      │
│   WEAVER · 1                                                         │
│   04 [/]  Group the dashboard r…  2 subagents                   9m  │
│                                                                      │
│   DOTFILES · 1                                                       │
│   05 [x]  Audit yabai float rules Removed two dead rules; th…  47m  │
│   ⏎ OPEN  n NEW  x CLOSE  h HOLD  / SEARCH  v REVIEW  ? HELP         │
│ ─────────────────────────────────────────────────────────────────────│
│ Add a CLI flag · try/add-a-cli-flag · turn 3                         │
│ needs you · 11m                                                      │
│                                                                      │
│ asked      add a CLI flag to app.py, then run it to check it works   │
│ waits      Bash: python app.py --name rob                            │
│ said       Added --name and --shout; running it to check.            │
│ tasks      [x] parse the flag  [x] wire it into main  [ ] run it     │
└──────────────────────────────────────────────────────────────────────┘
```

- **See every agent at once.** The board puts what needs you on top, then
  each repository's threads under its name, with what each is waiting on or
  doing.
- **Go straight to the one that's waiting.** `alt+1` jumps to the agent that
  has needed you longest; press it again for the next.
- **Review as it works.** The review beside each agent shows its branch as
  it changes, commit by commit or all at once, opens Neovim on a line, and
  keeps your line comments for the agent to read.
- **Start from a pull request or an issue.** Views of your GitHub pull
  requests and issues, and your Linear issues, start a thread on the right
  branch with the item as context.
- **Keep your threads.** A crash, a quit or a reboot doesn't lose them: `wvr`
  brings them back, each agent resuming its conversation.

## Requirements

- macOS, with [Homebrew](https://brew.sh).
- [Rex](https://www.superlogical.com/rex), the terminal weaver runs in, with
  Remote Control on in its settings (so `wvr` can show you its session).
- [Claude Code](https://github.com/anthropics/claude-code) or [Codex CLI](https://developers.openai.com/codex/cli/),
  installed and signed in. Codex needs `--no-daemon` and hooks (tested with 0.177.1).
- Option sending Alt to programs, since some of weaver's keys are its
  lists' own (`alt+m` in a view): in Rex, run Change Option Key Behavior from
  its command palette and have Option send Alt (its default, Automatic,
  sends Alt only on a U.S. keyboard layout, and types special characters on
  any other).

Homebrew installs everything else weaver uses: fzf, tuicr and
[Worktrunk](https://worktrunk.dev) (which makes the threads' worktrees), which
weaver needs, and Neovim (for editing from a review) and gh, which it can do
without. The tuicr is [a fork](https://github.com/robbowland/tuicr)
(`robbowland/kegs/tuicr`, 0.28.0-rb2 or later): it shows every change since
a branch started, committed or not, as the agent commits, keeps a base merged
into the branch out of the diff, and has the quieter look weaver's review uses. `wvr doctor` says
when the tuicr you have is upstream's.

## Install

```sh
brew install robbowland/kegs/weaver
```

The command is `wvr`. `brew upgrade` keeps it current.

## Quick start

1. **Start weaver.**

   ```sh
   wvr
   ```

   This opens weaver's Rex session on *home*, the board of your threads.
   The first time, `wvr` adds hooks for the agents you have set up. Restart
   running Claude Code sessions. In Codex, review and trust Weaver’s hooks
   in `/hooks` before starting work.

2. **Start a thread.** Press `alt+N`, choose the agent with `alt+c`, type the task
   and press `enter`. weaver creates a worktree on a new branch named after the task,
   opens a window with its review on the left and the agent on the right,
   gives the agent your task as its first prompt, and takes you to it.
   `shift+enter` starts it in the background instead, leaving you where you
   are.

3. **Check on your threads.** Press `alt+y`: the board opens over the thread
   you are in. Each thread is a row showing its state, what it is doing or
   waiting on, and for how long. Press `enter` on a row, or its number, to
   jump to it, or `esc` to close the board.

4. **Answer whoever is waiting.** When an agent needs you (a permission
   prompt, a question), the board moves it to the top and `alt+1` takes you
   to it.

5. **Close it when you're done.** On the board, `x` closes a thread: its
   agent, its review and its session, with any helpers in it. If weaver created the worktree and
   nothing in it would be lost, weaver offers to remove it. The branch always
   stays.

The session runs in Rex's server: closing the app leaves it running, and
`wvr` shows it again. `ctrl+q` quits the session and every agent in it; your threads
come back the next time you run `wvr`.

## How it works

**Threads.** A thread is one task for one agent, in a Rex session of its
own: its review on the left, the agent on the right, in a new worktree or a
checkout you choose. Each thread has a number, shown in its window's name
(`01 Add a CLI flag · repo/add-a-cli-flag`), and that number means the same
thread on the board, its views and its keys (`1`–`9` jump to it).

**Home.** Window 0 is home: the board of every thread. A card beside the
board shows the selected thread's last prompt, what it is waiting on, what it
last said and its task list.

**Views.** Beside home are GITHUB (your pull requests and issues) and LINEAR
(your Linear issues). `alt+N` on an item opens the new-thread form filled in
for it, and `alt+m` starts a read-only review or investigation of it. `m`
shows more of a section, `f` adds a quick filter (assigned to you, a
repository, a label), and `/` searches what the view holds, `ctrl+s`
asking GitHub or Linear instead.

**Its workflow.** weaver installs a `weaver` skill for Claude Code: agents start helpers in windows of their thread's session, close them
once their work is in, commit in small steps, report done as the branch's
commits, and read your review comments from tuicr.

**States.** weaver follows each agent through its hooks and shows its state
as a cell that reads without colour:

| Cell | State | Meaning |
| --- | --- | --- |
| `[!]` | needs you | A permission prompt, a question, an MCP prompt or an API error |
| `[x]` | done | It finished. It stays under DONE until you look at it |
| `[/]` | working | It is running a turn |
| `[ ]` | idle | It is waiting for your next prompt |
| `[-]` | interrupted | You pressed Esc, or rejected a dialog |

**Its own session.** weaver works in the Rex session it made, `weaver`, and
leaves your other Rex sessions alone: its keys are weaver's only there.

## Keys

Keys are written as you press them: `alt+v` is Alt and V, and `alt+V` is Alt,
Shift and V.

| Key | Does |
| --- | --- |
| `alt+N` | Start a thread (in a view: a thread on the selected item) |
| `alt+y` | In a thread: the board over it (`tab`: the views; `esc` or `alt+y`: close). On home: each view, then back |
| `alt+Y` | In a thread: its own board, its agent and its helpers |
| `alt+1` | The agent that has needed you longest; press again for the next, and once none is left, back where you started |
| `alt+j` / `alt+k` | The next / previous session in Rex's sidebar |
| `alt+h` / `alt+l` | The pane to the left / right |
| `alt+v` / `alt+V` | The focused agent's review / the same, full screen |
| `alt+m` | In a view: a read-only review of the selected item |
| `tab` / `shift+tab` | On home or in a view: the next / previous view |
| `ctrl+q` | Quit the session (asking first while an agent is mid-turn) |

On the board, `enter` or `1`–`9` jumps to a thread, `n` starts one, `x`
closes one (or every one you marked with `space`), `r` renames one, `m`
files one under REVIEWS or back under its repository, `R` restarts its
agent after an update, `a` adopts one (below), `v` opens its review, `s` swaps the card
for the agent's screen, `/` searches, and `?` lists every key. Everything can
be clicked too: the hints under a list are buttons.

## Threads survive crashes and restarts

A thread lasts until you close it. If Rex restarts, you quit with `ctrl+q`, or
the machine restarts while its agent runs, `wvr` brings the session back with
each thread in a session of its own and each agent resuming its conversation. A thread
weaver can't bring back by itself waits on the board under LOST, where `enter`
resumes it.

weaver keeps only threads. To keep an agent you started yourself, *adopt*
it: press `a` on its row, or type `! wvr adopt` into the agent, between
turns, and its conversation becomes a thread in a session of its own. To bring in a conversation that
isn't running (one you ran outside weaver before a reboot, say), press `a`
anywhere else on the board and pick it from your recent Claude Code
conversations.

## Review

Each thread's review is [tuicr](https://github.com/agavra/tuicr) (Rob's
fork of it), in its worktree: the branch since it left its base, commits and uncommitted edits
together, following the agent's edits as it makes them.

- `(` and `)` step through the branch commit by commit.
- `e` on a line opens Neovim there, with your own config; quitting it brings
  the review back where you were.
- `c` comments a line and `v` a range. When you're done, tell the agent to
  read your review: it reads the comments with `tuicr review comments`.
- `q` starts the review again, with any commits made since it opened.

The [guide](docs/guide.md#review) says what it is compared against.

## Configuration

Use `wvr new --agent codex "fix the flaky test"` for one thread or set
`WEAVER_AGENT=codex` for new threads. When both CLIs are installed, the
default is Claude Code. A thread keeps its agent when you resume it.
Choose the model in that CLI. See the [guide](docs/guide.md#settings)
for all settings.

`wvr doctor` checks what weaver depends on and says how to fix anything
missing; `wvr doctor --fix` fixes what it can.

## Documentation

- [Guide](docs/guide.md): weaver in detail, including the session, threads,
  views, the board, reviews, setup and settings.
- `wvr help`: every command.
- [Design](docs/design.md): the contracts between weaver's parts, its files
  and their formats.
- [Decisions](docs/decisions.md): why weaver is the way it is.

## Development

weaver is Go (`cmd/wvr`, `internal/`); its contracts (files, formats, and
what it asks of Rex, tuicr and the agents) are in
[docs/design.md](docs/design.md).

```sh
test/run.sh    # every suite, each on a throwaway Rex server (needs rex, jq and python3)
./install.sh   # build this checkout into ~/.local/bin/wvr, ahead of Homebrew's
```

Remove `~/.local/bin/wvr` to go back to Homebrew's build. The
[guide](docs/guide.md#development) describes each test suite.

## AI use

weaver is built with AI coding agents, Claude Code among them: they write most
of its code, tests and documentation. I direct the work, make the design
decisions, review what lands and use weaver every day. Read the code with
that in mind, and open an issue for anything that looks wrong.

## Credits

The GITHUB view's searches, and the pull request fields they read, come from
[gh-dash](https://github.com/dlvhdr/gh-dash) by Dolev Hadar (MIT). The LINEAR
view's queries, and the issue fields they read, come from
[linear-tui](https://github.com/k1-c/linear-tui) by k1-c (MIT). Reviews are
[tuicr](https://github.com/agavra/tuicr)'s (MIT).

## Licence

MIT: see [LICENSE](LICENSE).
