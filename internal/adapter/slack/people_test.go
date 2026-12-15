package slack

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/test/fakeslack"
)

func TestUsersReadsEveryPage(t *testing.T) {
	fs, _ := newWorld(t)
	for i := range 450 {
		fs.AddUser(fakeslack.User{ID: fmt.Sprintf("U%03d", i), Name: "n", RealName: "Real", DisplayName: fmt.Sprintf("p%d", i), Image: "https://img/x"})
	}
	fs.AddUser(fakeslack.User{ID: "UBOT1", DisplayName: "bot", Bot: true})
	fs.AddUser(fakeslack.User{ID: "UGONE", DisplayName: "gone", Deleted: true})
	fs.AddUser(fakeslack.User{ID: "USLACKBOT", DisplayName: "Slackbot"})
	k := NewChecker(CheckerConfig{APIURL: fs.URL})
	got, err := k.Users(bg, "xoxb-1", fs.Team())
	if err != nil || len(got) != 450 || fs.Calls()["users.list"] != 3 {
		t.Fatalf("Users = %d people in %d calls, %v", len(got), fs.Calls()["users.list"], err)
	}
	if want := (core.SlackUser{ID: "U000", Name: "p0", RealName: "Real", Picture: "https://img/x"}); got[0] != want {
		t.Fatalf("%+v", got[0])
	}
	// everybody of another workspace is outside
	if got, err := k.Users(bg, "xoxb-1", "TOTHER"); err != nil || len(got) != 0 {
		t.Fatalf("Users for another workspace = %d, %v", len(got), err)
	}
	fs.RevokeBot()
	if _, err := k.Users(bg, "xoxb-1", fs.Team()); !errors.Is(err, core.ErrTokenInvalid) {
		t.Fatalf("with a revoked token = %v", err)
	}
	if _, err := k.User(bg, "xoxb-1", fs.Team(), "U001"); !errors.Is(err, core.ErrTokenInvalid) {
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
