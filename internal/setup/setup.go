package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	weaver "github.com/robbowland/weaver"
	"github.com/robbowland/weaver/internal/adapter"
	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/session"
)

// reOurs is a hook of weaver's written as one command line (wvr by name or
// path, run as a hook): "wvr hook --async", "/some path/bin/wvr hook".
var reOurs = regexp.MustCompile(`^(exec )?('(.*/)?wvr'|(.*/)?wvr) hook( |$)`)

// A custom --bin can have any name. Both CLIs display this message
// while the hook runs. It also identifies the hook after a path change.
const customHookStatus = "Updating the Weaver board"

// Run adds Weaver's hooks to the agents' settings, each file backed up before
// it changes; the files it brings to other programs written (BroughtFiles);
// its files unpacked. `wvr` does the same as it starts (SelfSetup); this
// shows the changes.
func Run(args []string, self string, out io.Writer) error {
	dry, bin := false, self
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--dry-run":
			dry = true
		case "--bin":
			if i+1 >= len(args) {
				return &cli.ExitError{Code: 2, Err: errors.New("--bin needs a path")}
			}
			i++
			bin = args[i]
		default:
			return &cli.ExitError{Code: 2, Err: errors.New("usage: wvr setup [--dry-run] [--bin PATH]")}
		}
	}
	if !dry {
		if _, err := Runtime(); err != nil {
			return err
		}
	}
	ts := Timestamp()
	// Each configuration's problem is said as it comes; the others go on.
	var failed error
	var next []string
	for _, c := range adapter.All() {
		if !isDir(filepath.Dir(c.Settings)) && !c.Installed() {
			continue
		}
		ch, err := Plan(c, bin)
		if err != nil {
			fmt.Fprintln(os.Stderr, "weaver: "+err.Error())
			failed = cli.ErrSaid
			continue
		}
		next = append(next, c.AfterSetup)
		ch.Show(out)
		if dry || !ch.Changed() {
			continue
		}
		backup, err := ch.Apply(ts)
		if err != nil {
			fmt.Fprintln(os.Stderr, "weaver: "+err.Error())
			failed = cli.ErrSaid
			continue
		}
		if backup != "" {
			fmt.Fprintf(out, "backed up to %s\n", backup)
		}
	}
	for _, f := range BroughtFiles() {
		switch f.Fate() {
		case Current:
			fmt.Fprintf(out, "%s: %s is weaver's, as it writes it\n", f.Label, f.Path)
		case Yours:
			fmt.Fprintf(out, "%s: %s is yours, left alone\n", f.Label, f.Path)
		case ToWrite:
			if dry {
				fmt.Fprintf(out, "%s: would write %s\n", f.Label, f.Path)
			} else if err := f.Write(); err != nil {
				fmt.Fprintln(os.Stderr, "weaver: "+err.Error())
				failed = cli.ErrSaid
			} else {
				fmt.Fprintf(out, "%s: wrote %s\n", f.Label, f.Path)
			}
		}
	}
	if dry || failed != nil {
		return failed
	}
	for _, step := range next {
		fmt.Fprintln(out, "  - "+step)
	}
	return nil
}

// Change is what weaver's hooks make of an agent's hooks file: the
// file as it is (existed false: not there yet) and as it would be.
type Change struct {
	label, file string
	old, new    []byte
	existed     bool
}

// Plan is what putting weaver's embedded hooks, run by
// bin, into the agent's hooks file f would change.
func Plan(c adapter.CLI, bin string) (Change, error) {
	add, err := weaver.Files.ReadFile("config/" + string(c.Kind) + "-hooks.json")
	if err != nil {
		return Change{}, err
	}
	ch := Change{label: string(c.Kind), file: c.Settings}
	ch.old, err = os.ReadFile(c.Settings)
	switch {
	case err == nil:
		ch.existed = true
	case errors.Is(err, fs.ErrNotExist):
		ch.old = []byte("{}")
	default:
		// There, but not to be read (its permissions, a disk's error): never
		// taken for none, which would write weaver's hooks alone over it.
		return Change{}, fmt.Errorf("cannot read %s: %v", c.Settings, err)
	}
	if ch.new, err = mergeHooks(ch.old, add, bin); err != nil {
		return Change{}, fmt.Errorf("cannot parse %s: %v", c.Settings, err)
	}
	return ch, nil
}

