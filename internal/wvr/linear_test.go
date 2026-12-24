package wvr

import (
	"maps"
	"testing"

	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// A team's repository is the one its issues' threads last started in, by its
// key in any case; a thread from no Linear issue changes no team's.
func TestTeamRepos(t *testing.T) {
	e := &Env{&session.Env{StateDir: t.TempDir()}}
	start := func(kind, ref, repo string) { e.rememberTeamRepo(&store.ThreadItem{Kind: kind, Ref: ref}, repo) }
	start("linear", "ENG-1", "/old")
	start("linear", "OPS-7", "/ops")
	start("linear", "eng-2", "/eng")
	start("issue", "o/r#3", "/other")
	if got, want := e.teamRepos(), map[string]string{"ENG": "/eng", "OPS": "/ops"}; !maps.Equal(got, want) {
		t.Errorf("teams' repositories: %v, want %v", got, want)
	}
}
