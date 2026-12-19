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
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// ClientConfig configures Client.
type ClientConfig struct {
	// APIURL is the base of the Web API, for example https://slack.com/api
	// (the end to end test points it at test/fakeslack).
	APIURL string
	// BotToken is the xoxb- token. It is never logged and never put in an
	// error.
	BotToken string
	// HTTP is the transport; nil uses a client with a 30 second timeout.
	HTTP *http.Client
	// OnRateLimited is told of each 429 that a history or replies read
	// waited for, with the channel. nil: nobody is told.
	OnRateLimited func(channel string)
	// Sleep waits d or until ctx ends; nil waits on a timer. A test
	// replaces it.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Client implements core.Slack on the Slack Web API.
type Client struct {
	cfg ClientConfig
	hc  *http.Client

	mu      sync.Mutex
	team    string
	bot     string
	baseURL string          // the workspace's URL, from auth.test
	scopes  map[string]bool // what the last answer said that the bot token may do
}

// NewClient builds a Client.
func NewClient(cfg ClientConfig) *Client {
	hc := cfg.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	cfg.APIURL = strings.TrimRight(cfg.APIURL, "/")
	if cfg.OnRateLimited == nil {
		cfg.OnRateLimited = func(string) {}
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleep
	}
	return &Client{cfg: cfg, hc: hc}
}

// response is the part of every answer that the client reads.
type response struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
	Warn  string `json:"warning"`
}

// rejectedCodes are the codes of a message that Slack refuses for good.
var rejectedCodes = map[string]bool{
	"msg_too_long": true, "invalid_blocks": true, "invalid_blocks_format": true,
	"too_many_attachments": true, "no_text": true, "invalid_arguments": true,
}

// revokedCodes are the codes of a token that Slack no longer accepts: it
// was revoked, it expired, or the app was removed from the workspace.
var revokedCodes = map[string]bool{
	"invalid_auth": true, "token_revoked": true, "token_expired": true, "account_inactive": true, "not_authed": true,
}

// call makes one Web API call. A form call sends form values, a JSON call
// sends body. out receives the answer. The errors are core's: a 429 is
// *core.RateLimitError, and "channel_not_found" and "user_not_found" are
// core.ErrNotFound. Every other error names the method and Slack's code.
func (c *Client) call(ctx context.Context, method string, form url.Values, body any, out any) error {
	var req *http.Request
	var err error
	endpoint := c.cfg.APIURL + "/" + method
	if body != nil {
		b, _ := json.Marshal(body)
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
		if err == nil {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
		}
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	}
	if err != nil {
		return fmt.Errorf("slack %s: %w", method, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.BotToken)

	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("slack %s: %w", method, scrub(err, c.cfg.BotToken))
	}
	defer resp.Body.Close()
	c.keepScopes(resp.Header.Get("X-OAuth-Scopes"))

	if resp.StatusCode == http.StatusTooManyRequests {
		secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return &core.RateLimitError{After: time.Duration(secs) * time.Second}
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("slack %s: HTTP %d", method, resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("slack %s: %w", method, err)
	}
	var head response
	if err := json.Unmarshal(raw, &head); err != nil {
		return fmt.Errorf("slack %s: the answer is not JSON", method)
	}
	if !head.OK {
		return codeError(method, head.Error)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("slack %s: unreadable answer: %w", method, err)
		}
	}
	return nil
}

// keepScopes keeps the scopes that Slack names on an answer. A token gets a
// new scope when an admin installs the app again, and stays the same token.
func (c *Client) keepScopes(list string) {
	if list == "" {
		return
	}
	scopes := map[string]bool{}
	for s := range strings.SplitSeq(list, ",") {
		scopes[strings.TrimSpace(s)] = true
	}
	c.mu.Lock()
	c.scopes = scopes
	c.mu.Unlock()
}

// Commands tells if the Slack app has a slash command: its bot token has the
// scope commands. An app made before /statefs existed has none, and nothing
// in it takes a click on a button. False until Slack has answered a call.
func (c *Client) Commands() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.scopes["commands"]
}