// changed: does the file need writing (the same JSON, laid out differently,
// does not)?
func (ch Change) Changed() bool {
	var a, b bytes.Buffer
	return !ch.existed || json.Compact(&a, ch.old) != nil || json.Compact(&b, ch.new) != nil || a.String() != b.String()
}

// Show says what the change is: a diff, or that there is none.
func (ch Change) Show(out io.Writer) {
	if !ch.Changed() {
		fmt.Fprintf(out, "%s: %s already runs weaver on every event\n", ch.label, ch.file)
		return
	}
	fmt.Fprintf(out, "--- %s: %s\n", ch.label, ch.file)
	tmp, err := os.CreateTemp("", "weaver-setup.")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(ch.new); err != nil {
		return
	}
	if tmp.Close() != nil {
		return
	}
	from := ch.file
	if !ch.existed {
		from = "/dev/null"
	}
	d := exec.Command("diff", "-u", from, tmp.Name())
	d.Stdout = out
	_ = d.Run() // diff exits 1 when the files differ, which is the point
}

// Apply writes the change, the file backed up first (to its name and
// .bak.ts, -2 and on when that is taken) when it was there; the backup's
// name, or "". Whole or not at all: written beside the file it is (a link
// followed, so a linked settings file stays a link) and renamed over it,
// its mode kept, so a full disk, a crash or Claude Code reading it as it
// changes never sees it half written.
func (ch Change) Apply(ts string) (string, error) {
	target, mode := ch.file, os.FileMode(0o644)
	backup := ""
	if ch.existed {
		if t, err := filepath.EvalSymlinks(ch.file); err == nil {
			target = t
		}
		st, err := os.Stat(target)
		if err != nil {
			return "", fmt.Errorf("cannot read %s; not changing it", ch.file)
		}
		mode = st.Mode().Perm()
		if backup, err = backUp(target, ch.file+".bak."+ts, mode); err != nil {
			return "", fmt.Errorf("cannot back up %s; not changing it", ch.file)
		}
	} else if err := os.MkdirAll(filepath.Dir(ch.file), 0o755); err != nil {
		return "", fmt.Errorf("cannot create %s", filepath.Dir(ch.file))
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), filepath.Base(target)+".tmp")
	if err != nil {
		return backup, fmt.Errorf("cannot write %s (backup: %s)", ch.file, backup)
	}
	_, werr := tmp.Write(ch.new)
	serr := tmp.Sync()
	cerr := tmp.Close()
	if werr != nil || serr != nil || cerr != nil || os.Chmod(tmp.Name(), mode) != nil || os.Rename(tmp.Name(), target) != nil {
		os.Remove(tmp.Name())
		return backup, fmt.Errorf("cannot write %s (backup: %s)", ch.file, backup)
	}
	return backup, nil
}

// AddLine is the change that adds line at the end of file, for a file of
// yours weaver only adds to (Rex's init.lua loading weaver's keys): the
// file as it is, or none, and with line after what is there. Applied
// (Apply) as the hooks are, the file backed up beside it first.
func AddLine(label, file, line string) (Change, error) {
	ch := Change{label: label, file: file}
	old, err := os.ReadFile(file)
	switch {
	case err == nil:
		ch.existed = true
	case errors.Is(err, fs.ErrNotExist):
	default:
		return Change{}, fmt.Errorf("cannot read %s: %v", file, err)
	}
	ch.old = old
	ch.new = bytes.Clone(old)
	if len(old) > 0 && old[len(old)-1] != '\n' {
		ch.new = append(ch.new, '\n')
	}
	ch.new = append(ch.new, line+"\n"...)
	return ch, nil
}

func Timestamp() string { return time.Now().Format("20060102-150405") }

// backUp copies file from to a backup named as given, or with -2, -3, ...
// after it when that is taken (two setups in one second): never over
// another backup. The backup's name.
func backUp(from, name string, mode os.FileMode) (string, error) {
	b, err := os.ReadFile(from)
	if err != nil {
		return "", err
	}
	for i := 1; i < 100; i++ {
		to := name
		if i > 1 {
			to = name + "-" + strconv.Itoa(i)
		}
		f, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, werr := f.Write(b)
		if cerr := f.Close(); werr != nil || cerr != nil {
			os.Remove(to)
			return "", errors.Join(werr, cerr)
		}
		return to, nil
	}
	return "", errors.New("no backup name free")
}

