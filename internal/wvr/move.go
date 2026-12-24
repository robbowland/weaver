package wvr

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/oneline"
	"github.com/robbowland/weaver/internal/store"
)

// toProject is the group `wvr move` takes for no group: the thread back
// under its project.
const toProject = "project"

// Move is `wvr move [PANE] GROUP|reviews|project`: the thread of the agent
// in PANE (else the one this pane belongs to) filed on the board under a
// heading of that name, REVIEWS, or its project. Only where it is listed
// changes: it works as before.
func (e *Env) Move(args []string) error {
	if err := e.toWeaverSession(); err != nil {
		return err
	}
	p, args, err := e.leadingPane(args)
	if err != nil {
		return err
	}
	if p == "" && e.MyPane != "" {
		p = e.agentOf(e.MyPane)
	}
	to := strings.Join(args, " ")
	if strings.TrimSpace(to) == "" {
		return errors.New("usage: wvr move [pane-id] group|reviews|project")
	}
	if p == "" {
		return errors.New("wvr move files the thread of the agent it runs in, or pane-id's: run it there")
	}
	group, err := e.moveThread(p, to)
	if err != nil {
		return err
	}
	e.PushStatus()
	fmt.Println("weaver: this thread is filed under " + cmp.Or(strings.ToUpper(group), "its project"))
	return nil
}

// moveThread files the thread whose agent is pane p in group to (empty, or
// toProject: none, its project), and is the group it is in now. A
// read-only thread in no other group stays under REVIEWS
// (store.Thread.Filed).
func (e *Env) moveThread(p mux.PaneID, to string) (string, error) {
	if _, err := store.ReadThread(e.ThreadFile(p)); err != nil {
		return "", e.notThread(p)
	}
	group := oneline.Line(strings.TrimSpace(to))
	switch strings.ToLower(group) {
	case toProject:
		group = ""
	case store.GroupReviews:
		group = store.GroupReviews
	}
	filed := ""
	if !store.UpdateThread(e.ThreadFile(p), func(th *store.Thread) {
		th.Group = group
		filed = th.Filed()
	}) {
		return "", errors.New("cannot write its thread record")
	}
	if filed != group {
		return filed, errors.New("a read-only thread stays under REVIEWS")
	}
	return filed, nil
}

// groups are the groups this session's threads are in, REVIEWS among them,
// each once whatever its case, in order.
func (e *Env) groups() []string {
	var gs []string
	for _, th := range e.liveThreads() {
		if g := th.Filed(); g != "" && !slices.ContainsFunc(gs, func(x string) bool { return strings.EqualFold(x, g) }) {
			gs = append(gs, g)
		}
	}
	slices.Sort(gs)
	return gs
}
