package gatewayhttp_test

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/adapter/gatewayhttp"
	"github.com/quantumwake/statefs-slack/internal/core"
)

// The regression tests of the security review of 2026-12-12 (SPEC-0002
// §10).

// B3(d): one organization makes at most ChangesPerMinute changes a minute
// (connect, add and remove a link, disconnect, together), and its limit is
// its own: another organization is not slowed.
func TestChangesAreLimitedPerOrganization(t *testing.T) {
	clock := core.NewFakeClock(time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC))
	a := newAPI(t, func(c *gatewayhttp.Config) { c.ChangesPerMinute = 3; c.Clock = clock })
	if r := a.connect(t, "admin-a", "xoxb-a", "xapp-a"); r.status != 200 {
		t.Fatalf("connect: %d %s", r.status, r.body)
	}
	a.call(t, "DELETE", "/v1/slack/links/nothing", "admin-a", "")
	a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","channel":"C1"}`)
	r := a.call(t, "DELETE", "/v1/slack", "admin-a", "")
	wantError(t, r, 429, "rate_limited")
	if r.header.Get("Retry-After") != "20" {
		t.Fatalf("Retry-After = %q, want 20 (a token every 20 s)", r.header.Get("Retry-After"))
	}
	// Reads are not changes.
	if r := a.call(t, "GET", "/v1/slack", "admin-a", ""); r.status != 200 {
		t.Fatalf("a read was limited: %d", r.status)
	}
	// Another organization has its own limit.
	if r := a.connect(t, "admin-b", "xoxb-b", "xapp-b"); r.status != 200 {
		t.Fatalf("b was limited by a's changes: %d %s", r.status, r.body)
	}
	clock.Advance(20 * time.Second)
	if r := a.call(t, "DELETE", "/v1/slack", "admin-a", ""); r.status != 204 {
		t.Fatalf("after the wait: %d %s", r.status, r.body)
	}
}

// B3(e): when the directory check is limited, the API answers 429, not
// 502, and says to try again.
func TestABusyDirectoryCheckIs429(t *testing.T) {
	a := &api{srv: httptest.NewServer(gatewayhttp.New(gatewayhttp.Config{}, busyAdmins{}, nil, nil))}
	t.Cleanup(a.srv.Close)
	r := a.call(t, "GET", "/v1/slack", "anything", "")
	wantError(t, r, 429, "rate_limited")
	if r.header.Get("Retry-After") != "3" {
		t.Fatalf("Retry-After = %q", r.header.Get("Retry-After"))
	}
}

// B3(a): the link cap is a 409 with its own code.
func TestTooManyLinksIs409(t *testing.T) {
	a := newAPI(t, nil)
	a.check["ta"].Chans = nil
	for i := range core.DefaultMaxLinks + 1 {
		a.check["ta"].Chans = append(a.check["ta"].Chans, core.Channel{ID: "C" + string(rune('A'+i/26)) + string(rune('A'+i%26)), Name: "c", Member: true})
	}
	if r := a.connect(t, "admin-a", "xoxb-a", "xapp-a"); r.status != 200 {
		t.Fatalf("connect: %d %s", r.status, r.body)
	}
	for i, ch := range a.check["ta"].Chans[:core.DefaultMaxLinks] {
		rec := core.LinkRecord{Tenant: "ta", Conversation: "conv" + string(rune('A'+i/26)) + string(rune('A'+i%26)), Channel: ch.ID, State: core.LinkPending}
		if err := a.orgs.PutLink(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
	}
	last := a.check["ta"].Chans[core.DefaultMaxLinks].ID
	wantError(t, a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"one-more","channel":"`+last+`"}`), 409, "too_many_links")
}

type busyAdmins struct{ core.Admins }

func (busyAdmins) Verify(context.Context, string) (core.Principal, error) {
	return core.Principal{}, &core.RateLimitError{After: 2500 * time.Millisecond}
}