// mergeHooks is settings with every weaver hook (whatever its form: "wvr
// hook", or a path to wvr with args) removed and
// add's hooks put in, their "wvr" run as bin: so a changed matcher or
// event never leaves a stale entry behind. Hooks of anything else are never
// touched; a matcher group left empty, or an event left with none, goes.
// Members keep their order; new events go last. Two-space indented, as jq
// writes it.
func mergeHooks(settings, add []byte, bin string) ([]byte, error) {
	top, ok := parseOobj(settings)
	if !ok {
		return nil, fmt.Errorf("not a JSON object")
	}
	var hooks oobj
	if r, ok := top.get("hooks"); ok {
		if hooks, ok = parseOobj(r); !ok {
			return nil, fmt.Errorf(".hooks is not an object")
		}
	}
	var kept oobj
	for _, ev := range hooks {
		groups, ok := rawArray(ev.v)
		if !ok {
			return nil, fmt.Errorf(".hooks.%s is not an array", ev.k)
		}
		var gs []json.RawMessage
		for _, g := range groups {
			grp, ok := parseOobj(g)
			hr, has := grp.get("hooks")
			if !ok || !has {
				gs = append(gs, g)
				continue
			}
			hs, ok := rawArray(hr)
			if !ok {
				return nil, fmt.Errorf(".hooks.%s has hooks that are not an array", ev.k)
			}
			var keep []json.RawMessage
			for _, h := range hs {
				var c struct {
					Command any    `json:"command"`
					Args    any    `json:"args"`
					Status  string `json:"statusMessage"`
				}
				// A hook that is not an object is not weaver's: kept.
				if json.Unmarshal(h, &c) == nil && isOurs(c.Command, c.Args, c.Status) {
					continue
				}
				keep = append(keep, h)
			}
			if len(keep) == 0 {
				continue
			}
			gs = append(gs, json.RawMessage(grp.set("hooks", joinRaw(keep)).String()))
		}
		if len(gs) > 0 {
			kept = append(kept, kv{ev.k, json.RawMessage(joinRaw(gs))})
		}
	}
	at, _ := parseOobj(add)
	ar, _ := at.get("hooks")
	adds, _ := parseOobj(ar)
	for _, ev := range adds {
		groups, _ := rawArray(ev.v)
		var gs []json.RawMessage
		if r, ok := kept.get(ev.k); ok {
			gs, _ = rawArray(r)
		}
		for _, g := range groups {
			grp, _ := parseOobj(g)
			hr, _ := grp.get("hooks")
			hs, _ := rawArray(hr)
			for i, h := range hs {
				ho, _ := parseOobj(h)
				if r, ok := ho.get("command"); ok {
					var c string
					if json.Unmarshal(r, &c) == nil {
						switch {
						case c == "wvr":
							c = bin
						case strings.HasPrefix(c, "exec wvr "):
							c = "exec " + session.Quote(bin) + c[len("exec wvr"):]
						case strings.HasPrefix(c, "wvr "):
							c = bin + c[3:]
						}
						if filepath.Base(bin) != "wvr" {
							ho = ho.set("statusMessage", quote(customHookStatus))
						}
						hs[i] = json.RawMessage(ho.set("command", quote(c)).String())
					}
				}
			}
			gs = append(gs, json.RawMessage(grp.set("hooks", joinRaw(hs)).String()))
		}
		kept = kept.set(ev.k, joinRaw(gs))
	}
	if kept == nil {
		kept = oobj{}
	}
	top = top.set("hooks", kept.String())
	var b bytes.Buffer
	if err := json.Indent(&b, []byte(top.String()), "", "  "); err != nil {
		return nil, err
	}
	b.WriteByte('\n')
	return b.Bytes(), nil
}

// isOurs is whether a hook runs weaver as a hook: its command wvr (by name
// or path, spaces and all) with hook its first argument, or one command
// line saying that (reOurs). Another program named wvr, or wvr run
// otherwise, is yours.
func isOurs(command, args any, status string) bool {
	s, ok := command.(string)
	if !ok {
		return false
	}
	if as, ok := args.([]any); ok && len(as) > 0 {
		first, _ := as[0].(string)
		return (filepath.Base(s) == "wvr" || status == customHookStatus) && first == "hook"
	}
	return reOurs.MatchString(s) || status == customHookStatus && strings.Contains(s, " hook --agent ")
}
