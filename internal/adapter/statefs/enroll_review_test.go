package statefs

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

// The gateway does not know the name before the enrollment answers it
// (a self-service tenant prefixes it): an Enroller with no configured
// username answers the directory's name.
func TestEnrollerAnswersTheDirectorysName(t *testing.T) {
	f := newFakeStatefs(t)
	f.user = "acme.slack-gateway-acme"
	got, err := NewEnroller(f.server.Client(), EnrollerConfig{}).Enroll(bg, f.server.URL+"/enroll#en_good", make([]byte, 32), []string{"read", "write"})
	if err != nil || got != "acme.slack-gateway-acme" {
		t.Fatalf("Enroll = %q, %v; want the name the directory answered", got, err)
	}
}

// An enrollment URL never picks the host the gateway calls: a URL of
// another host is refused before any request, and the token goes to the
// configured directory only.
func TestEnrollerNeverCallsTheURLsHost(t *testing.T) {
	var hit atomic.Int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Add(1)
		_, _ = w.Write([]byte(`{"authenticator":{"username":"slack-gateway-acme"}}`))
	}))
	defer evil.Close()
	f := newFakeStatefs(t)
	f.user = "slack-gateway-acme"
	e := NewEnroller(f.server.Client(), EnrollerConfig{Directory: f.server.URL + "/"})
	_, err := e.Enroll(bg, evil.URL+"/enroll#en_good", make([]byte, 32), []string{"read", "write"})
	if hit.Load() != 0 {
		t.Fatalf("the Enroller called the URL's host %s (%d requests)", evil.URL, hit.Load())
	}
	if err == nil || !strings.Contains(err.Error(), "directory") || !errors.Is(err, core.ErrBadInput) || strings.Contains(err.Error(), "en_good") {
		t.Fatalf("Enroll = %v, want a plain refusal (bad input) that names the directory and not the token", err)
	}
	// The same scheme with another port, and another scheme, are other hosts.
	for _, u := range []string{strings.Replace(f.server.URL, "http://", "https://", 1) + "/enroll#en_good", "http://127.0.0.1:1/enroll#en_good"} {
		if _, err := e.Enroll(bg, u, make([]byte, 32), nil); !errors.Is(err, core.ErrBadInput) {
			t.Fatalf("Enroll(%s) = %v, want ErrBadInput", u, err)
		}
	}
	if len(f.enrolls) != 0 {
		t.Fatal("a refused URL reached the directory")
	}
	// The directory's own URL works, and goes to the directory.
	got, err := e.Enroll(bg, f.server.URL+"/enroll#en_good", make([]byte, 32), []string{"read", "write"})
	if err != nil || got != "slack-gateway-acme" || len(f.enrolls) != 1 {
		t.Fatalf("Enroll with the directory's URL = %q, %v (%d enrollments)", got, err, len(f.enrolls))
	}
}

// A directory that answers no username is an error, not an identity with
// no name.
func TestEnrollerRefusesAnAnswerWithNoName(t *testing.T) {
	f := newFakeStatefs(t)
	f.user = ""
	if _, err := NewEnroller(f.server.Client(), EnrollerConfig{}).Enroll(bg, f.server.URL+"/enroll#en_good", make([]byte, 32), nil); err == nil || !strings.Contains(err.Error(), "no username") {
		t.Fatalf("Enroll = %v", err)
	}
}

// The gateway's key: made before the name is known, written for the name
// the directory answered, and its public key is the file's.
func TestBridgeKey(t *testing.T) {
	k, err := NewBridgeKey()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := k.Identity("acme.slack-gateway-acme")
	if err != nil {
		t.Fatal(err)
	}
	f, err := identityfile.Parse(string(raw))
	if err != nil || f.Username != "acme.slack-gateway-acme" || f.Alg != "ed25519" || f.PublicKey != base64.StdEncoding.EncodeToString(k.PublicKey()) {
		t.Fatalf("%+v, %v", f, err)
	}
	priv, _ := f.Private()
	if !priv.Public().(ed25519.PublicKey).Equal(ed25519.PublicKey(k.PublicKey())) {
		t.Fatal("the public key is not the identity file's")
	}
	if _, err := k.Identity(""); err == nil {
		t.Fatal("an identity file with no name")
	}
}
