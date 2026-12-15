package fakeslack

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// This file is the part of the fake Slack that "talk to agents" needs
// (docs/SPEC-0005-agents-in-slack.md): users.list, chat.postEphemeral, the
// slash command, and the response address of a command. forms.go has the
// forms.

// Whisper is a text that one user sees: of chat.postEphemeral, or of the
// response address of a command (Command set, no channel).
type Whisper struct {
	Channel  string `json:"channel"`
	User     string `json:"user"`
	Text     string `json:"text"`
	ThreadTS string `json:"thread_ts,omitempty"`
	Command  bool   `json:"command,omitempty"`
}

func (s *Server) peopleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/users.list", s.web(s.usersList))
	mux.HandleFunc("/api/chat.postEphemeral", s.web(s.postEphemeral))
	mux.HandleFunc("/commands/{user}", s.commandReply)
	mux.HandleFunc("/control/command", s.controlCommand)
	mux.HandleFunc("/api/views.open", s.web(s.viewsOpen))
	mux.HandleFunc("/control/form", s.controlForm)
	mux.HandleFunc("/api/chat.update", s.web(s.chatUpdate))
	mux.HandleFunc("/control/click", s.controlClick)
	mux.HandleFunc("/control/whispers", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"whispers": s.Whispers()})
	})
}

// Whispers answers the private texts, in order.
func (s *Server) Whispers() []Whisper {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.whispers)
}

// userJSON is a user as users.info and users.list answer it; s.mu is held.
func (s *Server) userJSON(u User) map[string]any {
	return map[string]any{
		"id": u.ID, "team_id": s.team, "name": u.Name, "real_name": u.RealName, "is_bot": u.Bot, "deleted": u.Deleted,
		"profile": map[string]any{"display_name": u.DisplayName, "real_name": u.RealName, "image_48": u.Image},
	}
}

// usersList is users.list, with cursor paging of limit users.
func (s *Server) usersList(w http.ResponseWriter, p map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.users))
	for id := range s.users {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	start, _ := strconv.Atoi(p["cursor"])
	limit, _ := strconv.Atoi(p["limit"])
	if limit <= 0 {
		limit = 200
	}
	start = min(start, len(ids))
	end := min(start+limit, len(ids))
	members := []map[string]any{}
	for _, id := range ids[start:end] {
		members = append(members, s.userJSON(s.users[id]))
	}
	next := ""
	if end < len(ids) {
		next = strconv.Itoa(end)
	}
	reply(w, map[string]any{"ok": true, "members": members, "response_metadata": map[string]any{"next_cursor": next}})
}

// postEphemeral is chat.postEphemeral.
func (s *Server) postEphemeral(w http.ResponseWriter, p map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.channels[p["channel"]]
	switch {
	case !ok:
		fail(w, "channel_not_found")
	case p["user"] == "":
		fail(w, "user_not_in_channel")
	case p["text"] == "":
		fail(w, "no_text")
	default:
		s.whispers = append(s.whispers, Whisper{Channel: p["channel"], User: p["user"], Text: p["text"], ThreadTS: p["thread_ts"]})
		reply(w, map[string]any{"ok": true, "message_ts": s.nextTS()})
	}
}

// commandReply is the response address of a command.
func (s *Server) commandReply(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text string `json:"text"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil {
		http.Error(w, "invalid_payload", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.whispers = append(s.whispers, Whisper{User: r.PathValue("user"), Text: req.Text, Command: true})
	s.mu.Unlock()
	_, _ = io.WriteString(w, "ok")
}

// controlCommand types a command: it signs the form and posts it to the
// commands address of the gateway, next to its events address, as Slack
// does:
//
//	POST /control/command {"user","channel","text","signature"}
//
// signature is as in /control/event. It answers {"status", "body"}.
func (s *Server) controlCommand(w http.ResponseWriter, r *http.Request) {
	raw := map[string]string{}
	if json.NewDecoder(r.Body).Decode(&raw) != nil {
		http.Error(w, "not JSON", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	events, secret, team, api := s.eventsURL, s.eventsSecret, s.team, s.URL
	s.mu.Unlock()
	target, ok := strings.CutSuffix(events, "/events")
	if !ok {
		http.Error(w, "no events address: start the fake with --events-url", http.StatusConflict)
		return
	}
	body := url.Values{
		"channel_id": {raw["channel"]}, "trigger_id": {s.trigger(raw["user"])},
		"token": {"fake"}, "team_id": {team}, "user_id": {raw["user"]}, "command": {"/statefs"}, "text": {raw["text"]}, "api_app_id": {"A0FAKE"},
		"response_url": {strings.TrimSuffix(api, "/api/") + "/commands/" + raw["user"]},
	}.Encode()
	status, answer, err := signedPost(r, target+"/commands", "application/x-www-form-urlencoded", secret, raw["signature"], []byte(body))
	if err != nil {
		http.Error(w, "the commands address did not answer: "+err.Error(), http.StatusBadGateway)
		return
	}
	reply(w, map[string]any{"ok": true, "status": status, "body": answer})
}

// signedPost posts a body with Slack's signature. signature is valid (the
// default), forged, stale or none.
func signedPost(r *http.Request, target, contentType, secret, signature string, body []byte) (int, string, error) {
	ts := time.Now()
	if signature == "stale" {
		ts = ts.Add(-10 * time.Minute)
	}
	stamp := strconv.FormatInt(ts.Unix(), 10)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target, strings.NewReader(string(body)))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", contentType)
	if signature == "forged" {
		secret = "not-the-signing-secret"
	}
	if signature != "none" {
		req.Header.Set("X-Slack-Request-Timestamp", stamp)
		req.Header.Set("X-Slack-Signature", sign(secret, stamp, body))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode, string(answer), nil
}
