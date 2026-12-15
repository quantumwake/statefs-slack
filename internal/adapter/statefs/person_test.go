package statefs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// readDirectory answers the members route for a person with read as the
// directory does: the rows without email addresses.
func readDirectory(t *testing.T, status int, body string) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

const seats = `{"members":[
	{"username":"sam","kind":"person","tenant":"acme"},
	{"username":"bot","kind":"agent","tenant":"acme"},
	{"username":"gone","kind":"person","tenant":"acme","retired_at":"2026-12-02T00:00:00Z"}]}`

func TestPersonNeedsNoAdminSeat(t *testing.T) {
	d, _ := readDirectory(t, 200, seats)
	p, err := NewAdmins(d.URL, nil).Person(context.Background(), jwtOf(acting("sam", false, "read")))
	if err != nil || p.Tenant != "tid-acme" || p.TenantSlug != "acme" || p.Username != "sam" || p.IsAdmin {
		t.Fatalf("Person = %+v, %v", p, err)
	}
}

func TestPersonRefusals(t *testing.T) {
	with := func(k string, v any) map[string]any {
		c := acting("sam", false, "read")
		c[k] = v
		return c
	}
	for name, c := range map[string]struct {
		status int
		claims map[string]any
		want   error
	}{
		"a token that the directory refuses": {401, acting("sam", false, "read"), core.ErrUnauthorized},
		"a seat with no read":                {403, acting("sam", false), core.ErrNotPerson},
		"an agent":                           {200, acting("bot", false, "read"), core.ErrNotPerson},
		"a retired seat":                     {200, acting("gone", false, "read"), core.ErrNotPerson},
		"nobody of the organization":         {200, acting("eve", false, "read"), core.ErrNotPerson},
		"an application":                     {200, with("kind", "application"), core.ErrNotPerson},
		"the cluster's own tenant":           {200, with("tenant", clusterTenant), core.ErrNotPerson},
		"no organization":                    {200, with("tenant_id", ""), core.ErrUnauthorized},
		"no name":                            {200, with("sub", nil), core.ErrUnauthorized},
	} {
		d, _ := readDirectory(t, c.status, seats)
		if _, err := NewAdmins(d.URL, nil).Person(context.Background(), jwtOf(c.claims)); !errors.Is(err, c.want) {
			t.Errorf("%s = %v, want %v", name, err, c.want)
		}
	}
	// a credential that is not the directory's own token never gets there
	d, calls := readDirectory(t, 200, seats)
	for _, bearer := range []string{"", "junk", "sam:password", "a.b.c", strings.Replace(jwtOf(acting("sam", false, "read")), "eyJ", "xxx", 1)} {
		if _, err := NewAdmins(d.URL, nil).Person(context.Background(), bearer); !errors.Is(err, core.ErrUnauthorized) || *calls != 0 {
			t.Errorf("Person of %q = %v (%d calls)", bearer, err, *calls)
		}
	}
	down, _ := readDirectory(t, 502, "")
	if _, err := NewAdmins(down.URL, nil).Person(context.Background(), jwtOf(acting("sam", false, "read"))); err == nil || errors.Is(err, core.ErrNotPerson) || errors.Is(err, core.ErrUnauthorized) {
		t.Errorf("with the directory down = %v: it must not look like a refusal", err)
	}
}

func TestSeatMembersUsesTheGatewaysToken(t *testing.T) {
	d := newFakeDirectory(t)
	tok := d.token(acting("dana", true, "manage"))
	s := NewSeatMembers(NewAdmins(d.URL, nil), func(context.Context) (string, error) { return tok, nil })
	list, err := s.Members(context.Background())
	if err != nil || len(list) != 2 || list[0] != (core.Member{Username: "dana", Kind: core.KindPerson, IsAdmin: true}) {
		t.Fatalf("Members = %+v, %v", list, err)
	}
	s = NewSeatMembers(NewAdmins(d.URL, nil), func(context.Context) (string, error) { return "", errors.New("no token") })
	if _, err := s.Members(context.Background()); err == nil {
		t.Fatal("Members with no token worked")
	}
}
