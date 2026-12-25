package wvr

import (
	"cmp"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/robbowland/weaver/internal/adapter"
	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/git"
	"github.com/robbowland/weaver/internal/oneline"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
	"golang.org/x/term"
)

// Glyphs and colours: every state is a task cell, a mark between brackets.
const (
	GNeed = agent.CellNeedsYou
	GDone = agent.CellDone
	GSeen = agent.CellDone
	GWork = agent.CellWorking
	GIdle = agent.CellIdle
	GInt  = agent.CellInterrupted
	GEnd  = agent.CellEnded

	CRed   = "\033[38;2;255;59;47m"
	CGreen = "\033[38;2;57;217;122m"
	CGrey  = "\033[38;2;153;153;153m"
	CDim   = "\033[38;2;97;97;97m"
	CBold  = "\033[1m"
	CInk   = "\033[38;2;255;255;255m"
	COff   = "\033[0m"
)

// palette is the colours a list paints with: weaver's, or none (plain).
type palette struct{ red, green, grey, dim, off string }

// stateCell is row r's state cell, as the board paints it: by what it asks of you (session.Need), then how it is
// quiet.
func stateCell(r session.Row, now int64, p palette) string {
	switch r.Need(now) {
	case session.NeedYou:
		return paint(GNeed, p.red, p.dim, p.off)
	case session.NeedLook:
		return paint(GDone, p.green, p.dim, p.off)
	case session.NeedWait:
		return paint(GWork, p.grey, p.dim, p.off)
	case session.NeedNothing:
	}
	switch {
	case r.Exited, r.NotReporting(now):
	case r.State == agent.StateDone:
		return paint(GSeen, p.dim, p.dim, p.off)
	case r.State == agent.StateInterrupted:
		return paint(GInt, p.grey, p.dim, p.off)
	}
	return paint(GIdle, p.dim, p.dim, p.off)
}

// stateWord is row r's state in a word, as every card says it (an agent's,
// close's): exited, not reporting, needs you, done (not
// looked at yet), else its state's own word.
func stateWord(r session.Row, now int64) string {
	switch {
	case r.Exited:
		return "exited"
	case r.NotReporting(now):
		return "not reporting"
	}
	switch r.Need(now) {
	case session.NeedYou:
		return CRed + "needs you" + COff
	case session.NeedLook:
		return CGreen + string(agent.StateDone) + COff
	case session.NeedWait, session.NeedNothing:
	}
	return string(cmp.Or(r.State, agent.StateIdle))
}

// paint: a cell's brackets in dim, its mark in colour, each closed by off.
func paint(cell, colour, dim, off string) string {
	r := []rune(cell)
	for len(r) < 3 {
		r = append(r, ' ')
	}
	return dim + string(r[0]) + off + colour + string(r[1]) + off + dim + string(r[2]) + off
}

// age: 75s -> 1m, 2h ...
func age(s int64) string {
	switch {
	case s < 60:
		return strconv.FormatInt(s, 10) + "s"
	case s < 3600:
		return strconv.FormatInt(s/60, 10) + "m"
	case s < 172800:
		return strconv.FormatInt(s/3600, 10) + "h"
	}
	return strconv.FormatInt(s/86400, 10) + "d"
}

// ttySize is the terminal's rows and columns, from /dev/tty.
func ttySize() (rows, cols int, ok bool) {
	f, err := os.Open("/dev/tty")
	if err != nil {
		return 0, 0, false
	}
	defer func() { _ = f.Close() }()
	cols, rows, err = term.GetSize(int(f.Fd()))
	if err != nil || rows == 0 || cols == 0 {
		return 0, 0, false
	}
	return rows, cols, true
}

// lsSize is the dashboard's size, columns and lines:
// fzf's, which inside its border (border=true) is 4 columns and 2 lines
// short of the pane; else the terminal's.
func lsSize() (cols, lines int) {
	c, ok1 := cli.EnvInt("FZF_COLUMNS")
	l, ok2 := cli.EnvInt("FZF_LINES")
	if !ok1 || !ok2 {
		c, l = 0, 0
	}
	if c > 0 && l > 0 {
		c, l = c+4, l+2
	}
	if c == 0 || l == 0 {
		if r, k, ok := ttySize(); ok {
			l, c = r, k
		} else {
			c, l = 100, 40
			if n, ok := cli.EnvInt("COLUMNS"); ok {
				c = n
			}
			if n, ok := cli.EnvInt("LINES"); ok {
				l = n
			}
		}
	}
	return c, l
}

// The card: beside the list in a dashboard 150 columns wide or more (74 of
// them, its border included), else below it, in about 12 lines.
const cardW, cardH = 74, 12

func cardRight(cols int) bool { return cols >= 150 }

// lsWidth is the width of the dashboard's list: cols, less the card when
// that is beside it.
func lsWidth(cols int) int {
	if cardRight(cols) {
		return cols - cardW - 2
	}
	return cols
}

// sockBase is $FZF_SOCK without .sock: the dashboard's side files' stem.
func sockBase() string {
	s := os.Getenv("FZF_SOCK")
	if s == "" {
		return ""
	}
	return strings.TrimSuffix(s, ".sock")
}

// keepRows is rows as a list loads them, kept beside it (base.rows, base
// its side files' stem) for rowsChanged.
func keepRows(base, rows string) string {
	if base != "" {
		bestEffort(os.WriteFile(base+".rows", []byte(rows), 0o600))
	}
	return rows
}

// rowsChanged: are rows other than what the list at base last loaded? A
// list refreshed as threads change reloads only then: fzf runs its preview
// again on any reload, from the top, and a card you had scrolled would go
// back there for a change the list does not show.
func rowsChanged(base, rows string) bool {
	b, err := os.ReadFile(base + ".rows")
	return base == "" || err != nil || string(b) != rows
}

// A card you scroll holds its list: a reload would show the card from its
// top again, so while it is scrolled a refresh leaves the list as it is,
// till the cursor moves (focusRefresh) or the list is off screen. The mark
// is the list's input label, which shows nowhere: no list has an input
// border.
const scrolledMark = "scrolled"

// cardUnscrolled ends the hold, for actions that show the card from its
// top.
const cardUnscrolled = "change-input-label()"

// cardScrollBinds scroll the card as fzf does, marking it scrolled.
var cardScrollBinds = []string{
	"--bind", "preview-scroll-up,shift-up:preview-up+change-input-label(" + scrolledMark + ")",
	"--bind", "preview-scroll-down,shift-down:preview-down+change-input-label(" + scrolledMark + ")",
}

