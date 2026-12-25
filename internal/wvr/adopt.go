package wvr

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/git"
	"github.com/robbowland/weaver/internal/items"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/oneline"
	"github.com/robbowland/weaver/internal/process"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// Adopting: a conversation weaver did not start becomes a thread, kept as
// threads are (lost with its session, brought back as weaver starts). An
// agent you started by hand, and a conversation that runs nowhere, resume
// in a thread's session of its own.

const adoptUsage = "usage: wvr adopt [pane-id | session-id]"

// Adopt is `wvr adopt [PANE | SESSION-ID]`: the agent in PANE, else the
// one in this pane, made a thread from its pane; conversation SESSION-ID
// (or its first 4+ characters) resumed as a thread; with neither, a picker
// of Claude Code's recent conversations. Outside it, into the weaver
// session.
func (e *Env) Adopt(args []string) error {
	if len(args) > 1 || len(args) == 1 && strings.HasPrefix(args[0], "-") {
		return errors.New(adoptUsage)
	}
	// From a terminal outside it, into the weaver session.
	if err := e.toWeaverSession(); err != nil {
		return err
	}
	which := arg(args, 0)
	var msg string
	var err error
	picked := false
	switch p, ok := e.paneArg(which); {
	case ok:
		msg, err = e.adoptPane(p)
	case which != "":
		msg, err = e.adoptConversation(which)
	case e.MyPane != "" && files.Exists(e.StateFile(e.MyPane)):
		msg, err = e.adoptPane(e.MyPane)
	default:
		sid := e.pickConversation()
		if sid == "" {
			return cli.ErrCancelled
		}
		picked = true
		msg, err = e.adoptConversation(sid)
	}
	if err != nil {
		if picked {
			// The picker's popup closes as this ends: said on the status line.
			e.Mux().Say(4000, "weaver: "+err.Error())
		}
		return err
	}
	fmt.Println(msg)
	return nil
}

// parsePane is s as a pane, as every pane argument of a command reads
// one: a number, or the id of a Rex block weaver numbered ($REX_BLOCK, the
// one an agent has); false for anything else.
func (e *Env) parsePane(s string) (mux.PaneID, bool) {
	if rex.IsBlock(s) {
		return rex.PaneOf(e.RexDir(), s)
	}
	return mux.ParsePane(s)
}

// errNoPane is a command's pane argument naming no pane, which it refuses
// rather than act on another.
func errNoPane(arg string) error { return fmt.Errorf("no pane %s", arg) }

// paneArg is which as a pane (parsePane), where it may be something else
// too. Pane numbers have no length (they grow with each Rex block weaver
// meets), but a number of sidPrefix digits or more could be the start of a
// session id (adopt's) or a name (rename's): it is a pane only when weaver
// follows an agent there.
func (e *Env) paneArg(which string) (mux.PaneID, bool) {
	p, ok := e.parsePane(which)
	if !ok || rex.IsBlock(which) || len(p) < sidPrefix {
		return p, ok
	}
	return p, e.agentOf(p) == p
}

// leadingPane splits the arguments of `[PANE] [WORDS...]` (rename's name,
// hold's note): the pane the first one is (paneArg), and the words after
// it; with none, all of them are words. A block id weaver gave no number
// is refused: it is never a word.
func (e *Env) leadingPane(args []string) (mux.PaneID, []string, error) {
	if len(args) == 0 {
		return "", args, nil
	}
	if p, ok := e.paneArg(args[0]); ok {
		return p, args[1:], nil
	}
	if rex.IsBlock(args[0]) {
		return "", nil, errNoPane(args[0])
	}
	return "", args, nil
}

// threadArg reads the arguments of a command on one thread, `[PANE]
// [WORDS...]` as usage says: its agent's pane, PANE's or else the one this
// pane belongs to (the agent's, or its review panel's), in weaver's session;
// its record; and the words.
func (e *Env) threadArg(usage string, args []string) (mux.PaneID, store.Thread, []string, error) {
	if err := e.toWeaverSession(); err != nil {
		return "", store.Thread{}, nil, err
	}
	p, words, err := e.leadingPane(args)
	if err != nil {
		return "", store.Thread{}, nil, err
	}
	if p == "" && e.MyPane != "" {
		p = e.agentOf(e.MyPane)
	}
	if p == "" {
		return "", store.Thread{}, nil, errors.New("no agent runs here: wvr " + usage)
	}
	th, err := store.ReadThread(e.ThreadFile(p))
	if err != nil {
		return "", store.Thread{}, nil, e.notThread(p)
	}
	return p, th, words, nil
}

