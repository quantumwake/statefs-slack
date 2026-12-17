package gatewayhttp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// Config configures the handler.
type Config struct {
	// Origins are the browser origins that may call the API (home's
	// origin, such as https://statefs.io). A request from another origin
	// gets no CORS headers, and a preflight from it is refused.
	Origins []string
	// MaxBody bounds a request body in bytes (64 KiB).
	MaxBody int64
	// LinkWait is how long POST /v1/slack/links waits for the worker to
	// say whether the link runs (10 s).
	LinkWait time.Duration
	// Ready answers nil when the store answers; /readyz serves it. nil:
	// always ready.
	Ready func(ctx context.Context) error
	Log   *slog.Logger
	// ChangesPerMinute bounds the changes one organization makes: every
	// route that is not a GET (connect, adding and removing links,
	// disconnect), together (30). Each API replica counts on its own.
	ChangesPerMinute int
	// MaxLinks is how many links one organization may have
	// (core.DefaultMaxLinks); New sets it on the LinkAdmin.
	MaxLinks int
	// Clock is the time of the limit; nil is the system clock.
	Clock core.Clock

	// Install and Events turn on Add to Slack (docs/SPEC-0003): the route
	// that starts an install, Slack's OAuth callback and Slack's events.
	// Both are set when the statefs Slack app's client id is configured;
	// when either is nil the three routes are 404 and the description
	// offers no install.
	Install *core.Installer
	Events  *core.Events
	// People turns on "talk to agents" (docs/SPEC-0005): the connected
	// people, the Talk setting of a link, and, with Events, the /statefs
	// command. nil: the routes are 404 and the description leaves them out.
	People *core.PeopleDesk
	// HomeURL is where the callback sends the admin back to (the origin
	// of home). It is the only address the callback redirects to.
	HomeURL string
	// CallbackPerClientPerMinute bounds the callbacks of one client
	// address (10). CallbackPerMinute bounds the callbacks with an
	// unknown or expired state, of all clients together (60): a callback
	// of a real install does not spend it. EventsPerMinute bounds the
	// signed requests of the events route, all together (6000); an
	// unsigned one is refused before it counts. Each API replica counts on
	// its own.
	CallbackPerClientPerMinute, CallbackPerMinute, EventsPerMinute int
	// TrustedProxyHops is how many proxies in front of the gateway add
	// themselves to X-Forwarded-For (1: the ingress). The client address
	// of the callback's limit is the address that the outermost of them
	// added (clientIP). 0: the address of the TCP peer.
	TrustedProxyHops int
}

// Handler is the gateway API.
type Handler struct {
	cfg     Config
	admins  core.Admins
	connect *core.Connect
	links   *core.LinkAdmin
	changes *core.Limiter // one bucket for each tenant

	callbackLimit, eventsLimit *core.Limiter // one bucket each, for all callers together
	clientLimit                *core.Limiter // one bucket for each client address
	personLimit                *core.Limiter // one bucket for each bearer of the connect page
}

