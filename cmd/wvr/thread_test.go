package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/rex/rextest"
)

// weaver is a weaver session on a Rex server of the test's own, with what
// yours has around it: a repository, Claude Code's directory, and a claude
// that reports as Claude Code does. A test drives it by wvr's commands, and
// looks at what they say and at which agents run, never at weaver's files.
type weaver struct {
	t               *testing.T
	dir, repo, name string
	env             []string        // what everything here runs with
	home            string          // home's Rex session
	stop            func()          // stops the Rex server, as a restart of the Mac does
	seen            map[string]bool // the agents started has given, by their files
}

func startWeaver(t *testing.T) *weaver {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wvr") // short: sockets live in it
	if err != nil {
		t.Fatal(err)
	}
	dir, _ = filepath.EvalSymlinks(dir)
	w := &weaver{t: t, dir: dir, repo: dir + "/repo", name: "wvr-test-" + filepath.Base(dir), seen: map[string]bool{}}
	t.Cleanup(func() {
		// What weaver does in the background goes on for a moment after its
		// Rex has stopped, and writes here.
		w.until("weaver's programs to end", func() bool { return exec.Command("pgrep", "-qf", dir+"/bin/").Run() != nil })
		left, _ := filepath.Glob(fmt.Sprintf("/tmp/weaver-%d/%s.*", os.Getuid(), rex.Key(w.name)))
		for _, f := range append(left, dir) {
			os.RemoveAll(f)
		}
	})
	for _, d := range []string{"/rex", "/claude/started", "/claude/sessions", "/claude/projects/repo"} {
		if err := os.MkdirAll(dir+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	err = errors.Join(os.Symlink(programs, dir+"/bin"),
		os.WriteFile(dir+"/gitconfig", []byte("[user]\n\tname = t\n\temail = t@e\n"), 0o644))
	if err != nil {
		t.Fatal(err)
	}
	yours := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "WEAVER_") || strings.HasPrefix(kv, "REX_") && !strings.HasPrefix(kv, "REX_BIN_DIR=")
	})
	w.env = slices.Concat(yours, rextest.At(dir+"/rex"), []string{"PATH=" + dir + "/bin:" + os.Getenv("PATH"), "HOME=" + dir,
		"GIT_CONFIG_GLOBAL=" + dir + "/gitconfig", "XDG_STATE_HOME=" + dir + "/state", "XDG_CONFIG_HOME=" + dir + "/config",
		"XDG_DATA_HOME=" + dir + "/data", "XDG_CACHE_HOME=" + dir + "/cache", "CLAUDE_CONFIG_DIR=" + dir + "/claude",
		"CODEX_HOME=" + dir + "/codex", "TERM=xterm-256color", "WEAVER_SESSION=" + w.name, "WEAVER_SELF_SETUP=0",
		"WEAVER_CLAUDE=" + dir + "/bin/claude", "WEAVER_TUICR=" + dir + "/bin/tuicr"})
	w.git(dir, "init", "-q", "-b", "main", w.repo)
	w.git(w.repo, "commit", "-q", "--allow-empty", "-m", "init")
	w.start()
	return w
}

// start starts the Rex server, with settings of yours, and weaver in it, as
// you do after the last one stopped.
func (w *weaver) start(settings ...string) {
	w.t.Helper()
	w.env = append(w.env, settings...)
	w.stop = rextest.Run(w.t, rex.Bin(), w.dir+"/rex", w.env)
	w.open()
}

// open is `wvr` in a terminal: weaver's session, made when it is not there.
func (w *weaver) open() {
	w.t.Helper()
	w.home = ""
	w.wvr("start")
	w.until("one home session", func() bool {
		var list struct {
			Sessions []struct {
				ID    string `json:"session_id"`
				Label string `json:"label"`
			} `json:"sessions"`
		}
		if json.Unmarshal([]byte(w.rex("api", "call", "session.list", "{}")), &list) != nil {
			return false
		}
		homes := 0
		for _, s := range list.Sessions {
			if s.Label == w.name {
				w.home = s.ID
				homes++
			}
		}
		return homes == 1
	})
}

