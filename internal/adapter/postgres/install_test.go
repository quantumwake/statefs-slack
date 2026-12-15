package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

func TestInstallsConformance(t *testing.T) {
	coretest.Installs(t, func(t *testing.T) coretest.InstallsEnv {
		s, _ := newStore(t, Config{})
		return coretest.InstallsEnv{I: s}
	})
}

func seedOrgs(s *Store) func(t *testing.T, tenants ...string) {
	return func(t *testing.T, tenants ...string) {
		t.Helper()
		for _, tenant := range tenants {
			o := core.Org{Tenant: tenant, TenantSlug: tenant, TeamID: "T-" + tenant, TeamName: "n", BotUserID: "U", SealedBotToken: []byte("b"), SealedIdentity: []byte("i"), State: core.OrgConnected, CreatedBy: "x"}
			if err := s.Put(bg, o); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestInboxConformance(t *testing.T) {
	coretest.Inbox(t, func(t *testing.T) coretest.InboxEnv {
		s, _ := newStore(t, Config{})
		return coretest.InboxEnv{I: s, Seed: seedOrgs(s)}
	})
}

func TestInboxConformanceByPollAlone(t *testing.T) {
	// With no LISTEN, Wait still returns at its timeout and the caller reads again.
	s, _ := newStore(t, Config{DisableListen: true})
	seedOrgs(s)(t, "t1")
	if err := s.Wait(bg, "t1", 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}
}

func TestSlackOAuthIsNotTheStoresBusiness(t *testing.T) {
	// Installs and Inbox are the store's; SlackOAuth is the Slack adapter's.
	var _ core.Installs = (*Store)(nil)
	var _ core.Inbox = (*Store)(nil)
}

// The state is stored as its hash, and the enrollment URL sealed: a
// reader of the table cannot finish an install.
func TestInstallsStoreOnlyTheHash(t *testing.T) {
	s, dsn := newStore(t, Config{})
	state := "the-state-the-admin-carries"
	p := core.PendingInstall{StateHash: core.StateHash(state), Tenant: "t1", TenantSlug: "acme", SealedEnrollURL: []byte{0, 9, 255}, Username: "u", Admin: "dana", ExpiresAt: time.Now().Add(time.Minute)}
	if err := s.Save(bg, p); err != nil {
		t.Fatal(err)
	}
	conn, _ := pgx.Connect(bg, dsn)
	defer conn.Close(bg)
	var hash string
	var sealed []byte
	var n int
	if err := conn.QueryRow(bg, `SELECT count(*), max(state_hash) FROM installs`).Scan(&n, &hash); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(bg, `SELECT enroll_url FROM installs`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if n != 1 || hash != core.StateHash(state) || hash == state || string(sealed) != string([]byte{0, 9, 255}) {
		t.Fatalf("the table holds %d rows, hash %q, sealed %v", n, hash, sealed)
	}
	var stateColumns int
	_ = conn.QueryRow(bg, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'installs' AND column_name IN ('state', 'state_plain')`).Scan(&stateColumns)
	if stateColumns != 0 {
		t.Fatal("the installs table has a column for the state itself")
	}
}

// A finish keeps the code sealed as the core gave it, under the hash of
// the handle; the table has no stage but allow and finish.
func TestInstallsFinishStoresTheSealedCodeOnly(t *testing.T) {
	s, dsn := newStore(t, Config{})
	handle := "the-finish-handle-home-carries"
	p := core.PendingInstall{StateHash: core.StateHash(handle), Stage: core.StageFinish, Tenant: "t1", TenantSlug: "acme", SealedEnrollURL: []byte("x"),
		SealedCode: []byte{1, 2, 3}, Admin: "dana", ExpiresAt: time.Now().Add(time.Minute)}
	if err := s.Save(bg, p); err != nil {
		t.Fatal(err)
	}
	conn, _ := pgx.Connect(bg, dsn)
	defer conn.Close(bg)
	var stage string
	var code []byte
	if err := conn.QueryRow(bg, `SELECT stage, code FROM installs WHERE state_hash = $1`, core.StateHash(handle)).Scan(&stage, &code); err != nil {
		t.Fatal(err)
	}
	if stage != "finish" || string(code) != string([]byte{1, 2, 3}) {
		t.Fatalf("stage %q, code %v", stage, code)
	}
	if _, err := conn.Exec(bg, `INSERT INTO installs (state_hash, stage, tenant, tenant_slug, enroll_url, created_by, expires_at) VALUES ('z', 'other', 't', 's', 'x', 'a', now())`); err == nil {
		t.Fatal("a stage that is neither allow nor finish was stored")
	}
}

// Take is one DELETE ... RETURNING: two callbacks at once, one wins.
func TestInstallsTakeWorksOnceUnderRace(t *testing.T) {
	s, _ := newStore(t, Config{})
	if err := s.Save(bg, core.PendingInstall{StateHash: "h", Tenant: "t", TenantSlug: "s", SealedEnrollURL: []byte("x"), Admin: "a", ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	won := make(chan bool, 8)
	for range 8 {
		go func() { _, err := s.Take(bg, core.StageAllow, "h"); won <- err == nil }()
	}
	n := 0
	for range 8 {
		if <-won {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d callbacks took the same install, want exactly 1", n)
	}
}

func TestInboxRowsGoWithTheirOrganization(t *testing.T) {
	s, dsn := newStore(t, Config{})
	seedOrgs(s)(t, "t1")
	if _, err := s.Add(bg, core.InboxEvent{EventID: "Ev1", Tenant: "t1", Team: "T-t1", Payload: []byte("{}"), ReceivedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(bg, "t1"); err != nil {
		t.Fatal(err)
	}
	conn, _ := pgx.Connect(bg, dsn)
	defer conn.Close(bg)
	var n int
	if err := conn.QueryRow(bg, `SELECT count(*) FROM inbox`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("inbox has %d rows after the organization was deleted, %v", n, err)
	}
	// an event for no organization is an error, not a stray row
	if _, err := s.Add(bg, core.InboxEvent{EventID: "Ev2", Tenant: "nobody", Team: "T", Payload: []byte("{}"), ReceivedAt: time.Now()}); err == nil {
		t.Fatal("Add for a tenant that has no organization answered no error")
	}
}

func TestInboxWaitSurvivesAReconnectOfTheListener(t *testing.T) {
	s, _ := newStore(t, Config{})
	seedOrgs(s)(t, "t1")
	woke := make(chan struct{})
	go func() { _ = s.Wait(bg, "t1", 10*time.Second); close(woke) }()
	time.Sleep(400 * time.Millisecond)
	// kill the LISTEN connection from the server side
	conn, _ := pgx.Connect(bg, s.cfg.DSN)
	defer conn.Close(bg)
	if _, err := conn.Exec(bg, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE 'LISTEN%' AND pid <> pg_backend_pid()`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond) // the listener connects again
	if _, err := s.Add(bg, core.InboxEvent{EventID: "Ev1", Tenant: "t1", Team: "T-t1", Payload: []byte("{}"), ReceivedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-woke:
	case <-time.After(8 * time.Second):
		t.Fatal("Wait did not wake after the listener's connection was cut and made again")
	}
}

func TestInboxWaitClosesWithTheStore(t *testing.T) {
	s, _ := newStore(t, Config{})
	ended := make(chan error, 1)
	go func() { ended <- s.Wait(context.Background(), "t1", time.Minute) }()
	time.Sleep(300 * time.Millisecond)
	s.Close()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait outlived the store")
	}
}

// 002 lets an organization hold no app-level token (an install by Add to
// Slack has none).
func TestAnOrganizationMayHoldNoAppToken(t *testing.T) {
	s, dsn := newStore(t, Config{})
	o := core.Org{Tenant: "t", TenantSlug: "s", TeamID: "T", TeamName: "n", BotUserID: "U", SealedBotToken: []byte("b"), SealedAppToken: []byte{}, SealedIdentity: []byte("i"), State: core.OrgConnected, CreatedBy: "x"}
	if err := s.Put(bg, o); err != nil {
		t.Fatal(err)
	}
	conn, _ := pgx.Connect(bg, dsn)
	defer conn.Close(bg)
	var isNull bool
	if err := conn.QueryRow(bg, `SELECT app_token IS NULL FROM orgs WHERE tenant = 't'`).Scan(&isNull); err != nil || !isNull {
		t.Fatalf("an empty app token is stored as %v (want NULL), %v", isNull, err)
	}
	got, _ := s.Get(bg, "t")
	if !got.HTTPEvents() {
		t.Fatal("the organization does not take HTTPS events")
	}
}

func TestInstallsAndInboxFailOnAClosedPool(t *testing.T) {
	s, _ := newStore(t, Config{})
	s.Close()
	now := time.Now()
	if err := s.Save(bg, core.PendingInstall{StateHash: "h", ExpiresAt: now}); err == nil {
		t.Error("Save")
	}
	if _, err := s.Take(bg, core.StageAllow, "h"); err == nil || errors.Is(err, core.ErrNotFound) {
		t.Errorf("Take = %v, want a failure that is not ErrNotFound", err)
	}
	if _, err := s.Prune(bg, now); err == nil {
		t.Error("Prune")
	}
	if _, err := s.Clear(bg, "t"); err == nil {
		t.Error("Clear")
	}
	if _, err := s.Add(bg, core.InboxEvent{EventID: "e", Tenant: "t", ReceivedAt: now}); err == nil {
		t.Error("Add")
	}
	if _, err := s.Next(bg, "t", 1); err == nil {
		t.Error("Next")
	}
	if err := s.Done(bg, 1); err == nil {
		t.Error("Done")
	}
	if _, err := s.Drop(bg, now); err == nil {
		t.Error("Drop")
	}
}

func TestInboxListenerRetriesAnUnreachableDatabase(t *testing.T) {
	s, _ := newStore(t, Config{})
	broken := &Store{cfg: Config{DSN: "postgres://nobody:pw@127.0.0.1:1/none"}, hub: &inboxHub{}, listening: s.listening}
	ctx, cancel := context.WithTimeout(bg, 1500*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() { broken.listenInbox(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("listenInbox did not stop with its context")
	}
}
