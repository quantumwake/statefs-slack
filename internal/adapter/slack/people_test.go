package slack

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/test/fakeslack"
)

func TestMembersReadsTheChannelOnly(t *testing.T) {
	fs, _ := newWorld(t)
	ids := make([]string, 2500)
	for i := range ids {
		ids[i] = fmt.Sprintf("U%04d", i)
	}
	fs.SetMembers("C1", ids...)
	fs.AddChannel(fakeslack.Channel{ID: "C2", Name: "two", Member: true})
	fs.SetMembers("C2", "U0001")
	k := NewChecker(CheckerConfig{APIURL: fs.URL})
	got, err := k.Members(bg, "xoxb-1", "C1")
	if err != nil || !slices.Equal(got, ids) || fs.Calls()["conversations.members"] != 3 {
		t.Fatalf("Members = %d people in %d calls, %v", len(got), fs.Calls()["conversations.members"], err)
	}
	if got, err := k.Members(bg, "xoxb-1", "C2"); err != nil || !slices.Equal(got, []string{"U0001"}) {
		t.Fatalf("Members of another channel = %v, %v", got, err)
	}
	if _, err := k.Members(bg, "xoxb-1", "C404"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Members of no channel = %v", err)
	}
	fs.RevokeBot()
	if _, err := k.Members(bg, "xoxb-1", "C1"); !errors.Is(err, core.ErrTokenInvalid) {
		t.Fatalf("with a revoked token = %v", err)
	}
	if _, err := k.User(bg, "xoxb-1", fs.Team(), "U0001"); !errors.Is(err, core.ErrTokenInvalid) {
		t.Fatalf("with a revoked token = %v", err)
	}
}

