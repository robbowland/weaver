// Package github reads the pull requests and issues weaver's GITHUB view
// shows, through gh's GraphQL API (`gh api graphql`, so gh's sign-in).
//
// The searches and the fields they ask for come from gh-dash
// (https://github.com/dlvhdr/gh-dash, MIT, Copyright (c) 2025 Dolev Hadar):
// its search of the issues index per section (`is:pr archived:false ...`),
// and the members of a pull request its rows and preview read, the last
// commit's status check rollup and contexts among them. Here a pull
// request carries all weaver's card shows, so no second request follows a
// selection, and the sections are asked for at once.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/robbowland/weaver/internal/page"
)

// Kind is what a section searches: pull requests or issues.
type Kind string

const (
	PRs    Kind = "prs"
	Issues Kind = "issues"
)

// Section is one search: its title, and its filters (GitHub's search
// syntax, without is:pr or is:issue); Also, a second search whose items it
// shows too (GitHub's search has no OR between qualifiers); and how many
// it shows at most (0: Limit). One with Refs (owner/name#N, by spaces)
// names its items instead, each read as it is, for GitHub's search does
// not find an item by its number.
type Section struct {
	Title   string `json:"title"`
	Filters string `json:"filters"`
	Also    string `json:"also,omitempty"`
	Max     int    `json:"max,omitempty"`
	Refs    string `json:"refs,omitempty"`
}

// limit is how many items section s shows at most.
func (s Section) limit() int {
	if s.Max > 0 {
		return s.Max
	}
	return Limit
}

// pageMax is the most items GitHub's search answers a request with.
const pageMax = 100

// again is how many items to ask section s's first page for again, held
// as it is: as many as it holds (its pages read since), at least its own
// page, at most one request's.
func (s Section) again(held int) int { return min(max(held, s.limit()), pageMax) }

// Held is how many items of each section (of kind k) are held now, for a
// refresh to ask for as many again.
type Held func(k Kind, s Section) int

// Sections are weaver's: what waits on you, what is yours, and what you
// take part in. A review asked of a team you are in counts as asked of you
// (review-requested:@me), and in a busy organisation those outnumber your
// own many times: so pull requests waiting on you alone (asked of you, or
// assigned to you; drafts too) are Queue, shown whole, and those waiting
// on your teams Team.
var Sections = map[Kind][]Section{
	PRs: {
		{Title: "Queue", Filters: "is:open user-review-requested:@me sort:updated-desc",
			Also: "is:open assignee:@me -author:@me sort:updated-desc", Max: 100},
		{Title: "Team", Filters: "is:open review-requested:@me -user-review-requested:@me draft:false sort:updated-desc", Max: 50},
		{Title: "Mine", Filters: "is:open author:@me sort:updated-desc"},
		{Title: "Watch", Filters: "is:open involves:@me -author:@me -assignee:@me sort:updated-desc"},
	},
	Issues: {
		{Title: "Queue", Filters: "is:open assignee:@me sort:updated-desc"},
		{Title: "Mine", Filters: "is:open author:@me sort:updated-desc"},
		{Title: "Watch", Filters: "is:open involves:@me -assignee:@me -author:@me sort:updated-desc"},
	},
}

// Item is a pull request or an issue, as the view shows it. Members only a
// pull request has are empty on an issue.
type Item struct {
	Kind      Kind      `json:"kind"`
	Repo      string    `json:"repo"` // owner/name
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	URL       string    `json:"url"`
	State     string    `json:"state"` // OPEN, CLOSED, MERGED
	Author    string    `json:"author"`
	UpdatedAt time.Time `json:"updatedAt"`
	Labels    []string  `json:"labels,omitempty"`
	Assignees []string  `json:"assignees,omitempty"`
	Comments  int       `json:"comments"`
	// A pull request's.
	Draft         bool     `json:"draft,omitempty"`
	Head          string   `json:"head,omitempty"`
	Base          string   `json:"base,omitempty"`
	Review        string   `json:"review,omitempty"` // APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED
	Requested     []string `json:"requested,omitempty"`
	Additions     int      `json:"additions,omitempty"`
	Deletions     int      `json:"deletions,omitempty"`
	Files         int      `json:"files,omitempty"`
	Commits       int      `json:"commits,omitempty"`
	FailingChecks []string `json:"failingChecks,omitempty"`
	PassingChecks int      `json:"passingChecks,omitempty"`
	RunningChecks int      `json:"runningChecks,omitempty"`
	HeadInFork    bool     `json:"headInFork,omitempty"`
	HeadCommit    string   `json:"headCommit,omitempty"`
}