func (w *weaver) git(dir string, args ...string) string {
	w.t.Helper()
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	c.Env = w.env
	out, err := c.CombinedOutput()
	if err != nil {
		w.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// run runs a program in the repository, in home's session or as env says.
func (w *weaver) run(env []string, name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	c.Dir = w.repo
	c.Env = slices.Concat(w.env, []string{"REX_SESSION=" + w.home}, env)
	out, err := c.CombinedOutput()
	return string(out), err
}

// wvr is what `wvr args...` says; one that fails fails the test.
func (w *weaver) wvr(args ...string) string {
	w.t.Helper()
	out, err := w.run(nil, w.dir+"/bin/wvr", args...)
	if err != nil {
		w.t.Fatalf("wvr %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// refused is what `wvr args...` says as it fails.
func (w *weaver) refused(args ...string) string {
	w.t.Helper()
	out, err := w.run(nil, w.dir+"/bin/wvr", args...)
	if err == nil {
		w.t.Fatalf("wvr %s: not refused\n%s", strings.Join(args, " "), out)
	}
	return out
}

func (w *weaver) until(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	w.t.Fatalf("waited 10 s for %s\n%s", what, w.screens())
}

// rex is what `rex args...` prints, also as it fails, as while a session goes.
func (w *weaver) rex(args ...string) string {
	out, _ := w.run(nil, rex.Bin(), append([]string{"--autostart=false"}, args...)...)
	return out
}

// terminals are session's, by their blocks' ids: home's first is the board.
func (w *weaver) terminals(session string) (blocks []string) {
	view := w.rex("api", "call", "session.view", `{"session_id":"`+session+`"}`)
	for _, m := range blockID.FindAllStringSubmatch(view, -1) {
		blocks = append(blocks, m[1])
	}
	return blocks
}

var (
	blockID   = regexp.MustCompile(`"block_id": ?"([^"]+)"`)
	sessionID = regexp.MustCompile(`"session_id": ?"([^"]+)"`)
)

// screens is what each terminal of the test's Rex shows, and what weaver
// logged, for a failure.
func (w *weaver) screens() string {
	var b strings.Builder
	log, _ := os.ReadFile(w.dir + "/state/weaver/hook.log")
	fmt.Fprintf(&b, "--- hook.log\n%s\n", log)
	for _, s := range sessionID.FindAllStringSubmatch(w.rex("api", "call", "session.list", "{}"), -1) {
		for _, x := range w.terminals(s[1]) {
			fmt.Fprintf(&b, "--- %s %s\n%s\n", s[1], x, w.rex("capture", "-s", s[1], "-b", x, "--trim"))
		}
	}
	return b.String()
}

// agent is one start of the test's claude: what it was started with, and
// where. ID is its conversation; Resumed whether it was asked to resume it.
type agent struct {
	w                       *weaver
	Pid                     int
	ID, Dir, Session, Block string
	Prompt                  string
	Resumed                 bool
}

// started is an agent that started, each given once.
func (w *weaver) started() *agent {
	w.t.Helper()
	a := &agent{w: w}
	w.until("an agent to start", func() bool {
		fs, _ := filepath.Glob(w.dir + "/claude/started/*.json")
		i := slices.IndexFunc(fs, func(f string) bool { return !w.seen[f] })
		if i < 0 {
			return false
		}
		w.seen[fs[i]] = true
		b, err := os.ReadFile(fs[i])
		return err == nil && json.Unmarshal(b, a) == nil
	})
	return a
}

// thread is a new thread's agent.
func (w *weaver) thread(args ...string) *agent {
	w.t.Helper()
	w.wvr(append([]string{"new", "--no-focus"}, args...)...)
	return w.started()
}

func (a *agent) runs() bool { return syscall.Kill(a.Pid, 0) == nil }

func (a *agent) ended() bool { return !a.runs() }

// wvr is `wvr args...` typed into the agent (`! wvr ...`).
func (a *agent) wvr(args ...string) string {
	a.w.t.Helper()
	out, err := a.w.run([]string{"REX_SESSION=" + a.Session, "REX_BLOCK=" + a.Block}, a.w.dir+"/bin/wvr", args...)
	if err != nil {
		a.w.t.Fatalf("! wvr %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// hold puts a's thread on hold from its own pane, which another process
// finishes, and waits till it is held.
func (a *agent) hold(note string) {
	a.w.t.Helper()
	a.wvr("hold", note)
	a.w.until("it to be held", func() bool { return strings.Contains(a.w.wvr("resume"), "held: "+note) })
}

// claude is the program TestMain runs as claude: it reports through
// `wvr hook` as Claude Code does, keeps a transcript and a session file,
// and stays until it is ended. A prompt that says "keep working" leaves it
// in the middle of its turn.
func claude(args []string) {
	dir, _ := os.Getwd()
	a := agent{Pid: os.Getpid(), Dir: dir, Session: os.Getenv("REX_SESSION"), Block: os.Getenv("REX_BLOCK")}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--resume":
			i++
			a.ID, a.Resumed = args[i], true
		case "--session-id":
			i++
			a.ID = args[i]
		case "-n", "--append-system-prompt":
			i++
		default:
			a.Prompt = args[i]
		}
	}
	conf := os.Getenv("CLAUDE_CONFIG_DIR")
	transcript := conf + "/projects/repo/" + a.ID + ".jsonl"
	report := func(event string, more map[string]any) {
		in := map[string]any{"hook_event_name": event, "session_id": a.ID, "transcript_path": transcript, "cwd": dir}
		maps.Copy(in, more)
		b, _ := json.Marshal(in)
		c := exec.Command(filepath.Dir(os.Args[0])+"/wvr", "hook")
		c.Env = append(os.Environ(), "CLAUDE_PID="+strconv.Itoa(a.Pid))
		c.Stdin = strings.NewReader(string(b))
		_ = c.Run()
	}
	end := make(chan os.Signal, 1)
	signal.Notify(end, syscall.SIGHUP, syscall.SIGTERM)
	put := func(f string, v any) {
		b, _ := json.Marshal(v)
		if err := os.WriteFile(f+".new", append(b, '\n'), 0o644); err == nil {
			_ = os.Rename(f+".new", f)
		}
	}
	put(conf+"/sessions/"+strconv.Itoa(a.Pid)+".json", map[string]any{"pid": a.Pid, "sessionId": a.ID})
	source := "startup"
	if a.Resumed {
		source = "resume"
	} else {
		put(transcript, map[string]any{"type": "user", "cwd": dir, "gitBranch": "main", "message": map[string]any{"role": "user", "content": a.Prompt}})
	}
	report("SessionStart", map[string]any{"source": source})
	if a.Prompt != "" {
		report("UserPromptSubmit", map[string]any{"prompt": a.Prompt})
		if !strings.Contains(a.Prompt, "keep working") {
			report("Stop", map[string]any{"last_assistant_message": "done"})
		}
	}
	put(fmt.Sprintf("%s/started/%d.json", conf, a.Pid), a)
	<-end
	report("SessionEnd", map[string]any{"reason": "other"})
}

// press presses keys on home's board, and types what is not one key. It waits
// for the board to stand still: fzf drops keys while it loads rows.
func (w *weaver) press(keys ...string) {
	w.t.Helper()
	was := ""
	w.until("the board to stand still", func() bool {
		time.Sleep(200 * time.Millisecond)
		now := w.board()
		still := now == was
		was = now
		return still
	})
	for _, k := range keys {
		how := "send-key"
		if strings.Contains(k, " ") {
			how = "send"
		}
		if out, err := w.run(nil, rex.Bin(), "--autostart=false", how, "-s", w.home, "-b", w.terminals(w.home)[0], k); err != nil {
			w.t.Fatalf("press %q: %v %s", k, err, out)
		}
	}
}

// shows waits for home's board to show text.
func (w *weaver) shows(text string) {
	w.t.Helper()
	w.until("the board to show "+strconv.Quote(text), func() bool {
		return strings.Contains(w.board(), text)
	})
}

func (w *weaver) board() string {
	return w.rex("capture", "-s", w.home, "-b", w.terminals(w.home)[0], "--trim")
}
