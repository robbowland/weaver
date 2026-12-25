package wvr

import (
	"regexp"
	"strings"
	"testing"

	"github.com/robbowland/weaver/internal/session"
)

var reSGR = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// A click anywhere on a hint, its key or what it does, is that hint;
// between hints, none.
func TestHintAt(t *testing.T) {
	hs := []choice{{"⏎", "JUMP"}, {"1-9", ""}, {"n", "NEW"}, {"ctrl+q", "QUIT"}}
	line := reSGR.ReplaceAllString(hintLine(hs, 2), "")
	if want := "⏎ JUMP  1-9  n NEW  ctrl+q QUIT"; line != want {
		t.Fatalf("hintLine = %q, want %q", line, want)
	}
	for _, c := range []struct {
		col  int
		want string
	}{{1, "⏎"}, {6, "⏎"}, {7, ""}, {9, "1-9"}, {14, "n"}, {18, "n"}, {19, ""}, {21, "ctrl+q"}, {31, "ctrl+q"}, {32, ""}} {
		if h, _ := hintAt(hs, 2, c.col); h.key != c.want {
			t.Errorf("col %d: %q, want %q", c.col, h.key, c.want)
		}
	}
}

func TestHintAct(t *testing.T) {
	for key, want := range map[string]string{
		"⏎": "trigger(enter)", "esc": "trigger(esc)", "?": "trigger(?)", "n": "trigger(n)",
		"ctrl+r": "trigger(ctrl-r)", "ctrl+e": "trigger(ctrl-e)", "alt+r": "trigger(alt-r)", "alt+B": "trigger(alt-B)",
		"shift+tab": "trigger(btab)", "ctrl+q": "execute-silent(wvr _popup quit)", "1-9": "", "↑↓": "",
	} {
		if got := hintAct(key, "wvr"); got != want {
			t.Errorf("hintAct(%q) = %q, want %q", key, got, want)
		}
	}
}

// A dialog's footer hints, passed as it shows them, are buttons too.
func TestClickOnADialogsHints(t *testing.T) {
	e := &Env{&session.Env{Self: "wvr"}}
	for col, want := range map[string]string{"3": "trigger(enter)\n", "13": "trigger(esc)\n", "10": ""} {
		t.Setenv("FZF_CLICK_FOOTER_COLUMN", col)
		if got := stdout(t, func() { e.Click([]string{"⏎", "RENAME", "esc", "CANCEL"}) }); got != want {
			t.Errorf("a click in column %s of ⏎ RENAME   esc CANCEL: %q, want %q", col, got, want)
		}
	}
}

// Each of the welcome's key lines is the button for its key; no other
// line does anything.
func TestWelcomeClicks(t *testing.T) {
	text, acts := welcome(200, 56, "wvr")
	lines := strings.Split(text, "\n")
	if len(lines) != len(acts) {
		t.Fatalf("%d lines, %d actions", len(lines), len(acts))
	}
	got := map[string]string{}
	for i, l := range lines {
		if acts[i] != "" {
			key := strings.TrimSpace(reSGR.ReplaceAllString(l, ""))[:5]
			got[strings.TrimSpace(key)] = acts[i]
		}
	}
	want := map[string]string{"n": "trigger(n)", "alt+N": "execute-silent(wvr _popup new)", "a": "trigger(a)"}
	if len(got) != len(want) {
		t.Fatalf("buttons %q, want %q", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%q: %q, want %q", k, got[k], v)
		}
	}
}

// A dialog takes a share of the terminal within its bounds, and never
// runs past its edges.
func TestPopupSize(t *testing.T) {
	for _, c := range []struct{ cw, ch, w, h int }{
		{200, 56, 124, 28},  // a share of the width, its own height
		{100, 30, 96, 28},   // at least the least it needs
		{400, 120, 160, 28}, // at most what is worth reading
		{90, 20, 86, 18},    // inside a small terminal
	} {
		if w, h := formSize.of(c.cw, c.ch); w != c.w || h != c.h {
			t.Errorf("form on %dx%d: %dx%d, want %dx%d", c.cw, c.ch, w, h, c.w, c.h)
		}
	}
}
