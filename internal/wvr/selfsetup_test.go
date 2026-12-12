package wvr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/session"
)

// wvr sets itself up as it starts: only when it is the wvr on PATH, the
// hooks of an agent you have, and nothing the second time.
func TestSelfSetup(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(bin, "wvr")
	if err := os.WriteFile(self, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("WEAVER_SELF_SETUP", "")
	settings := filepath.Join(home, ".claude", "settings.json")

	t.Setenv("PATH", "/usr/bin:/bin")
	(&Env{&session.Env{Self: self}}).SelfSetup()
	if files.Exists(settings) || files.Exists(filepath.Join(home, ".claude")) {
		t.Fatal("not the wvr on PATH, yet set up")
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	(&Env{&session.Env{Self: self}}).SelfSetup()
	if files.Exists(filepath.Join(home, ".claude")) {
		t.Fatal("no Claude Code here, yet its settings were made")
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	(&Env{&session.Env{Self: self}}).SelfSetup()
	b, err := os.ReadFile(settings)
	if err != nil || !strings.Contains(string(b), `"`+self+`"`) {
		t.Fatalf("hooks not set up: %s", b)
	}
	(&Env{&session.Env{Self: self}}).SelfSetup()
	if b2, _ := os.ReadFile(settings); string(b2) != string(b) {
		t.Error("changed again")
	}
	if bk, _ := filepath.Glob(settings + ".bak.*"); len(bk) != 0 {
		t.Errorf("backups of a file that was not there: %v", bk)
	}
}

func TestSelfSetupPreservesOtherCodexHooks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home+"/codex")
	t.Setenv("CLAUDE_CONFIG_DIR", home+"/.claude")
	t.Setenv("XDG_CONFIG_HOME", home+"/config")
	t.Setenv("WEAVER_SELF_SETUP", "")
	t.Setenv("PATH", home+"/my bin:/usr/bin:/bin")
	self, hooks := home+"/my bin/wvr", home+"/codex/hooks.json"
	for path, content := range map[string]string{
		self:  "#!/bin/sh\n",
		hooks: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"personal-checks hook stop"}]}]}}`,
	} {
		if err := files.WriteAtomic(path, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(self, 0o755); err != nil {
		t.Fatal(err)
	}
	e := &Env{&session.Env{Self: self}}
	e.SelfSetup()
	b, err := os.ReadFile(hooks)
	if err != nil || !strings.Contains(string(b), "exec '"+self+"' hook --agent codex") || !strings.Contains(string(b), "personal-checks hook stop") {
		t.Fatalf("Codex hooks: %s (%v)", b, err)
	}
	e.SelfSetup()
	if backups, _ := filepath.Glob(hooks + ".bak.*"); len(backups) != 1 || files.Exists(home+"/.claude") {
		t.Fatalf("expected just one Codex backup, got %v", backups)
	}
}
