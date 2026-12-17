package slack

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// CheckerConfig configures Checker.
type CheckerConfig struct {
	// APIURL is the base of the Web API (https://slack.com/api).
	APIURL string
	// HTTP is the transport; nil uses a client with a 30 second timeout.
	HTTP *http.Client
}

// Checker implements core.SlackCheck: it asks Slack about the tokens of
// an organization before the gateway stores them (docs/SPEC-0002-hosted.md
// §3). It holds no token; each call gets its tokens and drops them. A
// token is never logged, put in an error or returned.
type Checker struct{ cfg CheckerConfig }

// NewChecker builds a Checker.
func NewChecker(cfg CheckerConfig) *Checker {
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	return &Checker{cfg: cfg}
}

func (k *Checker) client(bot string) *Client {
	return NewClient(ClientConfig{APIURL: k.cfg.APIURL, BotToken: bot, HTTP: k.cfg.HTTP})
}

// Check implements core.SlackCheck: auth.test with the bot token, the
// check that both tokens are of one Slack app, then apps.connections.open
// with the app-level token (the URL it answers is checked, not dialled, so
// no connection opens).
func (k *Checker) Check(ctx context.Context, botToken, appToken string) (core.TeamInfo, error) {
	c := k.client(botToken)
	who, err := k.authTest(ctx, c)
	if err != nil {
		return core.TeamInfo{}, err
	}
	if err := sameApp(ctx, c, who.BotID, appToken); err != nil {
		return core.TeamInfo{}, err
	}
	if _, err := c.openConnection(ctx, appToken); err != nil {
		if errors.Is(err, core.ErrAuthRevoked) {
			return core.TeamInfo{}, fmt.Errorf("%w: Slack did not accept the app-level token", core.ErrTokenInvalid)
		}
		var code *codeErr
		if errors.As(err, &code) {
			return core.TeamInfo{}, fmt.Errorf("%w: Slack answered %s", core.ErrSocketModeOff, code.code)
		}
		return core.TeamInfo{}, err
	}
	return core.TeamInfo{TeamID: who.TeamID, TeamName: who.Team, BotUserID: who.UserID}, nil
}

// CheckBot implements core.SlackCheck: auth.test with the bot token alone,
// for an organization that Add to Slack installed.
func (k *Checker) CheckBot(ctx context.Context, botToken string) (core.TeamInfo, error) {
	who, err := k.authTest(ctx, k.client(botToken))
	if err != nil {
		return core.TeamInfo{}, err
	}
	return core.TeamInfo{TeamID: who.TeamID, TeamName: who.Team, BotUserID: who.UserID}, nil
}

type whoAnswer struct {
	TeamID string `json:"team_id"`
	Team   string `json:"team"`
	UserID string `json:"user_id"`
	BotID  string `json:"bot_id"`
}

// authTest asks Slack who a bot token is; a token that Slack refuses is
// ErrTokenInvalid.
func (k *Checker) authTest(ctx context.Context, c *Client) (whoAnswer, error) {
	var who whoAnswer
	if err := c.call(ctx, "auth.test", url.Values{}, nil, &who); err != nil {
		if errors.Is(err, core.ErrAuthRevoked) {
			return who, fmt.Errorf("%w: Slack did not accept the bot token", core.ErrTokenInvalid)
		}
		return who, err
	}
	return who, nil
}

// appTokenShape is Slack's app-level token: xapp-<version>-<app id>-….
// Slack has no API that answers the app of an app-level token (auth.test
// refuses one), so its own text is the only place the app id is.
var appTokenShape = regexp.MustCompile(`^xapp-\d+-(A[A-Z0-9]{2,})-`)

// sameApp checks that the bot token and the app-level token are of one
// Slack app: the app of the bot (bots.info of the bot that auth.test
// named) and the app id in the app-level token. An app-level token whose
// app id cannot be read is not compared (SPEC-0002 §10); the Socket Mode
// listener still drops every event of another workspace.
func sameApp(ctx context.Context, c *Client, botID, appToken string) error {
	m := appTokenShape.FindStringSubmatch(appToken)
	if m == nil {
		return nil
	}
	var info struct {
		Bot struct {
			AppID string `json:"app_id"`
		} `json:"bot"`
	}
	if botID == "" {
		return fmt.Errorf("%w: Slack named no bot for the bot token, so it cannot be checked against the app-level token", core.ErrTokenInvalid)
	}
	if err := c.call(ctx, "bots.info", url.Values{"bot": {botID}}, nil, &info); err != nil {
		return fmt.Errorf("%w: could not read the bot's app (%v)", core.ErrTokenInvalid, err)
	}
	if info.Bot.AppID != m[1] {
		return fmt.Errorf("%w: the bot token and the app-level token are not of the same Slack app", core.ErrTokenInvalid)
	}
	return nil
}

// channelTypes are the channels that the bridge can link.
const channelTypes = "public_channel,private_channel"

// BotChannels implements core.SlackCheck: users.conversations, which lists
// only the channels that the bot is in. The number of calls goes with those,
// not with the size of the workspace. A workspace that approved the app
// before it could read private channels refuses that type; its public
// channels are still listed. Slack documents two codes for a type that the
// scopes do not allow: missing_scope and invalid_types.
func (k *Checker) BotChannels(ctx context.Context, botToken string) ([]core.Channel, error) {
	c := k.client(botToken)
	out, err := botChannels(ctx, c, channelTypes)
	if isCode(err, missingScope) || isCode(err, "invalid_types") {
		out, err = botChannels(ctx, c, "public_channel")
	}
	return out, refused(err)
}

func botChannels(ctx context.Context, c *Client, types string) ([]core.Channel, error) {
	form := url.Values{"types": {types}, "exclude_archived": {"true"}, "limit": {"200"}}
	var out []core.Channel
	for range 50 { // 50 pages of 200 channels: more than anyone links
		var page struct {
			Channels []slackChannel `json:"channels"`
			Meta     struct {
				Next string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := c.call(ctx, "users.conversations", form, nil, &page); err != nil {
			return nil, err
		}
		for _, ch := range page.Channels {
			if ch.Archived {
				continue
			}
			ch.Member = true // Slack lists the bot's own channels, and does not say so on each
			out = append(out, ch.channel())
		}
		if page.Meta.Next == "" {
			break
		}
		form.Set("cursor", page.Meta.Next)
	}
	return out, nil
}

// Channel implements core.SlackCheck: conversations.info.
func (k *Checker) Channel(ctx context.Context, botToken, id string) (core.Channel, error) {
	ch, err := k.client(botToken).Channel(ctx, id)
	return ch, refused(err)
}
