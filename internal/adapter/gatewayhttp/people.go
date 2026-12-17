package gatewayhttp

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// Talk to agents (docs/SPEC-0005-agents-in-slack.md, and the contract with
// home in docs/api-talk-to-agents.md).

// personCallsPerMinute bounds the calls that one person makes to the
// connect page's routes.
const personCallsPerMinute = 10

// maxPermissionBody bounds the body of a PUT of the permissions: a
// selected person is less than 200 bytes.
const maxPermissionBody = 256 << 10

func (h *Handler) peopleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/slack/people/lookup", h.person(h.lookupPerson))
	mux.HandleFunc("POST /v1/slack/people", h.person(h.connectPerson))
	mux.HandleFunc("GET /v1/slack/people", h.authed(h.listPeople))
	mux.HandleFunc("DELETE /v1/slack/people/{slack_user}", h.authed(h.removePerson))
	mux.HandleFunc("GET /v1/slack/users", h.authed(h.searchUsers))
	mux.HandleFunc("GET /v1/slack/links/{conversation}/users", h.authed(h.searchLinkUsers))
	mux.HandleFunc("GET /v1/slack/links/{conversation}/permissions", h.authed(h.permissions))
	mux.HandleFunc("PUT /v1/slack/links/{conversation}/permissions", h.authed(h.setPermissions))
	if h.addToSlack() {
		mux.HandleFunc("POST /slack/commands", h.slackCommand)
		mux.HandleFunc("POST /slack/interactions", h.slackForm)
	}
}

// person takes the bearer and the code of a call of the connect page. Any
// person of the organization may call it, so it has no admin check: the
// desk checks the token with the directory. The limit is by bearer, so one
// person cannot spend the calls of another.
func (h *Handler) person(next func(w http.ResponseWriter, r *http.Request, bearer, code string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if bearer = strings.TrimSpace(bearer); !ok || bearer == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "send the acting token as Authorization: Bearer <token>")
			return
		}
		sum := sha256.Sum256([]byte(bearer))
		if ok, wait := h.personLimit.Allow(string(sum[:])); !ok {
			tooMany(w, wait, "too many tries; wait a moment")
			return
		}
		var req struct {
			Code string `json:"code"`
		}
		if !h.decode(w, r, &req) {
			return
		}
		next(w, r, bearer, req.Code)
	}
}

// peopleError answers a failure of "talk to agents", and tells if it did.
func (h *Handler) peopleError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, core.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, "unauthorized", "the token is not valid or has expired")
	case errors.Is(err, core.ErrNotPerson):
		writeError(w, http.StatusForbidden, "not_a_person", "only a person who can read this organization can connect")
	case errors.Is(err, core.ErrWrongOrg):
		writeError(w, http.StatusForbidden, "wrong_tenant", "this Slack workspace belongs to another organization")
	case errors.Is(err, core.ErrCodeExpired):
		writeError(w, http.StatusGone, "code_expired", "this link was used or has expired; type /statefs connect in Slack again")
	case errors.Is(err, core.ErrPersonTaken):
		writeError(w, http.StatusConflict, "member_taken", "this account is connected to another Slack user")
	case errors.Is(err, core.ErrSelectionChanged):
		writeError(w, http.StatusConflict, "selection_changed", "the connection of a selected person changed; read the settings again")
	case errors.Is(err, core.ErrNotInChannel):
		writeError(w, http.StatusConflict, "not_in_channel", "a selected person is not in the Slack channel of this link")
	case errors.Is(err, core.ErrNamesLoading):
		writeError(w, http.StatusConflict, "names_loading", "the names of this large channel are still being read")
	case errors.Is(err, core.ErrNotMember):
		writeError(w, http.StatusConflict, "not_member", "the app is not in the Slack channel of this link")
	case errors.Is(err, core.ErrNotFound):
		writeError(w, http.StatusNotFound, "link_not_found", "there is no such link")
	case errors.Is(err, core.ErrRateLimited):
		tooMany(w, core.RetryAfter(err, time.Second), "too many calls; try again in a few seconds")
	case errors.Is(err, core.ErrBadInput):
		writeError(w, http.StatusBadRequest, "bad_request", plain(err, core.ErrBadInput))
	default:
		return h.slackError(w, err)
	}
	return true
}

func (h *Handler) lookupPerson(w http.ResponseWriter, r *http.Request, bearer, code string) {
	p, err := h.cfg.People.Preview(r.Context(), bearer, code)
	if h.peopleError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"slack_user": p.SlackUser.ID, "name": p.SlackUser.Name, "image": p.SlackUser.Picture,
		"team": p.TeamID, "team_name": p.TeamName, "organization": p.Org, "member": p.Member, "expires_at": p.ExpiresAt.UTC(),
	})
}

