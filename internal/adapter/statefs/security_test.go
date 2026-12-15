package statefs

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// The regression tests of the security review of 2026-12-12 (SPEC-0002
// §10). The tests of B1 failed on ca264ad; on ca264ad every check of the
// B3(e) tests asked the directory.

// yesDirectory answers 200 to every bearer on the members route, the way
// the directory answers any seat that holds read, and counts the calls.
func yesDirectory(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	d := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"members":[]}`))
	}))
	t.Cleanup(d.Close)
	return d, &calls
}

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

// sig32 is the shape of an HS256 signature: 32 bytes in base64url.
var sig32 = b64(strings.Repeat("s", 32))

const adminClaims = `{"sub":"ops","tenant":"victim","tenant_id":"t_victim","is_admin":true,"caps":["manage"]}`

// B1: the directory's validator chain also takes a Static "user:password"
// credential. A bearer "ops:x.<forged claims>.y" is a Static credential to
// the directory and looked like a JWT to Verify, which then read the
// forged claims as the directory's word.
func TestVerifyRefusesAStaticCredentialShapedLikeAJWT(t *testing.T) {
	dir, calls := yesDirectory(t)
	bearer := "ops:x." + b64(adminClaims) + ".y"
	p, err := NewAdmins(dir.URL, nil).Verify(context.Background(), bearer)
	if !errors.Is(err, core.ErrUnauthorized) {
		t.Fatalf("Verify = %+v, %v; want ErrUnauthorized", p, err)
	}
	if calls.Load() != 0 {
		t.Fatalf("the directory was asked %d times about a bearer that is not a JWT", calls.Load())
	}
}

// B1: only the directory's own kind of JWT is read: three base64url
// parts, alg HS256 (the directory's minter, statefs cluster/pkg/auth
// jwt.go), typ JWT when set, and a 32-byte signature.
func TestVerifyTakesOnlyTheDirectorysJWTShape(t *testing.T) {
	dir, _ := yesDirectory(t)
	a := NewAdmins(dir.URL, nil)
	claims := b64(adminClaims)
	bad := map[string]string{
		"alg none":                 b64(`{"alg":"none"}`) + "." + claims + "." + sig32,
		"alg RS256":                b64(`{"alg":"RS256","typ":"JWT"}`) + "." + claims + "." + sig32,
		"no alg":                   b64(`{"typ":"JWT"}`) + "." + claims + "." + sig32,
		"typ at+jwt":               b64(`{"alg":"HS256","typ":"at+jwt"}`) + "." + claims + "." + sig32,
		"header not JSON":          b64(`HS256`) + "." + claims + "." + sig32,
		"four parts":               b64(`{"alg":"HS256"}`) + "." + claims + "." + sig32 + ".x",
		"padded":                   b64(`{"alg":"HS256"}`) + "." + claims + "==." + sig32,
		"a colon":                  b64(`{"alg":"HS256"}`) + ":" + "." + claims + "." + sig32,
		"standard base64 alphabet": b64(`{"alg":"HS256"}`) + "." + claims + "." + strings.Repeat("+/", 21) + "a",
		"short signature":          b64(`{"alg":"HS256"}`) + "." + claims + "." + b64("sig"),
		"empty signature":          b64(`{"alg":"HS256"}`) + "." + claims + ".",
	}
	for name, bearer := range bad {
		if _, err := a.Verify(context.Background(), bearer); !errors.Is(err, core.ErrUnauthorized) {
			t.Errorf("%s: Verify = %v, want ErrUnauthorized", name, err)
		}
	}
	for name, header := range map[string]string{"HS256": `{"alg":"HS256"}`, "HS256 JWT": `{"alg":"HS256","typ":"JWT"}`} {
		p, err := a.Verify(context.Background(), b64(header)+"."+claims+"."+sig32)
		if err != nil || p.Tenant != "t_victim" {
			t.Errorf("%s: Verify = %+v, %v; want the directory's JWT taken", name, p, err)
		}
	}
}

// B3(e): an admin's bearer is remembered for 30 seconds, never past its
// exp, so a page that calls the API many times asks the directory once. A
// bearer that the directory refused is not remembered.
func TestVerifyRemembersAnAdminFor30Seconds(t *testing.T) {
	d := newFakeDirectory(t)
	a := NewAdmins(d.URL, nil)
	clock := core.NewFakeClock(time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC))
	a.clock, a.calls = clock, core.NewLimiter(directoryCalls, time.Second, clock)
	calls := func() int { d.mu.Lock(); defer d.mu.Unlock(); return d.calls }

	admin := d.token(acting("dana", true, "manage"))
	for range 5 {
		if _, err := a.Verify(context.Background(), admin); err != nil {
			t.Fatal(err)
		}
	}
	if calls() != 1 {
		t.Fatalf("the directory was asked %d times in 30 s, want 1", calls())
	}
	clock.Advance(31 * time.Second)
	if _, err := a.Verify(context.Background(), admin); err != nil || calls() != 2 {
		t.Fatalf("after 31 s: %v, %d calls; want the directory asked again", err, calls())
	}

	// A token that expires in 10 s is remembered for 10 s only.
	short := acting("dana", true, "manage")
	short["exp"] = float64(clock.Now().Add(10 * time.Second).Unix())
	tok := d.token(short)
	_, _ = a.Verify(context.Background(), tok)
	clock.Advance(11 * time.Second)
	before := calls()
	_, _ = a.Verify(context.Background(), tok)
	if calls() != before+1 {
		t.Fatal("a token was remembered past its exp")
	}

	// A member's token (403) is asked about every time.
	member := d.token(acting("sam", false, "read"))
	before = calls()
	for range 3 {
		if _, err := a.Verify(context.Background(), member); !errors.Is(err, core.ErrNotAdmin) {
			t.Fatalf("member = %v", err)
		}
	}
	if calls() != before+3 {
		t.Fatalf("a refused token was remembered: %d calls for 3 checks", calls()-before)
	}
}

// B3(e): every call to the directory, of all requests together, takes a
// token of one limiter (20 a second), so well-formed bearers that are
// not valid cannot hammer the directory.
func TestVerifyLimitsDirectoryCalls(t *testing.T) {
	d := newFakeDirectory(t)
	a := NewAdmins(d.URL, nil)
	clock := core.NewFakeClock(time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC))
	a.clock, a.calls = clock, core.NewLimiter(directoryCalls, time.Second, clock)
	limited := 0
	for i := range 30 {
		_, err := a.Verify(context.Background(), jwtOf(acting("eve"+string(rune('a'+i)), true, "manage")))
		switch {
		case errors.Is(err, core.ErrRateLimited):
			limited++
			if core.RetryAfter(err, 0) <= 0 {
				t.Fatalf("a limited check says no wait: %v", err)
			}
		case !errors.Is(err, core.ErrUnauthorized):
			t.Fatalf("check %d = %v", i, err)
		}
	}
	d.mu.Lock()
	asked := d.calls
	d.mu.Unlock()
	if asked != directoryCalls || limited != 30-directoryCalls {
		t.Fatalf("the directory was asked %d times and %d checks were limited; want %d and %d", asked, limited, directoryCalls, 30-directoryCalls)
	}
	clock.Advance(time.Second)
	admin := d.token(acting("dana", true, "manage"))
	if _, err := a.Verify(context.Background(), admin); err != nil {
		t.Fatalf("after a second: %v", err)
	}
}