func TestUser(t *testing.T) {
	fs, _ := newWorld(t)
	fs.AddUser(fakeslack.User{ID: "U1", RealName: "Dana Fox", Image: "http://plain/x"})
	fs.AddUser(fakeslack.User{ID: "UB", DisplayName: "b", Bot: true})
	k := NewChecker(CheckerConfig{APIURL: fs.URL})
	got, err := k.User(bg, "xoxb-1", fs.Team(), "U1")
	if want := (core.SlackUser{ID: "U1", Name: "Dana Fox", RealName: "Dana Fox"}); err != nil || got != want {
		t.Fatalf("User = %+v, %v", got, err)
	}
	if got, err := k.User(bg, "xoxb-1", fs.Team(), "UB"); err != nil || !got.Outside {
		t.Fatalf("a bot = %+v, %v", got, err)
	}
	if _, err := k.User(bg, "xoxb-1", fs.Team(), "U404"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("nobody = %v", err)
	}
	wrong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"user":{"id":"U2"}}`))
	}))
	defer wrong.Close()
	if _, err := NewChecker(CheckerConfig{APIURL: wrong.URL}).User(bg, "xoxb-1", "T", "U1"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("another user than asked for = %v", err)
	}
}

func TestWhisperIsSeenByOneUser(t *testing.T) {
	fs, c := newWorld(t)
	if err := c.Whisper(bg, "C1", "", "U1", "one"); err != nil {
		t.Fatal(err)
	}
	if err := c.Whisper(bg, "C1", "1.1", "U1", "two"); err != nil {
		t.Fatal(err)
	}
	want := []fakeslack.Whisper{{Channel: "C1", User: "U1", Text: "one"}, {Channel: "C1", User: "U1", Text: "two", ThreadTS: "1.1"}}
	if got := fs.Whispers(); !reflect.DeepEqual(got, want) || len(fs.Posted()) != 0 {
		t.Fatalf("%+v; posted %+v", got, fs.Posted())
	}
	if err := c.Whisper(bg, "C404", "", "U1", "x"); err == nil {
		t.Fatal("Whisper in an unknown channel worked")
	}
}

func TestReplierCallsSlackOnly(t *testing.T) {
	var hits int
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if status == http.StatusFound {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	prod := NewReplier("https://slack.com/api")
	for _, address := range []string{
		"", "nonsense", srv.URL + "/x", "http://hooks.slack.com/x", "https://hooks.slack.com.evil.test/x", "https://hooks.slack.com@127.0.0.1/x",
		"https://user@hooks.slack.com/x", "https://slack.com/x", "https://169.254.169.254/latest", "file:///etc/passwd", "https://hooks.slack.com:8443/x", "%zz",
	} {
		if err := prod.Reply(bg, address, "x"); err == nil || hits != 0 {
			t.Errorf("Reply to %q = %v (%d calls)", address, err, hits)
		}
	}
	for address, want := range map[string]bool{"https://hooks.slack.com/commands/T/1/k": true, "https://HOOKS.slack.com/x": true, "https://slack.com/x": false} {
		if got := prod.slackAddress(address); got != want {
			t.Errorf("slackAddress(%s) = %v", address, got)
		}
	}
	test := NewReplier(srv.URL + "/api/")
	if err := test.Reply(bg, srv.URL+"/hook", "x"); err != nil || hits != 1 {
		t.Fatalf("Reply on the fake's host = %v (%d calls)", err, hits)
	}
	if err := test.Reply(bg, "http://127.0.0.1:1/hook", "x"); err == nil {
		t.Fatal("Reply to another port worked")
	}
	for _, status = range []int{http.StatusFound, http.StatusNotFound} {
		before := hits
		if err := test.Reply(bg, srv.URL+"/hook-secret", "x"); err == nil || strings.Contains(err.Error(), "hook-secret") || hits != before+1 {
			t.Fatalf("HTTP %d = %v (%d calls)", status, err, hits-before)
		}
	}
	address := srv.URL + "/hook-secret"
	srv.Close()
	if err := test.Reply(bg, address, "x"); err == nil || strings.Contains(err.Error(), "hook-secret") {
		t.Fatalf("a server that is gone = %v", err)
	}
}

func TestNotePostsPlainTextToTheChannel(t *testing.T) {
	fs, _ := newWorld(t)
	k := NewChecker(CheckerConfig{APIURL: fs.URL})
	if err := k.Note(bg, "xoxb-1", "C1", "Permissions changed by boss: Instruct is now for Dana."); err != nil {
		t.Fatal(err)
	}
	got := fs.Posted()
	if len(got) != 1 || got[0].Channel != "C1" || got[0].Text != "Permissions changed by boss: Instruct is now for Dana." || got[0].ThreadTS != "" {
		t.Fatalf("%+v", got)
	}
	if err := k.Note(bg, "xoxb-1", "C404", "x"); err == nil {
		t.Fatal("a channel that does not exist is no error")
	}
}

// Slack documents two codes for a channel type that the token's scopes do
// not allow. With either, the public channels are still listed.
func TestAnOlderInstallStillListsItsPublicChannels(t *testing.T) {
	for _, code := range []string{"missing_scope", "invalid_types"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.FormValue("types"), "private_channel") {
				_, _ = fmt.Fprintf(w, `{"ok":false,"error":%q}`, code)
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"channels":[{"id":"C1","name":"one"}]}`))
		}))
		got, err := NewChecker(CheckerConfig{APIURL: srv.URL}).BotChannels(bg, "xoxb-1")
		srv.Close()
		if err != nil || len(got) != 1 || got[0].ID != "C1" {
			t.Errorf("%s: %+v, %v", code, got, err)
		}
	}
}

func TestMembersOfAChannelThatDoesNotEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"members":["U1"],"response_metadata":{"next_cursor":"more"}}`))
	}))
	defer srv.Close()
	if got, err := NewChecker(CheckerConfig{APIURL: srv.URL}).Members(bg, "xoxb-1", "C1"); err == nil {
		t.Errorf("a list that was cut = %d people and no error", len(got))
	}
}

func TestAUserWhomSlackDoesNotShow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":false,"error":"user_not_visible"}`))
	}))
	defer srv.Close()
	if _, err := NewChecker(CheckerConfig{APIURL: srv.URL}).User(bg, "xoxb-1", "T", "U1"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("user_not_visible = %v", err)
	}
}
