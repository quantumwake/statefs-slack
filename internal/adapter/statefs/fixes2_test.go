package statefs

// Regression tests for the second review of PR #2 (finding N2). Each one
// failed on 5451117.

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/quantumwake/statefs/client"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// exchangeDirectory is the fake directory behind a token exchange that
// answers the codes in turn (the last one for ever); 200 hands out a
// token that is stale at once, so every call exchanges again.
func exchangeDirectory(t *testing.T, f *fakeStatefs, codes ...int) *client.Client {
	t.Helper()
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth/token" {
			f.serve(w, r)
			return
		}
		mu.Lock()
		code := codes[0]
		if len(codes) > 1 {
			codes = codes[1:]
		}
		mu.Unlock()
		if code != http.StatusOK {
			http.Error(w, "the key is revoked", code)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "acting", "expires_in": 0})
	}))
	t.Cleanup(srv.Close)
	c := client.New(srv.URL, "", srv.Client())
	c.Credentials = client.Credentials{APIKey: "sk-bridge"}
	return c
}

// N2: a sign-in that the directory refuses (a revoked key) is ErrNoAccess,
// so the link check refuses the link and the runner stops it at once.
func TestARefusedSignInIsNoAccess(t *testing.T) {
	for name, codes := range map[string][]int{
		"find refused":   {http.StatusUnauthorized},
		"ticket refused": {http.StatusOK, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeStatefs(t)
			f.add("talk")
			_, err := NewConversations(exchangeDirectory(t, f, codes...), ConversationsConfig{}).Resolve(bg, "talk")
			if !errors.Is(err, core.ErrNoAccess) || core.Reason(err) != "no_access" {
				t.Fatalf("a refused sign-in: %v (reason %s), want no_access", err, core.Reason(err))
			}
		})
	}
}

// N2: a sign-in that fails for another reason stays an error, which the
// runner retries.
func TestAFailedSignInIsAnError(t *testing.T) {
	f := newFakeStatefs(t)
	f.add("talk")
	_, err := NewConversations(exchangeDirectory(t, f, http.StatusInternalServerError), ConversationsConfig{}).Resolve(bg, "talk")
	if err == nil || core.Reason(err) != "error" {
		t.Fatalf("a directory error: %v (reason %s), want error", err, core.Reason(err))
	}
}
