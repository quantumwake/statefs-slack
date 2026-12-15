package statefs

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// adminsProbe is the directory route that Admins calls with the bearer.
// The directory answers it 200 to any seat that holds read, with the rows
// of the token's own tenant; it does not check is_admin or manage. Its 200
// says only that the directory accepted the credential. The admin gate is
// the gateway's own: Verify reads is_admin and the manage capability from
// the claims, and takes the claims only from a bearer that is the
// directory's own kind of JWT (claimsOf). The directory's validator chain
// also takes a static "user:password" credential, whose "password" could
// carry claims that nobody signed: claimsOf refuses every bearer that is
// not exactly a JWT. A directory route that answers the claims it
// validated (GET /auth/whoami) would be the proper check (SPEC-0002 §10).
const adminsProbe = "/api/v1/tenant/members"

// The directory's JWT (statefs cluster/pkg/auth jwt.go, Mint): the
// header is {"alg":"HS256","typ":"JWT"}, the signature an HMAC-SHA256.
const (
	jwtAlg    = "HS256"
	jwtTyp    = "JWT"
	jwtSigLen = 32
)

// The limits of Verify (SPEC-0002 §10). A bearer that the directory
// accepted as an admin's is remembered for verifyTTL (never past its own
// exp), so a page that calls the API many times asks the directory once.
// Every call to the directory, of every request together, takes a token
// of one Limiter, so bearers that are not valid cannot hammer it.
const (
	verifyTTL      = 30 * time.Second
	maxCached      = 10_000
	directoryCalls = 20 // a second, for all requests together
)

// clusterTenant is the reserved tenant of applications. No organization
// is ever seated there, and it is never an organization of this gateway.
const clusterTenant = "_cluster"

// maxBearer bounds the token that Admins takes: a JWT is a few KiB.
const maxBearer = 16 << 10

// Admins implements core.Admins on the statefs directory: it asks the
// directory whether it accepts an acting token, and reads who the token is
// from the token's claims. With the same token it lists the members of the
// token's tenant.
//
// The claims are read from the token without checking its signature, and
// they are used only after the directory has accepted that same token.
// The bearer must be the directory's own kind of JWT (three base64url
// parts, alg HS256, a 32-byte signature, no colon), so the credential that
// the directory accepted is the JWT it signed, and its claims are the
// directory's own words. The gateway therefore holds no secret of the
// directory.
type Admins struct {
	directory string
	http      *http.Client
	clock     core.Clock
	calls     *core.Limiter

	mu    sync.Mutex
	known map[[32]byte]known // sha256 of a bearer → who it is, until when
}

type known struct {
	who   core.Principal
	until time.Time
}

// NewAdmins builds Admins for a directory URL (http://directory:8080).
// hc is the transport; nil uses a client with a 15 second timeout.
func NewAdmins(directory string, hc *http.Client) *Admins {
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	clock := core.SystemClock{}
	return &Admins{
		directory: strings.TrimRight(directory, "/"), http: hc, clock: clock,
		calls: core.NewLimiter(directoryCalls, time.Second, clock), known: map[[32]byte]known{},
	}
}

// Verify implements core.Admins. It answers a bearer that it verified in
// the last 30 seconds from memory.
func (a *Admins) Verify(ctx context.Context, bearer string) (core.Principal, error) {
	claims, ok := claimsOf(bearer)
	if !ok {
		return core.Principal{}, core.ErrUnauthorized
	}
	key := sha256.Sum256([]byte(bearer))
	if p, ok := a.remembered(key); ok {
		return p, nil
	}
	if err := a.ask(ctx, bearer, nil); err != nil {
		return core.Principal{}, err
	}

	p := core.Principal{
		Tenant: str(claims["tenant_id"]), TenantSlug: str(claims["tenant"]), Username: str(claims["sub"]),
		Caps: strs(claims["caps"]),
	}
	p.IsAdmin, _ = claims["is_admin"].(bool)
	switch {
	case p.Tenant == "" || p.TenantSlug == "" || p.Username == "":
		return core.Principal{}, core.ErrUnauthorized
	case p.TenantSlug == clusterTenant || str(claims["kind"]) == "application":
		return core.Principal{}, core.ErrNotAdmin
	case !p.IsAdmin || !slices.Contains(p.Caps, "manage"):
		return core.Principal{}, core.ErrNotAdmin
	}
	// Placeholder, the per-tenant gate (not built; statefs
	// docs/user-console-plugins.md, "Later: a per-tenant gate"). Today every
	// tenant may use the gateway. Later the operator turns the plugin on
	// for a tenant with a tenant tag (e.g. plugin:slack) in the directory.
	// The check goes here: read the tenant's tags from the answer of the
	// call above (a.ask), and refuse an untagged tenant with an error that
	// the HTTP adapter answers as 403 {"error":"plugin_not_enabled"}. home
	// already has words for that code.
	a.remember(key, p, claims["exp"])
	return p, nil
}