// New builds the handler of the API.
func New(cfg Config, admins core.Admins, connect *core.Connect, links *core.LinkAdmin) http.Handler {
	if cfg.MaxBody <= 0 {
		cfg.MaxBody = 64 << 10
	}
	if cfg.LinkWait <= 0 {
		cfg.LinkWait = 10 * time.Second
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.ChangesPerMinute <= 0 {
		cfg.ChangesPerMinute = 30
	}
	if cfg.Clock == nil {
		cfg.Clock = core.SystemClock{}
	}
	if cfg.CallbackPerMinute <= 0 {
		cfg.CallbackPerMinute = 60
	}
	if cfg.CallbackPerClientPerMinute <= 0 {
		cfg.CallbackPerClientPerMinute = 10
	}
	cfg.TrustedProxyHops = max(cfg.TrustedProxyHops, 0)
	if cfg.EventsPerMinute <= 0 {
		cfg.EventsPerMinute = 6000
	}
	if links != nil {
		links.WithMaxLinks(cfg.MaxLinks) // 0 keeps the LinkAdmin's own
	}
	h := &Handler{cfg: cfg, admins: admins, connect: connect, links: links,
		changes: core.NewLimiter(cfg.ChangesPerMinute, time.Minute, cfg.Clock)}
	h.callbackLimit = core.NewLimiter(cfg.CallbackPerMinute, time.Minute, cfg.Clock)
	h.eventsLimit = core.NewLimiter(cfg.EventsPerMinute, time.Minute, cfg.Clock)
	h.clientLimit = core.NewLimiter(cfg.CallbackPerClientPerMinute, time.Minute, cfg.Clock)
	h.personLimit = core.NewLimiter(personCallsPerMinute, time.Minute, cfg.Clock)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", h.readyz)
	mux.HandleFunc("GET /v1/plugin", func(w http.ResponseWriter, _ *http.Request) {
		d := Description()
		if !h.addToSlack() {
			d.Install = nil // the routes are off: do not offer the button
		}
		if h.cfg.People == nil {
			d.People, d.LinkPermissions = nil, nil
		}
		writeJSON(w, http.StatusOK, d)
	})
	mux.HandleFunc("GET /v1/slack", h.authed(h.state))
	mux.HandleFunc("POST /v1/slack/connect", h.authed(h.doConnect))
	mux.HandleFunc("POST /v1/slack/reconnect", h.authed(h.doReconnect))
	mux.HandleFunc("GET /v1/slack/channels", h.authed(h.channels))
	mux.HandleFunc("POST /v1/slack/links", h.authed(h.addLink))
	mux.HandleFunc("DELETE /v1/slack/links/{conversation}", h.authed(h.removeLink))
	mux.HandleFunc("DELETE /v1/slack", h.authed(h.disconnect))
	if h.addToSlack() {
		mux.HandleFunc("POST /v1/slack/install", h.authed(h.install))
		mux.HandleFunc("POST /v1/slack/install/finish", h.authed(h.finish))
		mux.HandleFunc("GET /slack/oauth/callback", h.oauthCallback)
		mux.HandleFunc("POST /slack/events", h.slackEvents)
	}
	if cfg.People != nil {
		h.peopleRoutes(mux)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "there is no such route")
	})
	return h.cors(mux)
}

// cors answers the preflight and sets the CORS headers of an allowed
// origin. An origin that is not in the list gets neither.
func (h *Handler) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowed := origin != "" && slices.Contains(h.cfg.Origins, origin)
		if allowed {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
		}
		if r.Method == http.MethodOptions {
			if !allowed {
				writeError(w, http.StatusForbidden, "origin_not_allowed", "this origin may not call the gateway")
				return
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) readyz(w http.ResponseWriter, r *http.Request) {
	if h.cfg.Ready != nil {
		if err := h.cfg.Ready(r.Context()); err != nil {
			writeError(w, http.StatusServiceUnavailable, "not_ready", "the store does not answer")
			return
		}
	}
	_, _ = w.Write([]byte("ok\n"))
}

// authed checks the acting token with the directory and gives the handler
// the admin it names. A request for another tenant is refused.
func (h *Handler) authed(next func(w http.ResponseWriter, r *http.Request, who core.Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || strings.TrimSpace(bearer) == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "send the acting token as Authorization: Bearer <token>")
			return
		}
		who, err := h.admins.Verify(r.Context(), strings.TrimSpace(bearer))
		switch {
		case errors.Is(err, core.ErrUnauthorized):
			writeError(w, http.StatusUnauthorized, "unauthorized", "the token is not valid or has expired")
			return
		case errors.Is(err, core.ErrNotAdmin):
			writeError(w, http.StatusForbidden, "forbidden", "only an admin of the organization can do this")
			return
		case errors.Is(err, core.ErrRateLimited):
			tooMany(w, core.RetryAfter(err, time.Second), "the gateway is checking too many tokens; try again in a few seconds")
			return
		case err != nil:
			h.cfg.Log.Warn("the directory did not answer", "err", err)
			writeError(w, http.StatusBadGateway, "directory_unavailable", "the directory did not answer; try again")
			return
		}
		if t := r.URL.Query().Get("tenant"); t != "" && t != who.Tenant && t != who.TenantSlug {
			writeError(w, http.StatusForbidden, "forbidden", "the token is for another organization")
			return
		}
		if r.Method != http.MethodGet {
			h.limited(next)(w, r, who) // a change: connect, links, disconnect
			return
		}
		next(w, r, who)
	}
}

