package gatewayhttp_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// home adds the member with create_only, so that a name another identity
// already holds is refused (identity_exists) instead of seating that
// identity; the description says what to tell the admin. It also says to
// send the username that addMember answered.
func TestPluginTellsHomeToCreateTheMemberOnly(t *testing.T) {
	a := newAPI(t, nil)
	r := a.call(t, "GET", "/v1/plugin", "", "")
	var p map[string]any
	if err := json.Unmarshal(r.body, &p); err != nil {
		t.Fatal(err)
	}
	m, _ := p["member"].(map[string]any)
	if m["create_only"] != true {
		t.Fatalf("member.create_only = %v, want true: %v", m["create_only"], m)
	}
	if exists, _ := m["on_exists"].(string); !strings.Contains(exists, "already used by another identity") {
		t.Fatalf("member.on_exists = %q", exists)
	}
	adv, _ := p["advanced"].(map[string]any)
	connect, _ := adv["connect"].(map[string]any)
	body, _ := json.Marshal(connect["body"])
	if !strings.Contains(string(body), `"username"`) {
		t.Fatalf("connect.body = %s, want username (the name addMember answered)", body)
	}
}

// Connect's new refusals: the plugin's member (bridge_member) and a bad
// username or URL (bad_request) answer the core's plain words; a token the
// directory no longer takes when the members are read is a 401 or 403.
func TestConnectMemberErrors(t *testing.T) {
	a := newAPI(t, nil)
	r := a.call(t, "POST", "/v1/slack/connect", "admin-a", `{"bot_token":"xoxb-a","app_token":"xapp-a","enroll_url":"https://d/enroll#good","username":"slack-gateway-globex"}`)
	wantError(t, r, 400, "bad_request")
	if m := r.json(t); !strings.Contains(m["error"].(string), "is not the plugin's member") || strings.HasPrefix(m["error"].(string), "bad input") {
		t.Fatalf("bad_request text: %v", m)
	}
	r = a.call(t, "POST", "/v1/slack/connect", "admin-a", `{"bot_token":"xoxb-a","app_token":"xapp-a","enroll_url":"https://d/enroll#good-globex"}`)
	wantError(t, r, 400, "bridge_member")
	if m := r.json(t); !strings.Contains(m["error"].(string), "revoke the new key") || strings.HasPrefix(m["error"].(string), "not the plugin's member") {
		t.Fatalf("bridge_member text: %v", m)
	}
	a.admins.MembersErr = core.ErrUnauthorized
	wantError(t, a.connect(t, "admin-a", "xoxb-a", "xapp-a"), 401, "unauthorized")
	a.admins.MembersErr = core.ErrNotAdmin
	wantError(t, a.connect(t, "admin-a", "xoxb-a", "xapp-a"), 403, "forbidden")
	a.admins.MembersErr = errors.New("directory down")
	wantError(t, a.connect(t, "admin-a", "xoxb-a", "xapp-a"), 500, "internal")
}