// remembered answers who a bearer is, when it was verified within
// verifyTTL and has not expired.
func (a *Admins) remembered(key [32]byte) (core.Principal, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	k, ok := a.known[key]
	if !ok || !a.clock.Now().Before(k.until) {
		return core.Principal{}, false
	}
	return k.who, true
}

// remember keeps who a bearer is for verifyTTL, never past exp (the
// token's own expiry, in Unix seconds, when the claims hold one).
func (a *Admins) remember(key [32]byte, p core.Principal, exp any) {
	now := a.clock.Now()
	until := now.Add(verifyTTL)
	if e, ok := exp.(float64); ok && time.Unix(int64(e), 0).Before(until) {
		until = time.Unix(int64(e), 0)
	}
	if !now.Before(until) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.known) >= maxCached {
		for k, v := range a.known {
			if !now.Before(v.until) {
				delete(a.known, k)
			}
		}
		if len(a.known) >= maxCached {
			clear(a.known)
		}
	}
	a.known[key] = known{who: p, until: until}
}

// Members implements core.Admins: the same route as Verify, whose answer
// to an admin seat with manage is the full rows of the token's own tenant
// ({"members": [{username, kind, is_admin, retired_at, …}]}). A retired
// seat is left out.
func (a *Admins) Members(ctx context.Context, bearer string) ([]core.Member, error) {
	if _, ok := claimsOf(bearer); !ok {
		return nil, core.ErrUnauthorized
	}
	var out struct {
		Members []struct {
			Username  string  `json:"username"`
			Kind      string  `json:"kind"`
			IsAdmin   bool    `json:"is_admin"`
			RetiredAt *string `json:"retired_at"`
		} `json:"members"`
	}
	if err := a.ask(ctx, bearer, &out); err != nil {
		return nil, err
	}
	members := make([]core.Member, 0, len(out.Members))
	for _, m := range out.Members {
		if m.RetiredAt != nil || m.Username == "" {
			continue
		}
		members = append(members, core.Member{Username: m.Username, Kind: m.Kind, IsAdmin: m.IsAdmin})
	}
	return members, nil
}

// ask calls the members route with the bearer and decodes the answer into
// out (nil: the answer is read and dropped). It maps 401 to
// ErrUnauthorized and 403 to ErrNotAdmin.
func (a *Admins) ask(ctx context.Context, bearer string, out any) error {
	if ok, wait := a.calls.Allow(""); !ok {
		return &core.RateLimitError{After: wait}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.directory+adminsProbe, nil)
	if err != nil {
		return fmt.Errorf("ask the directory: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("ask the directory: %w", scrubBearer(err, bearer))
	}
	defer resp.Body.Close()
	body := io.LimitReader(resp.Body, 4<<20)

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return core.ErrUnauthorized
	case http.StatusForbidden:
		return core.ErrNotAdmin
	default:
		return fmt.Errorf("the directory answered HTTP %d", resp.StatusCode)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, body)
		return nil
	}
	if err := json.NewDecoder(body).Decode(out); err != nil {
		return fmt.Errorf("read the directory's members: %w", err)
	}
	return nil
}

// claimsOf reads the payload of a JWT of the directory's kind. It answers
// false for anything else: a bearer that is not exactly three base64url
// parts (a colon, padding, a fourth part or a standard-base64 character
// is refused), a header whose alg is not HS256 or whose typ is set and not
// JWT, a signature that is not 32 bytes, or claims that are not a JSON
// object.
func claimsOf(bearer string) (map[string]any, bool) {
	if bearer == "" || len(bearer) > maxBearer || strings.ContainsAny(bearer, ": \t\r\n") {
		return nil, false
	}
	parts := strings.Split(bearer, ".")
	if len(parts) != 3 {
		return nil, false
	}
	raw := make([][]byte, 3)
	for i, part := range parts {
		b, err := base64.RawURLEncoding.Strict().DecodeString(part)
		if err != nil || len(b) == 0 {
			return nil, false
		}
		raw[i] = b
	}
	var header struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}
	if json.Unmarshal(raw[0], &header) != nil || header.Alg != jwtAlg || (header.Typ != "" && !strings.EqualFold(header.Typ, jwtTyp)) {
		return nil, false
	}
	if len(raw[2]) != jwtSigLen {
		return nil, false
	}
	var claims map[string]any
	if json.Unmarshal(raw[1], &claims) != nil || claims == nil {
		return nil, false
	}
	return claims, true
}

func strs(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// scrubBearer removes the token from an error text, in case a transport
// error quotes the request.
func scrubBearer(err error, bearer string) error {
	if !strings.Contains(err.Error(), bearer) {
		return err
	}
	return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), bearer, "[token]"))
}
