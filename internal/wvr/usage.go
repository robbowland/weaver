package wvr

import (
	"strings"

	"golang.org/x/term"
)

// usageCol is where Usage's descriptions start.
const usageCol = 31

// UsageHelp is Usage, in weaver's palette at a terminal: commands in ink, what
// they do in grey, the internal ones faint.
func UsageHelp() string {
	if !term.IsTerminal(1) {
		return Usage
	}
	var b strings.Builder
	for l := range strings.SplitSeq(strings.TrimSuffix(Usage, "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "usage:"):
			b.WriteString(CBold + l + COff)
		case len(l) > usageCol && strings.TrimSpace(l[:usageCol]) == "":
			b.WriteString(strings.Repeat(" ", usageCol) + CGrey + l[usageCol:] + COff)
		case len(l) > usageCol && strings.HasPrefix(l[usageCol:], "internal:"):
			b.WriteString(CDim + l + COff)
		case len(l) > usageCol && l[usageCol-1] == ' ' && l[usageCol-2] == ' ':
			b.WriteString(CInk + l[:usageCol] + COff + CGrey + l[usageCol:] + COff)
		default:
			b.WriteString(CInk + l + COff)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// Usage is `wvr help`.
const Usage = `usage: wvr [command]
  (none)                       outside it: start, or show, weaver's Rex session "weaver"
                               ($WEAVER_SESSION); inside it: the dashboard
  start [session]              the same, for another session
  new [task...]                start a thread: a session with its review and an agent, in a new
                               worktree whose branch starts from the remote's default
                               branch, fetched; with no task, a form. Options: --name NAME
                               (else an item's, or its agent's title), --repo DIR,
                               --agent claude|codex (default $WEAVER_AGENT),
                               --branch NAME, --base REF (@: this checkout's HEAD),
                               --here (the current checkout),
                               --edit (write the task in $EDITOR),
                               --from PANE (that agent's repository), --no-focus;
                               --pr REF / --issue REF: from a pull request or issue
                               (a number, owner/name#N, its URL, or a Linear ENG-42),
                               --review: read-only
  close [--yes] [--remove-worktree] [pane-id...]
                               close agents (the focused one) with their reviews and their
                               threads' sessions, after one card; offers to remove a
                               thread's worktree when it is clean and merged or pushed
  hold [pane-id] [note]        put a thread on hold (the focused one): note what's next;
                               its agent and review close, its worktree stays, and it waits
                               under HELD until you resume it
  resume [--all] [which]       threads lost when their session went (a crash, or quit), or
                               held: alone, list them; with a name, number or session id,
                               bring that one back in a session of its own resuming
                               its conversation; --all, every lost one. --forget [--yes] which:
                               drop one
  adopt [pane-id | session-id] make a conversation weaver did not start a thread, kept
                               and brought back as threads are: the agent in this pane
                               (or pane-id), ended between turns, or conversation
                               session-id, resumed in a session of its own; alone, pick
                               one of Claude Code's recent conversations. Outside it,
                               into the weaver session
  rename [pane-id] [name]      call a thread name on the board, its window and Rex's
                               sidebar, in place of its agent's title; with no name, ask;
                               an empty one gives the agent's title back
  title [--new-topic] title    (a thread's agent) call its thread title, unless you named it;
                               --new-topic, for the topic it moved to, in place of yours too
  move [pane-id] [reviews|project]
                               file a thread under REVIEWS on the board, or back under
                               its project; neither, the other one (the board's m)
  branch [pane-id] name        rename a thread's branch (pane-id's, else this agent's)
                               before it is pushed; its worktree keeps its directory
  restart [--all] [--force] [pane-id]
                               start a thread's agent again where it is (after an update),
                               resuming its conversation; --all, every thread's; one
                               mid-turn is left unless --force
  quit [--yes]                 quit this session (outside it, "weaver") with
                               every agent and review in it, after asking; its threads are
                               kept and come back as the weaver session starts again
  hook [--async|--agent NAME]  agent hook (reads the event JSON on stdin)
  review [--full] [pane-id]    open or jump to the review panel (tuicr) of the focused agent
  ls                           live dashboard of the agents in this session
  next                         jump to the next agent that needs you; repeat to cycle
  view [github|linear]         go to a view beside home: GITHUB or LINEAR (one
                               not set up shows how; one you hid shows again)
  status                       agent counts
  gc                           forget agents that are gone, and remove the worktrees
                               weaver left behind
  setup [--dry-run] [--bin PATH]
                               install hooks for the available agents, run by this binary
                               (or PATH), backing up each file
                               it changes; --dry-run shows the changes only
  doctor [--fix]               what weaver works with: there, set up, and how to fix
                               what is not; --fix installs what is missing (Homebrew),
                               sets up the hooks, and offers the sign-ins
  linear login                 sign in to Linear with a personal API key (kept in the
                               macOS Keychain), for the LINEAR view and Linear issues
  version                      weaver's version
`
