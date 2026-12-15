// Package slack is the adapter to Slack (docs/SPEC.md §3, §6). It has two
// parts, both on net/http and the coder/websocket library, with no Slack
// SDK:
//
//   - Client is a driven adapter. It implements core.Slack on the Web API
//     (auth.test, conversations.info, conversations.history,
//     conversations.replies, users.info, chat.postMessage). It maps
//     Slack's JSON and error codes to core types and core errors, so no
//     Slack type crosses into core.
//   - Listener is a driving adapter. It keeps a Socket Mode connection
//     (apps.connections.open, then a WebSocket), acks each envelope at
//     once, and hands the message to a core interface (core.MessageSink,
//     which the use case Inbound implements). It holds no
//     mirror logic: it does not decide what a message means.
//
// The conformance suite of core.Slack runs against test/fakeslack, which
// serves the same methods and the same socket.
package slack
