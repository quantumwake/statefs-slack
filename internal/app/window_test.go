package app

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// windowsIn counts the calls of EndWindows. The first one fails.
type windowsIn struct {
	Inbound
	calls *atomic.Int32
}

func (w windowsIn) EndWindows(context.Context, core.Link) error {
	if w.calls.Add(1) == 1 {
		return errors.New("down")
	}
	return nil
}

// A running link ends the approvals again and again, also after a failure.
func TestARunningLinkEndsTheWindowsOfItsApprovals(t *testing.T) {
	w := newWorld(t, core.Link{Conversation: "one", Channel: "C1"})
	var calls atomic.Int32
	w.runner.parts.In = windowsIn{w.runner.parts.In, &calls}
	w.start(t)
	eventually(t, "three calls of EndWindows", func() bool { return calls.Load() >= 3 })
}
