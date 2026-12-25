package wvr

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/rex/rextest"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// started is a process start at t as weaver records it (process.Starts):
// ps's lstart in UTC, a day under ten padded.
func started(t time.Time) string { return t.UTC().Format("Mon Jan _2 15:04:05 2006") }

// installClaude makes a claude that agents start ($WEAVER_CLAUDE), last
// changed at at; its path.
func installClaude(t *testing.T, at time.Time) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEAVER_CLAUDE", p)
	return p
}

// An agent runs an older Claude Code when its process started before the
// installed claude last changed, to the second its start is recorded to;
// one whose start is not recorded, or that exited, does not say.
func TestOutdated(t *testing.T) {
	installed := time.Date(2026, 11, 5, 22, 35, 29, 600_000_000, time.UTC)
	for _, c := range []struct {
		r    session.Row
		want bool
	}{
		{session.Row{Pstart: started(installed.Add(-time.Hour))}, true},
		{session.Row{Agent: "codex", Pstart: started(installed.Add(-time.Hour))}, false},
		{session.Row{Pstart: "Thu Nov  5 22:35:28 2026"}, true},
		{session.Row{Pstart: "Thu Nov  5 22:35:29 2026"}, false}, // the same second
		{session.Row{Pstart: started(installed.Add(time.Minute))}, false},
		{session.Row{Pstart: ""}, false},
		{session.Row{Pstart: "garbled"}, false},
		{session.Row{Pstart: started(installed.Add(-time.Hour)), Exited: true}, false},
	} {
		if got := outdated(c.r, installed); got != c.want {
			t.Errorf("outdated(%q, exited %v) = %v, want %v", c.r.Pstart, c.r.Exited, got, c.want)
		}
	}
	if outdated(session.Row{Pstart: started(installed.Add(-time.Hour))}, time.Time{}) {
		t.Error("no claude installed: outdated")
	}
}

// The installed claude is the file its command resolves to, links
// followed, and when that changed.
func TestClaudeInstalled(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	p := installClaude(t, at)
	link := filepath.Join(t.TempDir(), "claude")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEAVER_CLAUDE", link+" --verbose")
	got, when := claudeInstalled()
	if file, _ := filepath.EvalSymlinks(p); got != file || !when.Equal(at) {
		t.Errorf("claudeInstalled() = %s %v, want %s %v", got, when, file, at)
	}
	t.Setenv("WEAVER_CLAUDE", "/nonexistent/claude")
	if _, when := claudeInstalled(); !when.IsZero() {
		t.Errorf("no claude: changed at %v", when)
	}
}