// focusRefresh, on a list's focus, ends its hold: the card you scrolled is
// left, and the refresh it held goes ahead.
func focusRefresh(refresh string) string {
	return `transform{[ "$FZF_INPUT_LABEL" = ` + scrolledMark + ` ] && echo "` + cardUnscrolled + `+` + refresh + `"}`
}

// cardHeld: does a refresh hold off for a list whose card you scrolled?
// (Rex does not say whether the list is on screen: it is taken to be.)
func cardHeld() bool { return os.Getenv("FZF_INPUT_LABEL") == scrolledMark }

// cardRoom is where the card goes in a dashboard cols x lines with a list of
// items lines (fzf's --preview-window), kept next to the socket (.room,
// .tight) for _chrome and _view.
func cardRoom(items, cols, lines int) string {
	pw, hide := "", false
	switch {
	case items == 0:
		pw = "down,50%,border-top,wrap,hidden"
	case cardRight(cols):
		pw = fmt.Sprintf("right,%d,border-left,wrap", cardW)
	default:
		p := lines - items - 5
		if p < 6 {
			hide, pw = true, "down,50%,border-top,wrap,hidden"
		} else {
			pw = fmt.Sprintf("down,%d,border-top,wrap", p)
		}
	}
	if base := sockBase(); base != "" {
		bestEffort(os.WriteFile(base+".room", []byte(pw+"\n"), 0o644))
		if hide {
			bestEffort(os.WriteFile(base+".tight", nil, 0o644))
		} else if files.Exists(base + ".tight") {
			os.Remove(base + ".tight")
		}
	}
	return pw
}

// The board's sections, each under its heading: what needs you, pinned on
// top across every repository (needs you, then done and not yet looked at:
// what alt+1 visits, in its order); then a section per group you filed
// threads in (store.Thread.Filed), and per repository, its project, each
// named for it; then REVIEWS, a group of its own place; then the threads
// lost with their session, and those you put on hold. A section's key
// names its items: its heading h<key>, the gap above it g<key>, its fold
// row m<key>, and a project's stage sub-heading s<key>.<stage>.
const (
	secNeeds   = "needs"
	secReviews = "reviews"
	secLost    = "lost"
	secHeld    = "held"
)

// groupKey is the section key of the group of that name, in any case: its
// name's hash, since you may type anything.
func groupKey(name string) string { return groupPrefix + pathKey(strings.ToLower(name)) }

// groupPrefix starts a group's section key, as p does a project's.
const groupPrefix = "u"

// projectKey is the section key of repository repo's project: its name,
// in characters an fzf action and the shell pass as they are.
func projectKey(repo string) string {
	return "p" + strings.Map(func(r rune) rune {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)) || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, repo)
}

// pathKey is a short key of p, a path or a name, for a section's key: its FNV-32a
// hash.
func pathKey(p string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(p)) // a hash's Write never fails
	return fmt.Sprintf("%08x", h.Sum32())
}

// GHeld is a held thread's cell; heldStale, how long a hold lasts before
// its age stands out, as a weekly look at what waits would catch it;
// heldFold, how many held threads show before the rest fold; idleOld, how
// long a project's thread rests unchanged before it folds.
const (
	GHeld     = "[=]"
	heldStale = 7 * 24 * 3600
	heldFold  = 3
	idleOld   = 24 * 3600
)

// wipLimit is how many threads you mean to have open at once ($WEAVER_WIP,
// 5 when unset; 0, no limit). Past it, the board's count says so, and the
// form for a new thread: a nudge to hold or close one, never a block.
func wipLimit() int {
	if n, ok := cli.EnvInt("WEAVER_WIP"); ok && n >= 0 {
		return n
	}
	return 5
}

// overWIP is whether n threads open is past the limit.
func overWIP(n int) bool { return wipLimit() > 0 && n > wipLimit() }

// boardRow is a row of the board: in section sec, ordered there by key;
// the group it is in (in a group's section), else its repository's name, folder (git.Where.Home), and where that is
// (place: its parent, tildified) when another repository has its name.
type boardRow struct {
	sec, group, repo, home, place            string
	key, pane, tab, glyph, name, fact, where string
	age, label, root, num                    string
	since                                    int64
	stage                                    stage
	lost, stale, working, old                bool
}

// stage is where a thread is in its work, which orders a project's
// section under a sub-heading each: its agent at work, a pull request of
// its open, or neither.
type stage int

const (
	stageWorking stage = iota
	stagePR
	stageIdle
	stageCount
)

// stageNames are the stages' sub-headings; stageKeys, their items' ids'.
var (
	stageNames = [stageCount]string{"working", "pr open", "idle"}
	stageKeys  = [stageCount]string{"working", "pr", "idle"}
)

// section is one of the board's sections: its key, heading and rows (as
// indexes, in order), and its fold, how many of them show before the rest
// fold into a row of their own (-1: none fold); its name, a group's or a
// project's repository's, and where that is when another has that name.
type section struct {
	key, head, name, place string
	rows                   []int
	fold                   int
	working                int
	latest                 int64
	stages                 [stageCount]int // a group's or a project's rows in each stage
}

// Where a section goes among the board's (section.rank): what needs you,
// your groups, the projects, then reviews, lost and held.
const (
	rankNeeds = iota
	rankGroup
	rankProject
	rankReviews
	rankLost
	rankHeld
)

// rank is where section s goes among the board's.
func (s *section) rank() int {
	switch s.key {
	case secNeeds:
		return rankNeeds
	case secReviews:
		return rankReviews
	case secLost:
		return rankLost
	case secHeld:
		return rankHeld
	}
	if strings.HasPrefix(s.key, groupPrefix) {
		return rankGroup
	}
	return rankProject
}

// staged: do section s's rows go by stage, its old ones folded: a group's
// and a project's?
func (s *section) staged() bool { return s.rank() == rankGroup || s.rank() == rankProject }

// subheads is how many stage sub-headings section s shows: one for each
// stage its rows are in, none when they are all in one.
func (s *section) subheads() int {
	n := 0
	for _, c := range s.stages {
		if c > 0 {
			n++
		}
	}
	if n < 2 {
		return 0
	}
	return n
}

// subhead is section s's sub-heading of stage st, an item of the board's
// list (Rows): its id, and its text painted with p.
func (s *section) subhead(st stage, p palette) (id, text string) {
	return "s" + s.key + "." + stageKeys[st], "  " + p.dim + stageNames[st] + " · " + strconv.Itoa(s.stages[st]) + p.off
}