// sidPrefix is the fewest characters of a session id that name it.
const sidPrefix = 4

// adoptPane makes the agent in pane p, which weaver follows but did not
// start, a thread: its agent ends with its pane, between turns and with
// nothing in the background (one process to a conversation), and its
// conversation resumes in a thread's session of its own. What would stop
// that is found while the agent still runs. Its pane gone, the conversation
// is a lost thread until it is resumed, which waits for an agent slow to exit.
// Typed into the agent (`! wvr adopt`), this runs in the pane that goes: the
// rest is done from outside it.
func (e *Env) adoptPane(p mux.PaneID) (string, error) {
	st, err := store.ReadState(e.StateFile(p))
	if err != nil {
		return "", fmt.Errorf("weaver follows no agent in pane %s", p)
	}
	sid := oneline.Line(st.SessionID)
	pid, start := oneline.Line(string(st.Pid)), oneline.Line(st.ProcStart)
	switch {
	case st.State == agent.StateEnded || pid != "" && !process.StillRuns(pid, start, nil):
		return "", fmt.Errorf("its agent has ended: `wvr adopt %s` resumes its conversation as a thread", cmp.Or(sid, "SESSION-ID"))
	case sid == "":
		return "", errors.New("its agent has not said which conversation it is in yet")
	}
	if th, err := store.ReadThread(e.ThreadFile(p)); err == nil {
		return "", fmt.Errorf("%s is thread %d already", cmp.Or(oneline.Line(th.Name), "it"), th.Num)
	}
	// As the board says it: Esc ends a turn, and no hook says so.
	r, now, ok := e.RowOf(p)
	switch {
	case !ok:
		return "", errors.New("cannot tell whether its turn is under way")
	case r.MidTurn(now):
		return "", errors.New("its turn is under way: adopt it once it is done")
	case r.BackgroundWork():
		// Its pane goes, and what runs in it with it.
		return "", errors.New("its background work is under way: adopt it once that is done")
	}
	c, err := e.findConversation(sid)
	if err != nil {
		return "", err
	}
	lo := e.asThread(c)
	if dir := lo.Dir(); !files.IsDir(dir) {
		return "", fmt.Errorf("its directory %s is gone", tildify(dir))
	}
	if p == e.MyPane {
		if err := e.outside("adopt", sid); err != nil {
			return "", err
		}
		return "weaver: its agent ends here, and its conversation resumes in a thread's session", nil
	}
	panes, ok := e.Panes()
	if !ok {
		return "", errors.New("could not list the panes: Rex did not answer")
	}
	if err := e.end(e.closingOf(p, panes)); err != nil {
		return "", err
	}
	lo.State.Pid, lo.State.ProcStart = st.Pid, st.ProcStart
	lost, ok := e.KeepLost(lo)
	if !ok {
		return "", fmt.Errorf("could not save it as a thread: `wvr adopt %s` tries again", sid)
	}
	msg, err := e.threadRestore(lost, false)
	e.PushStatusAndLabels()
	return msg, err
}

// asThread is conversation c as a thread weaver has yet to open.
func (e *Env) asThread(c conversation) store.Lost {
	repo, _, _ := git.RepoOf(c.Start)
	name := cmp.Or(items.Slugify(c.Title), c.Branch, "thread-"+time.Now().Format("150405"))
	return c.lost(e.SKey, name, repo, time.Now().Unix())
}

func matchesSession(sid, which string) bool {
	return sid != "" && (sid == which || len(which) >= sidPrefix && strings.HasPrefix(sid, which))
}

func selectLost(rows []session.LostRow, which string, byName bool) (session.LostRow, error) {
	id := session.IsLostID(which)
	var found session.LostRow
	n := 0
	for _, r := range rows {
		match := which == r.Target
		if !id {
			match = match || matchesSession(r.Sid, which) || byName && (r.Name == which || r.Num == which)
		}
		if match {
			found = r
			n++
		}
	}
	if n > 1 {
		return session.LostRow{}, fmt.Errorf("%s names %d lost threads: use the ID from wvr resume", which, n)
	}
	return found, nil
}

