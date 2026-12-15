package statefs

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/quantumwake/statefs/client"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// refusingDirectory is a directory that answers like the real one when the
// sponsor of the bridge's seat is not live: 403 with {"error", "code"}
// (cluster/pkg/api/sponsors.go) at the token exchange (tokenCode) or at
// the ticket (ticketCode); everything else is the fake statefs.
func refusingDirectory(t *testing.T, f *fakeStatefs, tokenCode, ticketCode string) *client.Client {
	t.Helper()
	refuse := func(w http.ResponseWriter, code string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "this agent's sponsor has not signed in within 168h0m0s; it works again once they sign in", "code": code})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/auth/token" && tokenCode != "":
			refuse(w, tokenCode)
		case r.URL.Path == "/auth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "acting", "expires_in": 0})
		case r.URL.Path == "/auth/ticket" && ticketCode != "":
			refuse(w, ticketCode)
		default:
			f.serve(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := client.New(srv.URL, "", srv.Client())
	c.Credentials = client.Credentials{APIKey: "sk-bridge"}
	return c
}

// The directory's two refusals of a sponsored seat are told apart from
// every other 403, at the token exchange and at the ticket.
func TestSponsorRefusalsAreMapped(t *testing.T) {
	for _, tc := range []struct {
		name, token, ticket string
		want                error
		not                 error
	}{
		{"exchange, sponsor inactive", "sponsor_inactive", "", core.ErrSponsorInactive, core.ErrNoAccess},
		{"ticket, sponsor inactive", "", "sponsor_inactive", core.ErrSponsorInactive, core.ErrNoAccess},
		{"exchange, seat retired", "seat_retired", "", core.ErrBridgeRemoved, core.ErrNoAccess},
		{"ticket, seat retired", "", "seat_retired", core.ErrBridgeRemoved, core.ErrNoAccess},
		{"exchange, another 403", "forbidden", "", core.ErrNoAccess, core.ErrSponsorInactive},
		{"ticket, another 403", "", "forbidden", core.ErrNoAccess, core.ErrSponsorInactive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeStatefs(t)
			f.add("talk")
			f.tickets = true
			_, err := NewConversations(refusingDirectory(t, f, tc.token, tc.ticket), ConversationsConfig{}).Resolve(bg, "talk")
			if !errors.Is(err, tc.want) || errors.Is(err, tc.not) {
				t.Fatalf("Resolve = %v, want %v and not %v", err, tc.want, tc.not)
			}
		})
	}
}

// A route (a read) that meets the refusal is mapped too.
func TestSponsorRefusalAtTheRoute(t *testing.T) {
	f := newFakeStatefs(t)
	id := f.add("talk")
	c := NewConversations(refusingDirectory(t, f, "sponsor_inactive", ""), ConversationsConfig{})
	if _, err := c.Head(bg, id); !errors.Is(err, core.ErrSponsorInactive) {
		t.Fatalf("Head = %v, want ErrSponsorInactive", err)
	}
}

// Refusal is what the worker calls on the sign-in error of a new bridge.
func TestRefusal(t *testing.T) {
	exchange := func(code string) error {
		return fmt.Errorf("sign in to statefs: token exchange: HTTP 403: {\"code\":%q,\"error\":\"x\"}", code)
	}
	if err := Refusal(exchange("sponsor_inactive")); !errors.Is(err, core.ErrSponsorInactive) {
		t.Errorf("sponsor_inactive: %v", err)
	}
	if err := Refusal(exchange("seat_retired")); !errors.Is(err, core.ErrBridgeRemoved) {
		t.Errorf("seat_retired: %v", err)
	}
	other := errors.New("token exchange: HTTP 403: {\"code\":\"sponsor_inactive\"}")
	// A text that only mentions the word, or another status, is left alone.
	for _, e := range []error{nil, errors.New("connection refused"), errors.New("HTTP 500: sponsor_inactive"), exchange("forbidden")} {
		if got := Refusal(e); errors.Is(got, core.ErrSponsorInactive) || errors.Is(got, core.ErrBridgeRemoved) || (e == nil) != (got == nil) {
			t.Errorf("Refusal(%v) = %v", e, got)
		}
	}
	if err := Refusal(other); !errors.Is(err, core.ErrSponsorInactive) || !errors.Is(err, other) {
		t.Errorf("the cause is lost: %v", err)
	}
}