// sections are rows rs (in order) in their sections, in the board's order:
// what needs you, your groups and then the projects, each busiest first (the
// most at work, then the latest to change), then reviews, lost and held. With
// fold (the board, not its text), HELD's past its newest heldFold and a
// group's or a project's threads idle past idleOld fold, two or more of them.
func sections(rs []boardRow, order []int, fold bool) []*section {
	by := map[string]*section{}
	var ss []*section
	for _, i := range order {
		r := rs[i]
		s := by[r.sec]
		if s == nil {
			head := map[string]string{secNeeds: "NEEDS YOU", secReviews: "REVIEWS", secLost: "LOST", secHeld: "HELD"}[r.sec]
			name := cmp.Or(r.group, r.repo, "/")
			if head == "" {
				head = strings.ToUpper(name)
				if r.place != "" {
					head += " · " + r.place
				}
			}
			s = &section{key: r.sec, head: head, name: name, place: r.place, fold: -1}
			by[r.sec] = s
			ss = append(ss, s)
		}
		s.rows = append(s.rows, i)
		if r.working {
			s.working++
		}
		s.latest = max(s.latest, r.since)
	}
	// A group's or a project's rows by stage, each stage's in the order they came.
	for _, s := range ss {
		if !s.staged() {
			continue
		}
		slices.SortStableFunc(s.rows, func(i, j int) int { return cmp.Compare(rs[i].stage, rs[j].stage) })
		for _, i := range s.rows {
			s.stages[rs[i].stage]++
		}
	}
	sort.SliceStable(ss, func(i, j int) bool {
		a, b := ss[i], ss[j]
		switch {
		case a.rank() != b.rank():
			return a.rank() < b.rank()
		case a.working != b.working:
			return a.working > b.working
		case a.latest != b.latest:
			return a.latest > b.latest
		}
		return a.head < b.head
	})
	if !fold {
		return ss
	}
	for _, s := range ss {
		keep := len(s.rows)
		switch {
		case s.key == secHeld:
			keep = min(keep, heldFold)
		case s.staged():
			// Its old threads are its last, idle's: latest first.
			for _, i := range s.rows {
				if rs[i].old {
					keep--
				}
			}
		}
		// One row left out shows as it is: its fold row would take its
		// line.
		if len(s.rows)-keep > 1 {
			s.fold = keep
		}
	}
	return ss
}

// shown are the rows section s shows, open (unfolded: wvr _fold) or not,
// and whether its fold row follows them: the rows a fold leaves out stand
// in that row, unless open.
func (s *section) shown(open bool) (rows []int, foldRow bool) {
	switch {
	case s.fold < 0:
		return s.rows, false
	case open:
		return s.rows, true
	}
	return s.rows[:s.fold], true
}

// foldRow is the row section s folds its rows into: its mark, its text and
// its card's title, folded or open.
func (s *section) foldRow(open bool, p palette) (mark, text, label string) {
	n := strconv.Itoa(len(s.rows) - s.fold)
	if s.key == secHeld {
		if open {
			return "…", p.dim + "⏎ folds them again" + p.off, "every held thread"
		}
		return "…", p.grey + n + " more held" + p.off + p.dim + " · ⏎ shows them" + p.off, n + " more held"
	}
	mark, act := "+", " · ⏎ shows them"
	if open {
		mark, act = "-", " · ⏎ folds them again"
	}
	in := s.name
	if s.place != "" {
		in += " · " + s.place
	}
	return mark, p.grey + n + " older" + p.off + p.dim + act + p.off, n + " older in " + in
}

// foldCard is the card of section key's fold row, title its label
// (foldRow): what it stands for, which enter shows and folds again.
func foldCard(key, title string) string {
	what := "the threads idle for more than " + inWords(idleOld)
	if key == secHeld {
		what = "the held threads past the newest " + strconv.Itoa(heldFold)
	}
	return titleLine(title) + CDim + "⏎ shows " + what + ", or folds them again" + COff + "\n"
}

// inWords is secs, a whole number of days or hours, as a card says it: a
// day, 2 days, an hour, 6 hours.
func inWords(secs int) string {
	n, unit := secs/3600, "hour"
	if secs%86400 == 0 {
		n, unit = secs/86400, "day"
	}
	if n == 1 {
		return map[string]string{"day": "a day", "hour": "an hour"}[unit]
	}
	return strconv.Itoa(n) + " " + unit + "s"
}

// foldTo is the board's action (wvr q) that shows the rows of section sec
// folded away, and once they are, puts the cursor on pane's row; with
// jump, jumps there too (Chrome).
func foldTo(q, sec, pane string, jump bool) string {
	if jump {
		pane += " jump"
	}
	return "execute-silent(" + q + " _fold m" + sec + " " + pane + ")+reload-sync(" + q + " _rows)"
}

// foldedIn is the section whose fold leaves pane's row off the board at
// base, as it last made its rows; "" when none does.
func foldedIn(base, pane string) string {
	b, _ := os.ReadFile(base + ".folded")
	for l := range strings.SplitSeq(string(b), "\n") {
		if p, sec, ok := strings.Cut(l, " "); ok && p == pane {
			return sec
		}
	}
	return ""
}

// unfolded are the sections whose folded rows the board at base shows
// (wvr _fold): their keys.
func unfolded(base string) map[string]bool {
	open := map[string]bool{}
	if base == "" {
		return open
	}
	b, _ := os.ReadFile(base + ".unfolded")
	for k := range strings.FieldsSeq(string(b)) {
		open[k] = true
	}
	return open
}

// onBoard are the agents a board lists, of agents: a thread's own board
// (local, its Rex session) has the agents in that session, its agent and
// its helpers, each helper by its window's label when it has one; the
// board of every thread has the rest but the helpers, each thread as it
// shows (session.Row.Shown: what its helpers need of you rolled in).
func onBoard(agents []session.Row, local string) []session.Row {
	var out []session.Row
	for _, a := range agents {
		switch {
		case local != "":
			if a.Session != local {
				continue
			}
			if a.Helper() && a.WindowName != "" {
				a.Title = a.WindowName
			}
		case a.Helper():
			continue
		default:
			a = a.Shown()
		}
		out = append(out, a)
	}
	return out
}

