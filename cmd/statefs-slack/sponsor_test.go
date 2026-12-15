package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/quantumwake/statefs/client"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// The worker signs in as the bridge with identityOf. A directory that
// refuses the seat for its sponsor (403 sponsor_inactive, or seat_retired
// when the sponsor's seat was removed) is told apart, so that the
// Supervisor pauses or disconnects the organization instead of retrying
// as for any failure.
func TestSignInMapsTheSponsorRefusals(t *testing.T) {
	for code, want := range map[string]error{"sponsor_inactive": core.ErrSponsorInactive, "seat_retired": core.ErrBridgeRemoved} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"` + code + `","error":"x"}` + "\n"))
		}))
		c := client.New(srv.URL, "", srv.Client())
		c.Credentials = client.Credentials{APIKey: "sk"}
		if _, _, err := identityOf(context.Background(), c); !errors.Is(err, want) {
			t.Errorf("%s: identityOf = %v, want %v", code, err, want)
		}
		srv.Close()
	}
}
