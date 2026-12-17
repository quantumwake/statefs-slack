package fakeslack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Channel is a channel of the fake workspace.
type Channel struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Private    bool   `json:"is_private"`
	Archived   bool   `json:"is_archived"`
	IM         bool   `json:"is_im"`
	MPIM       bool   `json:"is_mpim"`
	ExtShared  bool   `json:"is_ext_shared"`
	PendingExt bool   `json:"is_pending_ext_shared"`
	Member     bool   `json:"is_member"`
}

// Message is a message of a channel, in Slack's JSON.
type Message struct {
	Type      string `json:"type"`
	Channel   string `json:"channel,omitempty"`
	User      string `json:"user,omitempty"`
	BotID     string `json:"bot_id,omitempty"`
	Username  string `json:"username,omitempty"`
	Subtype   string `json:"subtype,omitempty"`
	Text      string `json:"text"`
	TS        string `json:"ts"`
	ThreadTS  string `json:"thread_ts,omitempty"`
	Files     []File `json:"files,omitempty"`
	IconEmoji string `json:"icon_emoji,omitempty"`
	Blocks    []any  `json:"blocks,omitempty"`
	// A thread root in history: its replies, as Slack says them.
	ReplyCount  int    `json:"reply_count,omitempty"`
	LatestReply string `json:"latest_reply,omitempty"`
}

// File is a file of a message.
type File struct {
	Name string `json:"name"`
}

// User is a user of the workspace.
type User struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	RealName    string `json:"real_name"`
	DisplayName string `json:"display_name"`
	Image       string `json:"image_48,omitempty"`
	Bot         bool   `json:"is_bot,omitempty"`
	Deleted     bool   `json:"deleted,omitempty"`
}

// Server is the fake Slack.
type Server struct {
	// URL is the base of the Web API, ending in /api/, for the bridge's
	// slack.apiURL.
	URL string

	team, teamURL, botUser, botID string
	teamName, prefix              string // the workspace's name; the path prefix a Hub serves it under

	botRevoked bool // the bot token answers token_revoked
	socketOff  bool // apps.connections.open answers Socket Mode is off

	mu        sync.Mutex
	channels  map[string]Channel
	users     map[string]User
	messages  map[string][]Message
	last      int64 // the last ts, in microseconds
	postFail  []postFault
	posted    []Message
	whispers  []Whisper
	triggers  map[string]string // trigger → user
	forms     map[string]Form   // user → the form that is open
	conn      *websocket.Conn
	connCtx   context.Context
	envelopes int
	acked     map[string]bool
	sent      map[string]bool
	waiting   map[string]chan string // envelope → who waits for its ack (envelope.go)
	scopes    string                 // the scopes of the bot token
	members   map[string][]string    // channel → its people; none: everyone
	connected int                    // connections made so far
	closed    bool
	stalled   bool           // new connections send hello, then never read (no pongs)
	calls     map[string]int // Web API method → calls

	// Add to Slack (oauth.go): the app's OAuth credentials, the codes it
	// handed out, and where it sends signed events.
	slug         string
	oauthID      string
	oauthSecret  string
	codes        map[string]bool
	codeN        int
	denyNext     bool
	eventsURL    string
	eventsSecret string

	srv *httptest.Server
}

type postFault struct {
	kind  string // "rate" or an error code
	after int
}

// New makes a Server. With addr "" it listens on a free local port (for
// tests); NewHandler gives the handler to serve elsewhere.
func New() *Server {
	s := NewHandlerServer()
	s.srv = httptest.NewServer(s.Handler())
	s.setBase(s.srv.URL)
	return s
}

// NewHandlerServer makes a Server with no listener of its own. Call
// SetBase once the address is known, and serve Handler.
func NewHandlerServer() *Server {
	return &Server{
		team: "T0FAKE", botUser: "U0BOT", botID: "B0BOT",
		channels: map[string]Channel{}, users: map[string]User{},
		messages: map[string][]Message{}, acked: map[string]bool{}, sent: map[string]bool{},
		waiting: map[string]chan string{}, scopes: "channels:read,channels:history,groups:read,groups:history,chat:write,chat:write.customize,users:read,commands",
		members: map[string][]string{}, calls: map[string]int{}, codes: map[string]bool{}, slug: "fake",
	}
}