// limited lets a change through while the organization has changes left
// this minute (Config.ChangesPerMinute), and answers 429 otherwise. authed
// applies it to every route that is not a GET.
func (h *Handler) limited(next func(w http.ResponseWriter, r *http.Request, who core.Principal)) func(w http.ResponseWriter, r *http.Request, who core.Principal) {
	return func(w http.ResponseWriter, r *http.Request, who core.Principal) {
		if ok, wait := h.changes.Allow(who.Tenant); !ok {
			tooMany(w, wait, "this organization made too many changes in the last minute; try again shortly")
			return
		}
		next(w, r, who)
	}
}

// tooMany answers 429 with Retry-After in whole seconds, at least 1.
func tooMany(w http.ResponseWriter, wait time.Duration, msg string) {
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
	writeError(w, http.StatusTooManyRequests, "rate_limited", msg)
}

// decode reads a JSON body of at most MaxBody bytes.
func (h *Handler) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	return h.decodeUpTo(w, r, v, h.cfg.MaxBody)
}

// decodeUpTo reads a JSON body of at most limit bytes.
func (h *Handler) decodeUpTo(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	body, err := io.ReadAll(r.Body)
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the request is too large")
		return false
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "the request could not be read")
		return false
	}
	if err := json.Unmarshal(body, v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the body must be JSON of the shape this route takes")
		return false
	}
	return true
}

type linkJSON struct {
	Conversation string `json:"conversation"`
	// ConversationID is the namespace id of the conversation, when home
	// sent it with the link; home revokes slack-gateway's grant by it.
	ConversationID string   `json:"conversation_id,omitempty"`
	Channel        string   `json:"channel"`
	ChannelName    string   `json:"channel_name"`
	Kinds          []string `json:"kinds"`
	State          string   `json:"state"`
	Reason         string   `json:"reason,omitempty"`
}

func linksJSON(in []core.LinkRecord) []linkJSON {
	out := make([]linkJSON, len(in))
	for i, l := range in {
		out[i] = linkJSON{Conversation: l.Conversation, ConversationID: l.ConversationID, Channel: l.Channel, ChannelName: l.ChannelName, Kinds: l.Kinds, State: l.State, Reason: l.Reason}
		if out[i].Kinds == nil {
			out[i].Kinds = []string{}
		}
	}
	return out
}