// codeError maps Slack's error code to a core error.
func codeError(method, code string) error {
	switch {
	case code == "channel_not_found" || code == "user_not_found" || code == "thread_not_found":
		return fmt.Errorf("slack %s: %s: %w", method, code, core.ErrNotFound)
	case code == "ratelimited" || code == "rate_limited":
		return &core.RateLimitError{After: time.Second}
	case revokedCodes[code]:
		return fmt.Errorf("slack %s: %s: %w", method, code, core.ErrAuthRevoked)
	case rejectedCodes[code]:
		return fmt.Errorf("slack %s: %s: %w", method, code, core.ErrRejected)
	}
	return &codeErr{method: method, code: code}
}

// codeErr is a Slack error code that the bridge has no word for. Its text
// is the same as ever: the method and the code.
type codeErr struct{ method, code string }

func (e *codeErr) Error() string { return "slack " + e.method + ": " + e.code }

// missingScope is Slack's code for a call that needs a scope which the
// workspace has not approved.
const missingScope = "missing_scope"

// isCode tells if err is Slack's error code.
func isCode(err error, code string) bool {
	var e *codeErr
	return errors.As(err, &e) && e.code == code
}

// scrub removes the token from an error text, in case a transport
// error quotes the request.
func scrub(err error, token string) error {
	if token == "" || !strings.Contains(err.Error(), token) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), token, "[token]"))
}

// urlQuery is the query of a URL in a text: up to a space, a quote or
// the end.
var urlQuery = regexp.MustCompile(`(\w+://[^\s"'?]*)\?[^\s"']*`)

// scrubQuery removes the query of every URL in an error text. The Socket
// Mode URL carries a ticket in its query, and a dial error quotes it.
func scrubQuery(err error) error {
	if !urlQuery.MatchString(err.Error()) {
		return err
	}
	return errors.New(urlQuery.ReplaceAllString(err.Error(), "$1?[query removed]"))
}

// identify asks auth.test once and keeps the answer: the workspace, the
// bot and the workspace's URL.
func (c *Client) identify(ctx context.Context) error {
	c.mu.Lock()
	known := c.team != ""
	c.mu.Unlock()
	if known {
		return nil
	}

	var out struct {
		URL    string `json:"url"`
		TeamID string `json:"team_id"`
		UserID string `json:"user_id"`
	}
	if err := c.call(ctx, "auth.test", url.Values{}, nil, &out); err != nil {
		return err
	}
	c.mu.Lock()
	c.team, c.bot, c.baseURL = out.TeamID, out.UserID, out.URL
	c.mu.Unlock()
	return nil
}

// Team implements core.Slack.
func (c *Client) Team(ctx context.Context) (string, error) {
	if err := c.identify(ctx); err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.team, nil
}

// BotUser implements core.Slack.
func (c *Client) BotUser(ctx context.Context) (string, error) {
	if err := c.identify(ctx); err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bot, nil
}

// slackChannel is a channel in an answer.
type slackChannel struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Private   bool   `json:"is_private"`
	Archived  bool   `json:"is_archived"`
	IM        bool   `json:"is_im"`
	MPIM      bool   `json:"is_mpim"`
	ExtShared bool   `json:"is_ext_shared"`
	Pending   bool   `json:"is_pending_ext_shared"`
	Member    bool   `json:"is_member"`
}

func (ch slackChannel) channel() core.Channel {
	return core.Channel{
		ID: ch.ID, Name: ch.Name, Private: ch.Private, Archived: ch.Archived,
		IM: ch.IM, MPIM: ch.MPIM, ExtShared: ch.ExtShared, PendingExtShared: ch.Pending, Member: ch.Member,
	}
}

// Channel implements core.Slack. A private channel needs the scopes
// groups:read and groups:history. A workspace that approved the app before
// it asked for them gets core.ErrPrivateChannel, so the admin is told to
// approve again: without them the bridge would post there and hear nothing.
func (c *Client) Channel(ctx context.Context, id string) (core.Channel, error) {
	var out struct {
		Channel slackChannel `json:"channel"`
	}
	err := c.call(ctx, "conversations.info", url.Values{"channel": {id}}, nil, &out)
	if isCode(err, missingScope) {
		return core.Channel{}, fmt.Errorf("slack conversations.info: %w", core.ErrPrivateChannel)
	}
	if err != nil {
		return core.Channel{}, err
	}
	ch := out.Channel.channel()
	if ch.Private && !ch.IM && !ch.MPIM && c.lacks("groups:read", "groups:history") {
		return core.Channel{}, fmt.Errorf("slack conversations.info: %w", core.ErrPrivateChannel)
	}
	return ch, nil
}