// Rows is the dashboard's lines for fzf: one TAB-separated item per line,
// id pane tab prev next label display, with the border's label, the header
// and the 1-9 keys next to $FZF_SOCK. With token, the reload a refresh
// asked for (Refresh), the rows that refresh made, when they are still
// the ones it kept for that token (takeNext): made a moment ago, their
// side files written with them, they need no second look at the fleet.
func (e *Env) Rows(token string) string {
	base := sockBase()
	if rows, ok := takeNext(base, token); ok {
		return keepRows(base, rows)
	}
	return keepRows(base, e.rows(false))
}

// Refresh is what the board does as threads change (`_refresh`, which
// session.pushStatus posts): nothing while you read a card you scrolled
// (cardHeld) or type in the input line (fzf drops what you type while it
// loads rows; browseActs catches up); else its rows again if they changed,
// else its chrome alone.
func (e *Env) Refresh() string {
	if cardHeld() || searching() {
		return ""
	}
	base := sockBase()
	if rows := e.rows(false); rowsChanged(base, rows) {
		return "reload-sync(COLOR=1 " + session.Quote(e.Self) + " _rows" + keepNext(base, rows) + ")\n"
	}
	return e.Chrome()
}

// keepNext keeps rows a refresh made for the reload it asks for (base.next:
// a token, then the rows): " TOKEN", the reload's argument, or "" when
// they could not be kept (the reload makes its own).
func keepNext(base, rows string) string {
	if base == "" {
		return ""
	}
	token := strconv.FormatInt(time.Now().UnixNano(), 36)
	if files.WriteAtomic(base+".next", []byte(token+"\n"+rows)) != nil {
		return ""
	}
	return " " + token
}

// takeNext is the rows kept for token (keepNext), taken: false when there
// is no token, or the rows kept are another's (a later refresh's, whose
// own reload takes them; this one makes its own).
func takeNext(base, token string) (string, bool) {
	if base == "" || token == "" {
		return "", false
	}
	b, err := os.ReadFile(base + ".next")
	if err != nil {
		return "", false
	}
	t, rows, ok := strings.Cut(string(b), "\n")
	if !ok || t != token {
		return "", false
	}
	os.Remove(base + ".next")
	return rows, true
}

// lsJump is what the board does to jump to the row the cursor is on
// ($LS_JUMP, which ls sets for its fzf).
func lsJump() string { return cmp.Or(os.Getenv("LS_JUMP"), "print(jump)+accept") }

// PlainRows is the board as text, $COLUMNS wide (`wvr ls | cat`).
func (e *Env) PlainRows() string { return e.rows(true) }

func (e *Env) rows(plain bool) string {
	agents, now := e.AgentRows()
	return e.board(plain, onBoard(agents, os.Getenv("LS_SESSION")), e.LostRows(), now)
}

// boardSet is the board's rows, and what its title and layout need of
// them: rs[:live] are the live agents', the rest lost or held threads'.
type boardSet struct {
	rs         []boardRow
	live       int
	states     [3]int // needs you, done and working, read-only threads too: the title's counts
	wn, wf, ww int    // the widest name, fact and where
	numw       int    // the threads' numbers' width: 2 at least
	nums       bool   // whether a live thread has a number
}

// boardRows are the board's rows (boardSet): agents', then lost's, at now
// (epoch s), their cells painted with p.
func (e *Env) boardRows(agents []session.Row, lost []session.LostRow, now int64, p palette) boardSet {
	bs := boardSet{numw: 2}
	// When the Claude Code agents start now last changed: an agent started
	// before runs an older one (outdated). A few stats. And the threads'
	// pull requests, as the tender last read them (notePRs).
	_, installed := claudeInstalled()
	prs := e.readPRs()
	for _, a := range agents {
		if a.Pane == "" {
			continue
		}
		since := now
		if a.Since > 0 {
			since = a.Since
		}
		name := a.Called()
		// Its section is what it asks of you (session.Need), as the status
		// line counts it, else its group or project; the glyph and fact say how.
		need := a.Need(now)
		pr := prs[string(a.Pane)]
		glyph, fact := stateCell(a, now, p), rowSignals(rowFact(a, now), a, now, pr, outdated(a, installed))
		w := git.WhereOf(a.Root)
		// Needs you, done and working: longest first; the rest: latest
		// first.
		k := since
		if need == session.NeedNothing {
			k = 10000000000 - since
		} else {
			bs.states[need]++
		}
		// In a project, its heading names the repository: the branch is
		// what tells its rows apart.
		sec, where, group := projectKey(w.Repo), w.Branch, ""
		switch {
		case need == session.NeedYou || need == session.NeedLook:
			sec, where = secNeeds, w.Name()
		case a.Group == store.GroupReviews:
			sec, where = secReviews, w.Name()
		case a.Group != "":
			sec, where, group = groupKey(a.Group), w.Name(), a.Group
		}
		st := stageIdle
		switch {
		case need == session.NeedWait:
			st = stageWorking
		case pr.State == prOpen:
			st = stagePR
		}
		pn, _ := strconv.Atoi(string(a.Pane))
		r := boardRow{sec: sec, group: group, repo: w.Repo, home: w.Home, key: fmt.Sprintf("%d%011d%08d", need, k, pn), pane: string(a.Pane), tab: string(a.Window), glyph: glyph,
			name: name, fact: fact, where: where, age: age(now - since), root: a.Root, since: since, stage: st,
			working: need == session.NeedWait, old: need == session.NeedNothing && st == stageIdle && now-since > idleOld}
		r.label = name + " · " + w.Name() + " · turn " + strconv.Itoa(a.Turn)
		if agent.Recorded(a.Agent) != agent.Claude {
			r.label += " · " + string(a.Agent)
		}
		if a.Tnum > 0 {
			r.num = strconv.Itoa(a.Tnum)
			bs.nums = true
			bs.numw = max(bs.numw, len(r.num))
		}
		bs.wn = max(bs.wn, ansi.StringWidth(name))
		bs.wf = max(bs.wf, ansi.StringWidth(fact))
		bs.rs = append(bs.rs, r)
	}
	bs.live = len(bs.rs)
	running := map[string]bool{}
	for _, a := range agents {
		if a.Pane != "" && a.Sid != "" {
			running[a.Sid] = true
		}
	}
	// Threads lost with their session (a crash, or quit), then those you
	// held, last: enter resumes one in a session of its own (wvr resume).
	for _, l := range lost {
		// Held a moment ago: its agent is still closing.
		if l.Sid != "" && running[l.Sid] {
			continue
		}
		since := now
		if cli.Digits(l.Lost) {
			since, _ = strconv.ParseInt(l.Lost, 10, 64)
		}
		// Named as it was when live.
		name := l.Called()
		sec, fact, glyph, was := secLost, "its session went · ⏎ resumes", paint(GEnd, p.grey, p.dim, p.off), "lost"
		if l.Held != "" {
			since, _ = strconv.ParseInt(l.Held, 10, 64)
			sec, fact, glyph, was = secHeld, cmp.Or(l.Note, "held · ⏎ resumes"), paint(GHeld, p.grey, p.dim, p.off), "held"
		}
		where := git.WhereOf(l.Dir).Name()
		r := boardRow{sec: sec, key: fmt.Sprintf("%011d%08d", 10000000000-since, len(bs.rs)), pane: l.Target,
			glyph: glyph, lost: true, name: name, fact: fact, where: where, since: since,
			age: age(now - since), root: l.Dir, label: name + " · " + where + " · " + was,
			stale: sec == secHeld && now-since > heldStale}
		bs.wn = max(bs.wn, ansi.StringWidth(name))
		bs.wf = max(bs.wf, ansi.StringWidth(fact))
		bs.rs = append(bs.rs, r)
	}
	// Two repositories of one name (~/code/api, ~/work/api): a section
	// each, its heading saying where it is.
	rs := bs.rs
	homes := map[string][]string{}
	for _, r := range rs[:bs.live] {
		if r.sec == projectKey(r.repo) && !slices.Contains(homes[r.sec], r.home) {
			homes[r.sec] = append(homes[r.sec], r.home)
		}
	}
	for i := range rs[:bs.live] {
		if r := &rs[i]; len(homes[r.sec]) > 1 {
			r.sec += "-" + pathKey(r.home)
			r.place = tildify(filepath.Dir(r.home))
		}
	}
	// Two agents in one worktree: say so (×2).
	for i := range rs {
		if i < bs.live {
			c := 0
			for j := range bs.live {
				if rs[j].root == rs[i].root {
					c++
				}
			}
			if c > 1 {
				rs[i].where = strings.TrimPrefix(rs[i].where+" ×"+strconv.Itoa(c), " ")
			}
		}
		bs.ww = max(bs.ww, ansi.StringWidth(rs[i].where))
	}
	return bs
}

