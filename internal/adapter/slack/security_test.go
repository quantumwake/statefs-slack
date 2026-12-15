package slack

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// The regression tests of the security review of 2026-12-12 (SPEC-0002
// §10). Each one failed on ca264ad, but TestSocketURLRules, which tests
// the new checkSocketURL directly.

// C3: an event of another workspace is not the organization's, whatever
// the socket that carried it.
func TestListenerDropsEventsOfAnotherTeam(t *testing.T) {
	fs, c := newWorld(t)
	fs.SetTeam("T0ACME", "Acme")
	s := &sink{}
	startListener(t, fs, c, s)
	fs.Say("C1", "U1", "ours", "")
	eventually(t, "our message", func() bool { return len(s.all()) == 1 })

	fs.SetTeam("T0OTHER", "Other")
	fs.Say("C1", "U1", "theirs", "")
	eventually(t, "the other team's envelope to be acked", func() bool { return fs.Acked() == 2 })
	time.Sleep(100 * time.Millisecond)
	if got := s.all(); len(got) != 1 || got[0].Text != "ours" {
		t.Fatalf("the sink heard %+v: an event of another team got in", got)
	}
}

// C3: the URL that apps.connections.open answers is dialled with the
// organization's ticket, so it must be Slack's: wss:// on slack.com (or,
// when the Web API is not Slack's, as in the tests, on the API's own host).
func TestOpenConnectionRefusesAForeignSocketURL(t *testing.T) {
	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"url":"` + answer + `"}`))
	}))
	defer srv.Close()
	c := NewClient(ClientConfig{APIURL: srv.URL + "/api"})
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, bad := range []string{"ws://evil.example/socket", "wss://evil.example/socket", "http://" + host + "/socket", "ws://" + host + ".evil.example/socket", "not a url"} {
		answer = bad
		if _, err := c.openConnection(bg, "xapp-1"); err == nil {
			t.Errorf("the socket URL %q was taken", bad)
		}
	}
	answer = "ws://" + host + "/socket?ticket=1"
	if _, err := c.openConnection(bg, "xapp-1"); err != nil {
		t.Errorf("the API host's own socket was refused: %v", err)
	}
}

func TestSocketURLRules(t *testing.T) {
	const slackAPI = "https://slack.com/api"
	good := []string{"wss://wss-primary.slack.com/link/?ticket=abc&app_id=A1", "wss://slack.com/link", "wss://WSS-BACKUP.SLACK.COM:443/link"}
	bad := []string{"ws://wss-primary.slack.com/link", "wss://slack.com.evil.example/link", "wss://evilslack.com/link", "https://wss-primary.slack.com/link", "wss://user@evil.example/@slack.com", "", "wss://"}
	for _, u := range good {
		if err := checkSocketURL(slackAPI, u); err != nil {
			t.Errorf("checkSocketURL(%q) = %v", u, err)
		}
	}
	for _, u := range bad {
		if err := checkSocketURL(slackAPI, u); err == nil {
			t.Errorf("checkSocketURL(%q) took it", u)
		}
	}
	// A test API on https takes only wss on its own host.
	if err := checkSocketURL("https://fake.example:8443/api", "ws://fake.example:8443/socket"); err == nil {
		t.Error("an https API took a ws socket")
	}
	if err := checkSocketURL("https://fake.example:8443/api", "wss://fake.example:8443/socket"); err != nil {
		t.Errorf("an https API refused its own wss socket: %v", err)
	}
}

// slackApps answers auth.test with bot B0BOT, and bots.info with app
// botApp.
func slackApps(t *testing.T, botApp string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var botsInfo atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/auth.test"):
			_, _ = w.Write([]byte(`{"ok":true,"team_id":"T1","team":"Acme","user_id":"U0BOT","bot_id":"B0BOT"}`))
		case strings.HasSuffix(r.URL.Path, "/bots.info"):
			botsInfo.Add(1)
			if err := r.ParseForm(); err != nil || r.Form.Get("bot") != "B0BOT" {
				_, _ = w.Write([]byte(`{"ok":false,"error":"bot_not_found"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"bot":{"id":"B0BOT","app_id":"` + botApp + `","name":"statefs"}}`))
		case strings.HasSuffix(r.URL.Path, "/apps.connections.open"):
			_, _ = w.Write([]byte(`{"ok":true,"url":"ws://` + r.Host + `/socket"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &botsInfo
}

// C3: the bot token and the app-level token must be of the same Slack app.
// The app-level token carries its app's id (xapp-<n>-<app id>-…); the bot
// token's app is bots.info of the bot that auth.test names.
func TestCheckerRefusesTokensOfTwoApps(t *testing.T) {
	srv, _ := slackApps(t, "A0OURAPP")
	k := NewChecker(CheckerConfig{APIURL: srv.URL + "/api"})
	if _, err := k.Check(bg, "xoxb-1-2-x", "xapp-1-A0OTHER-123-abcdef"); !errors.Is(err, core.ErrTokenInvalid) || !strings.Contains(err.Error(), "same Slack app") {
		t.Fatalf("Check of two apps' tokens = %v, want ErrTokenInvalid (not the same Slack app)", err)
	}
	info, err := k.Check(bg, "xoxb-1-2-x", "xapp-1-A0OURAPP-123-abcdef")
	if err != nil || info.TeamID != "T1" {
		t.Fatalf("Check of one app's tokens = %+v, %v", info, err)
	}
}

// C3: an app-level token whose app id cannot be read (not Slack's own
// shape, as in the fake Slack) is not compared: Slack has no API that
// answers an app-level token's app. SPEC-0002 §10 records this.
func TestCheckerSkipsTheAppCompareForAnUnreadableAppToken(t *testing.T) {
	srv, botsInfo := slackApps(t, "A0OURAPP")
	if _, err := NewChecker(CheckerConfig{APIURL: srv.URL + "/api"}).Check(bg, "xoxb-1", "xapp-acme-1"); err != nil {
		t.Fatalf("Check = %v", err)
	}
	if botsInfo.Load() != 0 {
		t.Fatal("bots.info was asked although there is nothing to compare")
	}
	broken, _ := slackApps(t, "")
	if _, err := NewChecker(CheckerConfig{APIURL: broken.URL + "/api"}).Check(bg, "xoxb-1", "xapp-1-A0OURAPP-123-abcdef"); !errors.Is(err, core.ErrTokenInvalid) {
		t.Fatalf("a bot with no app = %v, want ErrTokenInvalid", err)
	}
}
