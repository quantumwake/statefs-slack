package postgres

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

var bg = context.Background()

func TestOrgsConformance(t *testing.T) {
	coretest.Orgs(t, func(t *testing.T) coretest.OrgsEnv {
		s, _ := newStore(t, Config{})
		return coretest.OrgsEnv{O: s}
	})
}

func TestOrgsConformanceByPollAlone(t *testing.T) {
	coretest.Orgs(t, func(t *testing.T) coretest.OrgsEnv {
		s, _ := newStore(t, Config{DisableListen: true, PollInterval: 50 * time.Millisecond})
		return coretest.OrgsEnv{O: s}
	})
}

func TestMigrateTwiceAndTogether(t *testing.T) {
	dsn := newDatabase(t)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() { errs <- Migrate(bg, dsn) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a concurrent Migrate: %v", err)
		}
	}
	if err := Migrate(bg, dsn); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(bg, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(bg)
	var n int
	if err := conn.QueryRow(bg, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil || n != len(mustMigrations(t)) {
		t.Fatalf("schema_migrations has %d rows, %v; want one for each migration file", n, err)
	}
}

// The schema is the one of SPEC-0002 §6: these are the columns and the
// constraints the spec names, read back from the database.
func TestSchemaIsTheSpecs(t *testing.T) {
	s, dsn := newStore(t, Config{})
	_ = s
	conn, _ := pgx.Connect(bg, dsn)
	defer conn.Close(bg)
	cols := func(table string) map[string]string {
		rows, err := conn.Query(bg, `SELECT column_name, data_type FROM information_schema.columns WHERE table_name = $1`, table)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var n, ty string
			_ = rows.Scan(&n, &ty)
			out[n] = ty
		}
		return out
	}
	orgs := cols("orgs")
	for col, ty := range map[string]string{"tenant": "text", "tenant_slug": "text", "team_id": "text", "team_name": "text", "bot_user_id": "text",
		"bot_token": "bytea", "app_token": "bytea", "identity": "bytea", "state": "text", "created_by": "text",
		"created_at": "timestamp with time zone", "updated_at": "timestamp with time zone"} {
		if orgs[col] != ty {
			t.Errorf("orgs.%s is %q, want %q", col, orgs[col], ty)
		}
	}
	links := cols("links")
	for col, ty := range map[string]string{"tenant": "text", "conversation": "text", "conversation_id": "text", "channel": "text",
		"channel_name": "text", "kinds": "ARRAY", "created_by": "text", "created_at": "timestamp with time zone"} {
		if links[col] != ty {
			t.Errorf("links.%s is %q, want %q", col, links[col], ty)
		}
	}
}

// What the tokens look like at rest: the database never holds a plain
// value that the adapter was not given sealed, and a Put stores exactly
// the bytes it is given.
func TestSealedBytesAreStoredAsGiven(t *testing.T) {
	s, dsn := newStore(t, Config{})
	raw := []byte{0, 1, 2, 255, 254, 0, 7}
	o := core.Org{Tenant: "t", TenantSlug: "s", TeamID: "T", TeamName: "n", BotUserID: "U", SealedBotToken: raw, SealedAppToken: raw, SealedIdentity: raw, State: core.OrgConnected, CreatedBy: "x"}
	if err := s.Put(bg, o); err != nil {
		t.Fatal(err)
	}
	conn, _ := pgx.Connect(bg, dsn)
	defer conn.Close(bg)
	var got []byte
	if err := conn.QueryRow(bg, `SELECT bot_token FROM orgs WHERE tenant = 't'`).Scan(&got); err != nil || string(got) != string(raw) {
		t.Fatalf("bot_token = %v, %v", got, err)
	}
}