// ageW is the width of the board's age column.
const ageW = 3

// boardLayout is how the board lays out its rows: the name, fact and
// where columns' widths (0: not shown), sep between the glyph and the
// name, a gap line between sections or not, the rows' width, and the
// list's columns (lsSize; 0 when plain).
type boardLayout struct {
	name, fact, where int
	sep               string
	gaps              bool
	width, cols       int
}

// layBoard is the board's layout (boardLayout) for rows bs, listed rows
// shown (their fold rows too) in groups sections, plain or as the list
// shows them; not plain, it makes the card room (cardRoom).
func layBoard(bs boardSet, listed, groups int, plain bool) boardLayout {
	width := 100
	if n, ok := cli.EnvInt("COLUMNS"); ok {
		width = n
	}
	if width < 40 {
		width = 40
	}
	n, wn, wf, ww := len(bs.rs), bs.wn, bs.wf, bs.ww
	// Columns: key and glyph, name, fact, where (when there is room), age.
	// fzf searches only what follows the TAB after the glyph (--nth 2).
	pre, sep, cw, gaps := 5, "  ", 0, true
	lsCols, lsLines := 0, 0
	if !plain {
		pre, sep = bs.numw+6, " \t"
		// The layout.
		nn := min(wn+2, 42)
		nf, nw := 0, 0
		if wf > 0 {
			nf = min(wf+2, 58)
		}
		if ww > 0 {
			nw = min(ww+2, 30)
		}
		// Each section's heading and the gap under it (the last one's
		// between the list and its keys).
		items := 0
		if n > 0 {
			items = listed + groups*2
		}
		lsCols, lsLines = lsSize()
		if n > 0 && items+4 > lsLines {
			gaps, items = false, listed+groups
		}
		width = lsWidth(lsCols) - 7
		// Repo/branch only when the name and the fact keep 24 and 20 columns.
		if nw > 0 && width-nw >= pre+min(nn, 24)+min(nf, 20)+ageW {
			cw = nw
		}
		cardRoom(items, lsCols, lsLines)
	} else if width >= 96 && ww > 0 {
		cw = min(ww+2, 30)
	}
	k := width - pre - ageW - cw
	// The name comes first: at least 24 columns, 45% of the room once there
	// is plenty, but never past 42.
	cn := k * 45 / 100
	cn = max(cn, 24)
	cn = min(cn, 42)
	if wn > 0 && wn+2 < cn {
		cn = wn + 2
	}
	cf := k - cn
	if cf < 10 {
		cn, cf = k, 0
	}
	// No wider than the facts need: repo/branch and age stay close by.
	if cf > wf+2 {
		cf = wf + 2
	}
	if wf == 0 {
		cf = 0
	}
	return boardLayout{name: cn, fact: cf, where: cw, sep: sep, gaps: gaps, width: pre + cn + cf + cw + ageW, cols: lsCols}
}

// boardTitle is the board's title: the threads live (against the limit
// you set, past it) and the counts of states (wvr status's) at the
// right, painted with p and bold, spread over room columns: by a rule
// (the list's border label), or plain by spaces.
func boardTitle(live int, states [3]int, p palette, bold string, plain bool, room int) string {
	red, green, grey, dim, off := p.red, p.green, p.grey, p.dim, p.off
	titleL := "[ WEAVER :: THREADS ]"
	// Past the limit you set yourself: the count against it, a shade
	// brighter.
	over := ""
	if overWIP(live) {
		over = "/" + strconv.Itoa(wipLimit())
	}
	if live > 0 {
		titleL += " " + strconv.Itoa(live) + over
	}
	tk := bold
	if !plain && bold != "" {
		tk = CBold + CInk
	}
	tl := dim + "[" + off + " " + tk + "WEAVER" + off + " " + dim + "::" + off + " " + grey + "THREADS" + off + " " + dim + "]" + off
	switch {
	case live > 0 && over != "" && grey != "":
		tl += " " + CInk + strconv.Itoa(live) + off + dim + over + off
	case live > 0:
		tl += " " + grey + strconv.Itoa(live) + over + off
	}
	titleR, tc := "", ""
	for g := range 3 {
		if states[g] == 0 {
			continue
		}
		shown, c := GWork, grey
		switch g {
		case 0:
			shown, c = GNeed, red
		case 1:
			shown, c = GDone, green
		}
		titleR += shown + " " + strconv.Itoa(states[g]) + "  "
		tc += paint(shown, c, dim, off) + " " + grey + strconv.Itoa(states[g]) + off + "  "
	}
	titleR, tc = strings.TrimSuffix(titleR, "  "), strings.TrimSuffix(tc, "  ")
	gap := ""
	if !plain {
		k := max(room-4-ansi.StringWidth(titleL)-ansi.StringWidth(titleR)-4, 1)
		if titleR != "" {
			gap = " " + dim + strings.Repeat("─", k) + off + " "
		}
	} else {
		gap = strings.Repeat(" ", max(room-ansi.StringWidth(titleL)-ansi.StringWidth(titleR), 2))
	}
	return tl + gap + tc
}