// A restart's message names the version installed: an npm package's, read
// from its package.json, or a native install's, its file's name.
func TestClaudeName(t *testing.T) {
	d := t.TempDir()
	pkg := filepath.Join(d, "node_modules", "@anthropic-ai", "claude-code")
	if err := os.MkdirAll(pkg+"/bin", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pkg+"/package.json", []byte("{\n  \"name\": \"@anthropic-ai/claude-code\",\n  \"version\": \"2.1.330\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		pkg + "/bin/claude.exe":                     "Claude Code 2.1.330",
		d + "/.local/share/claude/versions/2.1.331": "Claude Code 2.1.331",
		d + "/bin/claude":                           "the new Claude Code",
		"":                                          "the new Claude Code",
	} {
		if got := claudeName(path); got != want {
			t.Errorf("claudeName(%s) = %q, want %q", path, got, want)
		}
	}
}

// Of the threads' agents behind an update, those that restart by
// themselves rest (no turn, nothing asked of you, nothing in the
// background, and reported), have for ten minutes, have no helper at work, and are not
// in the session you look at.
func TestRestartable(t *testing.T) {
	now := int64(2_000_000_000)
	installed := time.Unix(now-3600, 0)
	old := started(installed.Add(-time.Hour))
	rest := func(pane mux.PaneID, sess string, f func(*session.Row)) session.Row {
		r := session.Row{Pane: pane, Session: sess, Tnum: 1, State: agent.StateIdle, Since: now - restIdle, Pstart: old, Turn: 1}
		if f != nil {
			f(&r)
		}
		return r
	}
	rows := []session.Row{
		rest("1", "s1", nil),
		rest("2", "s2", func(r *session.Row) { r.Since = now - restIdle + 1 }),
		rest("3", "s3", func(r *session.Row) { r.State = agent.StateWorking }),
		rest("4", "s4", func(r *session.Row) { r.State = agent.StateNeedsYou }),
		rest("5", "s5", func(r *session.Row) { r.State = agent.StateDone }),
		rest("6", "s6", func(r *session.Row) { r.State, r.Seen = agent.StateDone, true }),
		rest("7", "s7", func(r *session.Row) { r.Bg = 1 }),
		rest("8", "s8", func(r *session.Row) { r.Pstart = started(installed.Add(time.Minute)) }),
		rest("9", "shown", nil),
		rest("10", "s10", nil),
		// s10's helper at work.
		rest("11", "s10", func(r *session.Row) { r.Tnum, r.Thread, r.State = 0, 1, agent.StateWorking }),
		rest("12", "s12", func(r *session.Row) { r.Exited = true }),
		rest("13", "s13", func(r *session.Row) { r.State = agent.StateInterrupted }),
		// A helper itself, behind and resting: not a thread's agent.
		rest("14", "s1", func(r *session.Row) { r.Tnum, r.Thread = 0, 1 }),
		rest("15", "s15", func(r *session.Row) { r.Nsub = 1 }),
		// Its agent never reported, long past the time one takes.
		rest("16", "s16", func(r *session.Row) { r.State = agent.StateStarting }),
	}
	got := restartable(rows, now, installed, "shown")
	if want := []mux.PaneID{"1", "6", "13"}; strings.Join(panes(got), " ") != strings.Join(panes(want), " ") {
		t.Errorf("restartable = %v, want %v", got, want)
	}
}

func panes(ps []mux.PaneID) []string {
	var out []string
	for _, p := range ps {
		out = append(out, string(p))
	}
	return out
}

// The session the Rex app shows is its preference, as `defaults export`
// writes it: base64 of a JSON object naming it.
func TestLastFocused(t *testing.T) {
	data := base64.StdEncoding.EncodeToString([]byte(`{"sessionID":"session:01a1"}`))
	prefs := "<plist><dict>\n\t<key>Workspace.lastFocusedSession</key>\n\t<data>\n\t" + data[:10] + "\n\t" + data[10:] + "\n\t</data>\n</dict></plist>"
	if got, ok := lastFocused([]byte(prefs)); got != "session:01a1" || !ok {
		t.Errorf("lastFocused = %q %v, want session:01a1", got, ok)
	}
	if _, ok := lastFocused([]byte("<plist><dict></dict></plist>")); ok {
		t.Error("no preference: a session")
	}
}

// A row says its agent is behind an update (update · R) when R would
// restart it now: a thread's (R restarts no other), not mid-turn, not
// exited (whose fact already says R).
func TestRowSignalsUpdate(t *testing.T) {
	now := int64(2_000_000_000)
	for _, c := range []struct {
		r    session.Row
		fact string
		want string
	}{
		{session.Row{Tnum: 1, State: agent.StateIdle, Turn: 1}, "", "update · R"},
		{session.Row{Tnum: 1, State: agent.StateDone, Seen: true}, "Tidied.", "update · R · Tidied."},
		{session.Row{Tnum: 1, State: agent.StateDone}, "Tidied.", "update · R · Tidied."},
		{session.Row{Tnum: 1, State: agent.StateWorking}, "thinking", "thinking"},
		{session.Row{Tnum: 1, State: agent.StateNeedsYou}, "input", "input"},
		{session.Row{Tnum: 1, State: agent.StateIdle, Exited: true}, "exited · R starts it again, x closes it", "exited · R starts it again, x closes it"},
		// No thread (claude started by hand, a helper): R says "not a
		// thread", so nothing offers it.
		{session.Row{State: agent.StateIdle, Turn: 1}, "", ""},
		{session.Row{Thread: 1, State: agent.StateDone, Seen: true}, "Tidied.", "Tidied."},
	} {
		if got := rowSignals(c.fact, c.r, now, threadPR{}, true); got != c.want {
			t.Errorf("rowSignals(%q, %s) = %q, want %q", c.fact, c.r.State, got, c.want)
		}
	}
	if got := rowSignals("", session.Row{State: agent.StateIdle}, now, threadPR{}, false); got != "" {
		t.Errorf("not behind: %q", got)
	}
}

// The board says which agents run an older Claude Code than the one
// installed.
func TestBoardUpdateMarker(t *testing.T) {
	t.Setenv("COLUMNS", "120")
	t.Setenv("COLOR", "")
	e, agents, lost, now := boardScene(t)
	installed := time.Unix(now-1800, 0)
	installClaude(t, installed)
	for i := range agents {
		switch agents[i].Title {
		case "Board sections", "Background start":
			agents[i].Pstart = started(installed.Add(-time.Hour))
		case "Oldest":
			agents[i].Pstart = started(installed.Add(time.Minute))
		}
	}
	got := e.board(true, agents, lost, now)
	for title, want := range map[string]string{
		"Board sections":   "[ ] | Board sections | update · R | board | 40m",
		"Background start": "[/] | Background start | running tests | main | 2m",
		"Oldest":           "[ ] | Oldest | oldest | 3d",
	} {
		for l := range strings.SplitSeq(got, "\n") {
			if strings.Contains(l, title) {
				if l = spaced(l); l != want {
					t.Errorf("%s's row: %q, want %q", title, l, want)
				}
			}
		}
	}
}

// An idle thread's agent behind an update restarts by itself onto the new
// one, as R restarts it, saying so where you are; not while you look at
// its session, and not when weaver cannot tell where you look.
func TestRestartUpdated(t *testing.T) {
	e, p, sid, _ := threadToClose(t)
	home := e.RexHere
	installClaude(t, time.Now().Add(-time.Minute))
	long := time.Now().Add(-time.Hour)
	// (No pid: the test's own process is not the one that started then.)
	store.UpdateState(e.StateFile(p), func(r *agent.Record) {
		r.State, r.Since, r.ProcStart, r.Pid = agent.StateIdle, json.Number(strconv.FormatInt(long.Unix(), 10)), started(long), ""
	})
	restarted := func() bool { st, _ := store.ReadState(e.StateFile(p)); return st.ProcStart == "" }
	t.Cleanup(func() { shownSession = appSession })

	// You look at it: left.
	shownSession = func() (string, bool) { return sid, true }
	e.restartUpdated()
	if restarted() {
		t.Fatal("restarted the agent of the session you look at")
	}
	// Where you look is not known: left.
	shownSession = func() (string, bool) { return "", false }
	e.restartUpdated()
	if restarted() {
		t.Fatal("restarted not knowing where you look")
	}
	// You look at home: restarted, and said there.
	shownSession = func() (string, bool) { return home, true }
	e.restartUpdated()
	if !restarted() {
		t.Fatal("an idle agent behind an update was not restarted")
	}
	if got, want := messages(t, home), "weaver: restarted 01 onto the new Claude Code"; got != want {
		t.Errorf("home said %q, want %q", got, want)
	}
}

// A restart Rex refuses leaves its agent as it was: still named in its
// state, so its row still says it is behind an update, and the tender
// tries again.
func TestRestartRefusedKeepsAgent(t *testing.T) {
	e, _, _, _ := threadToClose(t)
	const p = mux.PaneID("9999") // no pane of Rex's
	if err := store.Write(e.ThreadFile(p), store.Thread{Num: 2, Name: "gone", SessionID: "conv2", Created: 78}); err != nil {
		t.Fatal(err)
	}
	long := started(time.Now().Add(-time.Hour))
	idle := agent.Record{Agent: agent.Claude, State: agent.StateIdle, SessionID: "conv2", Pid: "4242", ProcStart: long, TS: 5}
	if err := store.Write(e.StateFile(p), idle); err != nil {
		t.Fatal(err)
	}
	// Forced: a look at the rows would take the pane's agent for gone.
	if err := e.Restart([]string{"--force", string(p)}); err == nil {
		t.Fatal("restarted an agent in a pane Rex does not have")
	}
	st, _ := store.ReadState(e.StateFile(p))
	if st.Pid != "4242" || st.ProcStart != long || st.TS != 5 {
		t.Errorf("after a refused restart: pid %q, start %q, ts %d; want 4242, %q, 5", st.Pid, st.ProcStart, st.TS, long)
	}
}

// An agent is never started again in your home directory, where Rex puts
// one whose directory has gone.
func TestRestartRefusedWithItsDirectoryGone(t *testing.T) {
	e, p, _, _ := threadToClose(t)
	store.UpdateState(e.StateFile(p), func(r *agent.Record) { r.State, r.StartCwd = agent.StateIdle, "/gone/demo" })
	if err := e.Restart([]string{"--force", string(p)}); err == nil || !strings.Contains(err.Error(), "its directory /gone/demo is gone") {
		t.Errorf("restarted with nowhere to work: %v", err)
	}
}

// With no row to say whether the agent is mid-turn, Rex not answering, only
// a forced restart goes on.
func TestRestartRefusedWithNoRow(t *testing.T) {
	e, p, _, _ := threadToClose(t)
	e.Restarting(e.StateFile(p))
	rextest.NoRex(t)
	if _, err := e.restartAgent(p, false); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Errorf("not forced: %v, want a refusal that names --force", err)
	}
}

// Esc stops a turn, not what it left running in the background, which a
// restart would end.
func TestRestartLeavesBackgroundWork(t *testing.T) {
	e, p, _, _ := threadToClose(t)
	if !store.UpdateState(e.StateFile(p), func(r *agent.Record) { r.State, r.Background = agent.StateInterrupted, 1 }) {
		t.Fatal("no state")
	}
	err := e.Restart([]string{string(p)})
	if st, _ := store.ReadState(e.StateFile(p)); err != nil || st.Background != 1 || st.Pid == "" {
		t.Errorf("with a task in the background: %v, its state %+v; want it left at work", err, st)
	}
}
