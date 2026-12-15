package statefs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

// jwtOf makes a token in the shape of an acting token: three parts, the
// middle one the claims. Its signature is junk: only the fake directory
// below decides which tokens are good.
func jwtOf(claims map[string]any) string {
	b, _ := json.Marshal(claims)
	return "eyJhbGciOiJIUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("s", 32)))
}

// fakeDirectory answers the members route as the directory does: 401 for
// a token it did not sign, 403 unless the token is an admin seat with
// manage, 200 otherwise.
type fakeDirectory struct {
	*httptest.Server
	mu    sync.Mutex
	known map[string]map[string]any
	calls int
}

func newFakeDirectory(t *testing.T) *fakeDirectory {
	t.Helper()
	d := &fakeDirectory{known: map[string]map[string]any{}}
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.calls++
		claims, ok := d.known[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		d.mu.Unlock()
		switch {
		case r.URL.Path != "/api/v1/tenant/members" || r.Method != http.MethodGet:
			http.NotFound(w, r)
		case !ok:
			w.WriteHeader(http.StatusUnauthorized)
		case claims["is_admin"] != true || !hasCap(claims, "manage"):
			w.WriteHeader(http.StatusForbidden)
		default:
			// The full rows, as the directory answers an admin seat with
			// manage; a retired seat is in the rows too.
			_, _ = w.Write([]byte(`{"members":[
				{"id":"m1","identity_id":"i1","username":"dana","kind":"person","tenant_id":"tid-acme","tenant":"acme","is_admin":true,"created_at":"2026-12-01T00:00:00Z"},
				{"id":"m2","identity_id":"i2","username":"acme.slack-gateway-acme","kind":"service","tenant_id":"tid-acme","tenant":"acme","is_admin":false,"created_at":"2026-12-01T00:00:00Z"},
				{"id":"m3","identity_id":"i3","username":"gone","kind":"agent","tenant_id":"tid-acme","tenant":"acme","is_admin":false,"retired_at":"2026-12-02T00:00:00Z"}]}`))
		}
	}))
	t.Cleanup(d.Close)
	return d
}

func hasCap(claims map[string]any, c string) bool {
	list, _ := claims["caps"].([]any)
	for _, x := range list {
		if x == c {
			return true
		}
	}
	return false
}

func (d *fakeDirectory) token(claims map[string]any) string {
	tok := jwtOf(claims)
	d.mu.Lock()
	d.known[tok] = claims
	d.mu.Unlock()
	return tok
}

func acting(user string, admin bool, caps ...string) map[string]any {
	c := make([]any, len(caps))
	for i := range caps {
		c[i] = caps[i]
	}
	return map[string]any{"sub": user, "tenant": "acme", "tenant_id": "tid-acme", "kind": "person", "is_admin": admin, "caps": c}
}

func TestAdminsConformance(t *testing.T) {
	coretest.Admins(t, func(t *testing.T) coretest.AdminsEnv {
		d := newFakeDirectory(t)
		return coretest.AdminsEnv{
			A:        NewAdmins(d.URL, nil),
			Admin:    d.token(acting("dana", true, "read", "write", "manage")),
			Want:     core.Principal{Tenant: "tid-acme", TenantSlug: "acme", Username: "dana", IsAdmin: true, Caps: []string{"manage"}},
			Member:   d.token(acting("sam", false, "read", "write")),
			NoManage: d.token(acting("dana", true, "read", "write")),
			Members: []core.Member{
				{Username: "dana", Kind: "person", IsAdmin: true},
				{Username: "acme.slack-gateway-acme", Kind: "service"},
			},
		}
	})
}

