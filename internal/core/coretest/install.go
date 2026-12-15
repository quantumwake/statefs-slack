package coretest

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// InstallsEnv is an Installs.
type InstallsEnv struct{ I core.Installs }

// Installs runs the contract of core.Installs.
func Installs(t *testing.T, newEnv func(t *testing.T) InstallsEnv) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	pending := func(hash string, expires time.Time) core.PendingInstall {
		return core.PendingInstall{
			StateHash: hash, Tenant: "t1", TenantSlug: "acme", SealedEnrollURL: []byte("sealed-url-" + hash),
			Username: "slack-gateway-acme", Admin: "dana", ExpiresAt: expires, Stage: core.StageAllow,
		}
	}
	t.Run("take answers the install once", func(t *testing.T) {
		e := newEnv(t)
		if err := e.I.Save(ctx(t), pending("h1", now.Add(10*time.Minute))); err != nil {
			t.Fatal(err)
		}
		got, err := e.I.Take(ctx(t), core.StageAllow, "h1")
		if err != nil {
			t.Fatal(err)
		}
		if got.Tenant != "t1" || got.TenantSlug != "acme" || got.Username != "slack-gateway-acme" || got.Admin != "dana" ||
			string(got.SealedEnrollURL) != "sealed-url-h1" || !got.ExpiresAt.Equal(now.Add(10*time.Minute)) {
			t.Fatalf("Take = %+v", got)
		}
		if _, err := e.I.Take(ctx(t), core.StageAllow, "h1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("the second Take = %v, want ErrNotFound: an install works once", err)
		}
	})
	t.Run("a finish keeps its stage and its sealed code", func(t *testing.T) {
		e := newEnv(t)
		f := pending("f1", now.Add(5*time.Minute))
		f.Stage, f.SealedCode = core.StageFinish, []byte("sealed-code")
		if err := e.I.Save(ctx(t), f); err != nil {
			t.Fatal(err)
		}
		if _, err := e.I.Take(ctx(t), core.StageAllow, "f1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Take of a finish as a state = %v, want ErrNotFound", err)
		}
		got, err := e.I.Take(ctx(t), core.StageFinish, "f1")
		if err != nil {
			t.Fatalf("the finish is gone after a Take of the other stage: %v", err)
		}
		if got.Stage != core.StageFinish || string(got.SealedCode) != "sealed-code" || got.Admin != "dana" || got.Tenant != "t1" {
			t.Fatalf("Take = %+v", got)
		}
		if _, err := e.I.Take(ctx(t), core.StageFinish, "f1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("the second Take of a finish = %v, want ErrNotFound", err)
		}
		// an install of the allow stage holds no code, and is not a finish
		if err := e.I.Save(ctx(t), pending("a1", now.Add(time.Minute))); err != nil {
			t.Fatal(err)
		}
		if _, err := e.I.Take(ctx(t), core.StageFinish, "a1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Take of a state as a finish = %v, want ErrNotFound", err)
		}
		if got, err := e.I.Take(ctx(t), core.StageAllow, "a1"); err != nil || got.Stage != core.StageAllow || len(got.SealedCode) != 0 {
			t.Fatalf("Take = %+v, %v", got, err)
		}
	})
	t.Run("an unknown hash is not found", func(t *testing.T) {
		e := newEnv(t)
		if _, err := e.I.Take(ctx(t), core.StageAllow, "nope"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Take = %v, want ErrNotFound", err)
		}
	})
	t.Run("an expired install is answered and gone", func(t *testing.T) {
		e := newEnv(t)
		if err := e.I.Save(ctx(t), pending("old", now.Add(-time.Minute))); err != nil {
			t.Fatal(err)
		}
		got, err := e.I.Take(ctx(t), core.StageAllow, "old")
		if err != nil || !got.ExpiresAt.Equal(now.Add(-time.Minute)) {
			t.Fatalf("Take = %+v, %v; the caller checks the expiry", got, err)
		}
		if _, err := e.I.Take(ctx(t), core.StageAllow, "old"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("an expired install stayed: %v", err)
		}
	})
	t.Run("prune deletes the expired installs only", func(t *testing.T) {
		e := newEnv(t)
		for _, p := range []core.PendingInstall{pending("a", now.Add(-time.Hour)), pending("b", now.Add(-time.Second)), pending("c", now.Add(time.Minute))} {
			if err := e.I.Save(ctx(t), p); err != nil {
				t.Fatal(err)
			}
		}
		n, err := e.I.Prune(ctx(t), now)
		if err != nil || n != 2 {
			t.Fatalf("Prune = %d, %v; want 2", n, err)
		}
		if _, err := e.I.Take(ctx(t), core.StageAllow, "c"); err != nil {
			t.Fatalf("the live install was pruned: %v", err)
		}
	})
}

