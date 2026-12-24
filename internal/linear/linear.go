// Package linear reads the Linear issue a thread starts from, through
// Linear's GraphQL API, signed in with a personal API key ($LINEAR_API_KEY,
// else the one kept in the macOS Keychain by `wvr linear login`).
//
// Its viewer query comes from linear-tui (https://github.com/k1-c/linear-tui,
// MIT, Copyright (c) 2026 k1-c).
package linear

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

// endpoint is Linear's API ($WEAVER_LINEAR_URL in tests).
func endpoint() string {
	if u := os.Getenv("WEAVER_LINEAR_URL"); u != "" {
		return u
	}
	return "https://api.linear.app/graphql"
}

// keychainService is the Keychain item weaver keeps the key in.
const keychainService = "weaver.linear"

// ErrNoKey says weaver has no Linear key: `wvr linear login` keeps one.
var ErrNoKey = errors.New("no Linear API key (wvr linear login)")

// Key is the API key weaver signs in to Linear with: $LINEAR_API_KEY, else
// the Keychain's.
func Key() (string, error) {
	if k := strings.TrimSpace(os.Getenv("LINEAR_API_KEY")); k != "" {
		return k, nil
	}
	out, err := exec.Command("security", "find-generic-password", "-s", keychainService, "-w").Output()
	if k := strings.TrimSpace(string(out)); err == nil && k != "" {
		return k, nil
	}
	return "", ErrNoKey
}

// SaveKey keeps key in the Keychain, through security's own prompt-less
// command mode, so the key is never on a command line.
func SaveKey(key string) error {
	if strings.ContainsAny(key, " \t\n\"'\\") {
		return errors.New("that is not an API key")
	}
	c := exec.Command("security", "-i")
	c.Stdin = strings.NewReader("add-generic-password -U -s " + keychainService + " -a linear -w " + key + "\n")
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("security: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// query runs a GraphQL query with variables, as key, into v (its data).
func query(key, q string, vars map[string]any, v any) error {
	body, err := json.Marshal(map[string]any{"query": q, "variables": vars})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("linear: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var r struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return fmt.Errorf("linear: %s", resp.Status)
	}
	if len(r.Errors) > 0 && (len(r.Data) == 0 || string(r.Data) == "null") {
		return errors.New("linear: " + r.Errors[0].Message)
	}
	if resp.StatusCode != http.StatusOK && len(r.Data) == 0 {
		return fmt.Errorf("linear: %s", resp.Status)
	}
	return json.Unmarshal(r.Data, v)
}

// Viewer is who key signs in as: their name, and their workspace's.
func Viewer(key string) (name, workspace string, err error) {
	var d struct {
		Viewer struct {
			Name         string
			Organization struct{ Name string }
		}
	}
	err = query(key, "query Viewer { viewer { name organization { name } } }", nil, &d)
	return d.Viewer.Name, d.Viewer.Organization.Name, err
}

// Issue is a Linear issue, as a thread's prompt reads it.
type Issue struct {
	Identifier  string
	Title       string
	Description string
	URL         string
	BranchName  string
	State       string
	Creator     string
	Comments    []Comment
}

// Comment is a comment on an issue.
type Comment struct{ Author, Body string }

// Get is issue id (ENG-42) with its comments, for a thread's prompt.
func Get(id string) (Issue, error) {
	key, err := Key()
	if err != nil {
		return Issue{}, err
	}
	type person struct{ Name, DisplayName string }
	var d struct {
		Issue *struct {
			Identifier, Title, Description, URL, BranchName string

			State    struct{ Name string }
			Creator  *person
			Comments struct {
				Nodes []struct {
					Body string
					User *person
				}
			}
		}
	}
	q := `query Issue($id: String!) { issue(id: $id) {
  identifier title description url branchName
  state { name }
  creator { name displayName }
  comments(first: 50) { nodes { body user { name displayName } } }
} }`
	if err := query(key, q, map[string]any{"id": id}, &d); err != nil {
		return Issue{}, err
	}
	if d.Issue == nil {
		return Issue{}, fmt.Errorf("linear: no issue %s", id)
	}
	it := Issue{Identifier: d.Issue.Identifier, Title: d.Issue.Title, Description: d.Issue.Description, URL: d.Issue.URL,
		BranchName: d.Issue.BranchName, State: d.Issue.State.Name}
	if d.Issue.Creator != nil {
		it.Creator = d.Issue.Creator.Name
	}
	for _, c := range d.Issue.Comments.Nodes {
		who := ""
		if c.User != nil {
			who = c.User.DisplayName
		}
		it.Comments = append(it.Comments, Comment{Author: who, Body: c.Body})
	}
	return it, nil
}
