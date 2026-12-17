package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// slackUser is a user in an answer of users.info. The
// adapter decodes no email address: it does not have the scope to see one.
type slackUser struct {
	ID       string `json:"id"`
	Team     string `json:"team_id"`
	Deleted  bool   `json:"deleted"`
	Bot      bool   `json:"is_bot"`
	Stranger bool   `json:"is_stranger"`
	RealName string `json:"real_name"`
	Profile  struct {
		Display  string `json:"display_name"`
		RealName string `json:"real_name"`
		Image    string `json:"image_48"`
	} `json:"profile"`
}

// person maps a user to core's. team is the workspace that asks.
func (u slackUser) person(team string) core.SlackUser {
	out := core.SlackUser{ID: u.ID, RealName: firstOf(u.Profile.RealName, u.RealName)}
	out.Name = firstOf(u.Profile.Display, out.RealName, u.ID)
	if strings.HasPrefix(u.Profile.Image, "https://") {
		out.Picture = u.Profile.Image
	}
	// USLACKBOT is Slack's own bot, which is_bot does not say.
	out.Outside = u.ID == "" || u.Deleted || u.Bot || u.Stranger || u.ID == "USLACKBOT" || (u.Team != "" && u.Team != team)
	return out
}

func firstOf(names ...string) string {
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			return n
		}
	}
	return ""
}

// maxMemberPages bounds the pages of one read of the members of a channel.
const maxMemberPages = 200

// Members implements core.SlackPeople: conversations.members, page by page.
// Slack takes a limit under 1000, and may answer fewer. A channel that does
// not end is an error, so that nobody is said to be missing from a list that
// was cut.
// A 429 is answered at once, as it is: an admin's page waits for this call.
func (k *Checker) Members(ctx context.Context, botToken, channel string) ([]string, error) {
	c := k.client(botToken)
	form := url.Values{"channel": {channel}, "limit": {"999"}}
	var out []string
	for range maxMemberPages {
		var page struct {
			Members []string `json:"members"`
			Meta    struct {
				Next string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		err := c.call(ctx, "conversations.members", form, nil, &page)
		if isCode(err, missingScope) {
			return nil, fmt.Errorf("slack conversations.members: %w", core.ErrPrivateChannel)
		}
		if err != nil {
			return nil, refused(err)
		}
		out = append(out, page.Members...)
		if page.Meta.Next == "" {
			return out, nil
		}
		form.Set("cursor", page.Meta.Next)
	}
	return nil, fmt.Errorf("slack conversations.members: more than %d pages", maxMemberPages)
}

// User implements core.SlackPeople: users.info. A user whom Slack does not
// show to the app is one that it does not know.
func (k *Checker) User(ctx context.Context, botToken, team, id string) (core.SlackUser, error) {
	var out struct {
		User slackUser `json:"user"`
	}
	if err := k.client(botToken).call(ctx, "users.info", url.Values{"user": {id}}, nil, &out); err != nil {
		if isCode(err, "user_not_visible") {
			return core.SlackUser{}, fmt.Errorf("slack users.info: user_not_visible: %w", core.ErrNotFound)
		}
		return core.SlackUser{}, refused(err)
	}
	if out.User.ID != id {
		return core.SlackUser{}, fmt.Errorf("slack users.info: %w", core.ErrNotFound)
	}
	return out.User.person(team), nil
}

// refused maps a bot token that Slack no longer takes to ErrTokenInvalid,
// as the other calls of the API do.
func refused(err error) error {
	if errors.Is(err, core.ErrAuthRevoked) {
		return fmt.Errorf("%w: Slack did not accept the bot token", core.ErrTokenInvalid)
	}
	return err
}

// Whisper implements core.Whisperer: chat.postEphemeral, which shows text
// to one user of the channel only (the scope chat:write).
func (c *Client) Whisper(ctx context.Context, channel, thread, user, text string) error {
	body := map[string]any{"channel": channel, "user": user, "text": text, "parse": "none", "link_names": false}
	if thread != "" {
		body["thread_ts"] = thread
	}
	return c.call(ctx, "chat.postEphemeral", nil, body, nil)
}

// Replier implements core.Replier: it posts to the response address of a
// Slack command.
type Replier struct {
	apiURL string
	hc     *http.Client
}

// NewReplier builds a Replier. apiURL is the base of the Web API: when it
// is not Slack's (the end to end test), a response address on its host is
// taken too. The client follows no redirect.
func NewReplier(apiURL string) *Replier {
	return &Replier{apiURL: apiURL, hc: &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Reply implements core.Replier. The address holds a key of Slack's, so no
// error quotes it.
func (r *Replier) Reply(ctx context.Context, address, text string) error {
	if !r.slackAddress(address) {
		return errors.New("the response address is not Slack's")
	}
	b, _ := json.Marshal(map[string]any{"response_type": "ephemeral", "replace_original": false, "text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(b))
	if err != nil {
		return errors.New("the response address is not a URL")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := r.hc.Do(req)
	if err != nil {
		return errors.New("the response address did not answer")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the response address answered HTTP %d", resp.StatusCode)
	}
	return nil
}

// slackAddress tells if a response address is Slack's: https on
// hooks.slack.com, or, when the Web API is not Slack's, the API's own
// scheme and host.
func (r *Replier) slackAddress(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.User != nil || u.Host == "" {
		return false
	}
	if u.Scheme == "https" && strings.EqualFold(u.Host, "hooks.slack.com") {
		return true
	}
	api, err := url.Parse(r.apiURL)
	return err == nil && !isSlackHost(api.Hostname()) && u.Scheme == api.Scheme && strings.EqualFold(u.Host, api.Host)
}

// Note implements core.Noter: chat.postMessage of plain text. The core
// escaped & < >; Slack is also told to turn no name into a mention and to
// parse nothing.
func (k *Checker) Note(ctx context.Context, botToken, channel, text string) error {
	_, err := k.client(botToken).Post(ctx, core.OutMessage{Channel: channel, Fallback: text})
	return refused(err)
}

var _ core.Noter = (*Checker)(nil)
