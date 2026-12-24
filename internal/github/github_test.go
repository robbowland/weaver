package github

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestQuery(t *testing.T) {
	q := Query(PRs, Sections[PRs][0], "", Sections[PRs][0].limit())
	for _, want := range []string{`s: search(type: ISSUE, first: 100, query: "is:pr archived:false is:open user-review-requested:@me`,
		`t: search(type: ISSUE, first: 100, query: "is:pr archived:false is:open assignee:@me -author:@me`,
		"...pr", "fragment pr on PullRequest", "statusCheckRollup"} {
		if !strings.Contains(q, want) {
			t.Errorf("PR query lacks %q", want)
		}
	}
	if q := Query(PRs, Sections[PRs][1], "", Sections[PRs][1].limit()); !strings.Contains(q, `first: 50, query: "is:pr archived:false is:open review-requested:@me -user-review-requested:@me draft:false`) || strings.Contains(q, "t: search") {
		t.Errorf("Team query: %s", q)
	}
	if q := Query(Issues, Sections[Issues][1], "", Sections[Issues][1].limit()); !strings.Contains(q, `"is:issue archived:false is:open author:@me`) || !strings.Contains(q, "fragment issue on Issue") {
		t.Errorf("issue query: %s", q)
	}
}

// A section with a second search shows the items of both once each, most
// recently updated first, and counts each once.
func TestParseMerges(t *testing.T) {
	pr := func(n int, at string) string {
		return `{"number":` + strconv.Itoa(n) + `,"updatedAt":"` + at + `","repository":{"nameWithOwner":"o/r"}}`
	}
	answer := `{"data":{"s":{"issueCount":2,"nodes":[` + pr(1, "2026-10-16T10:00:00Z") + `,` + pr(2, "2026-10-16T09:00:00Z") +
		`]},"t":{"issueCount":2,"nodes":[` + pr(2, "2026-10-16T09:00:00Z") + `,` + pr(3, "2026-10-16T11:00:00Z") + `]}}}`
	r, err := Parse(PRs, Sections[PRs][0], []byte(answer))
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, it := range r.Items {
		refs = append(refs, it.Ref())
	}
	if got := strings.Join(refs, " "); got != "o/r#3 o/r#1 o/r#2" || r.Total != 3 {
		t.Errorf("items %s, total %d; want o/r#3 o/r#1 o/r#2, 3", got, r.Total)
	}
}

func TestParse(t *testing.T) {
	answer := `{"data":{"s":{"issueCount":55,"nodes":[
	  {"number":45,"title":"Add a flag","body":"Adds --name.","url":"https://github.com/o/r/pull/45","state":"OPEN","isDraft":false,
	   "author":{"login":"alice"},"updatedAt":"2026-10-16T10:00:00Z","repository":{"nameWithOwner":"o/r"},
	   "headRefName":"add-flag","baseRefName":"main","isCrossRepository":false,"reviewDecision":"CHANGES_REQUESTED","mergeable":"MERGEABLE",
	   "additions":130,"deletions":13,"changedFiles":6,"commits":{"totalCount":2},"comments":{"totalCount":3},
	   "labels":{"nodes":[{"name":"bug"}]},"assignees":{"nodes":[]},
	   "reviewRequests":{"nodes":[{"requestedReviewer":{"__typename":"Team","slug":"back-end"}},{"requestedReviewer":{"__typename":"User","login":"bob"}}]},
	   "last":{"nodes":[{"commit":{"statusCheckRollup":{"state":"FAILURE","contexts":{"nodes":[
	     {"__typename":"CheckRun","name":"lint","status":"COMPLETED","conclusion":"FAILURE"},
	     {"__typename":"CheckRun","name":"test","status":"COMPLETED","conclusion":"SUCCESS"},
	     {"__typename":"CheckRun","name":"e2e","status":"IN_PROGRESS","conclusion":null},
	     {"__typename":"StatusContext","context":"ci/legacy","state":"SUCCESS"}]}}}}]}},
	  {}
	]}}}`
	r, err := Parse(PRs, Sections[PRs][0], []byte(answer))
	if err != nil {
		t.Fatal(err)
	}
	if r.Title != "Queue" || r.Total != 55 || len(r.Items) != 1 {
		t.Fatalf("%+v", r)
	}
	it := r.Items[0]
	if it.Ref() != "o/r#45" || it.Head != "add-flag" || it.Review != "CHANGES_REQUESTED" || it.Files != 6 || it.Commits != 2 {
		t.Errorf("%+v", it)
	}
	if strings.Join(it.Requested, " ") != "back-end @bob" {
		t.Errorf("requested %v", it.Requested)
	}
	if strings.Join(it.FailingChecks, " ") != "lint" || it.PassingChecks != 2 || it.RunningChecks != 1 {
		t.Errorf("checks %v %d %d", it.FailingChecks, it.PassingChecks, it.RunningChecks)
	}
	if _, err := Parse(PRs, Sections[PRs][0], []byte(`{"errors":[{"message":"Bad credentials"}]}`)); err == nil || !strings.Contains(err.Error(), "Bad credentials") {
		t.Errorf("an error: %v", err)
	}
}

