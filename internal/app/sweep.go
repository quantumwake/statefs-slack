package app

import (
	"context"
	"log/slog"
	"time"
)

// Swept is an Instance that also runs a chore from time to time while the
// instance works: the check that every connected person is still a member,
// and the list of agents for the form (docs/SPEC-0005-agents-in-slack.md
// §5, §7).
type Swept struct {
	Instance
	// Chore names the chore in the log.
	Chore string
	Every time.Duration
	// Sweep does the chore and answers how many rows it ended.
	Sweep func(ctx context.Context) (int, error)
	Log   *slog.Logger
}

// Work implements Instance. The chore ends with the instance, and an error
// of the chore never stops the instance.
func (s Swept) Work(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(s.Every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			n, err := s.Sweep(ctx)
			switch {
			case ctx.Err() != nil:
				return
			case err != nil:
				s.Log.Warn("a chore failed; will try again", "chore", s.Chore, "err", err)
			case n > 0:
				s.Log.Info("a chore ended rows", "chore", s.Chore, "rows", n)
			}
		}
	}()
	defer func() { stop(); <-done }()
	return s.Instance.Work(ctx)
}