// board is the board's lines (rows) for agents, the agents it lists
// (onBoard), and lost, the threads lost or held, at now (epoch s).
func (e *Env) board(plain bool, agents []session.Row, lost []session.LostRow, now int64) string {
	var b strings.Builder
	colour := os.Getenv("COLOR")
	if _, set := os.LookupEnv("COLOR"); !set && !plain {
		colour = "1"
	}
	red, green, grey, dim, bold, off := "", "", "", "", "", ""
	if colour == "1" {
		red, green, grey, dim, bold, off = CRed, CGreen, CGrey, CDim, CBold, COff
	}
	p := palette{red, green, grey, dim, off}
	jump := lsJump()
	bs := e.boardRows(agents, lost, now, p)
	rs, live, numw, nums := bs.rs, bs.live, bs.numw, bs.nums
	n := len(rs)
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return rs[order[i]].key < rs[order[j]].key })
	// The sections, and the rows the board shows of each: those a fold
	// leaves out, unless you unfolded them, stand in one row of their own.
	base := sockBase()
	secs, open := sections(rs, order, !plain), unfolded(base)
	listed := 0
	for _, s := range secs {
		rows, foldRow := s.shown(open[s.key])
		listed += len(rows) + s.subheads()
		if foldRow {
			listed++
		}
	}

	lay := layBoard(bs, listed, len(secs), plain)
	cn, cf, cw, sep, gaps := lay.name, lay.fact, lay.where, lay.sep, lay.gaps
	// The title: the thread count, and the counts (wvr status's) at the right.
	room := lay.cols
	if plain {
		room = lay.width
	}
	title := boardTitle(live, bs.states, p, bold, plain, room)
	if !plain {
		// The border's label, and (no agents) what to do, for the header.
		if base != "" {
			bestEffort(files.Put(base+".label", " "+title+" "))
			out := ""
			if n == 0 {
				c, l := lsSize()
				out, _ = welcome(c, l, session.Quote(e.Self))
			}
			bestEffort(files.Put(base+".title", out))
			if n == 0 {
				bestEffort(os.WriteFile(base+".keys", nil, 0o644))
				bestEffort(os.WriteFile(base+".folded", nil, 0o644))
			}
		}
		if n == 0 {
			return ""
		}
	} else {
		b.WriteString(title + "\n\n")
		if n == 0 {
			b.WriteString("No agents in session " + e.Session + ".\n")
			return b.String()
		}
	}

	// Positions first (headings and gaps take one each), so each heading and
	// gap knows the agents around it.
	type item struct {
		id, pane, tab, text, label string
		isAgent                    bool
	}
	var ls []item
	var keyl [10]string
	q, folds := session.Quote(e.Self), ""
	a := 0
	for si, s := range secs {
		if si > 0 && gaps {
			ls = append(ls, item{id: "g" + s.key})
		}
		t := grey + s.head + off + dim + " · " + off + grey + strconv.Itoa(len(s.rows)) + off
		if plain {
			t = s.head + " · " + strconv.Itoa(len(s.rows))
		}
		ls = append(ls, item{id: "h" + s.key, text: t})
		rows, foldRow := s.shown(open[s.key])
		// The threads folded away, for _pos (foldedIn); a 1-9 key's unfolds
		// them, and the load that shows its thread puts the cursor there and
		// jumps (Chrome).
		for _, i := range s.rows[len(rows):] {
			if rs[i].lost {
				continue
			}
			folds += rs[i].pane + " " + s.key + "\n"
			if c := rs[i].num; nums && len(c) == 1 && c >= "1" && c <= "9" {
				keyl[c[0]-'0'] = foldTo(q, s.key, rs[i].pane, true)
			}
		}
		// A project's rows under a sub-heading per stage, when there are two
		// or more; its fold row is idle's.
		staged, last := s.subheads() > 0, stage(-1)
		addSubhead := func(st stage) {
			id, t := s.subhead(st, p)
			ls = append(ls, item{id: id, text: t})
			last = st
		}
		for _, i := range rows {
			r := rs[i]
			if staged && r.stage != last {
				addSubhead(r.stage)
			}
			lead := ""
			if r.lost {
				// A lost thread: no number, no 1-9 key.
				if !plain {
					lead = strings.Repeat(" ", numw) + " "
				}
			} else if !plain {
				a++
				// Threads' stable numbers when they have them, else the rows'
				// order; two digits (01).
				c, shown := "", ""
				if nums {
					c, shown = r.num, r.num
				} else {
					c = strconv.Itoa(a)
					if a <= 9 {
						shown = c
					}
				}
				if shown != "" {
					v, _ := strconv.Atoi(shown)
					shown = fmt.Sprintf("%02d", v)
				}
				lead = dim + fmt.Sprintf("%*s", numw, shown) + off + " "
				if len(c) == 1 && c >= "1" && c <= "9" {
					keyl[c[0]-'0'] = "pos(" + strconv.Itoa(len(ls)+1) + ")+" + jump
				}
			}
			f := oneline.Fit(r.name, cn-2)
			if s.key != secNeeds {
				f = grey + f + off
			}
			out := lead + r.glyph + sep + f + "  "
			if cf > 0 {
				out += grey + oneline.Fit(r.fact, cf-2) + off + "  "
			}
			if cw > 0 {
				out += dim + oneline.Fit(r.where, cw-2) + off + "  "
			}
			// A hold past a week: its age stands out, a nudge to look at it.
			ac := dim
			if r.stale {
				ac = grey
			}
			out += ac + fmt.Sprintf("%*s", ageW, r.age) + off
			id := "a" + r.pane
			if r.lost {
				id = "l" + r.pane
			}
			ls = append(ls, item{id: id, pane: r.pane, tab: r.tab, text: out, label: r.label, isAgent: true})
		}
		// The rows folded away, or unfolded: one row, whose enter folds or
		// unfolds them (wvr _fold).
		if foldRow {
			if staged && last != stageIdle {
				addSubhead(stageIdle)
			}
			mark, t, label := s.foldRow(open[s.key], p)
			ls = append(ls, item{id: "m" + s.key, text: strings.Repeat(" ", numw) + " " + dim + mark + off + sep + t, label: label, isAgent: true})
		}
	}
	// A gap under the last section too, between the list and its keys.
	if gaps && len(secs) > 0 && !plain {
		ls = append(ls, item{id: "gz"})
	}
	if plain {
		for _, it := range ls {
			if it.id[0] == 'g' {
				b.WriteString("\n")
			} else {
				b.WriteString(it.text + "\n")
			}
		}
		return b.String()
	}
	// 1-9: fzf actions that pick those agents; and the agents folded away,
	// by section (foldedIn).
	if base != "" {
		keys := ""
		for c := 1; c <= 9; c++ {
			keys += keyl[c] + "\n"
		}
		bestEffort(files.Put(base+".keys", keys))
		bestEffort(files.Put(base+".folded", folds))
	}
	for i, it := range ls {
		if it.isAgent {
			fmt.Fprintf(&b, "%s\t%s\t%s\t\t\t%s\t%s\n", it.id, it.pane, it.tab, it.label, it.text)
			continue
		}
		prevp, nextp := "", ""
		for j := i - 1; j >= 0; j-- {
			if ls[j].isAgent {
				prevp = strconv.Itoa(j + 1)
				break
			}
		}
		for j := i + 1; j < len(ls); j++ {
			if ls[j].isAgent {
				nextp = strconv.Itoa(j + 1)
				break
			}
		}
		fmt.Fprintf(&b, "%s\t\t\t%s\t%s\t\t%s\t\n", it.id, prevp, nextp, it.text)
	}
	return b.String()
}

