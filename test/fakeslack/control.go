package fakeslack

import (
	"encoding/json"
	"net/http"
	"strings"
)

// control serves the control API of the kind end to end test: the people
// of the workspace, as HTTP. The bridge never calls it.
//
//	POST /control/channel   a Channel as JSON
//	POST /control/user      a User as JSON
//	POST /control/say       {"channel","user","text","thread_ts"}; answers the message
//	POST /control/delete?channel=C1&ts=1765.0001   delete a message; sends message_deleted
//	GET  /control/messages?channel=C1   every message, replies included
//	GET  /control/posted    what the bot posted
//	GET  /control/stats     {"connections","sent","acked","calls":{method: n}}
//	POST /control/revoke      the bot token answers token_revoked from now on
//	POST /control/socketmode?on=false   apps.connections.open is refused
//	POST /control/uninstall   send app_uninstalled over the socket
//	POST /control/disconnect?reason=refresh_requested
//	POST /control/event       sign an event and post it to the gateway's /slack/events (oauth.go)
//	POST /control/command     sign a /statefs command and post it to the gateway (people.go)
//	POST /control/form        fill in the open form of a user, sign it and post it to the gateway (forms.go)
//	POST /control/click       click a button of a message, sign it and post it to the gateway (buttons.go)
//	GET  /control/whispers    the private texts: chat.postEphemeral and the answers to commands
//	POST /control/oauth-deny  the next Allow page answers access_denied
func (s *Server) control(mux *http.ServeMux) {
	mux.HandleFunc("/control/channel", func(w http.ResponseWriter, r *http.Request) {
		var c Channel
		_ = json.NewDecoder(r.Body).Decode(&c)
		s.AddChannel(c)
		reply(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/control/user", func(w http.ResponseWriter, r *http.Request) {
		var u User
		_ = json.NewDecoder(r.Body).Decode(&u)
		s.AddUser(u)
		reply(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/control/say", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Channel, User, Text, ThreadTS string }
		var raw map[string]string
		_ = json.NewDecoder(r.Body).Decode(&raw)
		req.Channel, req.User, req.Text, req.ThreadTS = raw["channel"], raw["user"], raw["text"], raw["thread_ts"]
		m := s.Say(req.Channel, req.User, req.Text, req.ThreadTS)
		reply(w, map[string]any{"ok": true, "message": m})
	})
	mux.HandleFunc("/control/delete", func(w http.ResponseWriter, r *http.Request) {
		s.Delete(r.URL.Query().Get("channel"), r.URL.Query().Get("ts"))
		reply(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/control/messages", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"messages": s.Messages(r.URL.Query().Get("channel"))})
	})
	mux.HandleFunc("/control/posted", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"messages": s.Posted()})
	})
	mux.HandleFunc("/control/stats", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"connections": s.Connections(), "sent": s.Sent(), "acked": s.Acked(), "calls": s.Calls()})
	})
	mux.HandleFunc("/control/revoke", func(w http.ResponseWriter, _ *http.Request) {
		s.RevokeBot()
		reply(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/control/socketmode", func(w http.ResponseWriter, r *http.Request) {
		s.SetSocketMode(r.URL.Query().Get("on") != "false")
		reply(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/control/uninstall", func(w http.ResponseWriter, _ *http.Request) {
		s.Uninstall()
		reply(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/control/disconnect", func(w http.ResponseWriter, r *http.Request) {
		reason := r.URL.Query().Get("reason")
		if strings.TrimSpace(reason) == "" {
			reason = "refresh_requested"
		}
		s.Disconnect(reason)
		reply(w, map[string]any{"ok": true})
	})
}
