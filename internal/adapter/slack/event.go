package slack

import (
	"encoding/json"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// Event is what one payload of Slack's Events API says, in the fields the
// bridge reads. Socket Mode (Listener) and the HTTPS events of Add to
// Slack (InboxListener) both read their payloads with ParseEvent, so a
// message maps to core.Message by one piece of code.
type Event struct {
	// Team is the workspace the payload is for.
	Team string
	// Type is the type of the event ("message", "app_uninstalled", ...).
	Type string
	// Message is set for a message event.
	Message *core.Message
	// Revoked is set for app_uninstalled and tokens_revoked: Slack no
	// longer accepts the organization's tokens.
	Revoked bool
	// Time is the event's event_time (zero when the payload has none).
	Time time.Time
}

// ParseEvent reads an events API payload (the body of an event_callback).
// It answers ok false for a payload that is not JSON.
func (c *Client) ParseEvent(payload []byte) (Event, bool) {
	var p struct {
		TeamID    string `json:"team_id"`
		EventTime int64  `json:"event_time"`
		Event     struct {
			Type      string `json:"type"`
			Channel   string `json:"channel"`
			User      string `json:"user"`
			BotID     string `json:"bot_id"`
			Subtype   string `json:"subtype"`
			Text      string `json:"text"`
			TS        string `json:"ts"`
			ThreadTS  string `json:"thread_ts"`
			DeletedTS string `json:"deleted_ts"`
			Previous  struct {
				User string `json:"user"`
			} `json:"previous_message"`
			Files []struct {
				Name string `json:"name"`
			} `json:"files"`
		} `json:"event"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return Event{}, false
	}
	e := p.Event
	out := Event{Team: p.TeamID, Type: e.Type}
	if p.EventTime > 0 {
		out.Time = time.Unix(p.EventTime, 0)
	}
	switch e.Type {
	case "app_uninstalled", "tokens_revoked":
		out.Revoked = true
	case "message":
		m := core.Message{
			Team: p.TeamID, Channel: e.Channel, TS: e.TS, ThreadTS: e.ThreadTS, User: e.User,
			BotID: e.BotID, Subtype: e.Subtype, Text: e.Text,
			Permalink: c.permalink(e.Channel, e.TS, e.ThreadTS),
		}
		for _, f := range e.Files {
			m.Files = append(m.Files, f.Name)
		}
		if e.Subtype == "message_deleted" {
			// The event does not name who deleted the message; the core
			// needs the author of the deleted one.
			m.DeletedTS, m.User, m.Permalink = e.DeletedTS, e.Previous.User, ""
		}
		out.Message = &m
	}
	return out, true
}
