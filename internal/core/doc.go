// Package core is the domain of statefs-slack: the types, the pure
// functions that turn a parley post into a Slack message and back, the
// ports the adapters implement, the use cases that mirror a public
// conversation into a Slack channel, and an in-memory fake of every port
// (docs/SPEC.md §3, §4).
//
// The package does no I/O. It imports the standard library and nothing
// else: no HTTP, no statefs client, no Slack library. Each port states
// its contract in its doc comment, and internal/core/coretest turns that
// contract into a test suite that runs against the fake here and against
// the real adapter, so the two cannot drift apart.
//
// Reading order for a newcomer: types.go (the vocabulary), ports.go (what
// the outside world must do), render.go and translate.go (the two pure
// directions), then outbound.go and inbound.go (the use cases), and
// state.go (the journal's contents in memory).
package core