func (h *Handler) state(w http.ResponseWriter, r *http.Request, who core.Principal) {
	st, err := h.links.Status(r.Context(), who.Tenant)
	if err != nil {
		h.internal(w, err)
		return
	}
	if st.Org.Tenant == "" {
		writeJSON(w, http.StatusOK, map[string]any{"connected": false})
		return
	}
	out := map[string]any{"connected": st.Connected, "team_name": st.Org.TeamName, "bot": st.Org.BotUserID, "state": st.Org.State, "links": linksJSON(st.Links)}
	if st.Org.Reason != "" {
		out["reason"] = st.Org.Reason
	}
	if st.Org.State == core.OrgPaused || st.Org.Reason == core.ReasonSponsorInactive || st.Org.Reason == core.ReasonBridgeRemoved {
		// The admin whose sign-in the bridge's seat waits for: the one who
		// connected Slack (or took it over). The directory does not name it.
		out["sponsor"] = cmp.Or(st.Org.CreatedBy, core.Sponsorless)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) doConnect(w http.ResponseWriter, r *http.Request, who core.Principal) {
	var req struct {
		BotToken  string `json:"bot_token"`
		AppToken  string `json:"app_token"`
		EnrollURL string `json:"enroll_url"`
		Username  string `json:"username"`
	}
	if !h.decode(w, r, &req) {
		return
	}
	// authed has checked this token; Connect reads the members with it.
	bearer := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	org, err := h.connect.Connect(r.Context(), who, core.ConnectRequest{
		BotToken: req.BotToken, AppToken: req.AppToken, EnrollURL: req.EnrollURL, Username: req.Username, Bearer: bearer,
	})
	switch {
	case errors.Is(err, core.ErrTokenInvalid):
		writeError(w, http.StatusBadRequest, "token_invalid", "Slack did not accept a token: check that you pasted the bot token (xoxb-…) and the app-level token (xapp-…) of the same app")
	case errors.Is(err, core.ErrSocketModeOff):
		writeError(w, http.StatusBadRequest, "socket_mode_off", "Socket Mode is off: turn it on in Settings → Socket Mode, and make the app-level token with the scope connections:write")
	case errors.Is(err, core.ErrTeamTaken):
		writeError(w, http.StatusConflict, "team_taken", "this Slack workspace is already joined to another organization")
	case errors.Is(err, core.ErrEnrollFailed):
		writeError(w, http.StatusBadRequest, "enroll_failed", "the enrollment URL was refused: it is single use and lasts 15 minutes; make a new one")
	case errors.Is(err, core.ErrBridgeMember):
		writeError(w, http.StatusBadRequest, "bridge_member", plain(err, core.ErrBridgeMember))
	case errors.Is(err, core.ErrBadInput):
		writeError(w, http.StatusBadRequest, "bad_request", plain(err, core.ErrBadInput))
	case errors.Is(err, core.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, "unauthorized", "the token is not valid or has expired")
	case errors.Is(err, core.ErrNotAdmin):
		writeError(w, http.StatusForbidden, "forbidden", "only an admin of the organization can do this")
	case err != nil:
		h.internal(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"connected": true, "team_name": org.TeamName, "bot": org.BotUserID})
	}
}

// doReconnect lets an admin take over the connection (SPEC-0002 §3).
func (h *Handler) doReconnect(w http.ResponseWriter, r *http.Request, who core.Principal) {
	var req struct {
		EnrollURL string `json:"enroll_url"`
		Username  string `json:"username"`
	}
	if !h.decode(w, r, &req) {
		return
	}
	bearer := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	got, err := h.connect.Reconnect(r.Context(), who, core.ReconnectRequest{EnrollURL: req.EnrollURL, Username: req.Username, Bearer: bearer})
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{
			"connected": true, "state": got.Org.State, "team_name": got.Org.TeamName, "bot": got.Org.BotUserID, "old_key_revoked": got.OldKeyRevoked,
		})
	case errors.Is(err, core.ErrEnrollFailed):
		writeError(w, http.StatusBadRequest, "enroll_failed", "the enrollment URL was refused: it is single use and lasts 15 minutes; make a new one")
	case errors.Is(err, core.ErrBridgeMember):
		writeError(w, http.StatusBadRequest, "bridge_member", plain(err, core.ErrBridgeMember))
	case errors.Is(err, core.ErrBadInput):
		writeError(w, http.StatusBadRequest, "bad_request", plain(err, core.ErrBadInput))
	case errors.Is(err, core.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, "unauthorized", "the token is not valid or has expired")
	case errors.Is(err, core.ErrNotAdmin):
		writeError(w, http.StatusForbidden, "forbidden", "only an admin of the organization can do this")
	default:
		h.slackError(w, err)
	}
}

// plain answers the text of an error without its sentinel's words: the
// part that says, in plain words, what to do. The core writes these texts
// for the admin; they hold no token.
func plain(err, sentinel error) string {
	text := err.Error()
	if i := strings.Index(text, sentinel.Error()+": "); i >= 0 {
		return text[i+len(sentinel.Error())+2:]
	}
	return text
}

