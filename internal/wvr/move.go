package wvr

import (
	"errors"
	"fmt"
	"strings"

	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/store"
)

// Move is `wvr move [PANE] [reviews|project]`: the thread of the agent in
// PANE (else the one this pane belongs to) filed under REVIEWS on the
// board, or back under its project; neither, the other one (the board's
// m). Its mode stays as it is: a thread filed under REVIEWS works as
// before.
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
	if to != "" && to != "reviews" && to != "project" {
		return errors.New("usage: wvr move [pane-id] [reviews|project]")
	}
	if p == "" {
		return errors.New("wvr move files the thread of the agent it runs in, or pane-id's: run it there")
	}
	reviews, err := e.moveThread(p, to)
	if err != nil {
		return err
	}
	e.PushStatus()
	if reviews {
		fmt.Println("weaver: this thread is filed under REVIEWS")
	} else {
		fmt.Println("weaver: this thread is filed under its project")
	}
	return nil
}

// moveThread files the thread whose agent is pane p under REVIEWS (to
// "reviews"), under its project ("project"), or ("") under the one it is
// not under: whether it is under REVIEWS now. A read-only thread stays
// there (store.Thread.UnderReviews).
func (e *Env) moveThread(p mux.PaneID, to string) (bool, error) {
	if _, err := store.ReadThread(e.ThreadFile(p)); err != nil {
		return false, e.notThread(p)
	}
	var want, under bool
	if !store.UpdateThread(e.ThreadFile(p), func(th *store.Thread) {
		want = to == "reviews" || to == "" && !th.UnderReviews()
		th.InReviews = want
		under = th.UnderReviews()
	}) {
		return false, errors.New("cannot write its thread record")
	}
	if want != under {
		return under, errors.New("a read-only thread stays under REVIEWS")
	}
	return under, nil
}
