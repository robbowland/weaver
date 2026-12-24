package wvr

import (
	"context"
	"os/exec"
	"time"

	"github.com/robbowland/weaver/internal/linear"
)

func onPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// ghSignedIn is whether gh has a token. Its auth status checks that over the
// network (2 s): whether it has one is enough, and it is never kept.
func ghSignedIn() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "gh", "auth", "token")
	c.WaitDelay = time.Second
	return c.Run() == nil
}

// linearSignedIn is whether weaver has a Linear key.
func linearSignedIn() bool {
	_, err := linear.Key()
	return err == nil
}