func (h *Handler) channels(w http.ResponseWriter, r *http.Request, who core.Principal) {
	chans, err := h.links.Channels(r.Context(), who.Tenant)
	if h.slackError(w, err) {
		return
	}
	type channel struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Member  bool   `json:"member"`
		Private bool   `json:"private"`
	}
	out := make([]channel, len(chans))
	for i, c := range chans {
		out[i] = channel{ID: c.ID, Name: c.Name, Member: c.Member, Private: c.Private}
	}
	writeJSON(w, http.StatusOK, out)
}

// slackError answers a failure of a call that needs the organization's
// Slack connection, and tells if it did.
func (h *Handler) slackError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, core.ErrRateLimited):
		tooMany(w, core.RetryAfter(err, time.Second), "Slack asks the gateway to wait; try again in a few seconds")
	case errors.Is(err, core.ErrTooManyLinks):
		writeError(w, http.StatusConflict, "too_many_links", err.Error())
	case errors.Is(err, core.ErrNotConnected):
		writeError(w, http.StatusConflict, "not_connected", "this organization is not connected to Slack")
	case errors.Is(err, core.ErrTokenInvalid), errors.Is(err, core.ErrAuthRevoked):
		writeError(w, http.StatusConflict, "token_invalid", "Slack no longer accepts the stored tokens: connect again")
	case errors.Is(err, core.ErrSocketModeOff):
		writeError(w, http.StatusConflict, "socket_mode_off", "Socket Mode is off for the stored app-level token: connect again")
	case errors.Is(err, core.ErrBadInput):
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
	case errors.Is(err, core.ErrNotFound):
		writeError(w, http.StatusBadRequest, "channel_not_found", "the app cannot see that channel, or it cannot be linked; type /invite @statefs in it")
	case errors.Is(err, core.ErrPrivateChannel):
		writeError(w, http.StatusConflict, "private", "this workspace approved the Slack app before it could read private channels: approve it again")
	case errors.Is(err, core.ErrChannelTaken):
		writeError(w, http.StatusConflict, "channel_taken", "that Slack channel, or that statefs channel, is in another link")
	default:
		h.internal(w, err)
	}
	return true
}

