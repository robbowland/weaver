// Package store is the records weaver keeps under $STATE_DIR
// (docs/design.md, Files), as types: read whole, written whole, atomically,
// and a state file changed under its lock.
package store

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/git"
	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/oneline"
)

// Thread is a thread's record (docs/design.md, Thread record): what `wvr
// new` made, and where; its agent's pane and conversation once it has them.
type Thread struct {
	// ID tells it from every other thread, for its own directory (Dir);
	// "" on a record from before threads had one.
	ID        string      `json:"id,omitempty"`
	Num       int         `json:"num"`
	Agent     agent.Kind  `json:"agent,omitempty"`
	Cmd       string      `json:"cmd"`
	Profile   *string     `json:"profile,omitempty"` // adapter.CLI.Profile, nil in older records
	Name      string      `json:"name"`
	Task      string      `json:"task"`
	Repo      string      `json:"repo"`
	Branch    string      `json:"branch"`
	Worktree  string      `json:"worktree"`
	Here      bool        `json:"here"`
	Created   int64       `json:"created"`
	Base      string      `json:"base"`
	Item      *ThreadItem `json:"item,omitempty"`
	Mode      agent.Mode  `json:"mode,omitempty"`
	Pane      *jsonx.Int  `json:"pane,omitempty"`
	SessionID string      `json:"session_id,omitempty"`
	// Title is the name you gave it (wvr new --name, the form's name,
	// wvr rename), shown in place of the title its agent gives it.
	Title string `json:"title,omitempty"`
	// AgentTitle is the name its agent gave it (wvr title), shown when you
	// gave none.
	AgentTitle string `json:"agent_title,omitempty"`
	// ConvName is the name weaver started its conversation with (claude
	// -n, its branch then), which Claude Code keeps as the conversation's
	// title: no name of its agent's.
	ConvName string `json:"conv_name,omitempty"`
	// Group is the heading its agent (wvr move), or you on the board (m),
	// filed it under, its mode left as it is; empty for none.
	Group string `json:"group,omitempty"`
	// InReviews is Group's REVIEWS as weaver kept it before groups:
	// ReadThread makes it one.
	InReviews bool `json:"in_reviews,omitempty"`
	// Keep has the thread kept once its pane goes, Note being what you said is
	// next as you held it: written just before weaver ends the pane, for
	// whichever weaver settles the thread after (session.endThread).
	Keep Keep   `json:"keep,omitempty"`
	Note string `json:"note,omitempty"`
}

// Keep is what a thread is kept as when weaver ends its pane to keep it; empty
// when it is closed, or its pane goes by itself.
type Keep string

const (
	KeepLost Keep = "lost" // wvr quit: it comes back with the rest
	KeepHeld Keep = "held" // wvr hold: it waits for you
)

// GroupReviews is the group of threads that review someone else's work,
// the board's REVIEWS.
const GroupReviews = "reviews"

// Filed is the group the board lists it in, empty for its project's: the
// one it is filed in, else REVIEWS for a read-only thread.
func (t Thread) Filed() string {
	if t.Group == "" && t.Mode == agent.ModeReview {
		return GroupReviews
	}
	return t.Group
}

// ReviewDir is the worktree the thread's review shows while its agent works
// in root. That is root, unless root is in a main checkout, which gives the
// thread's own worktree. An agent edits a main checkout in passing, such as
// to commit a note on main, and what is uncommitted there is not its work.
func (t Thread) ReviewDir(root string) string {
	if git.IsMainCheckout(root) {
		return t.Worktree
	}
	return root
}

// Called is what the thread is called, conv being its conversation's
// title (Claude Code's session_title): the name you gave it, else the one
// its agent gave it, else conv unless that is only the name weaver started
// the conversation with (ConvName; a record from before it was kept: its
// name or branch); "" for none of them.
func (t Thread) Called(conv string) string {
	if conv == t.ConvName || conv == t.Name || conv == t.Branch {
		conv = ""
	}
	return cmp.Or(t.Title, t.AgentTitle, conv)
}

// AgentNames records title, its agent's name for the thread: whether it
// shows. A name you gave shows instead (false), and clearing yours gives
// the agent's back.
func (t *Thread) AgentNames(title string) bool {
	t.AgentTitle = title
	return t.Title == ""
}

// NewTopic gives the thread its agent's name for the new topic its
// conversation moved to, title, in place of yours too: you named the work
// before it.
func (t *Thread) NewTopic(title string) {
	t.Title, t.AgentTitle = "", title
}

// Shown is what the thread is shown as, everywhere it is (the board, its
// card, its window's and its session's labels, rename's prompt), conv
// being its conversation's title: what it is Called, else the first line
// of what it is About; "" for neither.
func (t Thread) Shown(conv string) string {
	if c := t.Called(conv); c != "" {
		return c
	}
	about, _, _ := strings.Cut(t.About(), "\n")
	return about
}

// About is what the thread is about, for its label: its task, else (one
// from an item, told nothing) the item, as "#45 Add a flag" or "ENG-42 Fix
// it".
func (t Thread) About() string {
	if strings.TrimSpace(t.Task) != "" || t.Item == nil {
		return t.Task
	}
	return t.Item.Name()
}

