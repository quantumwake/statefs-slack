package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The tests run against a real Postgres: the server named by
// STATEFS_SLACK_TEST_PG (an admin DSN, which CI sets to its service), or a
// container that TestMain starts with docker on a random local port.
// Without either, every test that needs the database is skipped, with the
// reason.

// server is the Postgres of this test run.
type server struct {
	adminDSN string
	skip     string // why there is no server, when there is none
}

var pg server

func TestMain(m *testing.M) {
	stop := func() {}
	switch dsn := os.Getenv("STATEFS_SLACK_TEST_PG"); {
	case dsn != "":
		pg.adminDSN = dsn
	default:
		dsn, cleanup, err := startContainer()
		if err != nil {
			pg.skip = "no Postgres for the tests: set STATEFS_SLACK_TEST_PG to a DSN, or install docker (" + err.Error() + ")"
			break
		}
		pg.adminDSN, stop = dsn, cleanup
	}
	code := m.Run()
	stop()
	os.Exit(code)
}

// startContainer runs postgres:16 on a random port of 127.0.0.1 and waits
// until it takes connections. It answers the admin DSN and a function that
// removes the container.
func startContainer() (dsn string, stop func(), err error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return "", nil, fmt.Errorf("docker is not installed")
	}
	out, err := exec.Command("docker", "run", "-d", "--rm", "-p", "127.0.0.1::5432", "-e", "POSTGRES_PASSWORD=pw", "postgres:16").Output()
	if err != nil {
		return "", nil, fmt.Errorf("docker run postgres:16: %w", err)
	}
	id := strings.TrimSpace(string(out))
	stop = func() { _ = exec.Command("docker", "rm", "-f", id).Run() }
	portOut, err := exec.Command("docker", "port", id, "5432/tcp").Output()
	if err != nil {
		stop()
		return "", nil, fmt.Errorf("docker port: %w", err)
	}
	// "127.0.0.1:49153", maybe with a second line for IPv6.
	hostport := strings.TrimSpace(strings.SplitN(string(portOut), "\n", 2)[0])
	dsn = "postgres://postgres:pw@" + hostport + "/postgres?sslmode=disable"
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, err := pgx.Connect(ctx, dsn)
		if err == nil {
			var one int
			ok := conn.QueryRow(ctx, "SELECT 1").Scan(&one) == nil
			conn.Close(context.Background())
			if ok {
				cancel()
				return dsn, stop, nil
			}
		}
		cancel()
		time.Sleep(300 * time.Millisecond)
	}
	stop()
	return "", nil, fmt.Errorf("the container did not take connections in 60 s")
}

// newDatabase makes an empty database for one test and answers its DSN.
// The database is dropped when the test ends.
func newDatabase(t *testing.T) string {
	t.Helper()
	if pg.skip != "" {
		t.Skip(pg.skip)
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, pg.adminDSN)
	if err != nil {
		t.Fatalf("connect to the test Postgres: %v", err)
	}
	defer admin.Close(ctx)
	var b [6]byte
	_, _ = rand.Read(b[:])
	name := "t_" + hex.EncodeToString(b[:])
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(ctx, pg.adminDSN)
		if err != nil {
			return
		}
		defer c.Close(ctx)
		_, _ = c.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
	})
	u, err := url.Parse(pg.adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// newStore makes a migrated store on a database of its own.
func newStore(t *testing.T, cfg Config) (*Store, string) {
	t.Helper()
	dsn := newDatabase(t)
	if err := Migrate(context.Background(), dsn); err != nil {
		t.Fatal(err)
	}
	cfg.DSN = dsn
	s, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, dsn
}
