package fakeslack

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
)

// This file is the buttons of the fake Slack: a person who clicks a button
// of a message that the bot posted, and chat.update.

type button struct {
	Type   string `json:"type"`
	Action string `json:"action_id"`
	Text   *text  `json:"text"`
	Style  string `json:"style"`
	Value  string `json:"value"`
}

type actions struct {
	Type     string   `json:"type"`
	Block    string   `json:"block_id"`
	Elements []button `json:"elements"`
}

// buttonsOf answers the buttons of blocks, each with its block. It answers
// an error where Slack refuses them.
func buttonsOf(blocks []any) (all []actions, err error) {
	for _, b := range blocks {
		raw, _ := json.Marshal(b)
		var a actions
		if json.Unmarshal(raw, &a) != nil || a.Type != "actions" {
			continue
		}
		if len(a.Elements) == 0 || len(a.Elements) > 25 {
			return nil, fmt.Errorf("actions has 1 to 25 elements, not %d", len(a.Elements))
		}
		for _, e := range a.Elements {
			if e.Type != "button" || e.Action == "" || e.Text == nil || e.Text.Type != "plain_text" || e.Text.Text == "" || len(e.Text.Text) > 75 ||
				len(e.Value) > 2000 || !slices.Contains([]string{"", "primary", "danger"}, e.Style) {
				return nil, fmt.Errorf("a button that Slack refuses: %+v", e)
			}
		}
		all = append(all, a)
	}
	return all, nil
}

// chatUpdate is chat.update: the bot replaces a message of its own.
func (s *Server) chatUpdate(w http.ResponseWriter, p map[string]string) {
	var blocks []any
	if raw := p["blocks"]; raw != "" && json.Unmarshal([]byte(raw), &blocks) != nil {
		fail(w, "invalid_blocks")
		return
	}
	if _, err := buttonsOf(blocks); err != nil {
		fail(w, "invalid_blocks")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	for _, list := range [][]Message{s.messages[p["channel"]], s.posted} {
		for i := range list {
			if m := &list[i]; m.TS == p["ts"] && m.Channel == p["channel"] && m.BotID == s.botID {
				m.Text, m.Blocks, found = p["text"], blocks, true
			}
		}
	}
	if !found {
		fail(w, "message_not_found")
		return
	}
	reply(w, map[string]any{"ok": true, "channel": p["channel"], "ts": p["ts"]})
}

// Click is the payload of a click of user on the button with the label
// label of a message. It answers an error when the message has no such
// button.
func (s *Server) Click(channel, ts, user, label string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.messages[channel], func(m Message) bool { return m.TS == ts })
	if i < 0 {
		return nil, fmt.Errorf("no message %s in %s", ts, channel)
	}
	all, err := buttonsOf(s.messages[channel][i].Blocks)
	if err != nil {
		return nil, err
	}
	for _, a := range all {
		for _, e := range a.Elements {
			if e.Text.Text != label {
				continue
			}
			return json.Marshal(map[string]any{
				"type": "block_actions", "trigger_id": s.triggerLocked(user), "team": map[string]any{"id": s.team}, "user": map[string]any{"id": user, "team_id": s.team},
				"channel": map[string]any{"id": channel}, "message": map[string]any{"ts": ts},
				"container": map[string]any{"type": "message", "message_ts": ts, "channel_id": channel},
				"actions":   []any{map[string]any{"type": "button", "block_id": a.Block, "action_id": e.Action, "value": e.Value, "action_ts": s.nextTS()}},
			})
		}
	}
	return nil, fmt.Errorf("the message has no button %q", label)
}

// controlClick clicks a button, as a user:
//
//	POST /control/click {"user","channel","ts","button","signature","via"}
//
// It answers {"status","body"}, and 409 when there is no such button.
func (s *Server) controlClick(w http.ResponseWriter, r *http.Request) {
	raw := map[string]string{}
	if json.NewDecoder(r.Body).Decode(&raw) != nil {
		http.Error(w, "not JSON", http.StatusBadRequest)
		return
	}
	payload, err := s.Click(raw["channel"], raw["ts"], raw["user"], raw["button"])
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	s.sendInteraction(w, r, payload, raw)
}

// sendInteraction signs a payload, posts it to the gateway, and answers
// what the gateway answered. ok tells that this was an empty 200. The call
// names the signature, and via "socket" sends on the socket.
func (s *Server) sendInteraction(w http.ResponseWriter, r *http.Request, payload []byte, call map[string]string) (ok bool) {
	if call["via"] == viaSocket {
		return s.replyEnvelope(w, "interactive", json.RawMessage(payload))
	}
	target, secret, found := s.interactions()
	if !found {
		http.Error(w, "the fake has no --events-url", http.StatusConflict)
		return false
	}
	body := url.Values{"payload": {string(payload)}}.Encode()
	status, answer, err := signedPost(r, target, "application/x-www-form-urlencoded", secret, call["signature"], []byte(body))
	if err != nil {
		http.Error(w, "the interactions address did not answer: "+err.Error(), http.StatusBadGateway)
		return false
	}
	reply(w, map[string]any{"ok": true, "status": status, "body": answer})
	return status == http.StatusOK && answer == ""
}