// SetBase tells the server its own base URL, for the URLs it hands out.
func (s *Server) SetBase(base string) { s.setBase(base) }

func (s *Server) setBase(base string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	base = strings.TrimRight(base, "/")
	s.URL = base + "/api/"
	s.teamURL = base + "/"
}

// SetTeam names the workspace: its id and its display name.
func (s *Server) SetTeam(id, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.team, s.teamName = id, name
}

// SetPrefix tells the server the path prefix it is served under (a Hub
// serves each workspace under /t/<slug>), so the socket URL it hands out
// is reachable.
func (s *Server) SetPrefix(prefix string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prefix = strings.TrimRight(prefix, "/")
}

// RevokeBot makes every Web API call with the bot token answer
// token_revoked, as Slack does after the app's tokens are revoked.
func (s *Server) RevokeBot() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.botRevoked = true
}

// SetSocketMode turns Socket Mode of the app on or off. While off,
// apps.connections.open is refused.
func (s *Server) SetSocketMode(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.socketOff = !on
}

// Uninstall sends an app_uninstalled event over the socket, as Slack does
// when the app is removed from the workspace.
func (s *Server) Uninstall() { s.lifecycle("app_uninstalled") }

// Lifecycle sends an events API envelope whose event has the given type,
// for example tokens_revoked.
func (s *Server) Lifecycle(kind string) { s.lifecycle(kind) }

// lifecycle sends an events API envelope with an event of the given type.
func (s *Server) lifecycle(kind string) {
	s.mu.Lock()
	c, ctx := s.conn, s.connCtx
	if c == nil {
		s.mu.Unlock()
		return
	}
	s.envelopes++
	id := "env-" + strconv.Itoa(s.envelopes)
	s.sent[id] = true
	team := s.team
	s.mu.Unlock()
	env := map[string]any{
		"envelope_id": id, "type": "events_api", "accepts_response_payload": false,
		"payload": map[string]any{
			"token": "fake", "team_id": team, "type": "event_callback", "event_id": "Ev" + id, "event_time": time.Now().Unix(),
			"event": map[string]any{"type": kind},
		},
	}
	b, _ := json.Marshal(env)
	_ = c.Write(ctx, websocket.MessageText, b)
}

// Close stops the listener and the socket.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	if s.conn != nil {
		_ = s.conn.CloseNow()
	}
	s.mu.Unlock()
	if s.srv != nil {
		s.srv.Close()
	}
}

// Team and BotUser answer the ids of the workspace and its bot.
func (s *Server) Team() string    { return s.team }
func (s *Server) BotUser() string { return s.botUser }

// AddChannel makes or replaces a channel.
func (s *Server) AddChannel(c Channel) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.channels[c.ID] = c
}

// AddUser makes or replaces a user.
func (s *Server) AddUser(u User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[u.ID] = u
}

// FailNextPost makes the next chat.postMessage fail: kind "rate" answers
// 429 with Retry-After of retryAfter seconds, anything else is the error
// code of an ok:false answer.
func (s *Server) FailNextPost(kind string, retryAfter int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.postFail = append(s.postFail, postFault{kind: kind, after: retryAfter})
}

// nextTS answers a new ts that is later than every other. The caller
// holds mu.
func (s *Server) nextTS() string {
	now := time.Now().UnixMicro()
	if now <= s.last {
		now = s.last + 1
	}
	s.last = now
	return fmt.Sprintf("%d.%06d", now/1e6, now%1e6)
}

// Say makes a user write in a channel (in the thread of threadTS when it
// is not empty), stores the message and sends its event to the socket.
func (s *Server) Say(channel, user, text, threadTS string) Message {
	return s.Add(Message{Channel: channel, User: user, Text: text, ThreadTS: threadTS})
}

// Add stores a message as given (a subtype, files, a bot), gives it a ts
// when it has none, and sends its event to the socket.
func (s *Server) Add(m Message) Message {
	s.mu.Lock()
	m.Type = "message"
	if m.TS == "" {
		m.TS = s.nextTS()
	}
	s.messages[m.Channel] = append(s.messages[m.Channel], m)
	s.mu.Unlock()
	s.event(m)
	return m
}

