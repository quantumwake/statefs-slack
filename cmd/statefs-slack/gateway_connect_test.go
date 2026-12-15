package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/adapter/gatewayhttp"
	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

// dirFake is a statefs directory that is faithful, for the routes Connect
// and home use, to cluster/pkg/api/identity.go:
//
//   - GET /api/v1/tenant/members: an admin seat with manage gets the full
//     rows of its own tenant ({members: [{username, kind, tenant, is_admin}]}).
//   - POST /api/v1/tenant/members {username, kind, create_only}: in a
//     self-service tenant the name becomes <slug>.<name> and create_only is
//     forced (identity.go:1288-1312); an existing name with create_only is
//     409 identity_exists; without it, an operator tenant seats the
//     existing identity (ensureIdentity). It answers {member, username,
//     prefixed}.
//   - POST /api/v1/tenant/enroll-tokens {username, caps}: the member must
//     hold a live seat in the caller's tenant, and an identity seated in
//     another tenant is refused (credentialStopsAtTheTenantEdge).
//   - POST /auth/enroll: burns the token and answers {authenticator:
//     {username}}.
type dirFake struct {
	srv *httptest.Server

	mu         sync.Mutex
	selfServe  map[string]bool                // tenant slug → self-service
	seats      map[string]map[string]seatFake // username → tenant slug → seat
	tokens     map[string]map[string]any      // bearer → claims
	enrollToks map[string]string              // en_ token → username ("" once used)
	keys       map[string]int                 // username → keys enrolled
	auths      map[string][]authFake          // username → the public keys it holds, as the list shows them
	n          int
}

// authFake is one public key of a member. The list shows its fingerprint
// (the first 8 hex of SHA-256 over the raw key) and never the key.
type authFake struct{ ID, Fingerprint string }

type seatFake struct {
	Kind    string
	IsAdmin bool
}

func newDirFake(t *testing.T) *dirFake {
	t.Helper()
	d := &dirFake{selfServe: map[string]bool{}, seats: map[string]map[string]seatFake{}, tokens: map[string]map[string]any{},
		enrollToks: map[string]string{}, keys: map[string]int{}, auths: map[string][]authFake{}}
	d.srv = httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(d.srv.Close)
	return d
}

// tenant makes a tenant with an admin and answers the admin's acting token.
func (d *dirFake) tenant(slug string, selfService bool) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.selfServe[slug] = selfService
	admin := slug + "-admin"
	d.seatLocked(admin, slug, seatFake{Kind: "person", IsAdmin: true})
	claims := map[string]any{"sub": admin, "tenant": slug, "tenant_id": "id-" + slug, "is_admin": true, "caps": []any{"read", "write", "manage"}, "kind": "person"}
	b, _ := json.Marshal(claims)
	// The directory's JWT: header {"alg":"HS256","typ":"JWT"}, a 32-byte
	// signature (junk: only this fake decides which tokens are good).
	tok := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString([]byte(slug + strings.Repeat("s", 32))[:32])
	d.tokens[tok] = claims
	return tok
}

// admin seats a second admin of a tenant and answers its acting token.
func (d *dirFake) admin(slug, name string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.seatLocked(name, slug, seatFake{Kind: "person", IsAdmin: true})
	claims := map[string]any{"sub": name, "tenant": slug, "tenant_id": "id-" + slug, "is_admin": true, "caps": []any{"read", "write", "manage"}, "kind": "person"}
	b, _ := json.Marshal(claims)
	// The shape of the directory's own tokens (HS256, a 32-byte signature):
	// the gateway refuses any other shape (security review B1).
	tok := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString([]byte(name + strings.Repeat("s", 32))[:32])
	d.tokens[tok] = claims
	return tok
}

func (d *dirFake) seat(username, tenant string, s seatFake) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.seatLocked(username, tenant, s)
}

func (d *dirFake) seatLocked(username, tenant string, s seatFake) {
	if d.seats[username] == nil {
		d.seats[username] = map[string]seatFake{}
	}
	d.seats[username][tenant] = s
}

func (d *dirFake) keysOf(username string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.keys[username]
}

func writeCode(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": msg})
}