// lacks tells if Slack said what the bot token may do, and one of scopes is
// not in it.
func (c *Client) lacks(scopes ...string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range scopes {
		if c.scopes != nil && !c.scopes[s] {
			return true
		}
	}
	return false
}

// UserHandle implements core.Slack: the display name, else the real
// name, else the user id.
func (c *Client) UserHandle(ctx context.Context, user string) (string, error) {
	var out struct {
		User struct {
			ID       string `json:"id"`
			RealName string `json:"real_name"`
			Profile  struct {
				Display  string `json:"display_name"`
				RealName string `json:"real_name"`
			} `json:"profile"`
		} `json:"user"`
	}
	if err := c.call(ctx, "users.info", url.Values{"user": {user}}, nil, &out); err != nil {
		return "", err
	}
	for _, name := range []string{out.User.Profile.Display, out.User.Profile.RealName, out.User.RealName, user} {
		if name != "" {
			return name, nil
		}
	}
	return user, nil
}

// Post implements core.Slack. A message with Markdown goes as two blocks,
// a context line and a markdown block, and Fallback is the notification
// text. A message without goes as plain text.
func (c *Client) Post(ctx context.Context, m core.OutMessage) (string, error) {
	var out struct {
		TS string `json:"ts"`
	}
	if err := c.call(ctx, "chat.postMessage", nil, messageBody(m), &out); err != nil {
		return "", err
	}
	return out.TS, nil
}

// Update implements core.Slack: chat.update.
func (c *Client) Update(ctx context.Context, ts string, m core.OutMessage) error {
	body := messageBody(m)
	body["ts"] = ts
	for _, k := range []string{"thread_ts", "username", "icon_emoji", "unfurl_links", "unfurl_media"} {
		delete(body, k) // chat.update does not take them
	}
	return c.call(ctx, "chat.update", nil, body, nil)
}

// messageBody is a message as the Web API takes it.
func messageBody(m core.OutMessage) map[string]any {
	body := map[string]any{
		"channel": m.Channel, "text": m.Fallback, "unfurl_links": false, "unfurl_media": false,
		// The core escaped & < >; Slack is also told to turn no name into
		// a mention and to parse nothing (SPEC §4.2).
		"parse": "none", "link_names": false,
	}
	if m.ThreadTS != "" {
		body["thread_ts"] = m.ThreadTS
	}
	if m.Username != "" {
		body["username"] = m.Username
	}
	if m.IconEmoji != "" {
		body["icon_emoji"] = m.IconEmoji
	}
	if m.Markdown != "" {
		blocks := []any{}
		if m.Context != "" {
			blocks = append(blocks, map[string]any{
				"type": "context", "elements": []any{map[string]any{"type": "mrkdwn", "text": m.Context}},
			})
		}
		section := func(text string) map[string]any {
			return map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": text, "verbatim": true}}
		}
		// What statefs says about the action comes before the words of the
		// agent, so that they cannot push it down.
		if m.Action != "" {
			blocks = append(blocks, section(m.Action))
		}
		blocks = append(blocks, map[string]any{"type": "markdown", "text": m.Markdown})
		if m.Decision != "" {
			blocks = append(blocks, section(m.Decision))
		}
		if buttons := decisionButtons(m); buttons != nil {
			blocks = append(blocks, buttons)
		}
		body["blocks"] = blocks
	}
	return body
}

// slackMessage is a message in an answer.
type slackMessage struct {
	User     string `json:"user"`
	BotID    string `json:"bot_id"`
	Subtype  string `json:"subtype"`
	Text     string `json:"text"`
	TS       string `json:"ts"`
	ThreadTS string `json:"thread_ts"`
	// A thread root in history says how many replies it has and the ts
	// of the newest.
	ReplyCount  int    `json:"reply_count"`
	LatestReply string `json:"latest_reply"`
	Files       []struct {
		Name string `json:"name"`
	} `json:"files"`
}