// Each section says how asking for it went: one that fails, why, and the
// rest what GitHub found, when.
func TestFetchEachSection(t *testing.T) {
	bin := t.TempDir()
	gh := "#!/bin/sh\ncase \"$*\" in\n*'is:open author:@me'*) echo 'HTTP 502' >&2; exit 1 ;;\nesac\n" +
		`echo '{"data":{"s":{"issueCount":0,"nodes":[]}}}'` + "\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	search := Filters[4].Section()
	got, found := Fetch(func(Kind, Section) int { return 0 }, search)
	for _, k := range []Kind{PRs, Issues} {
		for i, r := range got[k] {
			mine := r.Title == "Mine"
			if r.Section != Sections[k][i] || mine != (r.Err == "gh: HTTP 502") || mine != r.Fetched.IsZero() {
				t.Errorf("%s %s: %+v", k, r.Title, r)
			}
		}
		// A search of your own, of each kind, with them.
		if len(found[k]) != 1 || found[k][0].Section != search || found[k][0].Err != "" || found[k][0].Fetched.IsZero() {
			t.Errorf("%s search: %+v", k, found[k])
		}
	}
}

// A label is a repository's: its search is within the repositories it was
// seen in, the label quoted.
func TestLabelFilter(t *testing.T) {
	f := LabelFilter("good first issue", []string{"o/r", "o/s"})
	if f.Title != "label good first issue" || f.Filters != `is:open label:"good first issue" repo:o/r repo:o/s sort:updated-desc` {
		t.Errorf("%+v", f)
	}
}

// A section pages on from where its last page ended; one with a second
// search pages both, each from its own cursor, leaving out one at its end.
func TestQueryPages(t *testing.T) {
	if q := Query(PRs, Sections[PRs][2], "c1", Sections[PRs][2].limit()); !strings.Contains(q, `s: search(type: ISSUE, first: 20, after: "c1", query: "is:pr archived:false is:open author:@me`) ||
		!strings.Contains(q, "issueCount pageInfo { hasNextPage endCursor } nodes") {
		t.Errorf("Mine's next page: %s", q)
	}
	queue := Sections[PRs][0]
	if q := Query(PRs, queue, "c1 c2", queue.limit()); !strings.Contains(q, `s: search(type: ISSUE, first: 100, after: "c1"`) || !strings.Contains(q, `t: search(type: ISSUE, first: 100, after: "c2"`) {
		t.Errorf("Queue's next page: %s", q)
	}
	if q := Query(PRs, queue, "c1 -", queue.limit()); !strings.Contains(q, `s: search(type: ISSUE, first: 100, after: "c1"`) || strings.Contains(q, "t: search") {
		t.Errorf("Queue's next page, its second search at its end: %s", q)
	}
	if q := Query(PRs, queue, "- c2", queue.limit()); strings.Contains(q, "s: search") || !strings.Contains(q, `t: search(type: ISSUE, first: 100, after: "c2"`) {
		t.Errorf("Queue's next page, its own search at its end: %s", q)
	}
}