// Delete deletes a message, as a user or an admin does, and sends the
// message_deleted event: the channel, the deleted ts and the deleted
// message, and a ts of its own. Slack's event does not say who deleted it.
func (s *Server) Delete(channel, ts string) {
	s.mu.Lock()
	var gone *Message
	kept := s.messages[channel][:0:0]
	for _, m := range s.messages[channel] {
		if m.TS == ts {
			m := m
			gone = &m
			continue
		}
		kept = append(kept, m)
	}
	s.messages[channel] = kept
	if gone == nil {
		s.mu.Unlock()
		return
	}
	c, ctx := s.conn, s.connCtx
	if c == nil {
		s.mu.Unlock()
		return
	}
	s.envelopes++
	id := "env-" + strconv.Itoa(s.envelopes)
	s.sent[id] = true
	team, now, kind := s.team, s.nextTS(), s.channelType(channel)
	s.mu.Unlock()

	env := map[string]any{
		"envelope_id": id, "type": "events_api", "accepts_response_payload": false,
		"payload": map[string]any{
			"token": "fake", "team_id": team, "type": "event_callback", "event_id": "Ev" + id, "event_time": time.Now().Unix(),
			"event": map[string]any{
				"type": "message", "subtype": "message_deleted", "channel": channel, "channel_type": kind,
				"deleted_ts": ts, "ts": now, "event_ts": now, "previous_message": gone,
			},
		},
	}
	b, _ := json.Marshal(env)
	_ = c.Write(ctx, websocket.MessageText, b)
}

// Messages answers the messages of a channel, in ts order, replies
// included.
func (s *Server) Messages(channel string) []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.messages[channel]...)
}

// Posted answers every message the bot posted, in order.
func (s *Server) Posted() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.posted...)
}

// Calls answers how many times each Web API method (other than
// chat.postMessage) was called.
func (s *Server) Calls() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.calls))
	for k, v := range s.calls {
		out[k] = v
	}
	return out
}

// Connections answers how many socket connections were made.
func (s *Server) Connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connected
}

// Acked answers how many envelopes the client acked.
func (s *Server) Acked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.acked)
}

// Sent answers how many envelopes were sent.
func (s *Server) Sent() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

// Disconnect sends a disconnect envelope with the reason (for example
// refresh_requested) and closes the socket, as Slack does.
func (s *Server) Disconnect(reason string) {
	s.mu.Lock()
	c, ctx := s.conn, s.connCtx
	s.mu.Unlock()
	if c == nil {
		return
	}
	b, _ := json.Marshal(map[string]any{"type": "disconnect", "reason": reason, "debug_info": map[string]any{}})
	_ = c.Write(ctx, websocket.MessageText, b)
	_ = c.Close(websocket.StatusNormalClosure, reason)
}

// event sends the events API envelope of a message, when a client is
// connected. Slack keeps no events for a client that is away, and neither
// does this.
func (s *Server) event(m Message) {
	s.mu.Lock()
	c, ctx := s.conn, s.connCtx
	if c == nil {
		s.mu.Unlock()
		return
	}
	s.envelopes++
	id := "env-" + strconv.Itoa(s.envelopes)
	s.sent[id] = true
	team, kind := s.team, s.channelType(m.Channel)
	s.mu.Unlock()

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
	env := map[string]any{
		"envelope_id": id, "type": "events_api", "accepts_response_payload": false,
		"payload": map[string]any{
			"token": "fake", "team_id": team, "type": "event_callback", "event_id": "Ev" + id, "event_time": time.Now().Unix(),
			"event": ev,
		},
	}
	b, _ := json.Marshal(env)
	_ = c.Write(ctx, websocket.MessageText, b)
}

// Handler serves the Web API, the socket and the control API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth.test", s.web(s.authTest))
	mux.HandleFunc("/api/conversations.info", s.web(s.convInfo))
	mux.HandleFunc("/api/users.conversations", s.web(s.botConversations))
	mux.HandleFunc("/api/conversations.members", s.web(s.convMembers))
	mux.HandleFunc("/api/conversations.history", s.web(s.convHistory))
	mux.HandleFunc("/api/conversations.replies", s.web(s.convReplies))
	mux.HandleFunc("/api/users.info", s.web(s.usersInfo))
	mux.HandleFunc("/api/chat.postMessage", s.postMessage)
	mux.HandleFunc("/api/apps.connections.open", s.connectionsOpen)
	mux.HandleFunc("/api/conversations.join", s.web(s.convJoin))
	mux.HandleFunc("/api/auth.revoke", s.web(s.authRevoke))
	s.oauthRoutes(mux)
	s.peopleRoutes(mux)
	mux.HandleFunc("/socket", s.socket)
	s.control(mux)
	return mux
}