// rowFact is what a live row says of its agent: what it waits on, what it
// runs (else does) while it works, what it last said, or why it is quiet.
func rowFact(a session.Row, now int64) string {
	switch {
	case a.Exited:
		return "exited · R starts it again, x closes it"
	case a.State == agent.StateNeedsYou:
		return cmp.Or(a.Waiting, "input")
	case a.State == agent.StateWorking:
		switch {
		case a.Doing != "":
			return "running " + a.Doing
		case a.Bg > 0:
			return strconv.Itoa(a.Bg) + " in background"
		case a.Nsub > 0:
			return strconv.Itoa(a.Nsub) + " subagent" + plural(a.Nsub)
		case a.Ttotal > 0:
			return strconv.Itoa(a.Tdone) + "/" + strconv.Itoa(a.Ttotal) + " tasks"
		case a.File != "":
			return "editing " + a.File
		}
		// Nothing it runs or edits yet: the model at work.
		return "thinking"
	case a.State == agent.StateDone:
		return a.Last
	case a.State == agent.StateInterrupted:
		return string(agent.StateInterrupted)
	case a.NotReporting(now):
		if cli, ok := adapter.Lookup(a.Agent); ok && cli.TrustHint != "" {
			return cli.TrustHint
		}
		return "not reporting"
	case a.State == agent.StateStarting:
		// Its agent reports within seconds.
		return string(agent.StateStarting)
	case a.Turn == 0:
		return "no prompt yet"
	}
	// Idle, or ended: quiet, the idle cell.
	return ""
}

// rowSignals is a live row's fact (rowFact) with what matters beyond its
// agent's turn: its pull request merged (x closes the thread, in place of
// the rest), its checks failing while it rests, a thread's agent behind an
// update of Claude Code (behind: R restarts it onto the new one; R
// restarts only a thread's), each first. Mid-turn, the turn's fact stands
// alone (R would stop the turn).
func rowSignals(fact string, a session.Row, now int64, pr threadPR, behind bool) string {
	if a.MidTurn(now) || a.NotReporting(now) {
		return fact
	}
	if pr.State == prMerged {
		return "merged · x closes"
	}
	if a.Exited {
		return fact
	}
	var out []string
	if pr.State == prOpen && pr.Checks == checksFailing && atRest(a, now) {
		out = append(out, "checks failing")
	}
	if behind && a.Tnum > 0 {
		out = append(out, "update · R")
	}
	if fact != "" {
		out = append(out, fact)
	}
	return strings.Join(out, " · ")
}

// boardHints are the dashboard's footer: the keys that work now, as many as
// fit the list's width, ? always last; the rest are in its help. ⏎ opens a
// row's thread: its window, or a lost or held one in a session of its own.
func (e *Env) boardHints() []choice {
	browse := "⏎ OPEN|n NEW|x CLOSE|h HOLD|/ SEARCH|v REVIEW|ctrl+q QUIT"
	search := "⏎ OPEN|esc BACK|ctrl+e REVIEW"
	// x closes the threads marked (space), when any are: how many.
	if n := os.Getenv("FZF_SELECT_COUNT"); n != "" && n != "0" {
		browse = strings.Replace(browse, "x CLOSE", "x CLOSE "+n, 1)
	}
	// A toggle says where it goes next: ? from the help back to the card.
	showing, base := "", sockBase()
	if base != "" {
		showing, _ = files.FirstLine(base + ".view")
	}
	helpWhat := "HELP"
	if showing == "help" {
		helpWhat = "CARD"
	}
	cols, _ := lsSize()
	width := lsWidth(cols) - 6
	w := 0
	var items []string
	help := false
	total := os.Getenv("FZF_TOTAL_COUNT")
	switch kind, which := editing(); {
	case kind == editRename:
		items = []string{"⏎ SAVE", "esc CANCEL", "ctrl+u CLEAR"}
	case kind == editMove:
		items = []string{"⏎ FILE", "esc CANCEL", "ctrl+u CLEAR"}
		// The groups there are, to file it in one of them.
		if gs := e.groups(); len(gs) > 0 {
			items = append(items, "· "+strings.ToUpper(strings.Join(gs, ", ")))
		}
	case kind == editHold:
		items = []string{"⏎ HOLD", "esc CANCEL"}
		// Said while you type, where the ghost would go.
		if p, ok := e.paneOfThread(which); ok {
			if st, err := store.ReadState(e.StateFile(p)); err == nil && st.State == agent.StateWorking {
				items = append(items, "! MID-TURN: HOLDING STOPS IT")
			}
		}
	case searching():
		items = strings.Split(search, "|")
	case os.Getenv("LS_EMPTY") == "1" || total == "0":
		if os.Getenv("LS_HOME") != "" {
			items = []string{"n NEW THREAD", "ctrl+q QUIT"}
		} else {
			items = []string{"n NEW THREAD", "q BACK", "ctrl+q QUIT"}
		}
	default:
		items = strings.Split(browse, "|")
		help, w = true, 6
		// A thread you held a moment ago, while its agent closes.
		if which, err := files.FirstLine(base + ".holding"); base != "" && err == nil {
			if _, ok := e.paneOfThread(which); ok {
				items = append([]string{"… HOLDING " + which}, items...)
			} else {
				bestEffort(os.Remove(base + ".holding"))
			}
		}
	}
	var hs []choice
	for _, it := range items {
		if w+ansi.StringWidth(it)+2 > width {
			break
		}
		k, rest, _ := strings.Cut(it, " ")
		hs = append(hs, choice{k, rest})
		w += ansi.StringWidth(it) + 2
	}
	if help {
		hs = append(hs, choice{"?", helpWhat})
	}
	return hs
}