// adoptConversation makes conversation which (its session id, or its
// first 4+ characters) a thread: one a session lost is resumed as lost
// threads are; one an agent here runs is adopted from its pane
// (adoptPane); one that runs nowhere is resumed (resumeThread).
func (e *Env) adoptConversation(which string) (string, error) {
	lost, err := selectLost(e.LostRows(), which, false)
	if err != nil {
		return "", err
	}
	if lost.File != "" && which == lost.Target {
		return e.threadRestore(lost.File, false)
	}
	var pane mux.PaneID
	var sid string
	for _, f := range e.SessionFiles("json") {
		st, err := store.ReadState(f)
		if err != nil || st.State == agent.StateEnded || !matchesSession(st.SessionID, which) {
			continue
		}
		// The agent of a thread lost can run on after its pane.
		if pane != "" || lost.File != "" && st.SessionID != lost.Sid {
			return "", fmt.Errorf("%s names multiple agents: give a full ID", which)
		}
		pane, sid = session.PaneOfFile(f), st.SessionID
	}
	if lost.File == "" && pane == "" {
		return e.resumeThread(which)
	}
	// The same Claude conversation may also have a transcript.
	for _, f := range e.transcripts(which) {
		id := strings.TrimSuffix(filepath.Base(f), ".jsonl")
		if id != sid && id != lost.Sid {
			return "", fmt.Errorf("%s names multiple conversations: give a full ID", which)
		}
	}
	if lost.File != "" {
		return e.threadRestore(lost.File, false)
	}
	return e.adoptPane(pane)
}

// resumeThread resumes conversation which (its session id, or its first
// 4+ characters), which runs nowhere, as a thread in a session of its own,
// in the directory it started in.
func (e *Env) resumeThread(which string) (string, error) {
	c, err := e.findConversation(which)
	if err != nil {
		return "", err
	}
	if pid := session.ClaudeRunning(e.ClaudeDir)[c.ID]; pid != "" {
		return "", fmt.Errorf("%s runs in Claude Code (pid %s) outside this session: /exit it there, then adopt it", cmp.Or(c.Title, c.ID), pid)
	}
	msg, err := e.threadReopen(e.asThread(c), "", false)
	if err != nil {
		return "", err
	}
	e.PushStatusAndLabels()
	return msg, nil
}

// adoptRows is how many of the newest conversations the picker offers.
const adoptRows = 80

// pickConversation picks one of Claude Code's recent conversations that is
// not a thread here already: its session id, "" for none.
func (e *Env) pickConversation() string {
	threads := map[string]bool{}
	for _, f := range e.SessionFiles("thread") {
		if t, err := store.ReadThread(f); err == nil {
			threads[t.SessionID] = true
		}
		if s, err := store.ReadState(strings.TrimSuffix(f, ".thread") + ".json"); err == nil {
			threads[s.SessionID] = true
		}
	}
	running := session.ClaudeRunning(e.ClaudeDir)
	now := time.Now().Unix()
	var b strings.Builder
	n := 0
	for _, f := range e.transcripts("") {
		if n == adoptRows {
			break
		}
		c, err := readConversation(f)
		if err != nil || c.Title == "" || threads[c.ID] {
			continue
		}
		n++
		w := git.WhereOf(cmp.Or(c.Cwd, c.Start))
		where := w.Repo
		if c.Branch != "" && c.Branch != "HEAD" {
			where += "/" + c.Branch
		}
		mark := ""
		if running[c.ID] != "" {
			mark = "  " + CDim + "running" + COff
		}
		// Its session id last, dim: searched for, as typed or pasted.
		fmt.Fprintf(&b, "%s\t%s  %s%s %4s%s%s  %s%s%s\n", c.ID, oneline.Fit(c.Title, 46), CGrey, oneline.Fit(where, 26), age(now-c.Mod), COff, mark,
			CDim, c.ID, COff)
	}
	if n == 0 {
		e.Mux().Say(3000, "weaver: no conversation to adopt")
		return ""
	}
	out := e.pick(b.String(), formLabel("ADOPT"), "adopt", "a conversation, or its session id", "")
	query, picked, _ := strings.Cut(out, "\n")
	if v, _, _ := strings.Cut(picked, "\t"); v != "" {
		return v
	}
	// None listed matches: a session id (or its first 4+ characters) is
	// looked for among them all.
	if q := strings.TrimSpace(query); sessionIDish(q) {
		return q
	}
	return ""
}

// sessionIDish: could s be a session id, or the first 4+ characters of one?
func sessionIDish(s string) bool {
	return len(s) >= sidPrefix && strings.Trim(s, "0123456789abcdefABCDEF-") == ""
}