// Ref is the item as weaver names it: owner/name#N.
func (it Item) Ref() string { return fmt.Sprintf("%s#%d", it.Repo, it.Number) }

// Result is a section's items, how many there are in all, and how asking
// for them went.
type Result struct {
	Section
	page.List[Item]
}

// Limit is how many items a section shows.
const Limit = 20

const prFields = `
fragment pr on PullRequest {
  number title body url state isDraft
  author { login }
  updatedAt
  repository { nameWithOwner }
  headRefName headRefOid baseRefName isCrossRepository
  reviewDecision
  additions deletions changedFiles
  commits { totalCount }
  comments { totalCount }
  labels(first: 6) { nodes { name } }
  assignees(first: 3) { nodes { login } }
  reviewRequests(first: 10) { nodes { requestedReviewer { __typename ... on User { login } ... on Team { slug } ... on Bot { login } ... on Mannequin { login } } } }
  last: commits(last: 1) { nodes { commit { statusCheckRollup { contexts(last: 100) { nodes { __typename ... on CheckRun { name status conclusion } ... on StatusContext { context state } } } } } } }
}`

const issueFields = `
fragment issue on Issue {
  number title body url state
  author { login }
  updatedAt
  repository { nameWithOwner }
  comments { totalCount }
  labels(first: 6) { nodes { name } }
  assignees(first: 3) { nodes { login } }
}`

// Query is the request for section s of kind k: its page of n items
// after cursor after ("": its first); one naming items, each of them, of
// either kind (one page).
func Query(k Kind, s Section, after string, n int) string {
	if s.Refs != "" {
		return refsQuery(s.Refs)
	}
	is, frag, fields := "is:pr", "pr", prFields
	if k == Issues {
		is, frag, fields = "is:issue", "issue", issueFields
	}
	search := func(alias, filters, after string) string {
		q, _ := json.Marshal(is + " archived:false " + filters)
		from := ""
		if after != "" {
			a, _ := json.Marshal(after)
			from = ", after: " + string(a)
		}
		return fmt.Sprintf("  %s: search(type: ISSUE, first: %d%s, query: %s) { issueCount pageInfo { hasNextPage endCursor } nodes { ...%s } }\n",
			alias, n, from, q, frag)
	}
	body := ""
	sa, ta := s.cursors(after)
	if sa != ended {
		body += search("s", s.Filters, sa)
	}
	if s.Also != "" && ta != ended {
		body += search("t", s.Also, ta)
	}
	return "query {\n" + body + "}\n" + fields + "\n"
}

// refsQuery is the request for the items refs names (owner/name#N, by
// spaces): each as rN, a pull request or an issue.
func refsQuery(refs string) string {
	body := ""
	for i, ref := range strings.Fields(refs) {
		m := RefPattern.FindStringSubmatch(ref)
		if m == nil {
			continue
		}
		owner, name, _ := strings.Cut(m[1], "/")
		o, _ := json.Marshal(owner)
		nm, _ := json.Marshal(name)
		body += fmt.Sprintf("  r%d: repository(owner: %s, name: %s) { issueOrPullRequest(number: %s) { __typename ...pr ...issue } }\n", i, o, nm, m[2])
	}
	return "query {\n" + body + "}\n" + prFields + "\n" + issueFields + "\n"
}

