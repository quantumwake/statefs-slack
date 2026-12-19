package slack

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// The form of /statefs ask (docs/SPEC-0005-agents-in-slack.md §4).

// askCallback names the form in what Slack sends back.
const askCallback = "statefs_ask"

func plainText(s string) map[string]any { return map[string]any{"type": "plain_text", "text": s} }

// OpenAsk implements core.AskForms: views.open, which needs no scope. The
// list of agents is a static_select: the person types some letters, and
// Slack shows the names that match. The channel goes in private_metadata,
// which Slack gives back and the person cannot change.
func (k *Checker) OpenAsk(ctx context.Context, botToken, trigger string, f core.AskForm) error {
	var options []map[string]any
	pick := map[string]any{"type": "static_select", "action_id": core.AskFieldAgent, "placeholder": plainText("Type some letters of the name")}
	for _, a := range f.Agents[:min(len(f.Agents), core.MaxAskAgents)] {
		o := map[string]any{"text": plainText(core.AgentLabel(f.Agents, a)), "value": a.Session, "description": plainText("Active " + core.Ago(f.Now.Sub(a.LastActive)))}
		options = append(options, o)
		if a.Session == f.Session {
			pick["initial_option"] = o
		}
	}
	pick["options"] = options
	text := map[string]any{"type": "plain_text_input", "action_id": core.AskFieldText, "multiline": true, "max_length": core.MaxAskText}
	if f.Text != "" {
		text["initial_value"] = f.Text
	}
	// The field to fill first has the cursor.
	if f.Session == "" {
		pick["focus_on_load"] = true
	} else {
		text["focus_on_load"] = true
	}
	view := map[string]any{
		"type": "modal", "callback_id": askCallback, "private_metadata": f.Channel,
		"title": plainText("Ask an agent"), "submit": plainText("Send"), "close": plainText("Cancel"),
		"blocks": []any{
			map[string]any{"type": "input", "block_id": core.AskFieldAgent, "label": plainText("Agent"), "element": pick},
			map[string]any{"type": "input", "block_id": core.AskFieldText, "label": plainText("Question"), "element": text,
				"hint": plainText("Everybody in the channel sees the question. The agent answers in its thread.")},
		},
	}
	return refused(k.client(botToken).call(ctx, "views.open", nil, map[string]any{"trigger_id": trigger, "view": view}, nil))
}

// ReadAsk implements core.AskForms.
func (k *Checker) ReadAsk(payload []byte) (a core.Ask, ok bool) {
	var p struct {
		Type string `json:"type"`
		Team struct {
			ID string `json:"id"`
		} `json:"team"`
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		View struct {
			ID       string `json:"id"`
			Callback string `json:"callback_id"`
			Metadata string `json:"private_metadata"`
			State    struct {
				Values map[string]map[string]struct {
					Value    string `json:"value"`
					Selected struct {
						Value string `json:"value"`
					} `json:"selected_option"`
				} `json:"values"`
			} `json:"state"`
		} `json:"view"`
	}
	if json.Unmarshal(payload, &p) != nil || p.Type != "view_submission" || p.View.Callback != askCallback {
		return core.Ask{}, false
	}
	v := p.View.State.Values
	return core.Ask{
		ID: p.View.ID, Team: p.Team.ID, Channel: p.View.Metadata, User: p.User.ID,
		Session: v[core.AskFieldAgent][core.AskFieldAgent].Selected.Value, Text: v[core.AskFieldText][core.AskFieldText].Value,
	}, true
}

// The buttons of a question that asks for an approval (SPEC-0006 and
// SPEC-0010). Each holds the event id of the question. Approve holds the mark of
// the action too, after a dot.
const (
	decisionBlock = "statefs_decision"
	approveButton = "approve"
	refuseButton  = "refuse"
	revokeButton  = "revoke"
)

// decisionButtons answers the buttons of a message, or nil. Slack has no
// button that is shown and cannot be clicked, so a question that nobody can
// approve has only Refuse.
func decisionButtons(m core.OutMessage) map[string]any {
	button := func(action, label, style, question string) map[string]any {
		return map[string]any{"type": "button", "action_id": action, "text": plainText(label), "style": style, "value": question}
	}
	var buttons []any
	if m.Buttons != "" && !m.NoApprove {
		value := m.Buttons
		if m.Shown != "" {
			value += "." + m.Shown
		}
		buttons = append(buttons, button(approveButton, "Approve", "primary", value))
	}
	if m.Buttons != "" {
		buttons = append(buttons, button(refuseButton, "Refuse", "danger", m.Buttons))
	}
	if m.Revoke != "" {
		buttons = append(buttons, button(revokeButton, "Revoke", "danger", m.Revoke))
	}
	if buttons == nil {
		return nil
	}
	return map[string]any{"type": "actions", "block_id": decisionBlock, "elements": buttons}
}

