// Package github asks GitHub how threads' pull requests stand, through gh's
// GraphQL API (`gh api graphql`, so gh's sign-in).
//
// Reading a pull request's checks from its last commit's status check rollup
// comes from gh-dash (https://github.com/dlvhdr/gh-dash, MIT, Copyright (c)
// 2025 Dolev Hadar).
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// PullRequest is how a pull request stands: its State (OPEN, CLOSED,
// MERGED), the branch it merges into, its head commit, its review decision
// (APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED or none) and whether a review
// is asked for, and how many of its checks fail, run and pass.
type PullRequest struct {
	Number     int
	State      string
	Draft      bool
	Base       string
	HeadCommit string
	Review     string
	Requested  bool

	Failing, Running, Passing int
}

const prFields = `
fragment pr on PullRequest {
  number state isDraft
  headRefOid baseRefName isCrossRepository
  reviewDecision
  reviewRequests(first: 1) { totalCount }
  last: commits(last: 1) { nodes { commit { statusCheckRollup { contexts(last: 100) { nodes { __typename ... on CheckRun { status conclusion } ... on StatusContext { state } } } } } } }
}`

// node is a pull request as the API sends it.
type node struct {
	Number            int    `json:"number"`
	State             string `json:"state"`
	IsDraft           bool   `json:"isDraft"`
	HeadRefOid        string `json:"headRefOid"`
	BaseRefName       string `json:"baseRefName"`
	IsCrossRepository bool   `json:"isCrossRepository"`
	ReviewDecision    string `json:"reviewDecision"`
	ReviewRequests    struct {
		TotalCount int `json:"totalCount"`
	} `json:"reviewRequests"`
	Last struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup struct {
					Contexts struct {
						Nodes []check `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"last"`
}

// check is a check run, or a commit's status from a service without them.
type check struct {
	Typename   string `json:"__typename"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
}

func (n node) pullRequest() *PullRequest {
	pr := &PullRequest{Number: n.Number, State: n.State, Draft: n.IsDraft, Base: n.BaseRefName, HeadCommit: n.HeadRefOid,
		Review: n.ReviewDecision, Requested: n.ReviewRequests.TotalCount > 0}
	for _, last := range n.Last.Nodes {
		for _, c := range last.Commit.StatusCheckRollup.Contexts.Nodes {
			outcome := c.Conclusion
			if c.Typename == "StatusContext" {
				outcome = c.State
			}
			switch {
			case c.Typename == "CheckRun" && c.Status != "COMPLETED", outcome == "PENDING", outcome == "EXPECTED":
				pr.Running++
			case outcome == "SUCCESS", outcome == "NEUTRAL", outcome == "SKIPPED":
				pr.Passing++
			default:
				pr.Failing++
			}
		}
	}
	return pr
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
func PullRequests(wanted []Wanted) map[Wanted]*PullRequest {
	b, _ := Gh("api", "graphql", "-f", "query="+wantedQuery(wanted)) // it fails for one, but answers for the rest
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
	got := map[Wanted]*PullRequest{}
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
				got[w] = n.pullRequest()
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