// parseRefs reads the answer to refsQuery for section s: its items of kind
// k, in the order named. One GitHub does not have (NOT_FOUND) is none; any
// other error, the answer's.
func parseRefs(k Kind, s Section, b []byte) (Result, error) {
	var resp struct {
		Data map[string]*struct {
			IssueOrPullRequest json.RawMessage `json:"issueOrPullRequest"`
		} `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(b, &resp); err != nil {
		return Result{}, fmt.Errorf("gh: %v", err)
	}
	for _, e := range resp.Errors {
		if e.Type != "NOT_FOUND" {
			return Result{}, errors.New("gh: " + e.Message)
		}
	}
	want := "PullRequest"
	if k == Issues {
		want = "Issue"
	}
	r := Result{Section: s}
	for i := range strings.Fields(s.Refs) {
		a := resp.Data["r"+strconv.Itoa(i)]
		if a == nil || len(a.IssueOrPullRequest) == 0 || string(a.IssueOrPullRequest) == "null" {
			continue
		}
		var n struct {
			Typename string `json:"__typename"`
			node
		}
		if json.Unmarshal(a.IssueOrPullRequest, &n) == nil && n.Typename == want {
			r.Items = append(r.Items, n.item(k))
		}
	}
	r.Total, r.Fetched = len(r.Items), time.Now()
	return r, nil
}

// ended is a search's cursor once it has no more pages, in a section's
// pair of them.
const ended = "-"

// cursors are the cursors of section s's searches, its own and its second
// one's, in after, the section's: a section with a second search pages
// both, its cursor the pair (ended for one at its end).
func (s Section) cursors(after string) (own, second string) {
	if s.Also == "" || after == "" {
		return after, ""
	}
	sa, ta, _ := strings.Cut(after, " ")
	return sa, ta
}

// next is section s's cursor after a page whose searches end at sa and ta
// ("": at their end), none when both are at their end.
func (s Section) next(sa, ta string) string {
	if s.Also == "" || sa == "" && ta == "" {
		return sa
	}
	if sa == "" {
		sa = ended
	}
	if ta == "" {
		ta = ended
	}
	return sa + " " + ta
}

type login struct {
	Login string `json:"login"`
}

type node struct {
	Number     int       `json:"number"`
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	URL        string    `json:"url"`
	State      string    `json:"state"`
	IsDraft    bool      `json:"isDraft"`
	Author     *login    `json:"author"`
	UpdatedAt  time.Time `json:"updatedAt"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	HeadRefName       string `json:"headRefName"`
	HeadRefOid        string `json:"headRefOid"`
	BaseRefName       string `json:"baseRefName"`
	IsCrossRepository bool   `json:"isCrossRepository"`
	ReviewDecision    string `json:"reviewDecision"`
	Additions         int    `json:"additions"`
	Deletions         int    `json:"deletions"`
	ChangedFiles      int    `json:"changedFiles"`
	Commits           struct {
		TotalCount int `json:"totalCount"`
	} `json:"commits"`
	Comments struct {
		TotalCount int `json:"totalCount"`
	} `json:"comments"`
	Labels struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	Assignees struct {
		Nodes []login `json:"nodes"`
	} `json:"assignees"`
	ReviewRequests struct {
		Nodes []struct {
			RequestedReviewer struct {
				Login string `json:"login"`
				Slug  string `json:"slug"`
			} `json:"requestedReviewer"`
		} `json:"nodes"`
	} `json:"reviewRequests"`
	Last struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *struct {
					Contexts struct {
						Nodes []struct {
							Typename   string `json:"__typename"`
							Name       string `json:"name"`
							Status     string `json:"status"`
							Conclusion string `json:"conclusion"`
							Context    string `json:"context"`
							State      string `json:"state"`
						} `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"last"`
}

func (n node) item(k Kind) Item {
	it := Item{Kind: k, Repo: n.Repository.NameWithOwner, Number: n.Number, Title: n.Title, Body: n.Body, URL: n.URL,
		State: n.State, UpdatedAt: n.UpdatedAt, Comments: n.Comments.TotalCount}
	if n.Author != nil {
		it.Author = n.Author.Login
	}
	for _, l := range n.Labels.Nodes {
		it.Labels = append(it.Labels, l.Name)
	}
	for _, a := range n.Assignees.Nodes {
		it.Assignees = append(it.Assignees, a.Login)
	}
	if k != PRs {
		return it
	}
	it.Draft, it.Head, it.Base, it.HeadInFork = n.IsDraft, n.HeadRefName, n.BaseRefName, n.IsCrossRepository
	it.HeadCommit, it.Review = n.HeadRefOid, n.ReviewDecision
	it.Additions, it.Deletions, it.Files, it.Commits = n.Additions, n.Deletions, n.ChangedFiles, n.Commits.TotalCount
	for _, r := range n.ReviewRequests.Nodes {
		if who := r.RequestedReviewer.Login; who != "" {
			it.Requested = append(it.Requested, "@"+who)
		} else if r.RequestedReviewer.Slug != "" {
			it.Requested = append(it.Requested, r.RequestedReviewer.Slug)
		}
	}
	if len(n.Last.Nodes) > 0 {
		if r := n.Last.Nodes[0].Commit.StatusCheckRollup; r != nil {
			for _, c := range r.Contexts.Nodes {
				name, outcome := c.Name, c.Conclusion
				if c.Typename == "StatusContext" {
					name, outcome = c.Context, c.State
				}
				switch {
				case c.Typename == "CheckRun" && c.Status != "COMPLETED", outcome == "PENDING", outcome == "EXPECTED":
					it.RunningChecks++
				case outcome == "SUCCESS", outcome == "NEUTRAL", outcome == "SKIPPED":
					it.PassingChecks++
				default:
					it.FailingChecks = append(it.FailingChecks, name)
				}
			}
		}
	}
	return it
}

// Parse reads the response to Query(k, s, after): that page of the
// section.
func Parse(k Kind, s Section, b []byte) (Result, error) {
	r := Result{Section: s}
	type search struct {
		IssueCount int `json:"issueCount"`
		PageInfo   struct {
			HasNextPage bool   `json:"hasNextPage"`
			EndCursor   string `json:"endCursor"`
		} `json:"pageInfo"`
		Nodes []node `json:"nodes"`
	}
	var resp struct {
		Data struct {
			S *search `json:"s"`
			T *search `json:"t"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(b, &resp); err != nil {
		return r, fmt.Errorf("github: %w", err)
	}
	if resp.Data.S == nil && resp.Data.T == nil {
		if len(resp.Errors) > 0 {
			return r, errors.New("github: " + resp.Errors[0].Message)
		}
		return r, errors.New("github: no search in the answer")
	}
	next := func(s *search) string {
		if s == nil || !s.PageInfo.HasNextPage {
			return ""
		}
		return s.PageInfo.EndCursor
	}
	r.Next = s.next(next(resp.Data.S), next(resp.Data.T))
	// The section's own search, then its second one's items it has not got
	// (an item can match both), most recently updated first; the total, as
	// many as both match, less those both returned.
	seen := map[string]bool{}
	for _, s := range []*search{resp.Data.S, resp.Data.T} {
		if s == nil {
			continue
		}
		r.Total += s.IssueCount
		for _, n := range s.Nodes {
			id := n.Repository.NameWithOwner + "#" + strconv.Itoa(n.Number)
			if n.Number <= 0 {
				continue
			}
			if seen[id] {
				r.Total--
				continue
			}
			seen[id] = true
			r.Items = append(r.Items, n.item(k))
		}
	}
	if resp.Data.T != nil {
		sort.SliceStable(r.Items, func(a, b int) bool { return r.Items[a].UpdatedAt.After(r.Items[b].UpdatedAt) })
	}
	r.Fetched = time.Now()
	return r, nil
}

// Fetch asks GitHub for every section of both kinds through gh, and for
// each of search (a search of your own, a Filter's) of both kinds, a
// request each, all at once (a search takes about a second; GitHub answers
// aliased ones in turn), within 30 s: what each found, or why asking for it
// failed; the sections by kind, then the searches by kind. Each first page
// as deep as held says it is held (Section.again).
func Fetch(held Held, search ...Section) (sections, searches map[Kind][]Result) {
	type answer struct {
		k Kind
		i int
		r Result
	}
	ch := make(chan answer)
	n := 0
	asked := map[Kind][]Section{}
	for _, k := range []Kind{PRs, Issues} {
		asked[k] = append(append([]Section{}, Sections[k]...), search...)
		for i, s := range asked[k] {
			n++
			go func() { ch <- answer{k, i, ask(k, s, "", s.again(held(k, s)))} }()
		}
	}
	out, found := map[Kind][]Result{}, map[Kind][]Result{}
	for k, ss := range asked {
		out[k] = make([]Result, len(ss))
	}
	for ; n > 0; n-- {
		a := <-ch
		out[a.k][a.i] = a.r
	}
	for k, rs := range out {
		out[k], found[k] = rs[:len(Sections[k])], rs[len(Sections[k]):]
	}
	return out, found
}

// Wanted is a pull request to ask for: Repo's (owner/name) by its number, or,
// with none, the newest made from its branch Branch.
type Wanted struct {
	Repo   string
	Number int
	Branch string
}

// PullRequests asks GitHub for every one of wanted in one request: each that
// was answered for, nil when there is no such pull request. One in a
// repository gh cannot read is not in the answer, nor is any when asking
// failed.
func PullRequests(wanted []Wanted) map[Wanted]*Item {
	b, _ := gh(wantedQuery(wanted)) // it fails for one, but answers for the rest
	var resp struct {
		Data map[string]*struct {
			PullRequest  *node `json:"pullRequest"`
			PullRequests struct {
				Nodes []node `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"data"`
	}
	if json.Unmarshal(b, &resp) != nil {
		return nil
	}
	got := map[Wanted]*Item{}
	for i, w := range wanted {
		repo := resp.Data["r"+strconv.Itoa(i)]
		if repo == nil {
			continue
		}
		got[w] = nil
		found := repo.PullRequests.Nodes
		if repo.PullRequest != nil {
			found = []node{*repo.PullRequest}
		}
		for _, n := range found {
			// A fork's branch only shares the name.
			if w.Number > 0 || !n.IsCrossRepository {
				it := n.item(PRs)
				got[w] = &it
				break
			}
		}
	}
	return got
}

// wantedQuery is the request for wanted, the one at i as ri.
func wantedQuery(wanted []Wanted) string {
	quoted := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b)
	}
	var q strings.Builder
	q.WriteString("query {\n")
	for i, w := range wanted {
		owner, name, _ := strings.Cut(w.Repo, "/")
		ask := fmt.Sprintf("pullRequest(number: %d) { ...pr }", w.Number)
		if w.Number == 0 {
			ask = fmt.Sprintf("pullRequests(headRefName: %s, first: 5, orderBy: { field: CREATED_AT, direction: DESC }) { nodes { ...pr } }", quoted(w.Branch))
		}
		fmt.Fprintf(&q, "  r%d: repository(owner: %s, name: %s) { %s }\n", i, quoted(owner), quoted(name), ask)
	}
	q.WriteString("}\n" + prFields + "\n")
	return q.String()
}

// Filter is a search of your own (a view's f): what it is called, and its
// filters (GitHub's search syntax, as a section's), or the items it names
// (Section.Refs), asked of pull requests and issues alike.
type Filter struct {
	Title, Filters, Refs string
}

// Section is f as a section, of either kind.
func (f Filter) Section() Section { return Section{Title: f.Title, Filters: f.Filters, Refs: f.Refs} }

// Filters are the searches of your own the views offer before a
// repository's and a label's.
var Filters = []Filter{
	{Title: "assigned to me", Filters: "is:open assignee:@me sort:updated-desc"},
	{Title: "review asked of me", Filters: "is:open user-review-requested:@me sort:updated-desc"},
	{Title: "review asked of my teams", Filters: "is:open review-requested:@me -user-review-requested:@me sort:updated-desc"},
	{Title: "opened by me", Filters: "is:open author:@me sort:updated-desc"},
	{Title: "mentions me", Filters: "is:open mentions:@me sort:updated-desc"},
}

// RepoFilter is what is open in repository repo (owner/name).
func RepoFilter(repo string) Filter {
	return Filter{Title: "repository " + repo, Filters: "is:open repo:" + repo + " sort:updated-desc"}
}

// RefPattern is a pull request's or issue's reference, owner/name#N: its
// repository and its number.
var RefPattern = regexp.MustCompile(`^([\w.-]+/[\w.-]+)#(\d+)$`)

var (
	reQualifier = regexp.MustCompile(`(^|\s)-?[a-z][a-z-]*:\S`)
	reNumber    = regexp.MustCompile(`^#(\d+)$`)
)

// refRepos is how many repositories a number alone (#45) is read in.
const refRepos = 10

// Words is a search for words as typed, repos the repositories weaver knows
// (owner/name, most recent first): an item named (o/r#45), read as it is;
// a number alone (#45), that number in each repository known (its first
// refRepos); GitHub's search syntax as it is, with a qualifier; else, since
// GitHub's search is of all of GitHub, the words within the repositories
// of their owners (none known: what involves you).
func Words(words string, repos []string) Filter {
	w := strings.Join(strings.Fields(words), " ")
	f := Filter{Title: w, Filters: w}
	switch {
	case RefPattern.MatchString(w):
		return Filter{Title: w, Refs: w}
	case reNumber.MatchString(w) && len(repos) > 0:
		var refs []string
		for _, r := range repos[:min(len(repos), refRepos)] {
			refs = append(refs, r+w)
		}
		return Filter{Title: w, Refs: strings.Join(refs, " ")}
	case reQualifier.MatchString(w):
		return f
	}
	var owners []string
	for _, r := range repos {
		o, _, _ := strings.Cut(r, "/")
		if !slices.ContainsFunc(owners, func(x string) bool { return strings.EqualFold(x, o) }) {
			owners = append(owners, o)
		}
	}
	if len(owners) > 0 {
		f.Filters = "user:" + strings.Join(owners, " user:") + " " + w
	} else {
		f.Filters = "involves:@me " + w
	}
	return f
}

// LabelFilter is what is open with label in repos: a label is a
// repository's, and alone it would search all of GitHub.
func LabelFilter(label string, repos []string) Filter {
	q, _ := json.Marshal(label)
	f := "is:open label:" + string(q)
	for _, r := range repos {
		f += " repo:" + r
	}
	return Filter{Title: "label " + label, Filters: f + " sort:updated-desc"}
}

// Ask asks GitHub for section s of kind k, its page after cursor after
// ("": its first): what it found, or why asking failed.
func Ask(k Kind, s Section, after string) Result { return ask(k, s, after, s.limit()) }

// ask is Ask, a page of n items.
func ask(k Kind, s Section, after string, n int) Result {
	b, err := gh(Query(k, s, after, n))
	var r Result
	switch {
	case s.Refs != "" && len(b) > 0:
		// gh fails for an item GitHub does not have, but answers with
		// the rest: the answer says.
		r, err = parseRefs(k, s, b)
	case err == nil:
		r, err = Parse(k, s, b)
	}
	if err != nil {
		return Result{Section: s, List: page.Failed[Item](err)}
	}
	return r
}

// gh runs a GraphQL query through gh (Gh).
func gh(query string) ([]byte, error) { return Gh("api", "graphql", "-f", "query="+query) }

// Gh runs gh with args, within 30 s: what it printed, and, when it failed,
// why, in gh's first line of complaint (with what it printed all the same).
func Gh(args ...string) ([]byte, error) {
	if _, err := exec.LookPath("gh"); err != nil {
		return nil, errors.New("gh is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "gh", args...)
	c.WaitDelay = time.Second
	var stderr strings.Builder
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if i := strings.IndexByte(msg, '\n'); i >= 0 {
			msg = msg[:i]
		}
		if msg == "" {
			msg = err.Error()
		}
		return out, errors.New("gh: " + strings.TrimPrefix(msg, "gh: "))
	}
	return out, nil
}
