package fakeslack

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// This file is what Slack sends on the socket of an app that has Socket Mode
// when a person types a command, sends a form or clicks a button, and the
// answer that the app puts in its ack.

// viaSocket is the value of "via" of /control/command, /control/form and
// /control/click that sends on the socket, not over signed HTTPS.
const viaSocket = "socket"

// DefaultAnswerWait is how long Slack waits for the ack.
const DefaultAnswerWait = 3 * time.Second

// Envelope sends an envelope of a kind (slash_commands or interactive) on the
// socket, and waits for its ack, at most d. answer is the payload of the ack
// ("" when it has none). ok is false when no client is connected, or when no
// ack came.
func (s *Server) Envelope(kind string, payload any, d time.Duration) (answer string, ok bool) {
	s.mu.Lock()
	c, ctx := s.conn, s.connCtx
	if c == nil {
		s.mu.Unlock()
		return "", false
	}
	s.envelopes++
	id := "env-" + strconv.Itoa(s.envelopes)
	s.sent[id] = true
	wait := make(chan string, 1)
	s.waiting[id] = wait
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.waiting, id)
		s.mu.Unlock()
	}()

	b, _ := json.Marshal(map[string]any{"envelope_id": id, "type": kind, "accepts_response_payload": true, "payload": payload})
	if c.Write(ctx, websocket.MessageText, b) != nil {
		return "", false
	}
	select {
	case answer = <-wait:
		return answer, true
	case <-time.After(d):
		return "", false
	}
}

// CommandPayload is what Slack sends when a user types /statefs and a text.
func (s *Server) CommandPayload(channel, user, text string) map[string]string {
	trigger := s.trigger(user)
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]string{
		"token": "fake", "api_app_id": "A0FAKE", "team_id": s.team, "channel_id": channel, "user_id": user,
		"command": "/statefs", "text": text, "trigger_id": trigger,
		"response_url": strings.TrimSuffix(s.URL, "/api/") + "/commands/" + user,
	}
}

// replyEnvelope sends an envelope and answers as the HTTPS calls do:
// {"status","body"}, with status 200 for an ack and 504 for none.
func (s *Server) replyEnvelope(w http.ResponseWriter, kind string, payload any) (empty bool) {
	answer, ok := s.Envelope(kind, payload, DefaultAnswerWait)
	status := http.StatusOK
	if !ok {
		status = http.StatusGatewayTimeout
	}
	reply(w, map[string]any{"ok": true, "status": status, "body": answer})
	return ok && answer == ""
}

// SetScopes sets the scopes that the answers of the Web API name for the bot
// token (X-OAuth-Scopes).
func (s *Server) SetScopes(scopes ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scopes = strings.Join(scopes, ",")
}
