package fakeslack

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// This file is the forms (modals) of the fake Slack: views.open, with the
// limits that Slack has for the parts the gateway uses, and a person who
// fills in the form and sends it.

// Form is an open form.
type Form struct {
	ID   string
	User string
	View View
	// Raw is the view as the gateway sent it.
	Raw json.RawMessage
}

type text struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Option is a choice of a list.
type Option struct {
	Text        text   `json:"text"`
	Value       string `json:"value"`
	Description *text  `json:"description"`
}

// View is a modal as views.open takes it.
type View struct {
	Type     string `json:"type"`
	Callback string `json:"callback_id"`
	Metadata string `json:"private_metadata"`
	Title    *text  `json:"title"`
	Submit   *text  `json:"submit"`
	Close    *text  `json:"close"`
	Blocks   []struct {
		Type    string `json:"type"`
		ID      string `json:"block_id"`
		Label   *text  `json:"label"`
		Option  bool   `json:"optional"`
		Element struct {
			Type    string   `json:"type"`
			Action  string   `json:"action_id"`
			Options []Option `json:"options"`
			Initial *Option  `json:"initial_option"`
			Value   string   `json:"initial_value"`
			Max     int      `json:"max_length"`
		} `json:"element"`
	} `json:"blocks"`
}

// check answers why Slack refuses the view ("" when it does not).
func (v View) check() string {
	short := func(t *text, most int) bool {
		return t != nil && t.Type == "plain_text" && t.Text != "" && len([]rune(t.Text)) <= most
	}
	switch {
	case v.Type != "modal" || !short(v.Title, 24) || !short(v.Submit, 24) || !short(v.Close, 24):
		return "a modal needs a title, submit and close of at most 24 characters"
	case len(v.Blocks) == 0 || len(v.Blocks) > 100 || len(v.Metadata) > 3000:
		return "the size of the view is wrong"
	}
	for _, b := range v.Blocks {
		e := b.Element
		if b.Type != "input" || b.ID == "" || !short(b.Label, 2000) || e.Action == "" {
			return "an input needs a block_id, a label and an action_id"
		}
		switch e.Type {
		case "plain_text_input":
			if e.Max > 3000 || len([]rune(e.Value)) > max(e.Max, 1) {
				return "the text of an input is too long"
			}
		case "static_select":
			if len(e.Options) == 0 || len(e.Options) > 100 {
				return fmt.Sprintf("a list has 1 to 100 options, not %d", len(e.Options))
			}
			for _, o := range e.Options {
				if !short(&o.Text, 75) || o.Value == "" || len(o.Value) > 150 || (o.Description != nil && !short(o.Description, 75)) {
					return "an option is too long or empty: " + o.Text.Text
				}
			}
			if e.Initial != nil && !slices.ContainsFunc(e.Options, func(o Option) bool { return o.Value == e.Initial.Value && o.Text == e.Initial.Text }) {
				return "initial_option is not one of the options"
			}
		default:
			return "unknown element " + e.Type
		}
	}
	return ""
}

// trigger makes a trigger for what a user does: a command, or a click.
func (s *Server) trigger(user string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.triggerLocked(user)
}

func (s *Server) triggerLocked(user string) string {
	if s.triggers == nil {
		s.triggers, s.forms = map[string]string{}, map[string]Form{}
	}
	id := "trig." + s.nextTS()
	s.triggers[id] = user
	return id
}

// Trigger makes a trigger_id of a user: what Slack sends with a command.
func (s *Server) Trigger(user string) string { return s.trigger(user) }

// FormOf answers the form that a user has open.
func (s *Server) FormOf(user string) (Form, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.forms[user]
	return f, ok
}

// viewsOpen is views.open. A trigger works once.
func (s *Server) viewsOpen(w http.ResponseWriter, p map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	user, ok := s.triggers[p["trigger_id"]]
	if !ok {
		fail(w, "invalid_trigger_id")
		return
	}
	var v View
	if json.Unmarshal([]byte(p["view"]), &v) != nil || v.check() != "" {
		fail(w, "invalid_arguments: "+v.check())
		return
	}
	delete(s.triggers, p["trigger_id"])
	f := Form{ID: "V" + strings.ReplaceAll(s.nextTS(), ".", ""), User: user, View: v, Raw: json.RawMessage(p["view"])}
	s.forms[user] = f
	reply(w, map[string]any{"ok": true, "view": map[string]any{"id": f.ID}})
}

// Submission is the payload of a form that its user sends, with the option
// whose label is agent and the text. It answers an error when the form has
// no such option.
func (f Form) Submission(team, agent, message string) ([]byte, error) {
	values := map[string]any{}
	for _, b := range f.View.Blocks {
		e := b.Element
		one := map[string]any{"type": e.Type}
		if e.Type == "static_select" {
			i := slices.IndexFunc(e.Options, func(o Option) bool { return o.Text.Text == agent })
			if i < 0 {
				return nil, fmt.Errorf("the form has no option %q", agent)
			}
			one["selected_option"] = e.Options[i]
		} else {
			if message == "" && !b.Option {
				return nil, fmt.Errorf("Slack does not send the form: %s is empty", b.ID)
			}
			one["value"] = message
		}
		values[b.ID] = map[string]any{e.Action: one}
	}
	return json.Marshal(map[string]any{
		"type": "view_submission", "team": map[string]any{"id": team}, "user": map[string]any{"id": f.User, "team_id": team},
		"view": map[string]any{"id": f.ID, "type": "modal", "callback_id": f.View.Callback, "private_metadata": f.View.Metadata, "state": map[string]any{"values": values}},
	})
}

// controlForm sends the form that a user has open:
//
//	POST /control/form {"user","agent","text","signature","via"}
//
// It answers {"status","body"}. The form closes when the gateway answers an
// empty 200, as in Slack; "options" are the labels of the list.
func (s *Server) controlForm(w http.ResponseWriter, r *http.Request) {
	raw := map[string]string{}
	if json.NewDecoder(r.Body).Decode(&raw) != nil {
		http.Error(w, "not JSON", http.StatusBadRequest)
		return
	}
	f, ok := s.FormOf(raw["user"])
	if !ok {
		http.Error(w, "the user has no open form", http.StatusConflict)
		return
	}
	s.mu.Lock()
	team := s.team
	s.mu.Unlock()
	payload, err := f.Submission(team, raw["agent"], raw["text"])
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if s.sendInteraction(w, r, payload, raw) {
		s.mu.Lock()
		delete(s.forms, raw["user"])
		s.mu.Unlock()
	}
}

// interactions answers the gateway's address for forms and buttons, and the
// signing secret.
func (s *Server) interactions() (target, secret string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	target, ok = strings.CutSuffix(s.eventsURL, "/events")
	return target + "/interactions", s.eventsSecret, ok
}