// InboxEnv is an Inbox.
type InboxEnv struct {
	I core.Inbox
	// Seed, when set, makes the tenants exist in the store (a store whose
	// rows belong to an organization needs that).
	Seed func(t *testing.T, tenants ...string)
}

// Inbox runs the contract of core.Inbox. The tenants it uses must exist
// in the store behind newEnv (the Postgres inbox keeps each row of an
// organization); newEnv makes them.
func Inbox(t *testing.T, newEnv func(t *testing.T) InboxEnv) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	ev := func(id, tenant string, at time.Time) core.InboxEvent {
		return core.InboxEvent{EventID: id, Tenant: tenant, Team: "T-" + tenant, Payload: []byte(`{"event_id":"` + id + `"}`), ReceivedAt: at}
	}
	newEnv = seeded(newEnv)
	t.Run("add, next and done keep the order", func(t *testing.T) {
		e := newEnv(t)
		for _, id := range []string{"Ev1", "Ev2", "Ev3"} {
			added, err := e.I.Add(ctx(t), ev(id, "t1", now))
			if err != nil || !added {
				t.Fatalf("Add %s = %v, %v", id, added, err)
			}
		}
		rows, err := e.I.Next(ctx(t), "t1", 10)
		if err != nil || len(rows) != 3 {
			t.Fatalf("Next = %d rows, %v", len(rows), err)
		}
		var ids []string
		for _, r := range rows {
			ids = append(ids, r.EventID)
		}
		if !slices.Equal(ids, []string{"Ev1", "Ev2", "Ev3"}) {
			t.Fatalf("the rows came as %v, want the order they were added in", ids)
		}
		if rows[0].Team != "T-t1" || rows[0].Tenant != "t1" || string(rows[0].Payload) != `{"event_id":"Ev1"}` || !rows[0].ReceivedAt.Equal(now) || rows[0].ID == 0 {
			t.Fatalf("a row = %+v", rows[0])
		}
		if two, _ := e.I.Next(ctx(t), "t1", 2); len(two) != 2 {
			t.Fatalf("Next with limit 2 answered %d rows", len(two))
		}
		if err := e.I.Done(ctx(t), rows[0].ID); err != nil {
			t.Fatal(err)
		}
		if err := e.I.Done(ctx(t), rows[0].ID); err != nil {
			t.Fatalf("Done of a row that is gone = %v, want nil", err)
		}
		left, _ := e.I.Next(ctx(t), "t1", 10)
		if len(left) != 2 || left[0].EventID != "Ev2" {
			t.Fatalf("after Done: %+v", left)
		}
	})
	t.Run("an event id is stored once", func(t *testing.T) {
		e := newEnv(t)
		if added, err := e.I.Add(ctx(t), ev("Ev1", "t1", now)); err != nil || !added {
			t.Fatalf("Add = %v, %v", added, err)
		}
		if added, err := e.I.Add(ctx(t), ev("Ev1", "t1", now)); err != nil || added {
			t.Fatalf("a repeat of Ev1 = %v, %v; want added false and no error", added, err)
		}
		if rows, _ := e.I.Next(ctx(t), "t1", 10); len(rows) != 1 {
			t.Fatalf("the inbox holds %d rows after a repeat", len(rows))
		}
	})
	t.Run("a tenant reads its own rows", func(t *testing.T) {
		e := newEnv(t)
		_, _ = e.I.Add(ctx(t), ev("Ev1", "t1", now))
		_, _ = e.I.Add(ctx(t), ev("Ev2", "t2", now))
		a, _ := e.I.Next(ctx(t), "t1", 10)
		b, _ := e.I.Next(ctx(t), "t2", 10)
		none, _ := e.I.Next(ctx(t), "t3", 10)
		if len(a) != 1 || a[0].EventID != "Ev1" || len(b) != 1 || b[0].EventID != "Ev2" || len(none) != 0 {
			t.Fatalf("t1 %+v, t2 %+v, t3 %+v", a, b, none)
		}
	})
	t.Run("drop deletes the rows received before the cutoff", func(t *testing.T) {
		e := newEnv(t)
		_, _ = e.I.Add(ctx(t), ev("old", "t1", now.Add(-25*time.Hour)))
		_, _ = e.I.Add(ctx(t), ev("new", "t1", now))
		n, err := e.I.Drop(ctx(t), now.Add(-24*time.Hour))
		if err != nil || n != 1 {
			t.Fatalf("Drop = %d, %v; want 1", n, err)
		}
		rows, _ := e.I.Next(ctx(t), "t1", 10)
		if len(rows) != 1 || rows[0].EventID != "new" {
			t.Fatalf("after Drop: %+v", rows)
		}
	})
	t.Run("clear deletes the rows of one tenant", func(t *testing.T) {
		e := newEnv(t)
		_, _ = e.I.Add(ctx(t), ev("A1", "t1", now))
		_, _ = e.I.Add(ctx(t), ev("A2", "t1", now))
		_, _ = e.I.Add(ctx(t), ev("B1", "t2", now))
		n, err := e.I.Clear(ctx(t), "t1")
		if err != nil || n != 2 {
			t.Fatalf("Clear = %d, %v; want 2", n, err)
		}
		a, _ := e.I.Next(ctx(t), "t1", 10)
		b, _ := e.I.Next(ctx(t), "t2", 10)
		if len(a) != 0 || len(b) != 1 {
			t.Fatalf("after Clear: t1 %+v, t2 %+v", a, b)
		}
		if n, err := e.I.Clear(ctx(t), "t3"); err != nil || n != 0 {
			t.Fatalf("Clear of a tenant with no rows = %d, %v", n, err)
		}
	})
	t.Run("wait wakes for an added row, and returns at its timeout", func(t *testing.T) {
		e := newEnv(t)
		start := time.Now()
		if err := e.I.Wait(ctx(t), "t1", 100*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("Wait took %s with d = 100ms", time.Since(start))
		}
		done := make(chan error, 1)
		go func() { done <- e.I.Wait(ctx(t), "t1", 10*time.Second) }()
		time.Sleep(300 * time.Millisecond) // the waiter is parked (and, in Postgres, LISTENs)
		if _, err := e.I.Add(ctx(t), ev("Ev1", "t1", now)); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Wait did not wake for an added row")
		}
	})
	t.Run("wait ends with the context", func(t *testing.T) {
		e := newEnv(t)
		c, cancel := contextWithCancel(t)
		cancel()
		if err := e.I.Wait(c, "t1", time.Minute); !errors.Is(err, c.Err()) {
			t.Fatalf("Wait = %v, want the context's error", err)
		}
	})
}