func (d *dirFake) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	str := func(k string) string { s, _ := body[k].(string); return s }

	if r.Method == http.MethodPost && r.URL.Path == "/auth/enroll" {
		user := d.enrollToks[str("token")]
		if user == "" {
			writeCode(w, http.StatusUnauthorized, "", "invalid, expired, or used enrollment token")
			return
		}
		d.enrollToks[str("token")] = ""
		d.keys[user]++
		raw, _ := base64.StdEncoding.DecodeString(str("public_key"))
		sum := sha256.Sum256(raw)
		d.auths[user] = append(d.auths[user], authFake{ID: fmt.Sprintf("auth-%d", d.keys[user]), Fingerprint: hex.EncodeToString(sum[:4])})
		_ = json.NewEncoder(w).Encode(map[string]any{"authenticator": map[string]any{"username": user, "kind": "public_key"}})
		return
	}

	claims, ok := d.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	tenant, _ := claims["tenant"].(string)
	if claims["is_admin"] != true {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tenant/members":
		members := []map[string]any{}
		for user, seats := range d.seats {
			if s, ok := seats[tenant]; ok {
				members = append(members, map[string]any{"username": user, "kind": s.Kind, "tenant": tenant, "tenant_id": "id-" + tenant, "is_admin": s.IsAdmin})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"members": members})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tenant/members":
		user, createOnly := str("username"), body["create_only"] == true
		restricted := d.selfServe[tenant]
		if restricted {
			user, createOnly = tenant+"."+user, true
		}
		if _, exists := d.seats[user]; exists && createOnly {
			writeCode(w, http.StatusConflict, "identity_exists", "identity already exists")
			return
		}
		d.seatLocked(user, tenant, seatFake{Kind: str("kind")})
		_ = json.NewEncoder(w).Encode(map[string]any{"member": map[string]any{"username": user, "kind": str("kind")}, "username": user, "prefixed": restricted})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tenant/authenticators":
		list := []map[string]any{}
		for _, a := range d.auths[r.URL.Query().Get("username")] {
			list = append(list, map[string]any{"id": a.ID, "kind": "public_key", "fingerprint": a.Fingerprint})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"authenticators": list})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/tenant/authenticators/"):
		user, id := r.URL.Query().Get("username"), strings.TrimPrefix(r.URL.Path, "/api/v1/tenant/authenticators/")
		kept := d.auths[user][:0:0]
		for _, a := range d.auths[user] {
			if a.ID != id {
				kept = append(kept, a)
			}
		}
		if len(kept) == len(d.auths[user]) {
			writeCode(w, http.StatusNotFound, "", "unknown authenticator")
			return
		}
		d.auths[user] = kept
		d.keys[user]--
		_ = json.NewEncoder(w).Encode(map[string]any{"revoked": id})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tenant/enroll-tokens":
		user := str("username")
		seats := d.seats[user]
		if _, ok := seats[tenant]; !ok {
			writeCode(w, http.StatusNotFound, "", "no such member")
			return
		}
		if len(seats) > 1 {
			writeCode(w, http.StatusForbidden, "", "this identity holds a seat in another tenant; its credentials are its own, or the operator's, to change")
			return
		}
		d.n++
		tok := fmt.Sprintf("en_%d", d.n)
		d.enrollToks[tok] = user
		_ = json.NewEncoder(w).Encode(map[string]any{"token": tok, "enroll_url": d.srv.URL + "/enroll#" + tok})
	default:
		http.NotFound(w, r)
	}
}

