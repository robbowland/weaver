package wvr

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/items"
)

// The new-thread form on screen: the task, a box of text as tall as what
// is in it, above the thread's choices (form.go). Enter in the box starts the
// thread, as it sends a prompt to an agent; on a choice it changes that.

// formBox is the form as it shows. Its rows are made behind the typing,
// since a branch's row asks git, making set while they are.
type formBox struct {
	e      *Env
	fm     *form
	task   textarea.Model
	nudge  string // of what is open and held (formNudge)
	errs   string // why the thread could not start
	rows   []formField
	making bool
	link   formLink
	at     int // the row the cursor is on; inTask in the box
	w, h   int
	end    formEnd
}

const inTask = -1

// formEnd is how the form ended.
type formEnd int

const (
	formOpen formEnd = iota
	formStarted
	formStartedBehind
	formCancelled
)

type (
	// formRows are the rows made for a task; fetching while the base's
	// fetch runs, whose row says how it went.
	formRows struct {
		task     string
		rows     []formField
		fetching bool
	}
	// formStale: the rows may have changed (a choice made, a fetch on).
	formStale struct{}
	// linkRead is the item a link names, or why it could not be read, and
	// the checkout to work on it in ("": none known). was is the form's
	// repository as the reading began.
	linkRead struct {
		ref       items.Ref
		item      items.Item
		err       error
		repo, was string
	}
	// formEdited is the task as you left it in $EDITOR.
	formEdited struct {
		task string
		err  error
	}
)

// askForm shows the form for fm until you start a thread it can start: the
// task, and whether you started it in the background.
func (e *Env) askForm(fm *form, task, errs string) (string, bool, error) {
	m := &formBox{e: e, fm: fm, task: taskBox(formGhost(*fm)), at: inTask, nudge: e.formNudge(), errs: errs}
	m.task.SetValue(task)
	if fm.Where == WhereWorktree && fm.Base == "" {
		e.fetchStart(fm.Repo) // while you type
	}
	if _, err := tea.NewProgram(m).Run(); err != nil {
		return "", false, err
	}
	if m.end == formCancelled || m.end == formOpen {
		return "", false, cli.ErrCancelled
	}
	return m.text(), m.end == formStartedBehind, nil
}

// taskLines is the most lines of the task the form shows at once.
const taskLines = 12

// taskBox is an empty box for the task, saying ghost until you type.
func taskBox(ghost string) textarea.Model {
	t := textarea.New()
	t.Prompt, t.Placeholder, t.ShowLineNumbers = "", ghost, false
	t.CharLimit, t.DynamicHeight, t.MaxContentHeight = 0, true, 10_000
	t.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "ctrl+j"))
	t.SetVirtualCursor(false)
	plain := textarea.StyleState{Placeholder: lipgloss.NewStyle().Foreground(lipgloss.Color("#999999")),
		Selection: lipgloss.NewStyle().Foreground(lipgloss.Color("#ffffff")).Background(lipgloss.Color("#616161"))}
	t.SetStyles(textarea.Styles{Focused: plain, Blurred: plain, Cursor: textarea.CursorStyle{Blink: true}})
	t.Focus()
	return t
}

func (m *formBox) text() string { return strings.TrimSpace(m.task.Value()) }

func (m *formBox) Init() tea.Cmd { return m.typed() }

// refresh makes the rows for the task as it is, one making at a time.
func (m *formBox) refresh() tea.Cmd {
	if m.making {
		return nil
	}
	m.making = true
	e, fm, task := m.e, *m.fm, m.text()
	return func() tea.Msg {
		_, fetching := fetchRuns(e.fetchFile(fm.Repo))
		return formRows{task, e.formFields(fm, task), fetching && fm.Where == WhereWorktree}
	}
}

