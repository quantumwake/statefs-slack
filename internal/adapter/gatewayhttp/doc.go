// Package gatewayhttp is the driving adapter of the gateway's API
// (docs/SPEC-0002-hosted.md §3): the HTTP routes that home calls. It turns
// a request into a call of the core use cases (core.Connect and
// core.LinkAdmin) and their answer into JSON.
//
// Every route but GET /v1/plugin and the probes needs an acting token of
// an admin of the organization it works on: the handler gives the token to
// core.Admins, which asks the directory, and serves only the tenant that
// the token names. A request that names another tenant (?tenant=) is a
// 403, so one organization can never read or change another's record.
//
// The handler allows cross-origin calls from the configured home origins
// and no other, limits the size of a body, answers every error as
// {"error": "<plain words>", "code": "<code>"}, and never echoes or logs a
// token, an enrollment URL or a body.
//
// The package imports core and the standard library only.
package gatewayhttp