// A page says where the next starts: for a section with a second search,
// both searches' cursors, one at its end marked so, and none once both
// are.
func TestParseNext(t *testing.T) {
	search := func(more bool, cursor string) string {
		return `{"issueCount":1,"pageInfo":{"hasNextPage":` + strconv.FormatBool(more) + `,"endCursor":"` + cursor + `"},"nodes":[]}`
	}
	queue := Sections[PRs][0]
	for _, c := range []struct {
		s           Section
		after, data string
		next        string
	}{
		{queue, "", `{"s":` + search(true, "c1") + `,"t":` + search(false, "x") + `}`, "c1 -"},
		{queue, "c1 -", `{"s":` + search(false, "c2") + `}`, ""},
		{queue, "c1 c9", `{"s":` + search(false, "c2") + `,"t":` + search(true, "c10") + `}`, "- c10"},
		{Sections[PRs][2], "", `{"s":` + search(true, "m1") + `}`, "m1"},
		{Sections[PRs][2], "m1", `{"s":` + search(false, "m2") + `}`, ""},
	} {
		r, err := Parse(PRs, c.s, []byte(`{"data":`+c.data+`}`))
		if err != nil || r.Next != c.next {
			t.Errorf("%s after %q: next %q, %v; want %q", c.s.Title, c.after, r.Next, err, c.next)
		}
	}
	if _, err := Parse(PRs, queue, []byte(`{"data":{}}`)); err == nil {
		t.Error("no search answered")
	}
}

// Words are asked as typed when they say where (a qualifier); a reference
// as its number in its repository; bare words within the owners known, as
// GitHub's search is of all of GitHub.
func TestWords(t *testing.T) {
	for _, c := range []struct {
		words string
		repos []string
		want  string
		refs  string
	}{
		{"flaky  test", []string{"o/r", "P/q", "o/s", "p/t"}, "user:o user:P flaky test", ""},
		{"flaky", nil, "involves:@me flaky", ""},
		{"is:open label:bug", []string{"o/r"}, "is:open label:bug", ""},
		{"crash -author:bot", []string{"o/r"}, "crash -author:bot", ""},
		// An item named: read as it is (GitHub's search does not find a
		// number), in its repository, or a number in each known.
		{"o/r#45", []string{"p/q"}, "", "o/r#45"},
		{"#45", []string{"o/r", "p/q"}, "", "o/r#45 p/q#45"},
		{"#45", nil, "involves:@me #45", ""},
	} {
		f := Words(c.words, c.repos)
		if f.Filters != c.want || f.Refs != c.refs || f.Title != strings.Join(strings.Fields(c.words), " ") || f.Section().Refs != c.refs {
			t.Errorf("%q: %+v, want filters %q refs %q", c.words, f, c.want, c.refs)
		}
	}
}

// A search that names items reads each as it is, a request for them all:
// what GitHub has, of each kind; one that does not exist is none, not a
// failure (gh says it, and fails, but answers with the rest).
func TestAskRefs(t *testing.T) {
	bin := t.TempDir()
	gh := `#!/bin/sh
case "$*" in
*'r0: repository(owner: "o", name: "r") { issueOrPullRequest(number: 45)'*'r1: repository(owner: "p", name: "q") { issueOrPullRequest(number: 45)'*'fragment pr on PullRequest'*'fragment issue on Issue'*)
	echo '{"data":{"r0":{"issueOrPullRequest":{"__typename":"PullRequest","number":45,"title":"Add a flag","state":"OPEN","repository":{"nameWithOwner":"o/r"},"updatedAt":"2026-10-16T10:00:00Z"}},"r1":{"issueOrPullRequest":null}},"errors":[{"type":"NOT_FOUND","path":["r1","issueOrPullRequest"],"message":"Could not resolve to an issue or pull request with the number of 45."}]}'
	echo 'gh: Could not resolve to an issue or pull request with the number of 45.' >&2
	exit 1 ;;
*'issueOrPullRequest'*) echo '{"errors":[{"type":"FORBIDDEN","message":"no"}]}'; echo 'gh: no' >&2; exit 1 ;;
esac
echo '{"data":{"s":{"issueCount":0,"nodes":[]}}}'
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	s := Words("#45", []string{"o/r", "p/q"}).Section()
	prs, iss := Ask(PRs, s, ""), Ask(Issues, s, "")
	if len(prs.Items) != 1 || prs.Items[0].Ref() != "o/r#45" || prs.Items[0].Title != "Add a flag" || prs.Err != "" || prs.Total != 1 || prs.Next != "" || prs.Fetched.IsZero() {
		t.Errorf("pull requests: %+v", prs)
	}
	if len(iss.Items) != 0 || iss.Err != "" || iss.Fetched.IsZero() {
		t.Errorf("issues: %+v", iss)
	}
	if r := Ask(PRs, Words("x/y#1", nil).Section(), ""); r.Err == "" {
		t.Errorf("a failure that is not a missing item: %+v", r)
	}
}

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