// message maps a Slack message to core's.
func (c *Client) message(channel string, m slackMessage) core.Message {
	out := core.Message{
		Team: c.teamID(), Channel: channel, TS: m.TS, ThreadTS: m.ThreadTS,
		User: m.User, BotID: m.BotID, Subtype: m.Subtype, Text: m.Text,
		Permalink:  c.permalink(channel, m.TS, m.ThreadTS),
		ReplyCount: m.ReplyCount, LatestReply: m.LatestReply,
	}
	for _, f := range m.Files {
		out.Files = append(out.Files, f.Name)
	}
	return out
}

func (c *Client) teamID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.team
}

// permalink builds a message's URL from the workspace URL that auth.test
// gave, as Slack does: archives/<channel>/p<ts without the dot>, and the
// thread for a reply.
func (c *Client) permalink(channel, ts, threadTS string) string {
	c.mu.Lock()
	base := c.baseURL
	c.mu.Unlock()
	if base == "" || ts == "" {
		return ""
	}
	link := strings.TrimRight(base, "/") + "/archives/" + channel + "/p" + strings.ReplaceAll(ts, ".", "")
	if threadTS != "" && threadTS != ts {
		link += "?thread_ts=" + threadTS + "&cid=" + channel
	}
	return link
}

// sleep waits d, or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// listPage is one page of a list method.
type listPage struct {
	Messages []slackMessage `json:"messages"`
	Meta     struct {
		Next string `json:"next_cursor"`
	} `json:"response_metadata"`
	HasMore bool `json:"has_more"`
}

// page reads one page. A 429 waits for Retry-After and asks for the same
// page again, at the same cursor, so a read that needs more pages than
// Slack allows in a minute still finishes.
func (c *Client) page(ctx context.Context, method string, form url.Values) (listPage, error) {
	for {
		var out listPage
		err := c.call(ctx, method, form, nil, &out)
		if !errors.Is(err, core.ErrRateLimited) {
			return out, err
		}
		c.cfg.OnRateLimited(form.Get("channel"))
		if err := c.cfg.Sleep(ctx, core.RetryAfter(err, time.Second)); err != nil {
			return listPage{}, err
		}
	}
}

// pages reads the pages of a list method, following Slack's cursor, and
// answers the messages. It stops when Slack has no more, or when it holds
// max messages and the pages run forward in time: then every message not
// read is newer than those it holds, which are the oldest max. When the
// pages run back in time (the newest first), only the last page holds the
// oldest, so it reads them all.
func (c *Client) pages(ctx context.Context, method string, form url.Values, max int) ([]slackMessage, error) {
	var all []slackMessage
	newest := "" // the newest ts read so far
	forward := false
	for {
		out, err := c.page(ctx, method, form)
		if err != nil {
			return nil, err
		}
		oldest, top := span(out.Messages)
		if len(all) > 0 && oldest != "" && core.TSAfter(oldest, newest) {
			forward = true
		}
		all = append(all, out.Messages...)
		newest = latestTS(newest, top)
		if !out.HasMore || out.Meta.Next == "" || forward && len(all) >= max {
			return all, nil
		}
		form.Set("cursor", out.Meta.Next)
	}
}

// span answers the oldest and the newest ts of a page.
func span(ms []slackMessage) (oldest, newest string) {
	for _, m := range ms {
		if oldest == "" || core.TSAfter(oldest, m.TS) {
			oldest = m.TS
		}
		newest = latestTS(newest, m.TS)
	}
	return oldest, newest
}

func latestTS(a, b string) string {
	if core.TSAfter(b, a) {
		return b
	}
	return a
}

// oldestFirst sorts by ts, oldest first, and cuts to max.
func oldestFirst(ms []core.Message, max int) []core.Message {
	sort.SliceStable(ms, func(a, b int) bool { return core.TSAfter(ms[b].TS, ms[a].TS) })
	if len(ms) > max {
		ms = ms[:max]
	}
	return ms
}

