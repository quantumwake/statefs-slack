package slack

import (
	"context"
	"encoding/json"
	"errors"
	"runtime/debug"
	"time"

	"github.com/coder/websocket"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// What people do in a workspace that has its own Slack app: Slack sends
// /statefs, the form of /statefs ask and a click on Approve or Refuse on the
// Socket Mode connection, with the same payloads that the statefs Slack app
// gets over HTTPS. The answer goes back in the ack.

// Desk does what a person asks for with a command, a form or a button
// (core.PeopleDesk).
type Desk interface {
	Command(ctx context.Context, c core.SlackCommand) (string, error)
	Click(ctx context.Context, payload []byte) (handled bool, err error)
	SendAsk(ctx context.Context, payload []byte) (field, why string, err error)
}

// The envelopes that hold what a person did.
const (
	envCommand     = "slash_commands"
	envInteractive = "interactive"
)

const (
	// answerIn bounds the work for one envelope: Slack waits 3 seconds for
	// the ack, and then tells the person that the app did not answer.
	answerIn = 2500 * time.Millisecond
	// maxAnswers bounds the envelopes of people that are done at one time.
	maxAnswers = 8
)

const (
	tryAgain   = "statefs could not do this now. Try again in a minute."
	noDeskText = "`/statefs` is not set up on this statefs bridge. The mirror of the channel works."
)

func private(text string) any {
	return map[string]string{"response_type": "ephemeral", "text": text}
}

func wrongField(field, why string) any {
	return map[string]any{"response_action": "errors", "errors": map[string]string{field: why}}
}

// busy is the answer to an envelope that nothing has room for.
func busy(kind string) any {
	if kind == envCommand {
		return private(tryAgain)
	}
	return wrongField(core.AskFieldText, tryAgain)
}

// ack acks an envelope, with an answer for the person when there is one.
func (l *Listener) ack(ctx context.Context, conn *websocket.Conn, env envelope, answer any) {
	out := map[string]any{"envelope_id": env.EnvelopeID}
	if answer != nil && env.Answers {
		out["payload"] = answer
	}
	b, _ := json.Marshal(out)
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil && ctx.Err() == nil {
		l.cfg.Log.Warn("socket mode: an answer for a person could not be sent", "type", env.Type, "err", err)
	}
}

// answer does what a person asked for, and acks with the answer. An envelope
// of a workspace other than team is dropped, and logged. A click that could
// not be stored gets no ack, so Slack shows the failure at the button.
func (l *Listener) answer(ctx context.Context, conn *websocket.Conn, env envelope, team string) {
	work, cancel := context.WithTimeout(ctx, answerIn)
	defer cancel()
	answer, done := l.serve(work, env, team)
	if done {
		l.ack(ctx, conn, env, answer)
	}
}

// serve answers what the ack holds for the person (nil: nothing), and done
// false when there must be no ack.
func (l *Listener) serve(ctx context.Context, env envelope, team string) (answer any, done bool) {
	defer func() {
		if p := recover(); p != nil {
			l.cfg.Log.Error("socket mode: a command, a form or a click panicked", "type", env.Type, "panic", p, "stack", string(debug.Stack()))
			answer, done = busy(env.Type), true
		}
	}()
	var p struct {
		TeamID      string `json:"team_id"` // of a command
		ChannelID   string `json:"channel_id"`
		UserID      string `json:"user_id"`
		Text        string `json:"text"`
		ResponseURL string `json:"response_url"`
		TriggerID   string `json:"trigger_id"`
		Team        struct {
			ID string `json:"id"` // of a form or a click
		} `json:"team"`
	}
	if json.Unmarshal(env.Payload, &p) != nil {
		l.cfg.Log.Warn("socket mode: an envelope is not readable and was dropped", "type", env.Type)
		return nil, true
	}
	from := p.TeamID
	if env.Type == envInteractive {
		from = p.Team.ID
	}
	if from != team {
		l.cfg.Log.Warn("socket mode: an envelope of another workspace was dropped", "team", from, "want", team, "type", env.Type)
		return nil, true
	}
	if env.Type == envInteractive {
		return l.serveForm(ctx, env.Payload)
	}
	if l.cfg.Desk == nil {
		return private(noDeskText), true
	}
	text, err := l.cfg.Desk.Command(ctx, core.SlackCommand{
		Team: p.TeamID, Channel: p.ChannelID, User: p.UserID, Text: p.Text, ReplyURL: p.ResponseURL, Trigger: p.TriggerID,
	})
	switch {
	case err != nil:
		l.cfg.Log.Error("socket mode: a command failed", "err", err)
		return private(tryAgain), true
	case text == "": // a form opened
		return nil, true
	}
	return private(text), true
}

// serveForm does a click on Approve or Refuse, or a sent form. No answer
// closes the form; a failure keeps it open with the person's words in it.
func (l *Listener) serveForm(ctx context.Context, payload []byte) (answer any, done bool) {
	if l.cfg.Desk == nil {
		return nil, true
	}
	if handled, err := l.cfg.Desk.Click(ctx, payload); handled {
		if err != nil {
			l.cfg.Log.Error("socket mode: a click on a button did not count", "err", err)
		}
		return nil, err == nil
	}
	field, why, err := l.cfg.Desk.SendAsk(ctx, payload)
	switch {
	case errors.Is(err, core.ErrBadInput):
		l.cfg.Log.Warn("socket mode: a form was refused", "err", err)
		return nil, true
	case err != nil:
		l.cfg.Log.Error("socket mode: a question could not be stored", "err", err)
		field, why = core.AskFieldText, tryAgain
	}
	if why == "" {
		return nil, true
	}
	return wrongField(field, why), true
}
