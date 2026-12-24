package wvr

import (
	"cmp"

	tea "charm.land/bubbletea/v2"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/items"
)

// A link to a pull request or an issue in the form's task makes the thread
// that item's: its name, its branch, its repository's checkout, and the item
// as context for the agent. The task stays as you typed it.

// formLink is the link the form follows: the item it names, whether that is
// being read, and how to start the thread once it is, when you have said to.
// before and after are the form without the item and with it, to put back
// what the item changed and you have not.
type formLink struct {
	ref           items.Ref
	reading       bool
	start         formEnd
	before, after form
}

// followLink follows the task's first link, when that is another than
// before. A form opened on an item keeps that one.
func (m *formBox) followLink() tea.Cmd {
	ref := items.FindLink(m.text())
	if ref == m.link.ref || m.link.ref == nil && m.fm.Item != nil {
		return nil
	}
	m.dropItem()
	m.fm.Link, m.link = "", formLink{ref: ref}
	if ref == nil {
		return nil
	}
	return m.readLink()
}

// readLink reads the link's item, and finds where to work on it, behind the
// form.
func (m *formBox) readLink() tea.Cmd {
	m.link.reading = true
	m.fm.Link = "reading " + items.RefName(m.link.ref) + "…"
	e, ref, fm := m.e, m.link.ref, *m.fm
	return func() tea.Msg {
		item, err := items.Fetch(ref, fm.Here)
		read := linkRead{ref: ref, item: item, err: err, repo: fm.Repo, was: fm.Repo}
		switch r := ref.(type) {
		case items.GitHubRef:
			_, read.repo, _, _ = e.itemCheckout(r, fm.Here, fm.Repo, fm.Here)
		case items.LinearRef:
			if known := e.teamRepos()[linearTeam(r.ID)]; known != "" && files.Exists(known) {
				read.repo = known
			}
		}
		return read
	}
}

// takeLink makes the form's thread the item's, on its branch and in its
// repository unless you named another, and starts it if you have said to. An
// item that could not be read is only a link in the task, which the agent
// can open.
func (m *formBox) takeLink(read linkRead) tea.Cmd {
	if read.ref != m.link.ref || !m.link.reading {
		return nil // the link has gone since
	}
	m.link.reading = false
	if read.err != nil {
		m.fm.Link = "only a link: " + read.err.Error()
	} else {
		m.link.before = *m.fm
		m.fm.Item, m.fm.Link, m.errs = &items.Box{Item: read.item}, "", ""
		if m.fm.Repo == read.was && read.repo != read.was {
			m.fm.Repo, m.fm.Here, m.fm.Base = read.repo, cmp.Or(read.repo, m.fm.Here), ""
			m.e.fetchStart(read.repo)
		}
		if m.fm.Branch == "" {
			m.fm.Branch = read.item.BranchName()
		}
		m.link.after = *m.fm
	}
	return m.startIfAsked()
}

// startIfAsked starts the thread if you said to while its link was read, and
// nothing found since stands in the way.
func (m *formBox) startIfAsked() tea.Cmd {
	how := m.link.start
	m.link.start = formOpen
	if how != formOpen && m.errs == "" {
		return tea.Batch(m.start(how), m.refresh())
	}
	return m.refresh()
}

// toggleLink has the thread be the link's item's, or the link only text,
// also while it is read. A form opened on an item keeps it.
func (m *formBox) toggleLink() tea.Cmd {
	if m.link.ref == nil {
		return nil
	}
	if m.fm.Item == nil && !m.link.reading {
		return tea.Batch(m.readLink(), m.refresh())
	}
	m.dropItem()
	m.link.reading = false
	m.fm.Link = items.RefName(m.link.ref) + " is only a link"
	return m.startIfAsked()
}

// dropItem takes the link's item out of the form, with what it brought that
// you have not changed since.
func (m *formBox) dropItem() {
	if m.link.ref == nil || m.fm.Item == nil {
		return
	}
	before, after := m.link.before, m.link.after
	m.fm.Item = nil
	if m.fm.Branch == after.Branch {
		m.fm.Branch = before.Branch
	}
	if m.fm.Repo == after.Repo {
		m.fm.Repo, m.fm.Here, m.fm.Base = before.Repo, before.Here, before.Base
	}
}

// checkForm is checkThread, and keeps two agents out of one worktree.
func (e *Env) checkForm(task string, fm form) string {
	why := checkThread(task, fm)
	if why != "" || fm.Where == WhereHere || fm.Branch == "" || e.threadOnBranch(fm.Repo, fm.Branch) == "" {
		return why
	}
	why = "a thread is on " + fm.Branch + " already: name another branch (alt+b)"
	if fm.Item != nil {
		why += ", or have " + fm.Item.Item.Label() + " be only a link (alt+l)"
	}
	return why
}