func (h *Handler) addLink(w http.ResponseWriter, r *http.Request, who core.Principal) {
	var req struct {
		Conversation   string   `json:"conversation"`
		ConversationID string   `json:"conversation_id"`
		Channel        string   `json:"channel"`
		Kinds          []string `json:"kinds"`
	}
	if !h.decode(w, r, &req) {
		return
	}
	before, err := h.links.Status(r.Context(), who.Tenant)
	if err != nil {
		h.internal(w, err)
		return
	}
	rec, err := h.links.AddByID(r.Context(), who, req.Conversation, req.ConversationID, req.Channel, req.Kinds)
	if h.slackError(w, err) {
		return
	}
	// The same pair again, with other kinds: the link can have permissions,
	// which end when it is removed. So it stays, also when it is refused.
	changed := slices.ContainsFunc(before.Links, func(l core.LinkRecord) bool {
		return l.Conversation == rec.Conversation && l.ConversationID == rec.ConversationID && l.Channel == rec.Channel
	})
	wait, cancel := context.WithTimeout(r.Context(), h.cfg.LinkWait+time.Second)
	defer cancel()
	got, err := h.links.AwaitLink(wait, who.Tenant, rec.Conversation, h.cfg.LinkWait)
	if err != nil {
		got = rec // the link is stored; its state will show in GET /v1/slack
	}
	if !changed && got.State == core.LinkRefused && got.Reason == core.Reason(core.ErrConversationMismatch) {
		// The id that home sent is of a channel with another name: a new
		// link with it can never run, and is not kept.
		if err := h.links.Remove(r.Context(), who, rec.Conversation); err != nil {
			h.internal(w, err)
			return
		}
		writeError(w, http.StatusBadRequest, "conversation_mismatch", "the statefs channel of conversation_id has another name than conversation")
		return
	}
	out := map[string]any{"state": got.State}
	if got.Reason != "" {
		out["reason"] = got.Reason
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) removeLink(w http.ResponseWriter, r *http.Request, who core.Principal) {
	if err := h.links.Remove(r.Context(), who, r.PathValue("conversation")); err != nil {
		h.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) disconnect(w http.ResponseWriter, r *http.Request, who core.Principal) {
	if err := h.connect.Disconnect(r.Context(), who); err != nil {
		h.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// internal logs the cause of a failure, which holds no secret, and
// answers a plain 500.
func (h *Handler) internal(w http.ResponseWriter, err error) {
	h.cfg.Log.Error("the request failed", "err", err)
	writeError(w, http.StatusInternalServerError, "internal", "something went wrong on the gateway; try again")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

// addToSlack tells if Add to Slack is on: the statefs Slack app is
// configured.
func (h *Handler) addToSlack() bool { return h.cfg.Install != nil && h.cfg.Events != nil }

// install starts an install (SPEC-0003 §3): the same checks as connect,
// then the address of Slack's Allow page.
func (h *Handler) install(w http.ResponseWriter, r *http.Request, who core.Principal) {
	var req struct {
		EnrollURL string `json:"enroll_url"`
		Username  string `json:"username"`
	}
	if !h.decode(w, r, &req) {
		return
	}
	bearer := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	authorize, err := h.cfg.Install.Start(r.Context(), who, core.InstallRequest{EnrollURL: req.EnrollURL, Username: req.Username, Bearer: bearer})
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]string{"authorize_url": authorize})
	case errors.Is(err, core.ErrBridgeMember):
		writeError(w, http.StatusBadRequest, "bridge_member", plain(err, core.ErrBridgeMember))
	case errors.Is(err, core.ErrBadInput):
		writeError(w, http.StatusBadRequest, "bad_request", plain(err, core.ErrBadInput))
	case errors.Is(err, core.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, "unauthorized", "the token is not valid or has expired")
	case errors.Is(err, core.ErrNotAdmin):
		writeError(w, http.StatusForbidden, "forbidden", "only an admin of the organization can do this")
	case errors.Is(err, core.ErrRateLimited):
		tooMany(w, core.RetryAfter(err, time.Second), "the gateway is checking too many tokens; try again in a few seconds")
	default:
		h.internal(w, err)
	}
}

// maxCodeLen bounds the code of the callback: Slack's codes are short.
const maxCodeLen = 512

// home answers the configured home URL with the query words, or false
// when it is not a usable address. Nothing of the request is in it.
func (h *Handler) home(words map[string]string) (string, bool) {
	u, err := url.Parse(h.cfg.HomeURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", false
	}
	if u.Path == "" {
		u.Path = "/"
	}
	q := u.Query()
	q.Set("plugin", "slack")
	for k, v := range words {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String(), true
}

// redirectHome sends the browser back to home with the query words.
func (h *Handler) redirectHome(w http.ResponseWriter, r *http.Request, words map[string]string) {
	to, ok := h.home(words)
	if !ok {
		h.cfg.Log.Error("the home URL is not configured; the install cannot send the admin back")
		writeError(w, http.StatusInternalServerError, "internal", "something went wrong on the gateway")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, to, http.StatusFound)
}

// goHome sends the browser back to home with a result, and the error code
// of a result=error.
func (h *Handler) goHome(w http.ResponseWriter, r *http.Request, result, code string) {
	words := map[string]string{"result": result}
	if code != "" {
		words["code"] = code
	}
	h.redirectHome(w, r, words)
}

// oauthCallback is the browser's return from Slack's Allow page
// (SPEC-0003 §3). It has no bearer, so it changes nothing: it keeps the
// code, sealed, under a one-time finish handle, and sends the browser home
// with that handle. Home finishes the install with POST
// /v1/slack/install/finish and the admin's own token.
//
// The order is the cheap checks first. A state that has not the shape of
// one is refused before any lookup. Then the lookup, which is one indexed
// DELETE by the state's hash. Only a state that is unknown or expired
// spends a limiter: the limit of the client address, then the global
// bucket. So a real install never meets a limiter, even behind a load
// balancer that hides the client's address and puts every caller in one
// bucket (security review N1); a flood of guesses only stops guesses.
func (h *Handler) oauthCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer") // the code and the state are in the address
	q := r.URL.Query()
	state, code := q.Get("state"), q.Get("code")
	wellFormed := core.WellFormedToken(state)
	if e := q.Get("error"); e != "" {
		if wellFormed {
			h.cfg.Install.Cancel(r.Context(), state) // the install is over, whatever the reason
		}
		if e == "access_denied" {
			h.goHome(w, r, "cancelled", "")
			return
		}
		h.goHome(w, r, "error", "oauth_failed")
		return
	}
	if !wellFormed || code == "" || len(code) > maxCodeLen {
		h.goHome(w, r, "error", "invalid_state")
		return
	}
	handle, err := h.cfg.Install.Accept(r.Context(), state, code)
	switch {
	case err == nil:
		h.redirectHome(w, r, map[string]string{"finish": handle})
	case errors.Is(err, core.ErrInvalidState):
		if !h.allowClient(r) {
			h.goHome(w, r, "error", "rate_limited")
			return
		}
		if ok, _ := h.callbackLimit.Allow("callback"); !ok {
			h.goHome(w, r, "error", "rate_limited")
			return
		}
		h.goHome(w, r, "error", "invalid_state")
	default:
		h.cfg.Log.Error("an install callback failed", "err", err)
		h.goHome(w, r, "error", "internal")
	}
}

// allowClient takes a token of the callback's limit of the request's
// client address.
func (h *Handler) allowClient(r *http.Request) bool {
	ok, _ := h.clientLimit.Allow(clientIP(r, h.cfg.TrustedProxyHops))
	return ok
}

// clientIP answers the address of the client of a request that came
// through hops proxies, each of which adds the address it took the
// request from to the right of X-Forwarded-For. The client writes what it
// likes to the left; only the right-most hops entries are the proxies'.
// So the client is the entry hops places from the right (1: the
// right-most, the one the ingress added). With fewer entries than hops,
// every entry is a proxy's, and the left-most is the client. With no
// header, or hops 0, it is the TCP peer.
func clientIP(r *http.Request, hops int) string {
	var entries []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for e := range strings.SplitSeq(v, ",") {
			if e = strings.TrimSpace(e); e != "" {
				entries = append(entries, e)
			}
		}
	}
	if hops <= 0 || len(entries) == 0 {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			return r.RemoteAddr
		}
		return host
	}
	e := entries[max(len(entries)-hops, 0)]
	if ip := net.ParseIP(e); ip != nil {
		return ip.String()
	}
	return e
}

