package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type workFunc struct {
	Instance
	work func(ctx context.Context) error
}

func (w workFunc) Work(ctx context.Context) error { return w.work(ctx) }

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *safeBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestSweptRunsTheChoreWhileTheInstanceWorks(t *testing.T) {
	cause := errors.New("the instance ended")
	var log safeBuffer
	n, third := 0, make(chan struct{})
	s := Swept{
		Instance: workFunc{work: func(context.Context) error { <-third; return cause }},
		Every:    time.Millisecond, Log: slog.New(slog.NewTextHandler(&log, nil)),
		Sweep: func(context.Context) (int, error) {
			n++
			switch n {
			case 1:
				return 0, errors.New("down")
			case 2:
				return 2, nil
			case 3:
				close(third)
			}
			return 0, nil
		},
	}
	if err := s.Work(context.Background()); !errors.Is(err, cause) {
		t.Fatalf("Work = %v", err)
	}
	after := n // the chore has ended with the instance: no race here
	time.Sleep(10 * time.Millisecond)
	if n != after || !strings.Contains(log.String(), "will try again") || !strings.Contains(log.String(), "rows=2") {
		t.Fatalf("%d then %d sweeps; log %s", after, n, log.String())
	}
}

func TestSweptStopsInTheMiddleOfAChore(t *testing.T) {
	var log safeBuffer
	started := make(chan struct{})
	s := Swept{
		Instance: workFunc{work: func(context.Context) error { <-started; return nil }},
		Every:    time.Millisecond, Log: slog.New(slog.NewTextHandler(&log, nil)),
		Sweep: func(ctx context.Context) (int, error) { close(started); <-ctx.Done(); return 0, ctx.Err() },
	}
	if err := s.Work(context.Background()); err != nil || log.String() != "" {
		t.Fatalf("Work = %v; log %s", err, log.String())
	}
}