// ThreadItem is the work item a thread started from.
type ThreadItem struct {
	Kind  string `json:"kind"`
	Ref   string `json:"ref"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

// Name is the item as a thread's name: "#45 Add a flag", "ENG-42 Fix it".
func (it ThreadItem) Name() string {
	ref := it.Ref
	if i := strings.LastIndexByte(ref, '#'); i >= 0 {
		ref = ref[i:]
	}
	return strings.TrimSpace(ref + " " + it.Title)
}

// Lost is a thread lost with its session (docs/design.md, Lost threads):
// when, which session, and its agent's state and thread record as they
// were. Held is when you put it on hold yourself (wvr hold), and Note what
// you said is next; a held thread is never brought back on its own.
type Lost struct {
	Lost   jsonx.Int    `json:"lost"`
	SKey   string       `json:"skey"`
	State  agent.Record `json:"state"`
	Thread Thread       `json:"thread"`
	Held   jsonx.Int    `json:"held,omitempty"`
	Note   string       `json:"note,omitempty"`
	// Session is older records' name for SKey.
	Session string `json:"session,omitempty"`
}

// Key is the session key the thread was lost from.
func (l Lost) Key() string {
	if l.SKey != "" {
		return l.SKey
	}
	return l.Session
}

// Dir is where it resumes, the first of these that is there: where its
// agent started (or went since, to a worktree that may have been removed),
// its worktree, where its agent last was, its repository's main checkout,
// from where Claude Code finds a session in any worktree of it. With none
// of them there, the first it had.
func (l Lost) Dir() string {
	had := ""
	for _, d := range []string{l.State.StartCwd, l.Thread.Worktree, l.State.Root, l.State.Cwd, l.Thread.Repo} {
		if files.IsDir(d) {
			return d
		}
		had = cmp.Or(had, d)
	}
	return had
}

// Task is what it was asked: its thread's task, else its agent's prompt.
func (l Lost) Task() string {
	if l.Thread.Task != "" {
		return l.Thread.Task
	}
	return oneline.Line(l.State.Prompt)
}

func ReadLost(f string) (Lost, error) {
	var l Lost
	err := Read(f, &l)
	return l, err
}

// Read reads the record in file f into v.
func Read(f string, v any) error {
	b, err := os.ReadFile(f)
	if err != nil {
		return err
	}
	return jsonx.Decode(jsonx.First(b), v)
}

// ReadThread is the thread record in file f.
func ReadThread(f string) (Thread, error) {
	var t Thread
	err := Read(f, &t)
	if t.InReviews {
		t.Group, t.InReviews = GroupReviews, false
	}
	return t, err
}

// Write writes v to file f as one line of JSON, whole or not at all:
// a temporary file beside it, renamed over it. A thread's record, which
// nothing could make again, is on the disk first.
func Write(f string, v any) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	switch v.(type) {
	case Thread, Lost:
		return files.WriteSynced(f, b.Bytes())
	}
	return files.WriteAtomic(f, b.Bytes())
}

// ReadState is the agent state in file sf. One cut short, the machine having
// stopped as it was written, never reads again: as good as none.
func ReadState(sf string) (agent.Record, error) {
	var st agent.Record
	err := Read(sf, &st)
	if failed := new(fs.PathError); err != nil && !errors.As(err, &failed) {
		return agent.Record{}, os.ErrNotExist
	}
	return st, err
}

// UpdateState changes the agent state in file sf under its lock: read,
// changed, written back whole. False when there was none to change.
func UpdateState(sf string, change func(*agent.Record)) bool {
	defer Lock(sf)()
	st, err := ReadState(sf)
	if err != nil {
		return false
	}
	change(&st)
	return Write(sf, st) == nil
}

// UpdateThread changes the thread record in file f under its lock, as
// UpdateState does a state.
func UpdateThread(f string, change func(*Thread)) error {
	defer Lock(f)()
	th, err := ReadThread(f)
	if err == nil {
		change(&th)
		err = Write(f, th)
	}
	if err != nil {
		return fmt.Errorf("cannot write its thread record: %w", err)
	}
	return nil
}

// Lock serialises read-modify-write of file f: an exclusive flock(2) on
// f.lock, which the kernel lets go when its holder ends, however it ends.
// After ~2s of a live holder, none (on we go). What it returns releases
// it; the lock file stays for the next holder (removePaneFiles removes a
// pane's with its files).
func Lock(f string) (release func()) {
	release, err := TryLock(f, 2*time.Second)
	if err != nil {
		return func() {}
	}
	return release
}

// ErrLocked is TryLock's error while another holder has the lock.
var ErrLocked = errors.New("locked")

// TryLock is Lock for a caller that must not go on without the lock. It
// gives up once a live holder has kept the lock for wait.
func TryLock(f string, wait time.Duration) (release func(), err error) {
	return flock(f, syscall.LOCK_EX, wait)
}

// Share is TryLock for one of several that may hold it at once, while no
// one has it by TryLock.
func Share(f string, wait time.Duration) (release func(), err error) {
	return flock(f, syscall.LOCK_SH, wait)
}

func flock(f string, how int, wait time.Duration) (release func(), err error) {
	for end := time.Now().Add(wait); ; time.Sleep(20 * time.Millisecond) {
		fh, err := os.OpenFile(f+".lock", os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return nil, err
		}
		if syscall.Flock(int(fh.Fd()), how|syscall.LOCK_NB) == nil && names(f+".lock", fh) {
			return func() { _ = fh.Close() }, nil
		}
		_ = fh.Close()
		if !time.Now().Before(end) {
			return nil, ErrLocked
		}
	}
}

// names: is fh the file at path? One its last holder removed (removePaneFiles)
// locks nothing: the next to open the path gets another.
func names(path string, fh *os.File) bool {
	here, err := fh.Stat()
	if err != nil {
		return false
	}
	there, err := os.Stat(path)
	return err == nil && os.SameFile(here, there)
}