// refuseCallback names the form that Refuse opens.
const refuseCallback = "statefs_refuse"

// refusing is the question that a form refuses. It goes in private_metadata,
// which Slack gives back and the person cannot change.
type refusing struct {
	Channel  string `json:"channel"`
	TS       string `json:"ts"`
	Question string `json:"question"`
}

// OpenRefuse implements core.AskForms. The reason is optional: nobody must be
// stopped from refusing.
func (k *Checker) OpenRefuse(ctx context.Context, botToken string, d core.Decision) error {
	about, err := json.Marshal(refusing{Channel: d.Channel, TS: d.TS, Question: d.Question})
	if err != nil {
		return err
	}
	view := map[string]any{
		"type": "modal", "callback_id": refuseCallback, "private_metadata": string(about),
		"title": plainText("Refuse"), "submit": plainText("Refuse"), "close": plainText("Cancel"),
		"blocks": []any{
			map[string]any{"type": "input", "block_id": core.AskFieldText, "label": plainText("Reason"), "optional": true,
				"element": map[string]any{"type": "plain_text_input", "action_id": core.AskFieldText, "multiline": true, "max_length": core.MaxReason, "focus_on_load": true},
				"hint":    plainText("The agent gets the reason, and everybody in the channel sees it.")},
		},
	}
	return refused(k.client(botToken).call(ctx, "views.open", nil, map[string]any{"trigger_id": d.Trigger, "view": view}, nil))
}

// ReadRefusal implements core.AskForms: the sent form of OpenRefuse.
func (k *Checker) ReadRefusal(payload []byte) (core.Decision, bool) {
	var p struct {
		Type string `json:"type"`
		Team struct {
			ID string `json:"id"`
		} `json:"team"`
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		View struct {
			ID       string `json:"id"`
			Callback string `json:"callback_id"`
			Metadata string `json:"private_metadata"`
			State    struct {
				Values map[string]map[string]struct {
					Value string `json:"value"`
				} `json:"values"`
			} `json:"state"`
		} `json:"view"`
	}
	var about refusing
	if json.Unmarshal(payload, &p) != nil || p.Type != "view_submission" || p.View.Callback != refuseCallback || p.View.ID == "" ||
		json.Unmarshal([]byte(p.View.Metadata), &about) != nil {
		return core.Decision{}, false
	}
	return core.Decision{
		ID:   strings.Join([]string{p.Team.ID, "refuse", p.View.ID}, "/"),
		Team: p.Team.ID, Channel: about.Channel, TS: about.TS, User: p.User.ID, Question: about.Question,
		Decided: core.DecisionRefused, Reason: p.View.State.Values[core.AskFieldText][core.AskFieldText].Value,
	}, true
}

// ReadDecision implements core.AskForms: the block_actions of a button.
func (k *Checker) ReadDecision(payload []byte) (core.Decision, bool) {
	var p struct {
		Type    string `json:"type"`
		Trigger string `json:"trigger_id"`
		Team    struct {
			ID string `json:"id"`
		} `json:"team"`
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
		Message struct {
			TS string `json:"ts"`
		} `json:"message"`
		Actions []struct {
			Action string `json:"action_id"`
			Block  string `json:"block_id"`
			Value  string `json:"value"`
			TS     string `json:"action_ts"`
		} `json:"actions"`
	}
	if json.Unmarshal(payload, &p) != nil || p.Type != "block_actions" || len(p.Actions) != 1 || p.Actions[0].Block != decisionBlock {
		return core.Decision{}, false
	}
	a := p.Actions[0]
	decided, ok := map[string]string{approveButton: core.DecisionApproved, refuseButton: core.DecisionRefused, revokeButton: core.DecisionRevoked}[a.Action]
	if !ok || a.TS == "" {
		return core.Decision{}, false
	}
	question, shown, _ := strings.Cut(a.Value, ".")
	return core.Decision{
		ID:   strings.Join([]string{p.Team.ID, p.Channel.ID, p.Message.TS, p.User.ID, a.Action, a.TS}, "/"),
		Team: p.Team.ID, Channel: p.Channel.ID, TS: p.Message.TS, User: p.User.ID, Question: question, Shown: shown, Decided: decided, Trigger: p.Trigger,
	}, true
}

var _ core.AskForms = (*Checker)(nil)