func TestAdminsTrustsTheDirectoryNotTheClaims(t *testing.T) {
	d := newFakeDirectory(t)
	a := NewAdmins(d.URL, nil)
	// A forged token that claims to be an admin of another tenant: the
	// directory does not know it, so it is refused.
	forged := jwtOf(acting("eve", true, "manage"))
	if _, err := a.Verify(context.Background(), forged); !errors.Is(err, core.ErrUnauthorized) {
		t.Fatalf("a forged token = %v, want ErrUnauthorized", err)
	}
	// Claims that say admin, on a token that the directory says is a
	// member: the directory's 403 wins.
	liar := acting("sam", true, "manage")
	d.mu.Lock()
	d.known[jwtOf(liar)] = acting("sam", false, "read")
	d.mu.Unlock()
	if _, err := a.Verify(context.Background(), jwtOf(liar)); !errors.Is(err, core.ErrNotAdmin) {
		t.Fatalf("a token that the directory calls a member = %v, want ErrNotAdmin", err)
	}
}

func TestAdminsNeverAsksTheDirectoryAboutJunk(t *testing.T) {
	d := newFakeDirectory(t)
	a := NewAdmins(d.URL, nil)
	for _, bad := range []string{"", "x", "a.b", "a.b.c.d", "a.!!!.c", "a." + base64.RawURLEncoding.EncodeToString([]byte("[1]")) + ".c", "a b.c.d", strings.Repeat("x", maxBearer+1)} {
		if _, err := a.Verify(context.Background(), bad); !errors.Is(err, core.ErrUnauthorized) {
			t.Errorf("Verify(%.20q) = %v, want ErrUnauthorized", bad, err)
		}
	}
	if d.calls != 0 {
		t.Fatalf("the directory was asked %d times about junk", d.calls)
	}
}

func TestAdminsRefusesWhatIsNotAnOrganization(t *testing.T) {
	d := newFakeDirectory(t)
	a := NewAdmins(d.URL, nil)
	cluster := acting("app", true, "manage")
	cluster["tenant"] = "_cluster"
	app := acting("app", true, "manage")
	app["kind"] = "application"
	for name, c := range map[string]map[string]any{"cluster tenant": cluster, "application": app} {
		if _, err := a.Verify(context.Background(), d.token(c)); !errors.Is(err, core.ErrNotAdmin) {
			t.Errorf("%s = %v, want ErrNotAdmin", name, err)
		}
	}
	noTenant := acting("dana", true, "manage")
	delete(noTenant, "tenant_id")
	if _, err := a.Verify(context.Background(), d.token(noTenant)); !errors.Is(err, core.ErrUnauthorized) {
		t.Errorf("a token with no tenant id = %v, want ErrUnauthorized", err)
	}
}

func TestAdminsDirectoryFailures(t *testing.T) {
	d := newFakeDirectory(t)
	tok := d.token(acting("dana", true, "manage"))
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer broken.Close()
	if _, err := NewAdmins(broken.URL, nil).Verify(context.Background(), tok); err == nil || errors.Is(err, core.ErrNotAdmin) || errors.Is(err, core.ErrUnauthorized) {
		t.Fatalf("a directory with a 502 = %v: it must be neither a refusal nor a pass", err)
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	_, err := NewAdmins(gone.URL, nil).Verify(context.Background(), tok)
	if err == nil || strings.Contains(err.Error(), tok) {
		t.Fatalf("a directory that is down = %v (and the error must not hold the token)", err)
	}
	if _, err := NewAdmins("http://%zz", nil).Verify(context.Background(), tok); err == nil {
		t.Fatal("a bad directory URL worked")
	}
}

func TestAdminsMembersFailures(t *testing.T) {
	d := newFakeDirectory(t)
	tok := d.token(acting("dana", true, "manage"))
	for name, h := range map[string]http.HandlerFunc{
		"502":      func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
		"not JSON": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) },
	} {
		srv := httptest.NewServer(h)
		_, err := NewAdmins(srv.URL, nil).Members(context.Background(), tok)
		srv.Close()
		if err == nil || errors.Is(err, core.ErrNotAdmin) || errors.Is(err, core.ErrUnauthorized) {
			t.Errorf("%s: Members = %v", name, err)
		}
	}
	if _, err := NewAdmins(d.URL, nil).Members(context.Background(), "junk"); !errors.Is(err, core.ErrUnauthorized) {
		t.Fatalf("Members(junk) = %v", err)
	}
	if d.calls != 0 {
		t.Fatal("the directory was asked about junk")
	}
}

var _ core.Admins = (*Admins)(nil)