// finish finishes an install (SPEC-0003 §3): home calls it with the
// finish handle of the return address and the admin's acting token. Only
// the admin who started the install, in the same organization, can.
func (h *Handler) finish(w http.ResponseWriter, r *http.Request, who core.Principal) {
	var req struct {
		Finish string `json:"finish"`
	}
	if !h.decode(w, r, &req) {
		return
	}
	if !core.WellFormedToken(req.Finish) {
		writeError(w, http.StatusBadRequest, "bad_request", "finish is the value of the finish parameter of the return address from Slack")
		return
	}
	bearer := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	got, err := h.cfg.Install.Finish(r.Context(), who, core.FinishRequest{Handle: req.Finish, Bearer: bearer})
	if err != nil {
		// The error names no token or secret: log it, whatever it is, so that
		// a token that could not be revoked is seen.
		h.cfg.Log.Warn("an install did not finish", "tenant", who.Tenant, "err", err)
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"connected": true, "team_name": got.Org.TeamName})
	case errors.Is(err, core.ErrInstallNotYours):
		writeError(w, http.StatusForbidden, "install_not_yours", "this install was started by another admin; statefs did not connect Slack")
	case errors.Is(err, core.ErrFinishExpired):
		writeError(w, http.StatusGone, "finish_expired", "this install was finished, or it waited too long; click Add to Slack again")
	case errors.Is(err, core.ErrOAuthRefused):
		writeError(w, http.StatusBadRequest, "oauth_failed", "Slack did not give statefs the key; click Add to Slack again")
	case errors.Is(err, core.ErrEnterpriseInstall):
		writeError(w, http.StatusBadRequest, "enterprise_install", "an install for all workspaces of an Enterprise Grid is not supported; install in one workspace")
	case errors.Is(err, core.ErrTeamTaken):
		writeError(w, http.StatusConflict, "team_taken", "this Slack workspace is already joined to another organization")
	case errors.Is(err, core.ErrEnrollFailed):
		writeError(w, http.StatusBadRequest, "enroll_failed", "the enrollment URL was refused: it is single use and lasts 15 minutes; make a new one")
	case errors.Is(err, core.ErrBridgeMember):
		writeError(w, http.StatusBadRequest, "bridge_member", plain(err, core.ErrBridgeMember))
	case errors.Is(err, core.ErrBadInput):
		writeError(w, http.StatusBadRequest, "bad_request", plain(err, core.ErrBadInput))
	case errors.Is(err, core.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, "unauthorized", "the token is not valid or has expired")
	case errors.Is(err, core.ErrNotAdmin):
		writeError(w, http.StatusForbidden, "forbidden", "only an admin of the organization can do this")
	case errors.Is(err, core.ErrRateLimited):
		tooMany(w, core.RetryAfter(err, time.Second), "the gateway is checking too many tokens; try again in a few seconds")
	default:
		writeError(w, http.StatusInternalServerError, "internal", "something went wrong on the gateway; try again")
	}
}

