package fakeslack

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// This file is the part of the fake Slack that Add to Slack needs
// (docs/SPEC-0003-add-to-slack.md): the Allow page (/oauth/v2/authorize),
// oauth.v2.access, auth.revoke, conversations.join, and a control call that signs an
// event as Slack does and posts it to the gateway's /slack/events.

// SetOAuthApp sets the client id and the client secret of the fake app.
func (s *Server) SetOAuthApp(clientID, clientSecret string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oauthID, s.oauthSecret = clientID, clientSecret
}

// SetSlug names the workspace in the tokens and the codes it hands out
// (xoxb-<slug>-oauth, code-<slug>-<n>), so that a Hub finds it again.
func (s *Server) SetSlug(slug string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.slug = slug
}

// SetEvents sets where the control call /control/event posts, and the
// signing secret that signs the event.
func (s *Server) SetEvents(target, signingSecret string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.eventsURL, s.eventsSecret = target, signingSecret
}

func (s *Server) oauthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/oauth/v2/authorize", s.authorize)
	mux.HandleFunc("/api/oauth.v2.access", s.oauthAccess)
	mux.HandleFunc("/control/oauth-deny", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		s.denyNext = true
		s.mu.Unlock()
		reply(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/control/event", s.controlEvent)
}

// authorize is the page of "Allow": it answers at once with the redirect
// back to the app, with a code and the state. After /control/oauth-deny,
// the next request is answered as Slack does when the admin cancels.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.mu.Lock()
	id, deny := s.oauthID, s.denyNext
	s.denyNext = false
	s.mu.Unlock()
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if id == "" || q.Get("client_id") != id || err != nil || redirect.Host == "" {
		http.Error(w, "invalid client_id or redirect_uri", http.StatusBadRequest)
		return
	}
	out := redirect.Query()
	out.Set("state", q.Get("state"))
	if deny {
		out.Set("error", "access_denied")
	} else {
		s.mu.Lock()
		s.codeN++
		code := "code-" + s.slug + "-" + strconv.Itoa(s.codeN)
		s.codes[code] = true
		s.mu.Unlock()
		out.Set("code", code)
	}
	redirect.RawQuery = out.Encode()
	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

// oauthAccess is oauth.v2.access: the code and the client's credentials
// (HTTP Basic or the form) for the bot token of the workspace.
func (s *Server) oauthAccess(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.Form.Get("client_id"), r.Form.Get("client_secret")
	}
	code := r.Form.Get("code")
	s.mu.Lock()
	s.calls["oauth.v2.access"]++
	okApp := s.oauthID != "" && id == s.oauthID && secret == s.oauthSecret
	known := okApp && s.codes[code]
	if known {
		delete(s.codes, code) // a code works once, and only for the app's own credentials
	}
	slug, team, name, botUser := s.slug, s.team, s.name(), s.botUser
	s.mu.Unlock()
	switch {
	case !okApp:
		fail(w, "invalid_client_id")
	case !known:
		fail(w, "invalid_code")
	default:
		reply(w, map[string]any{
			"ok": true, "access_token": "xoxb-" + slug + "-oauth", "token_type": "bot",
			"scope":       "channels:read,channels:history,channels:join,groups:read,groups:history,chat:write,chat:write.customize,users:read,commands",
			"bot_user_id": botUser, "app_id": "A0FAKE",
			"team":        map[string]any{"id": team, "name": name},
			"authed_user": map[string]any{"id": "U0ADMIN"},
		})
	}
}

// authRevoke is auth.revoke: the bot token stops working.
func (s *Server) authRevoke(w http.ResponseWriter, _ map[string]string) {
	s.mu.Lock()
	s.botRevoked = true
	s.mu.Unlock()
	reply(w, map[string]any{"ok": true, "revoked": true})
}

