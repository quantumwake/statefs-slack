package fakeslack

import (
	"net/http"
	"strings"
	"sync"
)

// Hub serves several fake workspaces from one address, for the gateway's
// end to end test, where each organization has a Slack workspace of its
// own.
//
// A workspace has a slug. Its tokens carry it: xoxb-<slug>-… and
// xapp-<slug>-… (a slug has no dash). The Web API at /api/ picks the workspace by the token,
// as Slack does. The socket and the control API of a workspace are under
// /t/<slug>/ (for example /t/acme/control/say).
type Hub struct {
	mu    sync.Mutex
	base  string
	salt  string
	teams map[string]*Server

	oauthID, oauthSecret string // the app of Add to Slack, for every workspace
	eventsURL, eventsKey string
}

// SetOAuthApp sets the client id and secret of the fake app, for every
// workspace of the Hub.
func (h *Hub) SetOAuthApp(clientID, clientSecret string) {
	h.mu.Lock()
	h.oauthID, h.oauthSecret = clientID, clientSecret
	teams := make([]*Server, 0, len(h.teams))
	for _, s := range h.teams {
		teams = append(teams, s)
	}
	h.mu.Unlock()
	for _, s := range teams {
		s.SetOAuthApp(clientID, clientSecret)
	}
}

// SetEvents sets where the workspaces post their signed events, and the
// signing secret.
func (h *Hub) SetEvents(target, signingSecret string) {
	h.mu.Lock()
	h.eventsURL, h.eventsKey = target, signingSecret
	teams := make([]*Server, 0, len(h.teams))
	for _, s := range h.teams {
		teams = append(teams, s)
	}
	h.mu.Unlock()
	for _, s := range teams {
		s.SetEvents(target, signingSecret)
	}
}

// NewHub makes a Hub with no workspace. base is the URL that clients
// reach it by.
func NewHub(base string) *Hub {
	return &Hub{base: strings.TrimRight(base, "/"), teams: map[string]*Server{}}
}

// SetTeamSalt makes the team ids of the workspaces made from now on end
// with salt (T0ACME<salt>), so that a second run of a test on the same
// statefs does not meet the journal that the first run left under the
// first run's team id.
func (h *Hub) SetTeamSalt(salt string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.salt = strings.ToUpper(salt)
}

// Workspace answers the workspace with this slug, making it when it is
// not there: team id T0<SLUG><salt> and the name "<slug> workspace".
func (h *Hub) Workspace(slug string) *Server {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s, ok := h.teams[slug]; ok {
		return s
	}
	s := NewHandlerServer()
	s.SetBase(h.base + "/t/" + slug)
	s.SetPrefix("/t/" + slug)
	s.SetSlug(slug)
	s.SetOAuthApp(h.oauthID, h.oauthSecret)
	s.SetEvents(h.eventsURL, h.eventsKey)
	s.SetTeam("T0"+strings.ToUpper(strings.NewReplacer("-", "").Replace(slug))+h.salt, slug+" workspace")
	h.teams[slug] = s
	return s
}

func (h *Hub) find(slug string) *Server {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.teams[slug]
}

// slugOf reads the workspace slug from a token: the part after the
// prefix.
func slugOf(authorization string) string {
	parts := strings.SplitN(strings.TrimPrefix(authorization, "Bearer "), "-", 3)
	if len(parts) < 3 {
		return ""
	}
	return parts[1]
}

// Handler serves every workspace.
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	// oauth.v2.access has no bot token: the code names the workspace
	// (code-<slug>-<n>).
	mux.HandleFunc("/api/oauth.v2.access", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		parts := strings.SplitN(r.Form.Get("code"), "-", 3)
		var s *Server
		if len(parts) == 3 && parts[0] == "code" {
			s = h.find(parts[1])
		}
		if s == nil {
			fail(w, "invalid_code")
			return
		}
		s.Handler().ServeHTTP(w, r)
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		s := h.find(slugOf(r.Header.Get("Authorization")))
		if s == nil {
			fail(w, "invalid_auth")
			return
		}
		s.Handler().ServeHTTP(w, r)
	})
	mux.HandleFunc("/t/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/t/")
		slug, path, _ := strings.Cut(rest, "/")
		s := h.find(slug)
		if s == nil {
			http.NotFound(w, r)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/" + path
		s.Handler().ServeHTTP(w, r2)
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	return mux
}
