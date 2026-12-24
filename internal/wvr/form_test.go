package wvr

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/rex/rextest"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// A fetch's pid left behind (its wvr _fetch killed, the machine shut down)
// is no fetch once another process has that pid: the form neither waits
// on it nor, when the wait ends, ends that process's group.
func TestFetchPidTakenAgain(t *testing.T) {
	dir := t.TempDir()
	repo := dir + "/repo"
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	e := &Env{&session.Env{StateDir: dir + "/state", Self: "/usr/bin/false"}}
	// Another process, a group of its own, now has the pid the fetch had.
	other := exec.Command("/bin/sleep", "60")
	other.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = other.Wait(); close(ended) }()
	t.Cleanup(func() { _ = other.Process.Kill(); <-ended })
	f := e.fetchFile(repo)
	if err := os.MkdirAll(dir+"/state/fetch", 0o755); err != nil {
		t.Fatal(err)
	}
	// As the fetch recorded itself: its pid, and when it started.
	if err := os.WriteFile(f+".pid", []byte(strconv.Itoa(other.Process.Pid)+"\nMon Jan  1 00:00:00 2001\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	e.fetchWait(repo, 500*time.Millisecond)
	if took := time.Since(start); took >= 500*time.Millisecond {
		t.Errorf("waited %v on a pid another process has", took.Round(10*time.Millisecond))
	}
	select {
	case <-ended:
		t.Error("the process that took the fetch's pid was ended")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestNewRejectsUnknownAgent(t *testing.T) {
	err := new(Env).New([]string{"--agent", "other", "do this"})
	if err == nil || !strings.Contains(err.Error(), "claude or codex") {
		t.Fatalf("wvr new --agent other: %v", err)
	}
}

// wvr new from a shell outside weaver's session starts the thread in
// weaver's session, from the directory it runs in; with weaver's not
// running, it says so.
func TestNewOutsideTheSession(t *testing.T) {
	e, home := outside(t)
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.email=t@e", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	t.Chdir(repo)
	if err := e.New([]string{"--here", "--no-focus", "say hello"}); err != nil {
		t.Fatalf("wvr new outside: %v", err)
	}
	recs := e.openingRecords()
	if e.Session != "demo" || e.RexID != home.ID || len(recs) != 1 {
		t.Fatalf("wvr new outside: in %q (%s), %d threads opening; want demo (%s), one", e.Session, e.RexID, len(recs), home.ID)
	}
	if th, err := store.ReadThread(recs[0]); err != nil || th.Worktree != repo || th.Task != "say hello" {
		t.Errorf("its thread: %+v (%v), want say hello in %s", th, err, repo)
	}
	if err := home.Quit(); err != nil {
		t.Fatal(err)
	}
	e = &Env{&session.Env{StateDir: e.StateDir, SockDir: e.SockDir, ClaudeDir: e.ClaudeDir, Self: e.Self}}
	if err := e.New([]string{"--here", "--no-focus", "say hello"}); err == nil || !strings.Contains(err.Error(), "no Rex session demo of weaver's is running") {
		t.Errorf("wvr new with weaver's not running: %v, want it said", err)
	}
}

// A thread the form started in the background that could not be made
// keeps its task, whole, in behind.log with why, and the message names
// it: the form that had the task has gone, and a message holds a line of
// it at most.
func TestBehindKeepsAFailedTask(t *testing.T) {
	rextest.NoRex(t)
	dir := t.TempDir()
	e := &Env{&session.Env{StateDir: dir + "/state", LostDir: dir + "/lost", SockDir: dir + "/sock",
		ClaudeDir: dir + "/claude", Self: "/usr/bin/true", Session: "demo"}}
	task := "a task longer than any message has room for, which says what to do\nand goes on to a second line"
	// Here, in a directory, with no Rex to open its session in.
	if err := e.startBehind(task, form{Where: WhereHere, Here: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	jobs, _ := filepath.Glob(e.StateDir + "/behind.*.*")
	if len(jobs) != 1 {
		t.Fatalf("the job files: %v, want one", jobs)
	}
	if err := e.Behind([]string{jobs[0]}); err == nil {
		t.Fatal("a thread made with no Rex")
	}
	b, _ := os.ReadFile(e.behindLog())
	if !strings.Contains(string(b), task+"\n") || !strings.Contains(string(b), "in Rex") {
		t.Errorf("behind.log: %q, want the task whole and why", b)
	}
	if _, err := os.Stat(jobs[0]); !os.IsNotExist(err) {
		t.Errorf("the job file, its task kept in the log: %v, want it gone", err)
	}
}

func TestDefaultAgent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("WEAVER_AGENT", "")
	t.Setenv("WEAVER_CLAUDE", "")
	for _, name := range []string{"codex", "claude"} {
		if err := os.Symlink("/usr/bin/true", dir+"/"+name); err != nil {
			t.Fatal(err)
		}
		if got := defaultAgent(); string(got) != name {
			t.Errorf("%s installed, chose %s", name, got)
		}
	}
	t.Setenv("WEAVER_AGENT", "codex")
	if got := defaultAgent(); got != "codex" {
		t.Errorf("explicit default: %s", got)
	}
}

// shownForm is the form for fm on a terminal w x h, its rows made.
func shownForm(t *testing.T, fm *form, w, h int) *formBox {
	t.Helper()
	e := &Env{&session.Env{StateDir: t.TempDir()}}
	m := &formBox{e: e, fm: fm, task: taskBox(formGhost(*fm)), at: inTask}
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	m.makeRows()
	return m
}

// makeRows makes the rows here and now, in place of any being made.
func (m *formBox) makeRows() {
	m.making = false
	m.show(m.refresh()().(formRows))
}

func (m *formBox) typeText(s string) {
	for _, r := range s {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

// The form's text box: enter starts the thread, shift+enter starts it in
// the background, and alt+enter is a new line, as an agent's prompt has it. A form with nothing to do says so and stays.
func TestFormTask(t *testing.T) {
	fm := &form{Agent: agent.Claude, Where: WhereHere, Here: t.TempDir()}
	t.Setenv("WEAVER_CLAUDE", "/usr/bin/true")
	m := shownForm(t, fm, 110, 28)
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	m.Update(enter)
	if m.end != formOpen || m.errs == "" {
		t.Fatalf("enter with no task: ended %v, says %q; want it open, saying why", m.end, m.errs)
	}
	m.typeText("one")
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt})
	m.typeText("two")
	if m.end != formOpen || m.errs != "" || m.text() != "one\ntwo" {
		t.Fatalf("after alt+enter: ended %v, says %q, task %q; want it open with two lines", m.end, m.errs, m.text())
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	if m.end != formStartedBehind {
		t.Errorf("shift+enter: ended %v, want started in the background", m.end)
	}
	m.end = formOpen
	if m.Update(enter); m.end != formStarted {
		t.Errorf("enter: ended %v, want started", m.end)
	}
}

// Nothing on the form moves as you type or go between its choices, and
// enter, or a click, on a choice changes it with the task left alone.
func TestFormHoldsStill(t *testing.T) {
	fm := &form{Agent: agent.Claude, Branch: "fix", Where: WhereWorktree}
	m := shownForm(t, fm, 110, 28)
	where := func() string {
		s := m.layout()
		agentLine := 0
		for y, row := range s.rowAt {
			if m.rows[row-1].id == "agent" {
				agentLine = y
			}
		}
		return fmt.Sprint(agentLine, s.footer, strings.Index(ansi.Strip(hintLine(m.hints(), formGap)), "esc"))
	}
	before := where()
	m.typeText("a task\nof some lines\nand another")
	for m.at == inTask || m.rows[m.at].id != "agent" {
		m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	}
	if after := where(); after != before {
		t.Errorf("the agent row, footer and esc hint went from %s to %s", before, after)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.makeRows()
	if fm.Agent != agent.Codex || fm.Branch != "fix" || !strings.Contains(m.rows[m.at].col, "codex") || m.end != formOpen {
		t.Errorf("enter on the agent: %+v, row %q; want codex on fix, the form open", fm, m.rows[m.at].col)
	}
	for y, row := range m.layout().rowAt {
		if m.rows[row-1].id == "agent" {
			m.Update(tea.MouseClickMsg{X: 20, Y: y})
		}
	}
	if fm.Agent != agent.Claude || m.text() == "" {
		t.Errorf("a click on the agent: %s, task %q; want claude, the task kept", fm.Agent, m.text())
	}
	// Every line fits the terminal, however small.
	for _, size := range [][2]int{{110, 28}, {80, 24}, {60, 16}, {30, 8}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) != size[1] {
			t.Errorf("%v: %d lines", size, len(lines))
		}
		for _, l := range lines {
			if w := ansi.StringWidth(l); w != size[0] {
				t.Errorf("%v: a line %d wide: %q", size, w, ansi.Strip(l))
			}
		}
	}
}

// Past the threads you mean to have open, and with some held, the form
// says so; else nothing.
func TestFormNudge(t *testing.T) {
	dir := t.TempDir()
	e := &Env{&session.Env{StateDir: dir, LostDir: dir + "/lost", SKey: "rex-demo"}}
	if got := ansi.Strip(e.formNudge()); got != "" {
		t.Errorf("nothing open or held: %q", got)
	}
	for _, f := range []string{"/rex-demo_1.thread", "/rex-demo_2.thread"} {
		if err := os.WriteFile(dir+f, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("WEAVER_WIP", "1")
	if got, want := ansi.Strip(e.formNudge()), "2 threads open, past your 1: h on the board holds one, x closes one"; got != want {
		t.Errorf("past the limit: %q, want %q", got, want)
	}
	t.Setenv("WEAVER_WIP", "5")
	held := map[string]any{"lost": 1, "held": 1, "skey": "rex-demo",
		"state": map[string]string{"session_id": "sid"}, "thread": map[string]string{"task": "t", "worktree": dir}}
	if err := store.Write(e.LostDir+"/rex-demo_sid.json", held); err != nil {
		t.Fatal(err)
	}
	if got, want := ansi.Strip(e.formNudge()), "1 held on the board: ⏎ on one there resumes it"; got != want {
		t.Errorf("one held: %q, want %q", got, want)
	}
}
