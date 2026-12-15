package app

import (
	"context"
	"fmt"
	"runtime/debug"
)

// Join makes one Listener of several. An organization with its own Slack app
// has two: Slack's events come over Socket Mode, and what its people ask and
// decide waits in the inbox. All of them stop when the first one stops.
func Join(listeners ...Listener) Listener { return joined(listeners) }

type joined []Listener

// Connected tells if every listener is connected.
func (j joined) Connected() bool {
	for _, l := range j {
		if !l.Connected() {
			return false
		}
	}
	return true
}

// Run runs the listeners until the first one ends, and answers its error. A
// panic of one comes out here, where the runner's guard is.
func (j joined) Run(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	type end struct {
		err      error
		panicked string
	}
	ends := make(chan end, len(j))
	for _, l := range j {
		go func() {
			var e end
			defer func() {
				if p := recover(); p != nil {
					e.panicked = fmt.Sprintf("%v\n%s", p, debug.Stack())
				}
				ends <- e
			}()
			e.err = l.Run(ctx)
		}()
	}
	var first error
	var panicked string
	for i := range j {
		e := <-ends
		stop()
		if i == 0 {
			first = e.err
		}
		if panicked == "" {
			panicked = e.panicked
		}
	}
	if panicked != "" {
		panic(panicked)
	}
	return first
}