// params reads the form or JSON body of a Web API call.
func params(r *http.Request) map[string]string {
	out := map[string]string{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var raw map[string]any
		_ = json.NewDecoder(r.Body).Decode(&raw)
		for k, v := range raw {
			if str, ok := v.(string); ok {
				out[k] = str
			} else if k == "view" || k == "blocks" {
				b, _ := json.Marshal(v)
				out[k] = string(b)
			}
		}
		return out
	}
	_ = r.ParseForm()
	for k := range r.Form {
		out[k] = r.Form.Get(k)
	}
	return out
}

func reply(w http.ResponseWriter, v map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code string) { reply(w, map[string]any{"ok": false, "error": code}) }

// token checks the bearer token's prefix.
func token(r *http.Request, prefix string) bool {
	return strings.HasPrefix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), prefix)
}

// web wraps a Web API method: it checks the bot token.
func (s *Server) web(h func(w http.ResponseWriter, p map[string]string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.calls[strings.TrimPrefix(r.URL.Path, "/api/")]++
		s.mu.Unlock()
		if !token(r, "xoxb-") {
			fail(w, "invalid_auth")
			return
		}
		s.mu.Lock()
		revoked, scopes := s.botRevoked, s.scopes
		s.mu.Unlock()
		w.Header().Set("X-OAuth-Scopes", scopes)
		if revoked {
			fail(w, "token_revoked")
			return
		}
		h(w, params(r))
	}
}

func (s *Server) authTest(w http.ResponseWriter, _ map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reply(w, map[string]any{"ok": true, "url": s.teamURL, "team": s.name(), "team_id": s.team, "user": "statefs", "user_id": s.botUser, "bot_id": s.botID})
}

// name is the workspace's display name; s.mu is held.
func (s *Server) name() string {
	if s.teamName == "" {
		return "Fake"
	}
	return s.teamName
}