func (h *Handler) connectPerson(w http.ResponseWriter, r *http.Request, bearer, code string) {
	p, err := h.cfg.People.Confirm(r.Context(), bearer, code)
	if h.peopleError(w, err) {
		return
	}
	h.cfg.Log.Info("a Slack user was connected to a member", "tenant", p.Tenant, "slack_user", p.SlackUser, "member", p.Member)
	writeJSON(w, http.StatusOK, map[string]any{"slack_user": p.SlackUser, "member": p.Member})
}

// orNull makes an empty word null: a person with no connection.
func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (h *Handler) listPeople(w http.ResponseWriter, r *http.Request, who core.Principal) {
	people, err := h.cfg.People.List(r.Context(), who)
	if h.peopleError(w, err) {
		return
	}
	out := make([]map[string]any, len(people))
	for i, p := range people {
		out[i] = map[string]any{"slack_user": p.SlackUser, "name": p.Name, "image": p.Picture, "member": p.Member, "connected_at": p.ConnectedAt.UTC()}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) removePerson(w http.ResponseWriter, r *http.Request, who core.Principal) {
	user := r.PathValue("slack_user")
	if h.peopleError(w, h.cfg.People.Remove(r.Context(), who, user)) {
		return
	}
	h.cfg.Log.Info("an admin ended the connection of a Slack user", "tenant", who.Tenant, "slack_user", user, "admin", who.Username)
	w.WriteHeader(http.StatusNoContent)
}

// searchLinkUsers searches the Slack channel of one link. loading tells the
// page that there may be more people than the answer has.
func (h *Handler) searchLinkUsers(w http.ResponseWriter, r *http.Request, who core.Principal) {
	users, loading, err := h.cfg.People.Search(r.Context(), who, r.PathValue("conversation"), r.URL.Query().Get("q"))
	if h.peopleError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": foundUsers(users), "loading": loading})
}

// searchUsers is the search of a page that does not know the link: in the
// channels of all links. Its answer is a plain list, so nobody found while
// names are still to be read is an error.
func (h *Handler) searchUsers(w http.ResponseWriter, r *http.Request, who core.Principal) {
	users, loading, err := h.cfg.People.Search(r.Context(), who, "", r.URL.Query().Get("q"))
	if err == nil && loading && len(users) == 0 {
		err = core.ErrNamesLoading
	}
	if h.peopleError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, foundUsers(users))
}

func foundUsers(users []core.FoundUser) []map[string]any {
	out := make([]map[string]any, len(users))
	for i, u := range users {
		out[i] = map[string]any{"slack_user": u.ID, "name": u.Name, "real_name": u.RealName, "image": u.Picture, "member": orNull(u.Member)}
	}
	return out
}

func (h *Handler) permissions(w http.ResponseWriter, r *http.Request, who core.Principal) {
	all, err := h.cfg.People.Permissions(r.Context(), who, r.PathValue("conversation"))
	if h.peopleError(w, err) {
		return
	}
	out := map[string]any{}
	for perm, t := range all {
		users := make([]map[string]any, len(t.Selected))
		for i, u := range t.Selected {
			users[i] = map[string]any{"slack_user": u.SlackUser, "name": u.Name, "image": u.Picture, "member": orNull(u.Member), "connected": orNull(u.Connected)}
		}
		one := map[string]any{"mode": t.Mode, "users": users, "changed_by": orNull(t.ChangedBy), "changed_at": nil}
		if !t.ChangedAt.IsZero() {
			one["changed_at"] = t.ChangedAt.UTC()
		}
		out[perm] = one
	}
	writeJSON(w, http.StatusOK, out)
}

// permissionBody is the new setting of one permission.
type permissionBody struct {
	Mode  string `json:"mode"`
	Users []struct {
		SlackUser string  `json:"slack_user"`
		Member    *string `json:"member"`
	} `json:"users"`
}