// Footer is the dashboard's footer: its hints, each a button.
func (e *Env) Footer() string { return hintLine(e.boardHints(), 2) + "\n" }

// welcome is the empty board's header: what to do, centred in the room
// the list has on a terminal cols x lines (a third of the way down, as a
// card sits), and for each of its lines (from 1) what a click on it does,
// "" for none: each key line is its key's button. An Alt key's button runs
// what the key does (wvr, as q quotes it).
func welcome(cols, lines int, q string) (string, []string) {
	type row struct{ key, what, act string }
	rows := []row{{"n", "start a thread here", "trigger(n)"}, {"alt+N", "start one from anywhere", "execute-silent(" + q + " _popup new)"},
		{"a", "resume a conversation as a thread", "trigger(a)"}}
	about := "a thread is a task, its worktree, and an agent beside its review"
	note := "or start claude in any pane: weaver follows it"
	text := []string{CBold + CInk + "No threads yet" + COff, CGrey + about + COff, ""}
	acts := []string{"", "", ""}
	w := max(ansi.StringWidth(about), ansi.StringWidth(note))
	for _, r := range rows {
		text = append(text, CInk+fmt.Sprintf("%-8s", r.key)+COff+CGrey+r.what+COff)
		acts = append(acts, r.act)
		w = max(w, 8+ansi.StringWidth(r.what))
	}
	text = append(text, "", CDim+note+COff)
	acts = append(acts, "", "")
	// The room (no card beside an empty list): less the borders and the
	// gutter.
	pad := strings.Repeat(" ", max((cols-4-w)/2, 0))
	top := max((lines-4-len(text))/3, 0)
	var b strings.Builder
	for range top {
		b.WriteString("\n")
	}
	for i, t := range text {
		if i > 0 {
			b.WriteString("\n")
		}
		if t != "" {
			b.WriteString(pad + t)
		}
	}
	return b.String(), append(make([]string, top), acts...)
}

// welcomeClick is the action for a click on line (from 1) of the empty
// board's welcome, when it shows.
func welcomeClick(q string) string {
	if t, _ := files.ReadTrim(sockBase() + ".title"); t == "" {
		return ""
	}
	line, _ := cli.EnvInt("FZF_CLICK_HEADER_LINE")
	c, l := lsSize()
	if _, acts := welcome(c, l, q); line >= 1 && line <= len(acts) && acts[line-1] != "" {
		return acts[line-1] + "\n"
	}
	return ""
}

// Title is the dashboard's header: with no agents,
// what to do; else a blank line while browsing, whose place the search input
// takes.
func Title() string {
	t, _ := files.ReadTrim(sockBase() + ".title")
	if t != "" {
		return t + "\n"
	}
	if in := os.Getenv("FZF_INPUT_STATE"); in == "" || in == "hidden" {
		return COff + "\n"
	}
	return ""
}

// fzfAct is fzf's action with text as its argument, in the first of fzf's
// delimiters whose closing one the text does not hold.
func fzfAct(action, text string) (string, bool) {
	for _, d := range []string{"()", "[]", "{}", "<>", "~~", "!!", "@@", "##", "%%", "^^", "**", ";;", "//", "||"} {
		if strings.IndexByte(text, d[1]) >= 0 {
			continue
		}
		return action + d[:1] + text + d[1:], true
	}
	return "", false
}

// HF is the dashboard's header and footer as fzf actions.
func (e *Env) HF() string {
	h := strings.TrimRight(Title(), "\n")
	f := strings.TrimRight(e.Footer(), "\n")
	var acts []string
	if a, ok := fzfAct("change-header", h); ok {
		acts = append(acts, a)
	}
	if a, ok := fzfAct("change-footer", f); ok {
		acts = append(acts, a)
	}
	return strings.Join(acts, "+")
}

// Chrome is what a reload changes besides the list (a transform on fzf's
// load): the header, the footer, the title on the border, and the card's
// room when the reload changed it.
func (e *Env) Chrome() string {
	base := sockBase()
	// The home board, with a newer weaver installed since it started: it
	// ends, for the board to start again in that weaver (installs.go).
	if os.Getenv("LS_HOME") != "" {
		if _, ok := e.successor(base + ".born"); ok {
			return "abort\n"
		}
	}
	out := ""
	// A thread that was folded away, which this load shows (wvr _fold): the
	// cursor on its row, and a 1-9 key's jump. Kept for a later load while
	// this one's rows (another reload's) do not show it, a few seconds.
	if g, err := files.FirstLine(base + ".goto"); err == nil {
		p, jump := strings.CutSuffix(g, " jump")
		rows, _ := os.ReadFile(base + ".rows")
		if i := rowOf(string(rows), "a"+p); i > 0 {
			bestEffort(os.Remove(base + ".goto"))
			out = "pos(" + strconv.Itoa(i) + ")+"
			if jump {
				out += lsJump() + "+"
			}
		} else if st, err := os.Stat(base + ".goto"); err == nil && time.Since(st.ModTime()) > 5*time.Second {
			bestEffort(os.Remove(base + ".goto"))
		}
	}
	if hf := e.HF(); hf != "" {
		out += hf + "+"
	}
	pw, _ := files.FirstLine(base + ".room")
	last, _ := files.FirstLine(base + ".shown")
	if pw != "" && pw != last {
		bestEffort(os.WriteFile(base+".shown", []byte(pw+"\n"), 0o644))
		out += "change-preview-window(" + pw + ")+"
	}
	label, _ := files.FirstLine(base + ".label")
	return out + "change-border-label:" + label + "\n"
}
