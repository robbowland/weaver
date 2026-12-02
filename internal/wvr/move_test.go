package wvr

import (
	"testing"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// A thread moves under REVIEWS and back, its mode as it was; with no
// section named (the board's m), to the one it is not under. A read-only
// thread stays under REVIEWS.
func TestMoveThread(t *testing.T) {
	for _, c := range []struct {
		name      string
		mode      agent.Mode
		filed     bool
		to        string
		wantUnder bool
		wantErr   string
	}{
		{"filed by its agent", "", false, "reviews", true, ""},
		{"back under its project", "", true, "project", false, ""},
		{"the board's m, to REVIEWS", "", false, "", true, ""},
		{"the board's m, back", "", true, "", false, ""},
		{"read-only, to its project", agent.ModeReview, false, "project", true, "a read-only thread stays under REVIEWS"},
		{"read-only, the board's m", agent.ModeReview, false, "", true, "a read-only thread stays under REVIEWS"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := &Env{&session.Env{StateDir: t.TempDir(), SKey: "rex-s"}}
			if err := store.Write(e.ThreadFile("5"), store.Thread{Num: 1, Mode: c.mode, InReviews: c.filed}); err != nil {
				t.Fatal(err)
			}

			under, err := e.moveThread("5", c.to)

			got := ""
			if err != nil {
				got = err.Error()
			}
			rec, _ := store.ReadThread(e.ThreadFile("5"))
			if under != c.wantUnder || got != c.wantErr || rec.UnderReviews() != c.wantUnder || rec.Mode != c.mode {
				t.Errorf("under REVIEWS %v (record %v, mode %q), error %q; want %v, %q, mode %q",
					under, rec.UnderReviews(), rec.Mode, got, c.wantUnder, c.wantErr, c.mode)
			}
		})
	}
}