// botConversations is users.conversations with a bot token: the channels
// that the bot is in, of the types asked for (public_channel by default),
// with cursor paging of limit channels. As in Slack, private_channel needs
// groups:read, and a channel does not say is_member.
func (s *Server) botConversations(w http.ResponseWriter, p map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	types := p["types"]
	if types == "" {
		types = "public_channel"
	}
	if strings.Contains(types, "private_channel") && !s.scoped("groups:read") {
		fail(w, "missing_scope")
		return
	}
	var all []Channel
	for _, c := range s.channels {
		switch {
		case !c.Member:
			continue
		case c.Private && !strings.Contains(types, "private_channel"):
			continue
		case !c.Private && !strings.Contains(types, "public_channel"):
			continue
		case c.Archived && p["exclude_archived"] == "true":
			continue
		}
		c.Member = false
		all = append(all, c)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	start, _ := strconv.Atoi(p["cursor"])
	limit, _ := strconv.Atoi(p["limit"])
	if limit <= 0 {
		limit = 100
	}
	start = min(start, len(all))
	end := min(start+limit, len(all))
	next := ""
	if end < len(all) {
		next = strconv.Itoa(end)
	}
	reply(w, map[string]any{"ok": true, "channels": all[start:end], "response_metadata": map[string]any{"next_cursor": next}})
}

func (s *Server) convInfo(w http.ResponseWriter, p map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.visible(w, p["channel"])
	if !ok {
		return
	}
	reply(w, map[string]any{"ok": true, "channel": c})
}

// channelType is the channel_type of an event: Slack calls a private channel
// a group. s.mu is held.
func (s *Server) channelType(id string) string {
	if s.channels[id].Private {
		return "group"
	}
	return "channel"
}

// scoped tells if the bot token has a scope; s.mu is held.
func (s *Server) scoped(scope string) bool {
	return slices.Contains(strings.Split(s.scopes, ","), scope)
}

// visible answers a channel that the bot can see, or fails the call as Slack
// does: a private channel needs groups:read and the bot in it. s.mu is held.
func (s *Server) visible(w http.ResponseWriter, id string) (Channel, bool) {
	c, ok := s.channels[id]
	switch {
	case ok && c.Private && !s.scoped("groups:read"):
		fail(w, "missing_scope")
	case !ok || c.Private && !c.Member:
		fail(w, "channel_not_found")
	default:
		return c, true
	}
	return Channel{}, false
}

// SetMembers sets the people of a channel. A channel with none set has
// everyone in it.
func (s *Server) SetMembers(channel string, users ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.members[channel] = users
}

// convMembers is conversations.members, with cursor paging of limit ids.
func (s *Server) convMembers(w http.ResponseWriter, p map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.visible(w, p["channel"])
	if !ok {
		return
	}
	if n, _ := strconv.Atoi(p["limit"]); n >= 1000 { // Slack: "a limit value under 1000"
		fail(w, "invalid_limit")
		return
	}
	ids, set := s.members[c.ID]
	if !set {
		for id := range s.users {
			ids = append(ids, id)
		}
	}
	ids = slices.Sorted(slices.Values(ids))
	start, _ := strconv.Atoi(p["cursor"])
	limit, _ := strconv.Atoi(p["limit"])
	if limit <= 0 {
		limit = 100
	}
	start = min(start, len(ids))
	end := min(start+limit, len(ids))
	next := ""
	if end < len(ids) {
		next = strconv.Itoa(end)
	}
	reply(w, map[string]any{"ok": true, "members": append([]string{}, ids[start:end]...), "response_metadata": map[string]any{"next_cursor": next}})
}

func (s *Server) usersInfo(w http.ResponseWriter, p map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[p["user"]]
	if !ok {
		fail(w, "user_not_found")
		return
	}
	reply(w, map[string]any{"ok": true, "user": s.userJSON(u)})
}

// later tells if ts a is after ts b ("" is before everything).
func later(a, b string) bool {
	if b == "" {
		return true
	}
	x, _ := strconv.ParseFloat(a, 64)
	y, _ := strconv.ParseFloat(b, 64)
	return a > b && len(a) == len(b) || x > y && len(a) != len(b)
}

// page cuts a newest-first list into pages with a cursor, like Slack.
func page(w http.ResponseWriter, p map[string]string, msgs []Message, key string) {
	limit, _ := strconv.Atoi(p["limit"])
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	start, _ := strconv.Atoi(p["cursor"])
	end := min(start+limit, len(msgs))
	out := map[string]any{"ok": true, key: msgs[min(start, end):end], "has_more": end < len(msgs)}
	if end < len(msgs) {
		out["response_metadata"] = map[string]any{"next_cursor": strconv.Itoa(end)}
	}
	reply(w, out)
}

func (s *Server) convHistory(w http.ResponseWriter, p map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.channels[p["channel"]]; !ok {
		fail(w, "channel_not_found")
		return
	}
	var msgs []Message
	all := s.messages[p["channel"]]
	for i := len(all) - 1; i >= 0; i-- { // newest first
		m := all[i]
		top := m.ThreadTS == "" || m.ThreadTS == m.TS || m.Subtype == "thread_broadcast"
		if top && later(m.TS, p["oldest"]) {
			msgs = append(msgs, s.withReplies(m))
		}
	}
	page(w, p, msgs, "messages")
}

// withReplies sets a root's reply_count and latest_reply, as Slack's
// history does. The caller holds mu.
func (s *Server) withReplies(root Message) Message {
	for _, m := range s.messages[root.Channel] {
		if m.ThreadTS == root.TS && m.TS != root.TS {
			root.ReplyCount++
			if later(m.TS, root.LatestReply) {
				root.LatestReply = m.TS
			}
		}
	}
	return root
}

func (s *Server) convReplies(w http.ResponseWriter, p map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.channels[p["channel"]]; !ok {
		fail(w, "channel_not_found")
		return
	}
	root := p["ts"]
	var msgs []Message
	for _, m := range s.messages[p["channel"]] { // oldest first, root first
		if (m.TS == root || m.ThreadTS == root) && (m.TS == root || later(m.TS, p["oldest"])) {
			msgs = append(msgs, m)
		}
	}
	if len(msgs) == 0 {
		fail(w, "thread_not_found")
		return
	}
	page(w, p, msgs, "messages")
}

func (s *Server) postMessage(w http.ResponseWriter, r *http.Request) {
	if !token(r, "xoxb-") {
		fail(w, "invalid_auth")
		return
	}
	var req struct {
		Channel   string `json:"channel"`
		Text      string `json:"text"`
		ThreadTS  string `json:"thread_ts"`
		Username  string `json:"username"`
		IconEmoji string `json:"icon_emoji"`
		Blocks    []any  `json:"blocks"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	s.mu.Lock()
	if len(s.postFail) > 0 {
		f := s.postFail[0]
		s.postFail = s.postFail[1:]
		s.mu.Unlock()
		if f.kind == "rate" {
			w.Header().Set("Retry-After", strconv.Itoa(f.after))
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fail(w, f.kind)
		return
	}
	if _, ok := s.channels[req.Channel]; !ok {
		s.mu.Unlock()
		fail(w, "channel_not_found")
		return
	}
	if req.Text == "" && len(req.Blocks) == 0 {
		s.mu.Unlock()
		fail(w, "no_text")
		return
	}
	if _, err := buttonsOf(req.Blocks); err != nil {
		s.mu.Unlock()
		fail(w, "invalid_blocks")
		return
	}
	m := Message{
		Type: "message", Channel: req.Channel, User: s.botUser, BotID: s.botID, Subtype: "bot_message",
		Username: req.Username, IconEmoji: req.IconEmoji, Text: req.Text, ThreadTS: req.ThreadTS, Blocks: req.Blocks, TS: s.nextTS(),
	}
	s.messages[req.Channel] = append(s.messages[req.Channel], m)
	s.posted = append(s.posted, m)
	s.mu.Unlock()
	s.event(m)
	reply(w, map[string]any{"ok": true, "channel": req.Channel, "ts": m.TS})
}

func (s *Server) connectionsOpen(w http.ResponseWriter, r *http.Request) {
	if !token(r, "xapp-") {
		fail(w, "invalid_auth")
		return
	}
	s.mu.Lock()
	off, prefix := s.socketOff, s.prefix
	s.mu.Unlock()
	if off {
		fail(w, "socket_mode_disabled")
		return
	}
	ws := "ws://" + r.Host + prefix + "/socket"
	reply(w, map[string]any{"ok": true, "url": ws})
}

// socket is the Socket Mode WebSocket. One client at a time: a new
// connection replaces the old.
func (s *Server) socket(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ctx := r.Context()
	s.mu.Lock()
	if s.conn != nil {
		_ = s.conn.CloseNow()
	}
	s.conn, s.connCtx = c, ctx
	s.connected++
	s.mu.Unlock()

	hello, _ := json.Marshal(map[string]any{
		"type": "hello", "num_connections": 1,
		"connection_info": map[string]any{"app_id": "A0FAKE"}, "debug_info": map[string]any{"host": "fakeslack"},
	})
	_ = c.Write(ctx, websocket.MessageText, hello)

	s.mu.Lock()
	stalled := s.stalled
	s.mu.Unlock()
	if stalled {
		// A server that stops answering: no read, so no pong and no ack,
		// and the socket stays open until a new connection replaces it or
		// the server closes.
		s.hold(ctx, c)
		return
	}

	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			break
		}
		var ack struct {
			EnvelopeID string          `json:"envelope_id"`
			Payload    json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(b, &ack) == nil && ack.EnvelopeID != "" {
			s.mu.Lock()
			s.acked[ack.EnvelopeID] = true
			if wait := s.waiting[ack.EnvelopeID]; wait != nil {
				select {
				case wait <- string(ack.Payload):
				default: // acked two times
				}
			}
			s.mu.Unlock()
		}
	}

	s.mu.Lock()
	if s.conn == c {
		s.conn = nil
	}
	s.mu.Unlock()
	_ = c.CloseNow()
}

// hold keeps a stalled connection open, unread, until a new connection
// replaces it, the server closes or ctx ends.
func (s *Server) hold(ctx context.Context, c *websocket.Conn) {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	defer c.CloseNow()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		s.mu.Lock()
		gone := s.conn != c || s.closed
		s.mu.Unlock()
		if gone {
			return
		}
	}
}

// Stall makes every new connection a dead one while on is true: it
// sends hello and then never reads, so it answers no ping and acks
// nothing, and it stays open until the client closes it.
func (s *Server) Stall(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stalled = on
}

// Drop closes the socket without a disconnect envelope, as a network
// failure would.
func (s *Server) Drop() {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c != nil {
		_ = c.CloseNow()
	}
}
