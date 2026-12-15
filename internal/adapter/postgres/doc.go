// Package postgres is the driven adapter that keeps the gateway's
// organizations and links in Postgres (docs/SPEC-0002-hosted.md §2, §6).
// It implements core.Orgs on github.com/jackc/pgx/v5 (MIT).
//
//   - Migrate applies the embedded migrations, one transaction each, under
//     an advisory lock, so two API replicas that start together do not
//     race. The schema is migrations/001_init.sql.
//   - Store reads and writes the records. The secrets it holds are sealed
//     values (core.Sealer): this package never sees a plain token and never
//     logs one.
//   - Watch tells the worker which tenant changed. A trigger sends NOTIFY
//     statefs_slack with the tenant on every change, and Watch LISTENs. A
//     NOTIFY is lost while the connection is down, so Watch also reads
//     every tenant again every PollInterval (30 s) and after each
//     reconnect: the poll is the fallback that makes "none is lost for
//     good" true.
//
// The conformance suite of core.Orgs runs against a real Postgres: a
// container that the test starts (docker run postgres:16 on a random
// local port), or the server named by STATEFS_SLACK_TEST_PG, and it is
// skipped with a message when neither is there.
package postgres
