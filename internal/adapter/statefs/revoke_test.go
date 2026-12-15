package statefs

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

// keysDirectory is the authenticators API of the directory: a list of a
// member's keys (with fingerprints, never keys) and a delete.
type keysDirectory struct {
	mu      sync.Mutex
	keys    []map[string]string
	deleted []string
	status  int // when not 0, the answer to every call
	calls   []string
}

func (d *keysDirectory) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, r.Method+" "+r.URL.RequestURI())
	if r.Header.Get("Authorization") != "Bearer admin-token" {
		http.Error(w, "no", http.StatusUnauthorized)
		return
	}
	if d.status != 0 {
		http.Error(w, "refused", d.status)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == authenticatorsRoute:
		_ = json.NewEncoder(w).Encode(map[string]any{"authenticators": d.keys})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, authenticatorsRoute+"/"):
		id := strings.TrimPrefix(r.URL.Path, authenticatorsRoute+"/")
		d.deleted = append(d.deleted, id)
		d.keys = slices.DeleteFunc(d.keys, func(k map[string]string) bool { return k["id"] == id })
		_ = json.NewEncoder(w).Encode(map[string]any{"revoked": "x"})
	default:
		http.NotFound(w, r)
	}
}

func fingerprintOf(f identityfile.File) string {
	raw, _ := base64.StdEncoding.DecodeString(f.PublicKey)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:4])
}

func TestRevokerDeletesTheOldKeyOnly(t *testing.T) {
	old, _ := identityfile.Generate("acme.slack-gateway-acme")
	fresh, _ := identityfile.Generate("acme.slack-gateway-acme")
	identity, _ := json.Marshal(old)
	d := &keysDirectory{keys: []map[string]string{
		{"id": "k-new", "kind": "public_key", "fingerprint": fingerprintOf(fresh)},
		{"id": "k-pw", "kind": "password"},
		{"id": "k-old", "kind": "public_key", "fingerprint": fingerprintOf(old)},
	}}
	srv := httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(srv.Close)

	if err := NewRevoker(srv.URL+"/", nil).Revoke(bg, "admin-token", identity); err != nil {
		t.Fatal(err)
	}
	if len(d.deleted) != 1 || d.deleted[0] != "k-old" {
		t.Fatalf("deleted %v, want only the old key", d.deleted)
	}
	if want := "GET /api/v1/tenant/authenticators?username=acme.slack-gateway-acme"; d.calls[0] != want {
		t.Fatalf("the list call = %q, want %q", d.calls[0], want)
	}
}

func TestRevokerAnswers(t *testing.T) {
	old, _ := identityfile.Generate("slack-gateway-acme")
	identity, _ := json.Marshal(old)
	run := func(d *keysDirectory, bearer string, id []byte) error {
		srv := httptest.NewServer(http.HandlerFunc(d.serve))
		defer srv.Close()
		return NewRevoker(srv.URL, srv.Client()).Revoke(bg, bearer, id)
	}
	t.Run("a key that is gone is not an error", func(t *testing.T) {
		d := &keysDirectory{}
		if err := run(d, "admin-token", identity); err != nil || len(d.deleted) != 0 {
			t.Fatalf("Revoke = %v, deleted %v", err, d.deleted)
		}
	})
	t.Run("a fingerprint that fits two keys deletes none", func(t *testing.T) {
		k := map[string]string{"id": "a", "kind": "public_key", "fingerprint": fingerprintOf(old)}
		d := &keysDirectory{keys: []map[string]string{k, {"id": "b", "kind": "public_key", "fingerprint": fingerprintOf(old)}}}
		if err := run(d, "admin-token", identity); err == nil || len(d.deleted) != 0 {
			t.Fatalf("Revoke = %v, deleted %v", err, d.deleted)
		}
	})
	t.Run("the directory refuses", func(t *testing.T) {
		for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError} {
			d := &keysDirectory{status: status}
			err := run(d, "admin-token", identity)
			if err == nil || strings.Contains(err.Error(), "admin-token") {
				t.Fatalf("Revoke = %v", err)
			}
		}
	})
	t.Run("the delete is refused", func(t *testing.T) {
		d := &keysDirectory{keys: []map[string]string{{"id": "k", "kind": "public_key", "fingerprint": fingerprintOf(old)}}}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				http.Error(w, "SR-41", http.StatusForbidden)
				return
			}
			d.serve(w, r)
		}))
		defer srv.Close()
		if err := NewRevoker(srv.URL, nil).Revoke(bg, "admin-token", identity); err == nil {
			t.Fatal("Revoke worked though the delete was refused")
		}
	})
	t.Run("an identity that cannot be read", func(t *testing.T) {
		for _, id := range []string{"", "not json", `{"username":"x","alg":"ed25519","public_key":"!!"}`, `{"username":"","alg":"ed25519","public_key":"AAAA"}`} {
			if err := run(&keysDirectory{}, "admin-token", []byte(id)); err == nil {
				t.Errorf("Revoke(%q) worked", id)
			}
		}
	})
	t.Run("a bad answer or no server", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("not json")) }))
		if err := NewRevoker(srv.URL, nil).Revoke(bg, "admin-token", identity); err == nil {
			t.Error("Revoke worked with a bad answer")
		}
		srv.Close()
		err := NewRevoker(srv.URL, nil).Revoke(bg, "admin-token", identity)
		if err == nil || strings.Contains(err.Error(), "admin-token") {
			t.Errorf("Revoke with no server = %v", err)
		}
		if err := NewRevoker("http://127.0.0.1:1\x7f", nil).Revoke(bg, "admin-token", identity); err == nil {
			t.Error("Revoke worked with a bad URL")
		}
	})
}

// The real Revoker keeps the contract of core.KeyRevoker, on the
// authenticators API.
func TestRevokerConformance(t *testing.T) {
	coretest.KeyRevoker(t, func(t *testing.T) coretest.KeyRevokerEnv {
		a, _ := identityfile.Generate("acme.slack-gateway-acme")
		b, _ := identityfile.Generate("acme.slack-gateway-acme")
		d := &keysDirectory{keys: []map[string]string{
			{"id": "k-a", "kind": "public_key", "fingerprint": fingerprintOf(a)},
			{"id": "k-b", "kind": "public_key", "fingerprint": fingerprintOf(b)},
		}}
		srv := httptest.NewServer(http.HandlerFunc(d.serve))
		t.Cleanup(srv.Close)
		idA, _ := json.Marshal(a)
		idB, _ := json.Marshal(b)
		held := func(identity []byte) bool {
			f, _ := identityfile.Parse(string(identity))
			d.mu.Lock()
			defer d.mu.Unlock()
			for _, k := range d.keys {
				if k["fingerprint"] == fingerprintOf(f) && !slices.Contains(d.deleted, k["id"]) {
					return true
				}
			}
			return false
		}
		return coretest.KeyRevokerEnv{R: NewRevoker(srv.URL, srv.Client()), Bearer: "admin-token", Bad: "member-token", Identity: idA, Other: idB, Held: held}
	})
}
