package app

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type listenerFake struct {
	run func(ctx context.Context) error
	up  bool
}

func (l listenerFake) Run(ctx context.Context) error { return l.run(ctx) }
func (l listenerFake) Connected() bool               { return l.up }

func TestJoinRunsAndStopsTogether(t *testing.T) {
	stopped := make(chan struct{}, 1)
	waits := func(ctx context.Context) error { <-ctx.Done(); stopped <- struct{}{}; return ctx.Err() }
	gone := errors.New("revoked")
	if err := Join(listenerFake{run: waits}, listenerFake{run: func(context.Context) error { return gone }}).Run(context.Background()); !errors.Is(err, gone) {
		t.Fatalf("Run = %v", err)
	}
	<-stopped

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Join(listenerFake{run: waits}).Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
	for _, up := range []bool{true, false} {
		if got := Join(listenerFake{up: true}, listenerFake{up: up}).Connected(); got != up {
			t.Fatalf("Connected = %v, want %v", got, up)
		}
	}
}

// A panic of one listener comes out of Run, where the runner's guard is.
func TestJoinPassesAPanicOn(t *testing.T) {
	defer func() {
		if p, _ := recover().(string); !strings.Contains(p, "is broken") {
			t.Fatalf("recovered %q", p)
		}
	}()
	_ = Join(panicListener{}, listenerFake{run: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}).Run(context.Background())
	t.Fatal("Run returned")
}
