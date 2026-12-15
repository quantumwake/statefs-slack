// Package archtest enforces the architecture of docs/SPEC.md §3 as a Go
// test: the hexagonal boundaries are checked on every `go test ./...`,
// not only followed.
//
// The rules (each is a test in arch_test.go):
//
//  1. internal/core imports the standard library and itself only.
//     internal/core/coretest also imports internal/core, and the tests of
//     internal/core also import internal/core/coretest to run the suites
//     on the fakes.
//  2. internal/app imports the standard library and internal/core only.
//  3. An adapter (internal/adapter/...) imports no other adapter, no
//     internal/app, no internal/config and nothing under cmd.
//  4. No package outside cmd imports an adapter. Packages under test/ are
//     the exception (the fake Slack is test support), as are the adapters'
//     own tests.
//  5. internal/config imports no adapter and no internal/app.
//
// The test asks `go list` for the imports of every package of the module,
// the test imports of internal/core included, so a rule cannot be dodged
// from a _test.go file.
package archtest
