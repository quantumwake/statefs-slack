package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// orgNow reads the stored record of a tenant.
func (w *supWorld) orgNow(t *testing.T, tenant string) core.Org {
	t.Helper()
	o, err := w.orgs.Get(context.Background(), tenant)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// The directory refuses the bridge's seat while its sponsor has not
// signed in: the organization is paused (not disconnected), the worker
// asks again at the paused rate (not the fast restart rate), and the
// state goes back to connected when the directory accepts the seat.
func TestSupervisorPausesOnSponsorInactiveAndRecovers(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{Resync: 20 * time.Millisecond, RetryMin: time.Hour, RetryMax: time.Hour, PausedRetry: 40 * time.Millisecond}, nil)
	w.connect(t, "a", "TA")
	w.factory.fail("a", fmt.Errorf("sign in to statefs: %w", core.ErrSponsorInactive))
	w.run(t)

	eventually(t, "the organization to be paused", func() bool { return w.orgNow(t, "a").State == core.OrgPaused })
	if got := w.orgNow(t, "a"); got.Reason != core.ReasonSponsorInactive {
		t.Fatalf("reason = %q, want %q", got.Reason, core.ReasonSponsorInactive)
	}
	eventually(t, "the worker to ask the directory again", func() bool { return w.factory.attempts("a") >= 3 })
	if w.sup.Running() != 0 {
		t.Fatal("a paused organization has a running bridge")
	}

	w.factory.fail("a", nil) // the sponsor signed in
	eventually(t, "the bridge to run", func() bool { return w.sup.Running() == 1 })
	eventually(t, "the state to go back to connected", func() bool {
		o := w.orgNow(t, "a")
		return o.State == core.OrgConnected && o.Reason == ""
	})
}

// A running bridge whose link check meets sponsor_inactive stops and the
// organization is paused.
func TestSupervisorPausesARunningBridge(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{PausedRetry: time.Hour}, nil)
	w.connect(t, "a", "TA")
	w.run(t)
	eventually(t, "the bridge to run", func() bool { return w.sup.Running() == 1 })

	w.factory.last("a").exit <- fmt.Errorf("link talk: %w", core.ErrSponsorInactive)
	eventually(t, "the organization to be paused", func() bool { return w.orgNow(t, "a").State == core.OrgPaused })
	eventually(t, "the bridge to stop", func() bool { return w.sup.Running() == 0 })
}

// When the sponsor's seat is removed, the bridge's seat goes with it: the
// organization is disconnected with reason bridge_removed, and the worker
// does not ask again.
func TestSupervisorBridgeRemoved(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{Resync: 20 * time.Millisecond, PausedRetry: 20 * time.Millisecond, RetryMin: 20 * time.Millisecond, RetryMax: 20 * time.Millisecond}, nil)
	w.connect(t, "a", "TA")
	w.factory.fail("a", fmt.Errorf("sign in: %w", core.ErrBridgeRemoved))
	w.run(t)

	eventually(t, "the organization to be disconnected", func() bool { return w.orgNow(t, "a").State == core.OrgDisconnected })
	if got := w.orgNow(t, "a"); got.Reason != core.ReasonBridgeRemoved {
		t.Fatalf("reason = %q, want %q", got.Reason, core.ReasonBridgeRemoved)
	}
	n := w.factory.attempts("a")
	time.Sleep(200 * time.Millisecond)
	if got := w.factory.attempts("a"); got != n {
		t.Fatalf("the worker asked the directory %d more times for a removed seat", got-n)
	}
}

// An admin who reconnects while the organization is paused gets a bridge
// at once, whatever the retry wait is, and an old bridge's late pause does
// not undo the new identity.
func TestSupervisorReconnectEndsThePause(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{PausedRetry: time.Hour}, nil)
	old := w.connect(t, "a", "TA")
	w.factory.fail("a", core.ErrSponsorInactive)
	w.run(t)
	eventually(t, "the organization to be paused", func() bool { return w.orgNow(t, "a").State == core.OrgPaused })

	w.factory.fail("a", nil)
	fresh := old
	fresh.SealedIdentity, _ = w.sealer.Seal(fresh.Tenant, core.FieldIdentity, []byte("id-a-new"))
	fresh.State, fresh.Reason = core.OrgConnected, ""
	if err := w.orgs.Put(context.Background(), fresh); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the new identity to run", func() bool {
		b := w.factory.last("a")
		return b != nil && string(b.spec.Identity) == "id-a-new" && w.sup.Running() == 1
	})
	// The old bridge's word arrives late: the record holds another identity.
	if err := w.orgs.SetStateIf(context.Background(), "a", old.SealedBotToken, old.SealedAppToken, old.SealedIdentity, core.OrgPaused, core.ReasonSponsorInactive); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("a late pause = %v, want ErrNotFound", err)
	}
	if got := w.orgNow(t, "a").State; got != core.OrgConnected {
		t.Fatalf("state = %q", got)
	}
}

// The log of a pause says who, and holds no secret.
func TestSupervisorPauseIsLoggedWithoutSecrets(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{PausedRetry: time.Hour}, nil)
	w.connect(t, "a", "TA")
	w.factory.fail("a", core.ErrSponsorInactive)
	w.run(t)
	eventually(t, "the organization to be paused", func() bool { return w.orgNow(t, "a").State == core.OrgPaused })
	eventually(t, "the log", func() bool { return strings.Contains(w.logged(), "paused") })
	if strings.Contains(w.logged(), "xoxb-") || strings.Contains(w.logged(), "id-a") {
		t.Fatalf("a secret is in the log:\n%s", w.logged())
	}
}

// A link check that meets the directory's refusal of the bridge's seat
// ends the bridge with the error, so that the Supervisor can pause or
// disconnect the organization. v1 (no StopOnRevoked) keeps trying.
func TestRunnerStopsWhenTheSeatIsRefused(t *testing.T) {
	for name, cause := range map[string]error{"sponsor_inactive": core.ErrSponsorInactive, "bridge_removed": core.ErrBridgeRemoved} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, one)
			w.runner.cfg.StopOnRevoked = true
			for range 30 {
				w.conv.Fail("Resolve", fmt.Errorf("find conversation: %w", cause))
			}
			done := make(chan error, 1)
			go func() { done <- w.runner.Work(context.Background()) }()
			select {
			case err := <-done:
				if !errors.Is(err, cause) {
					t.Fatalf("Work = %v, want %v", err, cause)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the runner did not stop")
			}
		})
	}
}
