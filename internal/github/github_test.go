package github

import (
	"os"
	"path/filepath"
	"testing"
)

// The pull requests wanted are asked for at once: one of its branch, not a
// fork's of the same name; nil where there is none; and none for one in a
// repository that cannot be read, with the rest answered all the same.
func TestPullRequests(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
case "$4" in
*'r0: repository(owner: "o", name: "r") { pullRequests(headRefName: "a \"b\"", '*'r1: repository(owner: "o", name: "r") { pullRequest(number: 7) '*'...pr'*) ;;
*) echo "not the query: $4" >&2; exit 2 ;;
esac
echo '{"data":{"r0":{"pullRequests":{"nodes":[{"number":9,"state":"OPEN","isCrossRepository":true},{"number":8,"state":"MERGED","headRefOid":"c0"}]}},
"r1":{"pullRequest":null},"r2":null,"r3":{"pullRequests":{"nodes":[]}}},"errors":[{"type":"NOT_FOUND","path":["r2"],"message":"no"}]}'
exit 1
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	branch, gone, unread, none := Wanted{Repo: "o/r", Branch: `a "b"`}, Wanted{Repo: "o/r", Number: 7}, Wanted{Repo: "o/x", Number: 1}, Wanted{Repo: "o/r", Branch: "c"}
	got := PullRequests([]Wanted{branch, gone, unread, none})
	if it := got[branch]; it == nil || it.Number != 8 || it.State != "MERGED" || it.HeadCommit != "c0" {
		t.Errorf("its branch's: %+v, want #8, merged at c0", it)
	}
	for _, w := range []Wanted{gone, none} {
		if it, answered := got[w]; !answered || it != nil {
			t.Errorf("%+v: %+v (answered %v), want none", w, it, answered)
		}
	}
	if _, answered := got[unread]; answered {
		t.Error("a repository not read: answered for")
	}
}