// setPermissions takes the permissions that the body names, and leaves the
// others: a page that knows only Talk changes only Talk.
func (h *Handler) setPermissions(w http.ResponseWriter, r *http.Request, who core.Principal) {
	var req struct {
		Talk    *permissionBody `json:"talk"`
		Approve *permissionBody `json:"approve"`
		// Instruct is nil when the body has no instruct: such a body leaves
		// the setting as it is.
		Instruct *permissionBody `json:"instruct"`
		// Merge, Release and Delete are the same: a body that does not name
		// them (an older page) leaves them as they are.
		Merge   *permissionBody `json:"merge"`
		Release *permissionBody `json:"release"`
		Delete  *permissionBody `json:"delete"`
	}
	if !h.decodeUpTo(w, r, &req, max(h.cfg.MaxBody, maxPermissionBody)) {
		return
	}
	changes, log := map[string]core.PermissionChange{}, []any{}
	for _, p := range []struct {
		name string
		body *permissionBody
	}{{core.PermTalk, req.Talk}, {core.PermApprove, req.Approve}, {core.PermInstruct, req.Instruct}, {core.PermMerge, req.Merge}, {core.PermRelease, req.Release}, {core.PermDelete, req.Delete}} {
		if p.body == nil {
			continue
		}
		people := make([]core.TalkPerson, len(p.body.Users))
		for i, u := range p.body.Users {
			people[i].SlackUser = u.SlackUser
			if u.Member != nil {
				people[i].Member = *u.Member
			}
		}
		changes[p.name] = core.PermissionChange{Mode: p.body.Mode, People: people}
		log = append(log, p.name, p.body.Mode, p.name+"_users", len(people))
	}
	if len(changes) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "send talk, approve, instruct, merge, release or delete, with its mode and users")
		return
	}
	conversation := r.PathValue("conversation")
	if h.peopleError(w, h.cfg.People.SetPermissions(r.Context(), who, conversation, changes)) {
		return
	}
	h.cfg.Log.Info("an admin changed the permissions of a link", append([]any{"tenant", who.Tenant, "conversation", conversation, "admin", who.Username}, log...)...)
	h.permissions(w, r, who)
}

// signedForm reads a form that Slack signed: the same signature check as
// the events. It answers ok false when it has answered the request.
func (h *Handler) signedForm(w http.ResponseWriter, r *http.Request) (form url.Values, ok bool) {
	body, ok := h.signedBody(w, r)
	if !ok {
		return nil, false
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the body is not a form")
		return nil, false
	}
	if form.Get("ssl_check") == "1" {
		w.WriteHeader(http.StatusOK)
		return nil, false
	}
	return form, true
}

// slackForm takes what a person does with a button or a form: a click on
// Approve or Refuse (SPEC-0006), and the form of /statefs ask (SPEC-0005
// §4). A click that could not be stored is an error: Slack shows it at the
// button. An empty 200 closes the form; a failure keeps it open with the
// person's words in it.
func (h *Handler) slackForm(w http.ResponseWriter, r *http.Request) {
	form, ok := h.signedForm(w, r)
	if !ok {
		return
	}
	payload := []byte(form.Get("payload"))
	if handled, err := h.cfg.People.Click(r.Context(), payload); handled {
		switch {
		case errors.Is(err, core.ErrBadInput):
			writeError(w, http.StatusBadRequest, "bad_request", plain(err, core.ErrBadInput))
		case err != nil:
			h.cfg.Log.Error("a click on a button could not be stored", "err", err)
			writeError(w, http.StatusServiceUnavailable, "unavailable", "the click could not be stored; click again")
		default:
			w.WriteHeader(http.StatusOK)
		}
		return
	}
	field, why, err := h.cfg.People.SendAsk(r.Context(), payload)
	switch {
	case errors.Is(err, core.ErrBadInput):
		writeError(w, http.StatusBadRequest, "bad_request", plain(err, core.ErrBadInput))
		return
	case err != nil:
		h.cfg.Log.Error("a question from Slack could not be stored", "err", err)
		field, why = core.AskFieldText, "statefs could not do this now. Try again in a minute."
	}
	if why == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"response_action": "errors", "errors": map[string]string{field: why}})
}

// slackCommand takes /statefs (SPEC-0005 §7). The answer is private to the person who typed
// it. Slack waits 3 seconds and does not send a command again, so a failure
// is answered in words, with status 200.
func (h *Handler) slackCommand(w http.ResponseWriter, r *http.Request) {
	form, ok := h.signedForm(w, r)
	if !ok {
		return
	}
	text, err := h.cfg.People.Command(r.Context(), core.SlackCommand{
		Team: form.Get("team_id"), Channel: form.Get("channel_id"), User: form.Get("user_id"), Text: form.Get("text"),
		ReplyURL: form.Get("response_url"), Trigger: form.Get("trigger_id"),
	})
	switch {
	case errors.Is(err, core.ErrBadInput):
		writeError(w, http.StatusBadRequest, "bad_request", plain(err, core.ErrBadInput))
		return
	case err != nil:
		h.cfg.Log.Error("a command failed", "err", err)
		text = "statefs could not do this now. Try again in a minute."
	case text == "": // a form opened
		w.WriteHeader(http.StatusOK)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"response_type": "ephemeral", "text": text})
}