func (m *formBox) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.fit()
		return m, nil
	case formRows:
		return m, m.show(msg)
	case formStale:
		m.fit()
		return m, m.refresh()
	case linkRead:
		return m, m.takeLink(msg)
	case formEdited:
		m.task.SetValue(msg.task)
		m.focus(inTask)
		cmd := m.typed()
		if msg.err != nil {
			m.errs = msg.err.Error()
		}
		return m, cmd
	case tea.KeyPressMsg:
		if cmd, ok := m.press(formKeyOf(msg)); ok {
			return m, cmd
		}
	case tea.MouseClickMsg:
		return m, m.click(msg.X, msg.Y)
	case tea.PasteMsg:
	default:
		var cmd tea.Cmd
		m.task, cmd = m.task.Update(msg)
		return m, cmd
	}
	// Typing is for the task, wherever the cursor is.
	m.focus(inTask)
	var cmd tea.Cmd
	m.task, cmd = m.task.Update(msg)
	return m, tea.Batch(cmd, m.typed())
}

// typed brings the form up to date with the task, which has changed.
func (m *formBox) typed() tea.Cmd {
	m.errs = ""
	return tea.Batch(m.followLink(), m.refresh())
}

// show puts rows made on screen, and makes them again when the task has
// changed since, or soon while a fetch runs.
func (m *formBox) show(made formRows) tea.Cmd {
	m.making = false
	m.rows = made.rows
	m.at = min(m.at, len(m.rows)-1)
	m.fit()
	switch {
	case made.task != m.text():
		return m.refresh()
	case made.fetching:
		return tea.Tick(200*time.Millisecond, func(time.Time) tea.Msg { return formStale{} })
	}
	return nil
}

// formKeyOf is the key pressed, as weaver labels it.
func formKeyOf(msg tea.KeyPressMsg) string {
	k := msg.Keystroke()
	if k == "alt+shift+b" {
		return formKeys["base"]
	}
	return strings.Replace(k, "enter", "⏎", 1)
}

// press does what key k, as weaver labels it, does in the form; false for
// one that types.
func (m *formBox) press(k string) (tea.Cmd, bool) {
	switch k {
	case "esc", "ctrl+c":
		m.end = formCancelled
		return tea.Quit, true
	case "shift+⏎":
		return m.start(formStartedBehind), true
	case "ctrl+e":
		return m.edit(), true
	case "tab":
		m.focus(m.at + 1)
		return nil, true
	case "shift+tab":
		m.focus(m.at - 1)
		return nil, true
	case "down":
		if m.at == inTask && !m.onLastLine() {
			return nil, false
		}
		m.focus(m.at + 1)
		return nil, true
	case "up":
		if m.at == inTask {
			return nil, false
		}
		m.focus(m.at - 1)
		return nil, true
	case "⏎":
		if m.at == inTask {
			return m.start(formStarted), true
		}
		return m.choose(m.rows[m.at].id), true
	}
	for id, rowKey := range formKeys {
		if k == rowKey {
			return m.choose(id), true
		}
	}
	return nil, false
}

// onLastLine: is the cursor on the last line of the task, as wrapped?
func (m *formBox) onLastLine() bool {
	at := m.task.LineInfo()
	return m.task.Line() == m.task.LineCount()-1 && at.RowOffset >= at.Height-1
}

// focus moves the cursor to row at, or into the box (inTask), going round
// past either end.
func (m *formBox) focus(at int) {
	switch {
	case at < inTask:
		at = len(m.rows) - 1
	case at >= len(m.rows):
		at = inTask
	}
	m.at = at
	if at == inTask {
		m.task.Focus()
	} else {
		m.task.Blur()
	}
}

// start ends the form as how, when a thread can start from it; else it says
// why not.
func (m *formBox) start(how formEnd) tea.Cmd {
	if m.link.reading {
		m.link.start = how
		m.fm.Link = "starts once " + items.RefName(m.link.ref) + " is read; alt+l starts without it"
		return m.refresh()
	}
	if m.errs = m.e.checkForm(m.text(), *m.fm); m.errs != "" {
		return nil
	}
	m.end = how
	return tea.Quit
}

