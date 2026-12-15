// Package statefs is the driven adapter to statefs (docs/SPEC.md §4.5,
// §4.6, §5). It implements four core ports on the statefs Go client:
//
//   - Conversations resolves a conversation by its display name, checks
//     that the identity may read and write it, scans and appends posts,
//     and waits on the live tail (the doorbell) when the member serves it.
//   - Journal keeps the bridge's own rows in one namespace of its own.
//   - Enroller registers the bridge's public key with an enrollment URL.
//   - Keygen makes the identity file that holds the key.
//
// Rows are parley's row shape. parley is AGPL-3.0, so this repository
// does not import it: rows.go writes and reads the same JSON field names
// itself, and testdata/ pins the encoding with files copied from parley's
// testdata/events. When parley changes the shape, compare by hand.
//
// Every type here uses the statefs client over HTTP, so the tests run the
// real client against a small fake directory and member (fakes_test.go).
package statefs
