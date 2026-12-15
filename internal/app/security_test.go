package app

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// The regression tests of the security review of 2026-12-12 (SPEC-0002
// §10). Each one failed on ca264ad.

// hangingFactory builds the fake bridges, and makes the bridges of one
// tenant keep running after their context ends, until release closes.
type hangingFactory struct {
	*fakeFactory
	tenant  string
	release chan struct{}
}

func (h hangingFactory) Build(ctx context.Context, spec OrgSpec) (Instance, error) {
	inst, err := h.fakeFactory.Build(ctx, spec)
	if err != nil || spec.Org.Tenant != h.tenant {
		return inst, err
	}
	return hangingBridge{Instance: inst, release: h.release}, nil
}

type hangingBridge struct {
	Instance
	release chan struct{}
}

func (b hangingBridge) Work(ctx context.Context) error {
	err := b.Instance.Work(ctx)
	<-b.release
	return err
}

// newHangingWorld answers the world and a function that lets the
// hanging bridges stop.
func newHangingWorld(t *testing.T) (*supWorld, func()) {
	t.Helper()
	w := newSupWorld(t, SupervisorConfig{StopTimeout: 20 * time.Second}, nil)
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)
	w.sup = NewSupervisor(SupervisorConfig{StopTimeout: 20 * time.Second}, w.orgs, w.sealer,
		hangingFactory{fakeFactory: w.factory, tenant: "slow", release: release}, core.SystemClock{}, slog.New(slog.NewTextHandler(w, nil)))
	return w, free
}

// B3(c): one organization's bridge that takes its whole StopTimeout to
// stop must not hold back the start of another organization.
func TestASlowStopDoesNotHoldBackOtherOrgs(t *testing.T) {
	w, free := newHangingWorld(t)
	w.connect(t, "slow", "TS")
	w.run(t)
	eventually(t, "slow to run", func() bool { return w.sup.Running() == 1 })

	_ = w.orgs.Delete(context.Background(), "slow") // its stop takes up to 20 s
	time.Sleep(50 * time.Millisecond)
	w.connect(t, "quick", "TQ")
	deadline := time.Now().Add(2 * time.Second)
	for w.factory.count("quick") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("quick did not start while slow was stopping: one organization's stop held back another")
		}
		time.Sleep(10 * time.Millisecond)
	}
	free()
}

// B3(c): a restart of the same organization still waits for its old
// bridge to stop, so two bridges of one organization never run at once.
func TestARestartWaitsForTheOldBridge(t *testing.T) {
	w, free := newHangingWorld(t)
	w.connect(t, "slow", "TS")
	w.run(t)
	eventually(t, "slow to run", func() bool { return w.sup.Running() == 1 })

	w.link(t, "slow", "talk", "C1") // the record changed: a restart
	w.connect(t, "quick", "TQ")
	eventually(t, "quick to start", func() bool { return w.factory.count("quick") == 1 })
	time.Sleep(100 * time.Millisecond)
	if n := w.factory.count("slow"); n != 1 {
		t.Fatalf("slow was built %d times while its old bridge still ran", n)
	}
	free()
	eventually(t, "the new bridge of slow", func() bool { return w.factory.count("slow") == 2 })
	eventually(t, "both to run", func() bool { return w.sup.Running() == 2 })
}