// maxEventBody is the largest body of /slack/events (1 MiB).
const maxEventBody = 1 << 20

// signedHeaders tells if a request carries Slack's signature headers, with
// a timestamp in the window of the signature (core.SlackSignatureWindow).
// It reads no body: a request without them costs nothing.
func (h *Handler) signedHeaders(r *http.Request) bool {
	sec, err := strconv.ParseInt(r.Header.Get("X-Slack-Request-Timestamp"), 10, 64)
	if r.Header.Get("X-Slack-Signature") == "" || err != nil {
		return false
	}
	d := h.cfg.Clock.Now().Sub(time.Unix(sec, 0))
	return d <= core.SlackSignatureWindow && d >= -core.SlackSignatureWindow
}

// slackEvents takes Slack's events (SPEC-0003 §4). A request with no
// signature, or with a timestamp out of the window, is refused before its
// body is read. The body is capped at 1 MiB, and its signature is checked
// on the raw bytes before it is read as JSON. Only a signed request
// counts in the limiter, so a flood of unsigned ones cannot make Slack's
// real events get 429. The route answers fast: the work is the worker's.
func (h *Handler) slackEvents(w http.ResponseWriter, r *http.Request) {
	body, ok := h.signedBody(w, r)
	if !ok {
		return
	}
	res, err := h.cfg.Events.Handle(r.Context(), body)
	switch {
	case errors.Is(err, core.ErrBadInput):
		writeError(w, http.StatusBadRequest, "bad_request", plain(err, core.ErrBadInput))
	case err != nil:
		h.internal(w, err)
	case res.Outcome == core.EventChallenge:
		writeJSON(w, http.StatusOK, map[string]string{"challenge": res.Challenge})
	default:
		w.WriteHeader(http.StatusOK)
	}
}

// signedBody reads the body of a request of Slack and checks its
// signature, by the order that slackEvents describes. It answers false
// when it refused the request.
func (h *Handler) signedBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if !h.signedHeaders(r) {
		writeError(w, http.StatusUnauthorized, "bad_signature", "the request is not signed by Slack")
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxEventBody)
	body, err := io.ReadAll(r.Body)
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the request is too large")
		return nil, false
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "the request could not be read")
		return nil, false
	}
	if err := h.cfg.Events.Verify(body, r.Header.Get("X-Slack-Request-Timestamp"), r.Header.Get("X-Slack-Signature")); err != nil {
		writeError(w, http.StatusUnauthorized, "bad_signature", "the request is not signed by Slack")
		return nil, false
	}
	if ok, wait := h.eventsLimit.Allow("events"); !ok {
		tooMany(w, wait, "too many events; Slack will send them again")
		return nil, false
	}
	return body, true
}