// call sends a JSON request and answers the status and the decoded body.
func call(t *testing.T, method, url, bearer string, body any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// testAPI is the gateway API as gatewayAPI composes it, on the directory
// fake, a fake Slack check and in-memory Orgs.
type testAPI struct {
	srv    *httptest.Server
	orgs   *core.FakeOrgs
	sealer *core.FakeSealer
}

func newTestAPI(t *testing.T, directory string) *testAPI {
	t.Helper()
	a := &testAPI{orgs: core.NewFakeOrgs(), sealer: core.NewFakeSealer("k1")}
	check := &core.FakeSlackCheck{Bot: "xoxb-1", App: "xapp-1", Team: core.TeamInfo{TeamID: "T1", TeamName: "Acme", BotUserID: "U0BOT"}}
	h := gatewayHandler(gatewayhttp.Config{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, directory, check, a.orgs, a.sealer, core.SystemClock{}, nil)
	a.srv = httptest.NewServer(h)
	t.Cleanup(a.srv.Close)
	return a
}

// identityOf opens the stored identity file of a tenant.
func (a *testAPI) identityOf(t *testing.T, tenantID string) identityfile.File {
	t.Helper()
	org, err := a.orgs.Get(bg, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := a.sealer.Open(org.Tenant, core.FieldIdentity, org.SealedIdentity)
	var f identityfile.File
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// homeConnect is what home does on Connect: add the member (create_only,
// as the plugin description says), mint its enrollment URL, and send the
// tokens, the URL and the username addMember answered.
func homeConnect(t *testing.T, d *dirFake, a *testAPI, admin, slug string) (int, map[string]any, string) {
	t.Helper()
	code, added := call(t, "POST", d.srv.URL+"/api/v1/tenant/members", admin, map[string]any{"username": "slack-gateway-" + slug, "kind": "service", "create_only": true})
	if code != 200 {
		t.Fatalf("addMember: %d %v", code, added)
	}
	user, _ := added["username"].(string)
	code, minted := call(t, "POST", d.srv.URL+"/api/v1/tenant/enroll-tokens", admin, map[string]any{"username": user, "caps": []string{"read", "write"}})
	if code != 200 {
		t.Fatalf("enrollToken: %d %v", code, minted)
	}
	code, out := call(t, "POST", a.srv.URL+"/v1/slack/connect", admin, map[string]any{
		"bot_token": "xoxb-1", "app_token": "xapp-1", "enroll_url": minted["enroll_url"], "username": user,
	})
	return code, out, user
}

// A self-service organization (made by an account, as statefs.io makes
// every organization) connects: the directory names the member
// <slug>.slack-gateway-<slug>, the gateway takes that name, and the
// identity file signs with it.
func TestConnectInASelfServiceTenant(t *testing.T) {
	d := newDirFake(t)
	admin := d.tenant("initech", true)
	a := newTestAPI(t, d.srv.URL)
	code, out, user := homeConnect(t, d, a, admin, "initech")
	if user != "initech.slack-gateway-initech" {
		t.Fatalf("the directory named the member %q", user)
	}
	if code != 200 || out["connected"] != true {
		t.Fatalf("connect in a self-service tenant: %d %v", code, out)
	}
	if f := a.identityOf(t, "id-initech"); f.Username != user {
		t.Fatalf("the identity file signs as %q, want %q", f.Username, user)
	}
	if d.keysOf(user) != 1 {
		t.Fatalf("keys of %s: %d", user, d.keysOf(user))
	}
}

// An operator-made organization keeps the plain name.
func TestConnectInAnOperatorTenant(t *testing.T) {
	d := newDirFake(t)
	admin := d.tenant("acme", false)
	a := newTestAPI(t, d.srv.URL)
	code, out, user := homeConnect(t, d, a, admin, "acme")
	if code != 200 || user != "slack-gateway-acme" || a.identityOf(t, "id-acme").Username != user {
		t.Fatalf("connect in an operator tenant: %d %v (member %q)", code, out, user)
	}
}

// An enrollment URL whose host is not the directory's is refused before
// any request: it can neither probe an internal host nor get "connected"
// with a key no real directory saw.
func TestConnectRefusesAnEnrollmentURLOfAnotherHost(t *testing.T) {
	var hit atomic.Int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Add(1)
		_, _ = w.Write([]byte(`{"authenticator":{"username":"slack-gateway-acme"}}`))
	}))
	defer evil.Close()
	d := newDirFake(t)
	admin := d.tenant("acme", false)
	d.seat("slack-gateway-acme", "acme", seatFake{Kind: "service"})
	a := newTestAPI(t, d.srv.URL)
	code, out := call(t, "POST", a.srv.URL+"/v1/slack/connect", admin, map[string]any{
		"bot_token": "xoxb-1", "app_token": "xapp-1", "enroll_url": evil.URL + "/enroll#en_1", "username": "slack-gateway-acme",
	})
	if hit.Load() != 0 {
		t.Fatalf("the gateway called the URL's host (%d requests)", hit.Load())
	}
	if msg, _ := out["error"].(string); code != 400 || !strings.Contains(msg, "directory") {
		t.Fatalf("connect with another host's URL: %d %v", code, out)
	}
	if _, err := a.orgs.Get(bg, "id-acme"); err == nil {
		t.Fatal("an organization was stored")
	}
}

// mint mints an enrollment URL for a member, as an admin.
func mint(t *testing.T, d *dirFake, admin, user string) (int, string) {
	t.Helper()
	code, out := call(t, "POST", d.srv.URL+"/api/v1/tenant/enroll-tokens", admin, map[string]any{"username": user, "caps": []string{"read", "write"}})
	u, _ := out["enroll_url"].(string)
	return code, u
}

// A name that another identity already holds (it is seated in another
// tenant) is never seated as the plugin's member: home's create_only gets
// identity_exists; without it the directory seats the stranger but never
// mints its enrollment URL here, so the gateway never sees one.
func TestAForeignIdentityIsNeverThePluginsMember(t *testing.T) {
	d := newDirFake(t)
	admin := d.tenant("acme", false)
	d.tenant("evilcorp", false)
	d.seat("slack-gateway-acme", "evilcorp", seatFake{Kind: "service"})
	code, out := call(t, "POST", d.srv.URL+"/api/v1/tenant/members", admin, map[string]any{"username": "slack-gateway-acme", "kind": "service", "create_only": true})
	if code != 409 || out["code"] != "identity_exists" {
		t.Fatalf("addMember with create_only of a taken name: %d %v", code, out)
	}
	code, _ = call(t, "POST", d.srv.URL+"/api/v1/tenant/members", admin, map[string]any{"username": "slack-gateway-acme", "kind": "service"})
	if code != 200 {
		t.Fatalf("addMember without create_only: %d", code)
	}
	if code, _ := mint(t, d, admin, "slack-gateway-acme"); code != 403 {
		t.Fatalf("minting for an identity seated in another tenant: %d, want 403", code)
	}
}

// The gateway checks the plugin's member: a service of this organization
// with one of the plugin's names. A missing member spends no URL; a URL
// minted for another member is refused, and nothing is stored.
func TestConnectChecksThePluginsMember(t *testing.T) {
	connect := func(a *testAPI, admin, url, user string) (int, map[string]any) {
		return call(t, "POST", a.srv.URL+"/v1/slack/connect", admin, map[string]any{"bot_token": "xoxb-1", "app_token": "xapp-1", "enroll_url": url, "username": user})
	}
	t.Run("no member", func(t *testing.T) {
		d := newDirFake(t)
		admin := d.tenant("acme", false)
		d.seat("sam", "acme", seatFake{Kind: "person"})
		a := newTestAPI(t, d.srv.URL)
		_, url := mint(t, d, admin, "sam")
		code, out := connect(a, admin, url, "")
		if msg, _ := out["error"].(string); code != 400 || out["code"] != "bridge_member" || !strings.Contains(msg, "slack-gateway-acme") {
			t.Fatalf("connect with no plugin member: %d %v", code, out)
		}
		if d.keysOf("sam") != 0 {
			t.Fatal("the URL was spent before the member was checked")
		}
	})
	t.Run("a member of the plugin's name that is a person", func(t *testing.T) {
		d := newDirFake(t)
		admin := d.tenant("acme", false)
		d.seat("slack-gateway-acme", "acme", seatFake{Kind: "person"})
		a := newTestAPI(t, d.srv.URL)
		_, url := mint(t, d, admin, "slack-gateway-acme")
		if code, out := connect(a, admin, url, "slack-gateway-acme"); code != 400 || out["code"] != "bridge_member" {
			t.Fatalf("connect with a person as the member: %d %v", code, out)
		}
	})
	t.Run("a URL minted for another member", func(t *testing.T) {
		d := newDirFake(t)
		admin := d.tenant("acme", false)
		d.seat("slack-gateway-acme", "acme", seatFake{Kind: "service"})
		d.seat("other-bot", "acme", seatFake{Kind: "service"})
		a := newTestAPI(t, d.srv.URL)
		_, url := mint(t, d, admin, "other-bot")
		code, out := connect(a, admin, url, "")
		if msg, _ := out["error"].(string); code != 400 || out["code"] != "bridge_member" || !strings.Contains(msg, `"other-bot"`) || !strings.Contains(msg, "revoke") {
			t.Fatalf("connect with another member's URL: %d %v", code, out)
		}
		if _, err := a.orgs.Get(bg, "id-acme"); err == nil {
			t.Fatal("an organization was stored")
		}
	})
	t.Run("a username that is not the plugin's", func(t *testing.T) {
		d := newDirFake(t)
		admin := d.tenant("acme", false)
		a := newTestAPI(t, d.srv.URL)
		if code, out := connect(a, admin, d.srv.URL+"/enroll#en_1", "globex.slack-gateway-globex"); code != 400 || out["code"] != "bad_request" {
			t.Fatalf("connect with another organization's name: %d %v", code, out)
		}
	})
	t.Run("the self-service name in an operator tenant is the plugin's too", func(t *testing.T) {
		d := newDirFake(t)
		admin := d.tenant("acme", false)
		d.seat("acme.slack-gateway-acme", "acme", seatFake{Kind: "service"})
		a := newTestAPI(t, d.srv.URL)
		_, url := mint(t, d, admin, "acme.slack-gateway-acme")
		if code, out := connect(a, admin, url, ""); code != 200 || a.identityOf(t, "id-acme").Username != "acme.slack-gateway-acme" {
			t.Fatalf("connect: %d %v", code, out)
		}
	})
}

// Reconnect, on a directory that is faithful to the routes it uses: a
// second admin mints a new enrollment of the member, the gateway enrolls a
// new key, replaces the identity, and revokes the old key through the
// authenticators API (list by fingerprint, delete by id).
func TestReconnectInASelfServiceTenant(t *testing.T) {
	d := newDirFake(t)
	first := d.tenant("initech", true)
	second := d.admin("initech", "initech-second")
	a := newTestAPI(t, d.srv.URL)
	if code, out, _ := homeConnect(t, d, a, first, "initech"); code != 200 {
		t.Fatalf("connect: %d %v", code, out)
	}
	user := "initech.slack-gateway-initech"
	old := a.identityOf(t, "id-initech")
	if d.keysOf(user) != 1 {
		t.Fatalf("keys of %s: %d", user, d.keysOf(user))
	}

	// Home mints a new enrollment URL for the member as the second admin.
	code, minted := call(t, "POST", d.srv.URL+"/api/v1/tenant/enroll-tokens", second, map[string]any{"username": user, "caps": []string{"read", "write"}})
	if code != 200 {
		t.Fatalf("enrollToken: %d %v", code, minted)
	}
	code, out := call(t, "POST", a.srv.URL+"/v1/slack/reconnect", second, map[string]any{"enroll_url": minted["enroll_url"], "username": user})
	if code != 200 || out["connected"] != true || out["old_key_revoked"] != true {
		t.Fatalf("reconnect: %d %v", code, out)
	}
	now := a.identityOf(t, "id-initech")
	if now.Username != user || now.PublicKey == old.PublicKey || now.PrivateKey == old.PrivateKey {
		t.Fatalf("the identity was not replaced by a new key: %+v", now)
	}
	if d.keysOf(user) != 1 {
		t.Fatalf("keys of %s after reconnect: %d, want only the new one", user, d.keysOf(user))
	}
	org, _ := a.orgs.Get(bg, "id-initech")
	if org.CreatedBy != "initech-second" || org.State != core.OrgConnected {
		t.Fatalf("the record: %+v", org)
	}
	bot, _ := a.sealer.Open(org.Tenant, core.FieldBotToken, org.SealedBotToken)
	if string(bot) != "xoxb-1" {
		t.Fatalf("the bot token changed: %q", bot)
	}

	// A spent URL, and an admin of no connection, are refused.
	if code, out := call(t, "POST", a.srv.URL+"/v1/slack/reconnect", second, map[string]any{"enroll_url": minted["enroll_url"]}); code != 400 || out["code"] != "enroll_failed" {
		t.Fatalf("a spent URL: %d %v", code, out)
	}
	other := d.tenant("globex", false)
	if code, out := call(t, "POST", a.srv.URL+"/v1/slack/reconnect", other, map[string]any{"enroll_url": minted["enroll_url"]}); code != 409 || out["code"] != "not_connected" {
		t.Fatalf("another organization: %d %v", code, out)
	}
}