// formExec is work that takes the terminal from the form for a while.
type formExec func()

func (f formExec) Run() error        { f(); return nil }
func (formExec) SetStdin(io.Reader)  {}
func (formExec) SetStdout(io.Writer) {}
func (formExec) SetStderr(io.Writer) {}

// choose changes the form's choice id, in its picker when it has one.
func (m *formBox) choose(id string) tea.Cmd {
	if id == "from" {
		return m.toggleLink()
	}
	change := func() { m.e.formChoose(m.fm, id, m.text()) }
	if id == "mode" || id == "agent" {
		change()
		return m.refresh()
	}
	return tea.Exec(formExec(change), func(error) tea.Msg { return formStale{} })
}

// edit opens the task in $EDITOR.
func (m *formBox) edit() tea.Cmd {
	back := formEdited{task: m.task.Value()}
	return tea.Exec(formExec(func() { back.task, back.err = editTask(back.task) }), func(error) tea.Msg { return back })
}

// editTask is task after you edited it in $EDITOR; as it was, and why, when it
// could not be.
func editTask(task string) (string, error) {
	f, err := os.CreateTemp("", "weaver-task.")
	if err != nil {
		return task, fmt.Errorf("cannot make a file to edit: %w", err)
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(task)
	if err := errors.Join(err, f.Close()); err != nil {
		return task, fmt.Errorf("cannot write the task for the editor: %w", err)
	}
	editFile(f.Name())
	edited, err := files.ReadTrim(f.Name())
	if err != nil {
		return task, fmt.Errorf("cannot read the task back: %w", err)
	}
	return edited, nil
}

// click does what a click at column x, line y does: a hint its key, a row
// what enter does there, anywhere else puts the cursor in the box.
func (m *formBox) click(x, y int) tea.Cmd {
	screen := m.layout()
	switch id := screen.rowAt[y]; {
	case y == screen.footer:
		if h, ok := hintAt(m.hints(), formGap, x-screen.left+1); ok {
			if cmd, ok := m.press(h.key); ok {
				return cmd
			}
			// The one hint that types: a new line.
			m.focus(inTask)
			m.task.InsertString("\n")
			return m.typed()
		}
	case id > 0:
		m.focus(id - 1)
		return m.choose(m.rows[id-1].id)
	default:
		m.focus(inTask)
	}
	return nil
}

// hints are the form's footer: the same keys in the same places wherever
// the cursor is, so nothing in it moves.
func (m *formBox) hints() []choice {
	enter := "START "
	if m.at != inTask {
		enter = "CHANGE"
	}
	return []choice{{"⏎", enter}, {"shift+⏎", "BACKGROUND"}, {"alt+⏎", "NEW LINE"}, {"tab", "CHOICES"}, {"ctrl+e", "$EDITOR"}, {"esc", "CANCEL"}}
}

// formGrid is the column the form's values start in.
const formGrid = 10

// formScreen is the form as laid out: its lines inside the border, which
// of the terminal's lines each row (from 1) and the footer are on, and where
// the text in them starts.
type formScreen struct {
	lines             []string
	rowAt             map[int]int
	footer, left, top int
}

// margins are the form's, inside its border, across and down.
func (m *formBox) margins() (x, y int) {
	if m.h >= 20 && m.w >= 100 {
		return 2, 1
	}
	return 0, 0
}

// fit sets how tall the box may grow with the task: to the room the rows
// leave it, and taskLines at most.
func (m *formBox) fit() {
	x, y := m.margins()
	rest := 5 + len(m.rows) + m.gaps() // the notice, a blank line each side of it, one above the footer, and it
	m.task.MaxHeight = min(max(m.h-2-2*y-rest, 1), taskLines)
	m.task.SetWidth(max(m.w-4-2*x-formGrid, 10)) // takes the height anew
}

// gaps is how many blank lines part the rows' groups.
func (m *formBox) gaps() int {
	n := 0
	for i := range m.rows {
		if m.opensGroup(i) {
			n++
		}
	}
	return n
}

// opensGroup: is row i the first of its group, a blank line before it?
func (m *formBox) opensGroup(i int) bool {
	return i > 0 && formGroup[m.rows[i].id] != formGroup[m.rows[i-1].id]
}

func (m *formBox) layout() formScreen {
	x, y := m.margins()
	s := formScreen{rowAt: map[int]int{}, left: 2 + x, top: 1 + y}
	width, height := max(m.w-4-2*x, 1), max(m.h-2-2*y, 1)
	for i, l := range strings.Split(strings.TrimRight(m.task.View(), "\n"), "\n") {
		label := strings.Repeat(" ", formGrid)
		if i == 0 {
			label = CGrey + formPrompt("task") + COff
		}
		s.lines = append(s.lines, label+l)
	}
	notice := m.nudge
	if m.errs != "" {
		notice = CRed + m.errs + COff
	}
	s.lines = append(s.lines, "", strings.Repeat(" ", formGrid)+notice, "")
	for i, f := range m.rows {
		if m.opensGroup(i) {
			s.lines = append(s.lines, "")
		}
		s.rowAt[s.top+len(s.lines)] = i + 1
		s.lines = append(s.lines, m.row(i, f, width))
	}
	s.lines = s.lines[:min(len(s.lines), height-1)]
	for len(s.lines) < height-1 {
		s.lines = append(s.lines, "")
	}
	s.footer = s.top + len(s.lines)
	s.lines = append(s.lines, hintLine(m.hints(), formGap))
	for i, l := range s.lines {
		s.lines[i] = ansi.Truncate(l, width, "…")
	}
	return s
}

// row is row i, its key beside what it changes; black on white, width wide,
// with the cursor on it, as fzf shows a list's.
func (m *formBox) row(i int, f formField, width int) string {
	k := ""
	if formKeys[f.id] != "" && (f.id != "from" || m.link.ref != nil) {
		k = "  " + CDim + formKeys[f.id] + COff
	}
	l := ansi.Truncate(CGrey+formPrompt(f.label)+COff+f.col, max(width-ansi.StringWidth(k), 0), "…") + k
	if i == m.at {
		return "\033[38;2;0;0;0;48;2;255;255;255m" + ansi.Strip(l) + strings.Repeat(" ", max(width-ansi.StringWidth(l), 0)) + COff
	}
	return l
}

func (m *formBox) View() tea.View {
	s := m.layout()
	pad := strings.Repeat(" ", s.left-2)
	body := make([]string, s.top-1, len(s.lines)+s.top)
	for _, l := range s.lines {
		body = append(body, pad+l)
	}
	v := tea.NewView(strings.Join(boxed(newFormLabel(*m.fm), body, m.w, m.h), "\n"))
	v.AltScreen, v.MouseMode = true, tea.MouseModeCellMotion
	if c := m.task.Cursor(); c != nil {
		c.X += s.left + formGrid
		c.Y += s.top
		v.Cursor = c
	}
	return v
}

// formNudge is what the form says under the task: that you are past the
// limit on open threads, and what you held, to look at before starting
// another. Its line stays when it says nothing, so no row moves.
func (e *Env) formNudge() string {
	held := 0
	for _, r := range e.LostRows() {
		if r.Held != "" {
			held++
		}
	}
	var says []string
	if n := len(e.SessionFiles("thread")); overWIP(n) {
		says = append(says, fmt.Sprintf("%d threads open, past your %d: h on the board holds one, x closes one", n, wipLimit()))
	}
	if held > 0 {
		says = append(says, fmt.Sprintf("%d held on the board: ⏎ on one there resumes it", held))
	}
	return CDim + strings.Join(says, " · ") + COff
}