func TestDisconnectDeletesTheRowsForGood(t *testing.T) {
	s, dsn := newStore(t, Config{})
	_ = s.Put(bg, core.Org{Tenant: "t", TenantSlug: "s", TeamID: "T", TeamName: "n", BotUserID: "U", SealedBotToken: []byte("a"), SealedAppToken: []byte("b"), SealedIdentity: []byte("c"), State: core.OrgConnected, CreatedBy: "x"})
	_ = s.PutLink(bg, core.LinkRecord{Tenant: "t", Conversation: "c", Channel: "C1", CreatedBy: "x"})
	if err := s.Delete(bg, "t"); err != nil {
		t.Fatal(err)
	}
	conn, _ := pgx.Connect(bg, dsn)
	defer conn.Close(bg)
	for _, table := range []string{"orgs", "links"} {
		var n int
		if err := conn.QueryRow(bg, `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s has %d rows after Delete, %v", table, n, err)
		}
	}
}

func TestPutLinkWithNoKindsAndNoTime(t *testing.T) {
	s, _ := newStore(t, Config{})
	_ = s.Put(bg, core.Org{Tenant: "t", TenantSlug: "s", TeamID: "T", TeamName: "n", BotUserID: "U", SealedBotToken: []byte("a"), SealedAppToken: []byte("b"), SealedIdentity: []byte("c"), State: core.OrgConnected, CreatedBy: "x"})
	if err := s.PutLink(bg, core.LinkRecord{Tenant: "t", Conversation: "c", Channel: "C1", CreatedBy: "x"}); err != nil {
		t.Fatal(err)
	}
	links, _ := s.Links(bg, "t")
	if len(links) != 1 || len(links[0].Kinds) != 0 || links[0].CreatedAt.IsZero() {
		t.Fatalf("%+v", links)
	}
}

func TestOpenAndPing(t *testing.T) {
	s, dsn := newStore(t, Config{})
	if err := s.Ping(bg); err != nil {
		t.Fatal(err)
	}
	// A DSN that fails never appears in the error.
	bad := strings.Replace(dsn, "pw", "secretpw", 1)
	_, err := Open(bg, Config{DSN: bad})
	if err == nil || strings.Contains(err.Error(), "secretpw") {
		t.Fatalf("Open with a bad password = %v (the error must not hold the DSN)", err)
	}
	if _, err := Open(bg, Config{DSN: "postgres://%zz"}); err == nil {
		t.Fatal("Open with junk worked")
	}
	if err := Migrate(bg, bad); err == nil || strings.Contains(err.Error(), "secretpw") {
		t.Fatalf("Migrate with a bad password = %v", err)
	}
}

func TestStoreErrorsWhenTheDatabaseIsGone(t *testing.T) {
	s, _ := newStore(t, Config{})
	s.Close()
	for name, err := range map[string]error{
		"Put":          s.Put(bg, core.Org{Tenant: "t"}),
		"SetStateIf":   s.SetStateIf(bg, "t", nil, nil, nil, "x", ""),
		"Delete":       s.Delete(bg, "t"),
		"PutLink":      s.PutLink(bg, core.LinkRecord{Tenant: "t"}),
		"SetLinkState": s.SetLinkState(bg, "t", "c", "x", ""),
		"DeleteLink":   s.DeleteLink(bg, "t", "c"),
	} {
		if err == nil {
			t.Errorf("%s worked on a closed store", name)
		}
	}
	if _, err := s.Get(bg, "t"); err == nil || errors.Is(err, core.ErrNotFound) {
		t.Errorf("Get on a closed store = %v", err)
	}
	if _, err := s.ByTeam(bg, "t"); err == nil || errors.Is(err, core.ErrNotFound) {
		t.Errorf("ByTeam on a closed store = %v", err)
	}
	if _, err := s.Links(bg, "t"); err == nil {
		t.Error("Links on a closed store worked")
	}
	if _, err := s.All(bg); err == nil {
		t.Error("All on a closed store worked")
	}
	if _, err := s.Watch(bg); err == nil {
		t.Error("Watch on a closed store worked")
	}
}

// A NOTIFY that is sent while the listener's connection is down is lost.
// The poll that follows the reconnect finds what changed.
func TestWatchFindsWhatChangedWhileTheConnectionWasDown(t *testing.T) {
	s, dsn := newStore(t, Config{PollInterval: 200 * time.Millisecond})
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	ch, err := s.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Kill every listening backend of this database, then write.
	admin, _ := pgx.Connect(bg, dsn)
	defer admin.Close(bg)
	if _, err := admin.Exec(bg, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE 'LISTEN %' AND pid <> pg_backend_pid()`); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(bg, core.Org{Tenant: "late", TenantSlug: "s", TeamID: "TL", TeamName: "n", BotUserID: "U", SealedBotToken: []byte("a"), SealedAppToken: []byte("b"), SealedIdentity: []byte("c"), State: core.OrgConnected, CreatedBy: "x"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(15 * time.Second)
	for {
		select {
		case got := <-ch:
			if got == "late" {
				return
			}
		case <-deadline:
			t.Fatal("the change made while the connection was down was never reported")
		}
	}
}

// A tenant that was deleted while the connection was down is reported
// too: the poll knows who was there.
func TestWatchReportsAVanishedTenant(t *testing.T) {
	s, _ := newStore(t, Config{DisableListen: true, PollInterval: 50 * time.Millisecond})
	_ = s.Put(bg, core.Org{Tenant: "gone", TenantSlug: "s", TeamID: "TG", TeamName: "n", BotUserID: "U", SealedBotToken: []byte("a"), SealedAppToken: []byte("b"), SealedIdentity: []byte("c"), State: core.OrgConnected, CreatedBy: "x"})
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	ch, err := s.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := <-ch; got != "gone" {
		t.Fatalf("first event %q", got)
	}
	_ = s.Delete(bg, "gone")
	timeout := time.After(10 * time.Second)
	for {
		select {
		case got := <-ch:
			if got == "gone" {
				return
			}
		case <-timeout:
			t.Fatal("the deletion was not reported")
		}
	}
}

func TestWatchSurvivesAnUnreachableListener(t *testing.T) {
	s, dsn := newStore(t, Config{PollInterval: 100 * time.Millisecond})
	_ = s.Put(bg, core.Org{Tenant: "t", TenantSlug: "s", TeamID: "T", TeamName: "n", BotUserID: "U", SealedBotToken: []byte("a"), SealedAppToken: []byte("b"), SealedIdentity: []byte("c"), State: core.OrgConnected, CreatedBy: "x"})
	// A store whose LISTEN cannot connect (another port) reads the tenants
	// through the pool only after we point it elsewhere: here the pool is
	// fine and the DSN of the listener is wrong, so only the poll works.
	broken := *s
	broken.cfg.DSN = strings.Replace(dsn, "/"+dsn[strings.LastIndex(dsn, "/")+1:], "/nope_no_such_db", 1)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	ch, err := broken.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ch:
		if got != "t" {
			t.Fatalf("event %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no event: the poll did not run while LISTEN failed")
	}
}

func TestMigrationFiles(t *testing.T) {
	good := fstest.MapFS{
		"migrations/001_a.sql": {Data: []byte("CREATE TABLE a (x int);")},
		"migrations/002_b.sql": {Data: []byte("CREATE TABLE b (x int);")},
	}
	got, err := migrations(good)
	if err != nil || len(got) != 2 || got[0].version != 1 || got[1].version != 2 {
		t.Fatalf("migrations = %+v, %v", got, err)
	}
	for name, files := range map[string]fs.FS{
		"no directory": fstest.MapFS{},
		"no number":    fstest.MapFS{"migrations/init.sql": {}},
		"not sql":      fstest.MapFS{"migrations/001_a.txt": {}},
		"twice":        fstest.MapFS{"migrations/001_a.sql": {}, "migrations/001_b.sql": {}},
	} {
		if _, err := migrations(files); err == nil {
			t.Errorf("%s: migrations worked", name)
		}
	}
}

func TestMigrateStopsOnBadSQL(t *testing.T) {
	dsn := newDatabase(t)
	conn, err := pgx.Connect(bg, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(bg)
	bad := fstest.MapFS{"migrations/001_a.sql": {Data: []byte("CREATE TABLE a (x int); THIS IS NOT SQL;")}}
	if err := migrate(bg, conn, bad); err == nil {
		t.Fatal("migrate worked with bad SQL")
	}
	// The transaction rolled back: table a is not there, and the run can
	// be tried again with good SQL.
	good := fstest.MapFS{"migrations/001_a.sql": {Data: []byte("CREATE TABLE a (x int);")}}
	if err := migrate(bg, conn, good); err != nil {
		t.Fatalf("after a failed migration: %v", err)
	}
	if err := migrate(bg, conn, fstest.MapFS{}); err == nil {
		t.Fatal("migrate worked with no migrations directory")
	}
	canceled, cancel := context.WithCancel(bg)
	cancel()
	if err := migrate(canceled, conn, good); err == nil {
		t.Fatal("migrate worked with a canceled context")
	}
}

func TestPutLinkKeepsAGivenCreatedTime(t *testing.T) {
	s, _ := newStore(t, Config{})
	_ = s.Put(bg, core.Org{Tenant: "t", TenantSlug: "s", TeamID: "T", TeamName: "n", BotUserID: "U", SealedBotToken: []byte("a"), SealedAppToken: []byte("b"), SealedIdentity: []byte("c"), State: core.OrgConnected, CreatedBy: "x"})
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := s.PutLink(bg, core.LinkRecord{Tenant: "t", Conversation: "c", Channel: "C1", CreatedBy: "x", CreatedAt: when, State: core.LinkRunning, Reason: ""}); err != nil {
		t.Fatal(err)
	}
	links, _ := s.Links(bg, "t")
	if !links[0].CreatedAt.Equal(when) || links[0].State != core.LinkRunning {
		t.Fatalf("%+v", links[0])
	}
}

func TestReadsOfAClosedPoolFail(t *testing.T) {
	s, _ := newStore(t, Config{})
	s.Close()
	if _, err := s.Links(bg, "t"); err == nil {
		t.Fatal("Links")
	}
	if _, err := s.All(bg); err == nil {
		t.Fatal("All")
	}
	if err := s.Ping(bg); err == nil {
		t.Fatal("Ping")
	}
}

func TestListenFailsWithABadDSN(t *testing.T) {
	s := &Store{cfg: Config{DSN: "postgres://nobody:secretpw@127.0.0.1:1/none"}}
	_, err := s.listen(bg)
	if err == nil || strings.Contains(err.Error(), "secretpw") {
		t.Fatalf("listen = %v", err)
	}
}

func TestPollKeepsWhatItKnewWhenTheReadFails(t *testing.T) {
	s, _ := newStore(t, Config{})
	s.Close()
	p := newPending()
	got := s.poll(bg, p, []string{"a"})
	if len(got) != 1 || got[0] != "a" || len(p.list) != 0 {
		t.Fatalf("poll = %v, pending %v", got, p.list)
	}
}

func mustMigrations(t *testing.T) []migration {
	t.Helper()
	m, err := migrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
