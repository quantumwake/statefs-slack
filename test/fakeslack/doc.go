// Package fakeslack is a fake Slack for tests (docs/SPEC.md §3, §9). It
// serves the Web API methods the bridge uses (auth.test,
// conversations.info, conversations.members, conversations.history,
// conversations.replies, users.conversations, users.info, chat.postMessage, apps.connections.open) and a Socket Mode
// WebSocket, with the shapes and error codes of the real service: history
// newest first, replies with the root first, a 429 with Retry-After,
// ok:false with an error code, envelopes that the client must ack.
//
// The adapter conformance tests (internal/adapter/slack) run against it
// in process, and the kind end to end test runs it as a Deployment
// (cmd/fakeslack) with a small control API (under /control) that stands in
// for the people in the workspace: say something, read what the bot
// posted, close the socket.
//
// It knows nothing of the bridge's packages, so it cannot share a bug
// with them. It checks the token shape only: the bot token must start
// with xoxb- and the app token with xapp-. No real token is ever used
// with it.
package fakeslack