// convJoin is conversations.join: a public channel gets the bot as a
// member.
func (s *Server) convJoin(w http.ResponseWriter, p map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch, ok := s.channels[p["channel"]]
	switch {
	case !ok:
		fail(w, "channel_not_found")
	case ch.Private || ch.IM || ch.MPIM:
		fail(w, "method_not_supported_for_channel_type")
	case ch.Archived:
		fail(w, "is_archived")
	default:
		ch.Member = true
		s.channels[ch.ID] = ch
		reply(w, map[string]any{"ok": true, "channel": map[string]any{"id": ch.ID, "name": ch.Name}})
	}
}

// controlEvent signs an event and posts it to the events address, as Slack
// does:
//
//	POST /control/event {"kind","channel","ts","event_id","signature","challenge"}
//
// kind is message (the stored message channel/ts), app_uninstalled,
// tokens_revoked or url_verification. signature is valid (the default),
// forged (signed with another secret), stale (signed right, 10 minutes
// old) or none. It answers {"status": the gateway's HTTP status, "body"}.
func (s *Server) controlEvent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind, Channel, TS, EventID, Signature, Challenge string
	}
	raw := map[string]string{}
	if json.NewDecoder(r.Body).Decode(&raw) != nil {
		http.Error(w, "not JSON", http.StatusBadRequest)
		return
	}
	req.Kind, req.Channel, req.TS, req.EventID, req.Signature, req.Challenge = raw["kind"], raw["channel"], raw["ts"], raw["event_id"], raw["signature"], raw["challenge"]
	s.mu.Lock()
	target, secret, team := s.eventsURL, s.eventsSecret, s.team
	s.mu.Unlock()
	if target == "" {
		http.Error(w, "no events address: start the fake with --events-url", http.StatusConflict)
		return
	}
	if req.EventID == "" {
		s.mu.Lock()
		s.codeN++
		req.EventID = "Ev" + strconv.Itoa(s.codeN)
		s.mu.Unlock()
	}
	var body map[string]any
	switch req.Kind {
	case "url_verification":
		body = map[string]any{"type": "url_verification", "token": "fake", "challenge": req.Challenge}
	case "app_uninstalled", "tokens_revoked":
		body = s.callback(team, req.EventID, map[string]any{"type": req.Kind})
	case "message":
		m, ok := s.find(req.Channel, req.TS)
		if !ok {
			http.Error(w, "no such message", http.StatusNotFound)
			return
		}
		body = s.callback(team, req.EventID, messageEvent(m, s.channelType(m.Channel)))
	default:
		http.Error(w, "unknown kind", http.StatusBadRequest)
		return
	}
	b, _ := json.Marshal(body)
	status, answer, err := signedPost(r, target, "application/json", secret, req.Signature, b)
	if err != nil {
		http.Error(w, "the events address did not answer: "+err.Error(), http.StatusBadGateway)
		return
	}
	reply(w, map[string]any{"ok": true, "status": status, "body": answer, "event_id": req.EventID})
}

// find answers a stored message of a channel by its ts.
func (s *Server) find(channel, ts string) (Message, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.messages[channel] {
		if m.TS == ts {
			return m, true
		}
	}
	return Message{}, false
}

func (s *Server) callback(team, id string, event map[string]any) map[string]any {
	return map[string]any{
		"token": "fake", "team_id": team, "api_app_id": "A0FAKE", "type": "event_callback",
		"event_id": id, "event_time": time.Now().Unix(), "event": event,
	}
}

// messageEvent is the event of a message, as the socket sends it.
func messageEvent(m Message, kind string) map[string]any {
	ev := map[string]any{
		"type": "message", "channel": m.Channel, "channel_type": kind, "user": m.User, "text": m.Text,
		"ts": m.TS, "event_ts": m.TS,
	}
	if m.ThreadTS != "" {
		ev["thread_ts"] = m.ThreadTS
	}
	if m.Subtype != "" {
		ev["subtype"] = m.Subtype
	}
	if m.BotID != "" {
		ev["bot_id"] = m.BotID
	}
	if len(m.Files) > 0 {
		ev["files"] = m.Files
	}
	return ev
}

func sign(secret, ts string, body []byte) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte("v0:" + ts + ":"))
	h.Write(body)
	return "v0=" + hex.EncodeToString(h.Sum(nil))
}
