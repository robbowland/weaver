package linear

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// noKey is a Keychain with no key of weaver's, and none in the
// environment.
func noKey(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "security"), []byte("#!/bin/sh\nexit 44\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("LINEAR_API_KEY", "")
}

// fakeLinear is Linear's API at a test server, answering with answer for
// each request's query (and its variables), signed in as lin_test.
func fakeLinear(t *testing.T, answer func(q string, vars map[string]any) string) {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if r.Header.Get("Authorization") != "lin_test" || json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, `{"errors":[{"message":"no"}]}`, http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, answer(req.Query, req.Variables))
	}))
	t.Cleanup(s.Close)
	t.Setenv("WEAVER_LINEAR_URL", s.URL)
	t.Setenv("LINEAR_API_KEY", "lin_test")
}

// An issue is read with who made it and its comments, each with who wrote
// it, one by an integration with nobody; without a key, or such an issue, it
// says so.
func TestGet(t *testing.T) {
	fakeLinear(t, func(q string, vars map[string]any) string {
		if vars["id"] != "ENG-42" || !strings.Contains(q, "issue(id: $id)") {
			return `{"data":{"issue":null}}`
		}
		return `{"data":{"issue":{"identifier":"ENG-42","title":"Greet by name","description":"Say hello.","url":"u","branchName":"amy/eng-42-greet",
			"state":{"name":"Todo"},"creator":{"name":"Amy","displayName":"amy"},
			"comments":{"nodes":[{"body":"Soon?","user":{"name":"Bob","displayName":"bob"}},{"body":"Linked.","user":null}]}}}}`
	})
	want := Issue{Identifier: "ENG-42", Title: "Greet by name", Description: "Say hello.", URL: "u", BranchName: "amy/eng-42-greet",
		State: "Todo", Creator: "Amy", Comments: []Comment{{Author: "bob", Body: "Soon?"}, {Body: "Linked."}}}
	if got, err := Get("ENG-42"); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Get: %+v, %v; want %+v", got, err, want)
	}
	if _, err := Get("ENG-1"); err == nil || !strings.Contains(err.Error(), "ENG-1") {
		t.Errorf("no such issue: %v", err)
	}
	noKey(t)
	if _, err := Get("ENG-42"); !errors.Is(err, ErrNoKey) {
		t.Errorf("no key: %v", err)
	}
}