// SlackOAuthEnv is a SlackOAuth with a secret that signs, and a code that
// Exchange accepts once, for the grant Want.
type SlackOAuthEnv struct {
	O core.SlackOAuth
	// Sign makes a signature with the right secret.
	Sign func(body []byte, timestamp string) string
	// Code is accepted by Exchange (once), and answers Want; BadCode is
	// refused.
	Code, BadCode string
	Want          core.OAuthGrant
	// Revoked, when set, tells if Slack no longer takes a token.
	Revoked func(token string) bool
}

// SlackOAuth runs the contract of core.SlackOAuth.
func SlackOAuth(t *testing.T, newEnv func(t *testing.T) SlackOAuthEnv) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return itoa(now.Add(d).Unix()) }
	body := []byte(`{"type":"event_callback","team_id":"T1","event_id":"Ev1","event":{"type":"message"}}`)
	t.Run("a good signature is accepted", func(t *testing.T) {
		e := newEnv(t)
		if err := e.O.VerifyEvent(body, ts(0), e.Sign(body, ts(0)), now); err != nil {
			t.Fatalf("VerifyEvent = %v", err)
		}
		if err := e.O.VerifyEvent(body, ts(-4*time.Minute), e.Sign(body, ts(-4*time.Minute)), now); err != nil {
			t.Fatalf("a 4 minute old request = %v, want accepted", err)
		}
	})
	t.Run("a bad signature, an old timestamp and a changed body are refused", func(t *testing.T) {
		e := newEnv(t)
		good := e.Sign(body, ts(0))
		changed := append([]byte(nil), body...)
		changed[len(changed)-3] = 'X'
		for name, c := range map[string]struct {
			body    []byte
			ts, sig string
		}{
			"no signature":        {body, ts(0), ""},
			"a wrong signature":   {body, ts(0), "v0=00"},
			"the body changed":    {changed, ts(0), good},
			"the timestamp old":   {body, ts(-6 * time.Minute), e.Sign(body, ts(-6*time.Minute))},
			"the timestamp new":   {body, ts(6 * time.Minute), e.Sign(body, ts(6*time.Minute))},
			"a timestamp swap":    {body, ts(time.Second), good},
			"no timestamp":        {body, "", e.Sign(body, "")},
			"a timestamp of text": {body, "yesterday", e.Sign(body, "yesterday")},
		} {
			if err := e.O.VerifyEvent(c.body, c.ts, c.sig, now); !errors.Is(err, core.ErrBadSignature) {
				t.Errorf("%s: VerifyEvent = %v, want ErrBadSignature", name, err)
			}
		}
	})
	t.Run("exchange answers the grant once", func(t *testing.T) {
		e := newEnv(t)
		got, err := e.O.Exchange(ctx(t), e.Code)
		if err != nil {
			t.Fatal(err)
		}
		if got.TeamID != e.Want.TeamID || got.TeamName != e.Want.TeamName || got.BotUserID != e.Want.BotUserID || got.BotToken != e.Want.BotToken {
			t.Fatalf("Exchange = %+v, want %+v", got, e.Want)
		}
		if _, err := e.O.Exchange(ctx(t), e.BadCode); !errors.Is(err, core.ErrOAuthRefused) {
			t.Fatalf("Exchange of a bad code = %v, want ErrOAuthRefused", err)
		}
	})
	t.Run("revoke gives a token back, and a token that is gone is no error", func(t *testing.T) {
		e := newEnv(t)
		got, err := e.O.Exchange(ctx(t), e.Code)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.O.Revoke(ctx(t), got.BotToken); err != nil {
			t.Fatalf("Revoke = %v", err)
		}
		if err := e.O.Revoke(ctx(t), got.BotToken); err != nil {
			t.Fatalf("a second Revoke = %v, want nil: the token is gone", err)
		}
		if e.Revoked != nil && !e.Revoked(got.BotToken) {
			t.Fatal("the token still works after Revoke")
		}
	})
	t.Run("the authorize address holds the state", func(t *testing.T) {
		e := newEnv(t)
		if u := e.O.AuthorizeURL("st4te"); !containsText(u, "state=st4te") {
			t.Fatalf("AuthorizeURL = %q", u)
		}
	})
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func containsText(s, sub string) bool { return strings.Contains(s, sub) }

// seeded makes newEnv seed the tenants that the inbox suite uses.
func seeded(newEnv func(t *testing.T) InboxEnv) func(t *testing.T) InboxEnv {
	return func(t *testing.T) InboxEnv {
		e := newEnv(t)
		if e.Seed != nil {
			e.Seed(t, "t1", "t2")
		}
		return e
	}
}