// History implements core.Slack.
func (c *Client) History(ctx context.Context, channel, after string, max int) ([]core.Message, error) {
	if err := c.identify(ctx); err != nil {
		return nil, err
	}
	form := url.Values{"channel": {channel}, "limit": {"200"}, "inclusive": {"false"}}
	if after != "" {
		form.Set("oldest", after)
	}
	raw, err := c.pages(ctx, "conversations.history", form, max)
	if err != nil {
		return nil, err
	}
	var out []core.Message
	for _, m := range raw {
		isReply := m.ThreadTS != "" && m.ThreadTS != m.TS
		if isReply && m.Subtype != "thread_broadcast" {
			continue
		}
		out = append(out, c.message(channel, m))
	}
	return oldestFirst(out, max), nil
}

// Replies implements core.Slack.
func (c *Client) Replies(ctx context.Context, channel, threadTS, after string, max int) ([]core.Message, error) {
	if err := c.identify(ctx); err != nil {
		return nil, err
	}
	form := url.Values{"channel": {channel}, "ts": {threadTS}, "limit": {"200"}, "inclusive": {"false"}}
	if after != "" {
		form.Set("oldest", after)
	}
	raw, err := c.pages(ctx, "conversations.replies", form, max+1) // the root is in it
	if err != nil {
		return nil, err
	}
	var out []core.Message
	for _, m := range raw {
		if m.TS == threadTS {
			continue
		}
		out = append(out, c.message(channel, m))
	}
	return oldestFirst(out, max), nil
}

// openConnection asks for a Socket Mode URL with the app-level token.
func (c *Client) openConnection(ctx context.Context, appToken string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.APIURL+"/apps.connections.open", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+appToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("slack apps.connections.open: %w", scrub(err, appToken))
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return "", &core.RateLimitError{After: time.Duration(secs) * time.Second}
	}
	var out struct {
		response
		URL string `json:"url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", fmt.Errorf("slack apps.connections.open: HTTP %d, not JSON", resp.StatusCode)
	}
	if !out.OK {
		return "", codeError("apps.connections.open", out.Error)
	}
	if err := checkSocketURL(c.cfg.APIURL, out.URL); err != nil {
		return "", fmt.Errorf("slack apps.connections.open: %w", err)
	}
	return out.URL, nil
}

// checkSocketURL tells if the URL that apps.connections.open answered is
// Slack's own: wss:// on slack.com or a host under it. The bridge dials it
// and reads every event it sends as the organization's, so a URL elsewhere
// is refused. When the Web API is not Slack's (the end to end test points
// it at a fake Slack), the socket must be on the API's own host, over ws://
// for an http API and wss:// for an https one. The error never quotes the
// URL: its query is a ticket.
func checkSocketURL(apiURL, socketURL string) error {
	api, err := url.Parse(apiURL)
	if err != nil {
		return errors.New("the Web API URL does not parse")
	}
	u, err := url.Parse(socketURL)
	if err != nil || u.Host == "" || u.User != nil {
		return errors.New("the Socket Mode URL is not a URL with a host")
	}
	if isSlackHost(api.Hostname()) {
		if u.Scheme != "wss" || !isSlackHost(u.Hostname()) {
			return errors.New("the Socket Mode URL is not wss:// on a slack.com host")
		}
		return nil
	}
	want := map[string]string{"http": "ws", "https": "wss"}[api.Scheme]
	if u.Scheme != want || !strings.EqualFold(u.Host, api.Host) {
		return fmt.Errorf("the Socket Mode URL is not %s:// on the Web API's host %s", want, api.Host)
	}
	return nil
}

// isSlackHost tells if host is slack.com or a host under it.
func isSlackHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host == "slack.com" || strings.HasSuffix(host, ".slack.com")
}

// Join implements core.Joiner: conversations.join, which makes the bot a
// member of a public channel (the scope channels:join; SPEC-0003 §5).
func (c *Client) Join(ctx context.Context, channel string) error {
	return c.call(ctx, "conversations.join", url.Values{"channel": {channel}}, nil, &response{})
}
