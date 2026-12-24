package wvr

import (
	"os"
	"testing"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// A thread is filed in the group named, or none, its mode as it was. A
// read-only thread is under REVIEWS while it is in no other group.
func TestMoveThread(t *testing.T) {
	const stays = "a read-only thread stays under REVIEWS"
	for _, c := range []struct {
		name    string
		mode    agent.Mode
		in, to  string
		want    string
		wantErr string
	}{
		{"in a group", "", "", " Launch week ", "Launch week", ""},
		{"filed by its agent, in any case", "", "launch", "Reviews", store.GroupReviews, ""},
		{"back under its project", "", "launch", "project", "", ""},
		{"the edit left empty", "", store.GroupReviews, "", "", ""},
		{"read-only, in a group", agent.ModeReview, "", "launch", "launch", ""},
		{"read-only, to its project", agent.ModeReview, "launch", "project", store.GroupReviews, stays},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := &Env{&session.Env{StateDir: t.TempDir(), SKey: "rex-s"}}
			if err := store.Write(e.ThreadFile("5"), store.Thread{Num: 1, Mode: c.mode, Group: c.in}); err != nil {
				t.Fatal(err)
			}

			filed, err := e.moveThread("5", c.to)

			got := ""
			if err != nil {
				got = err.Error()
			}
			rec, _ := store.ReadThread(e.ThreadFile("5"))
			if filed != c.want || got != c.wantErr || rec.Filed() != c.want || rec.Mode != c.mode {
				t.Errorf("in %q (record %q, mode %q), error %q; want %q, %q, mode %q",
					filed, rec.Filed(), rec.Mode, got, c.want, c.wantErr, c.mode)
			}
		})
	}
}

// A thread filed under REVIEWS before there were groups is still there,
// and moves out of it like any other.
func TestMoveThreadFiledBeforeGroups(t *testing.T) {
	e := &Env{&session.Env{StateDir: t.TempDir(), SKey: "rex-s"}}
	if err := os.WriteFile(e.ThreadFile("5"), []byte(`{"num":1,"in_reviews":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := store.ReadThread(e.ThreadFile("5"))

	after, err := e.moveThread("5", "project")

	if rec, _ := store.ReadThread(e.ThreadFile("5")); before.Filed() != store.GroupReviews || err != nil || after != "" || rec.Filed() != "" {
		t.Errorf("in %q, then %q (record %q), error %v; want reviews, then none", before.Filed(), after, rec.Filed(), err)
	}
}
