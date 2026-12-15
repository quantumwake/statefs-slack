package slack

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// payloads are events API payloads that Socket Mode and the inbox must
// read in the same way.
var payloads = map[string]string{
	"a message": `{"team_id":"T1","type":"event_callback","event_id":"Ev1","event":{"type":"message","channel":"C1","user":"U1","text":"hello","ts":"1700000000.000100"}}`,
	"a reply":   `{"team_id":"T1","event_id":"Ev2","event":{"type":"message","channel":"C1","user":"U1","text":"re","ts":"1700000001.000100","thread_ts":"1700000000.000100"}}`,
	"a file":    `{"team_id":"T1","event_id":"Ev3","event":{"type":"message","subtype":"file_share","channel":"C1","user":"U1","text":"look","ts":"1700000002.000100","files":[{"name":"a.png"},{"name":"b.pdf"}]}}`,
	"a bot":     `{"team_id":"T1","event_id":"Ev4","event":{"type":"message","subtype":"bot_message","channel":"C1","bot_id":"B1","text":"beep","ts":"1700000003.000100"}}`,
	"an edit":   `{"team_id":"T1","event_id":"Ev5","event":{"type":"message","subtype":"message_changed","channel":"C1","text":"","ts":"1700000004.000100"}}`,
	"a delete":  `{"team_id":"T1","event_id":"Ev6","event":{"type":"message","subtype":"message_deleted","channel":"C1","ts":"1700000005.000100","deleted_ts":"1700000000.000100","previous_message":{"user":"U9"}}}`,
	"a join":    `{"team_id":"T1","event_id":"Ev7","event":{"type":"member_joined_channel","channel":"C1","user":"U1"}}`,
	"nothing":   `{"team_id":"T1","event_id":"Ev8","event":{}}`,
}

// A message reads the same through Socket Mode and through the inbox: the
// same payloads give the same core.Message, field by field.
func TestInboxMapsLikeSocketMode(t *testing.T) {
	_, c := newWorld(t)
	if _, err := c.Team(bg); err != nil { // the permalink base comes from auth.test
		t.Fatal(err)
	}
	for name, payload := range payloads {
		t.Run(name, func(t *testing.T) {
			viaSocket := &sink{}
			l := NewListener(c, viaSocket, ListenerConfig{AppToken: "xapp-test"})
			l.handle(json.RawMessage(payload), "T1")

			viaInbox := &sink{}
			inbox := core.NewFakeInbox()
			_, _ = inbox.Add(bg, core.InboxEvent{EventID: "Ev", Tenant: "t1", Team: "T1", Payload: []byte(payload), ReceivedAt: time.Now()})
			runInbox(t, c, inbox, viaInbox, func(*InboxConfig) {}, func() bool { return inbox.Len() == 0 })

			if got, want := viaInbox.all(), viaSocket.all(); !reflect.DeepEqual(got, want) {
				t.Fatalf("the inbox gave %+v, Socket Mode gave %+v", got, want)
			}
		})
	}
	// the table has messages in it: the parity is not empty
	s := &sink{}
	NewListener(c, s, ListenerConfig{AppToken: "x"}).handle(json.RawMessage(payloads["a message"]), "T1")
	if got := s.all(); len(got) != 1 || got[0].Text != "hello" || got[0].Channel != "C1" || got[0].Permalink == "" {
		t.Fatalf("the message of the table = %+v", got)
	}
}

// runInbox runs an InboxListener until done answers true, and answers the
// error Run ended with when it ended before.
func runInbox(t *testing.T, c *Client, inbox core.Inbox, s core.MessageSink, set func(*InboxConfig), done func() bool) error {
	t.Helper()
	cfg := InboxConfig{Tenant: "t1", Team: "T1", Poll: 20 * time.Millisecond, StopOnRevoked: true}
	set(&cfg)
	l := NewInboxListener(c, inbox, s, cfg)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- l.Run(ctx) }()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case err := <-ended:
			return err
		case <-deadline:
			t.Fatal("the inbox listener did not reach the state the test waits for")
		case <-time.After(5 * time.Millisecond):
			if done() {
				cancel()
				<-ended
				return nil
			}
		}
	}
}

func TestInboxListenerHandlesRowsInOrderAndDeletesThem(t *testing.T) {
	_, c := newWorld(t)
	inbox, s := core.NewFakeInbox(), &sink{}
	for _, n := range []string{"a message", "a reply", "a file"} {
		_, _ = inbox.Add(bg, core.InboxEvent{EventID: n, Tenant: "t1", Team: "T1", Payload: []byte(payloads[n]), ReceivedAt: time.Now()})
	}
	_, _ = inbox.Add(bg, core.InboxEvent{EventID: "other", Tenant: "t2", Team: "T2", Payload: []byte(payloads["a message"]), ReceivedAt: time.Now()})
	runInbox(t, c, inbox, s, func(*InboxConfig) {}, func() bool { return len(s.all()) == 3 })
	var texts []string
	for _, m := range s.all() {
		texts = append(texts, m.Text)
	}
	if strings.Join(texts, ",") != "hello,re,look" {
		t.Fatalf("handled %v, want the rows in order", texts)
	}
	eventually(t, "the handled rows to be deleted", func() bool { rows, _ := inbox.Next(bg, "t1", 10); return len(rows) == 0 })
	if rows, _ := inbox.Next(bg, "t2", 10); len(rows) != 1 {
		t.Fatalf("a row of another tenant was taken: %v", rows)
	}
}

func TestInboxListenerWakesForANewRow(t *testing.T) {
	_, c := newWorld(t)
	inbox, s := core.NewFakeInbox(), &sink{}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = inbox.Add(bg, core.InboxEvent{EventID: "e", Tenant: "t1", Team: "T1", Payload: []byte(payloads["a message"]), ReceivedAt: time.Now()})
	}()
	runInbox(t, c, inbox, s, func(cfg *InboxConfig) { cfg.Poll = time.Minute }, func() bool { return len(s.all()) == 1 })
}

func TestInboxListenerDropsRowsOlderThan24Hours(t *testing.T) {
	_, c := newWorld(t)
	inbox, s := core.NewFakeInbox(), &sink{}
	now := time.Now()
	_, _ = inbox.Add(bg, core.InboxEvent{EventID: "old", Tenant: "t1", Team: "T1", Payload: []byte(payloads["a message"]), ReceivedAt: now.Add(-25 * time.Hour)})
	_, _ = inbox.Add(bg, core.InboxEvent{EventID: "new", Tenant: "t1", Team: "T1", Payload: []byte(payloads["a reply"]), ReceivedAt: now})
	runInbox(t, c, inbox, s, func(*InboxConfig) {}, func() bool { return len(s.all()) == 1 && inbox.Len() == 0 })
	if got := s.all(); len(got) != 1 || got[0].Text != "re" {
		t.Fatalf("handled %+v: the row of 25 hours ago must be dropped, not handled", got)
	}
}

func TestInboxListenerDropsAnEventOfAnotherTeam(t *testing.T) {
	_, c := newWorld(t)
	inbox, s := core.NewFakeInbox(), &sink{}
	_, _ = inbox.Add(bg, core.InboxEvent{EventID: "x", Tenant: "t1", Team: "T9", Payload: []byte(strings.Replace(payloads["a message"], `"T1"`, `"T9"`, 1)), ReceivedAt: time.Now()})
	runInbox(t, c, inbox, s, func(*InboxConfig) {}, func() bool { return inbox.Len() == 0 })
	if len(s.all()) != 0 {
		t.Fatalf("an event of another workspace reached the sink: %+v", s.all())
	}
}

func TestInboxListenerDropsARowThatIsNotJSON(t *testing.T) {
	_, c := newWorld(t)
	inbox, s := core.NewFakeInbox(), &sink{}
	_, _ = inbox.Add(bg, core.InboxEvent{EventID: "x", Tenant: "t1", Team: "T1", Payload: []byte("not json"), ReceivedAt: time.Now()})
	_, _ = inbox.Add(bg, core.InboxEvent{EventID: "y", Tenant: "t1", Team: "T1", Payload: []byte(payloads["a message"]), ReceivedAt: time.Now()})
	runInbox(t, c, inbox, s, func(*InboxConfig) {}, func() bool { return len(s.all()) == 1 && inbox.Len() == 0 })
}

// app_uninstalled and tokens_revoked arrive through the inbox, and end the
// listener as they end Socket Mode.
func TestInboxListenerStopsOnUninstallAndRevoke(t *testing.T) {
	for _, kind := range []string{"app_uninstalled", "tokens_revoked"} {
		t.Run(kind, func(t *testing.T) {
			_, c := newWorld(t)
			inbox, s := core.NewFakeInbox(), &sink{}
			_, _ = inbox.Add(bg, core.InboxEvent{EventID: "u", Tenant: "t1", Team: "T1", Payload: []byte(`{"team_id":"T1","event_id":"u","event":{"type":"` + kind + `"}}`), ReceivedAt: time.Now()})
			err := runInbox(t, c, inbox, s, func(*InboxConfig) {}, func() bool { return false })
			if !errors.Is(err, core.ErrAuthRevoked) || !strings.Contains(err.Error(), kind) {
				t.Fatalf("Run = %v, want ErrAuthRevoked naming %s", err, kind)
			}
			if inbox.Len() != 0 {
				t.Fatal("the row of the revocation stayed in the inbox")
			}
		})
	}
	t.Run("not asked", func(t *testing.T) {
		_, c := newWorld(t)
		inbox, s := core.NewFakeInbox(), &sink{}
		_, _ = inbox.Add(bg, core.InboxEvent{EventID: "u", Tenant: "t1", Team: "T1", Payload: []byte(`{"team_id":"T1","event_id":"u","event":{"type":"app_uninstalled"}}`), ReceivedAt: time.Now()})
		if err := runInbox(t, c, inbox, s, func(cfg *InboxConfig) { cfg.StopOnRevoked = false }, func() bool { return inbox.Len() == 0 }); err != nil {
			t.Fatalf("Run = %v, want to go on", err)
		}
	})
}

func TestInboxListenerReportsConnectedWhileItReads(t *testing.T) {
	_, c := newWorld(t)
	inbox := core.NewFakeInbox()
	l := NewInboxListener(c, inbox, &sink{}, InboxConfig{Tenant: "t1", Team: "T1", Poll: 10 * time.Millisecond})
	if l.Connected() {
		t.Fatal("connected before Run")
	}
	ctx, cancel := context.WithCancel(bg)
	var wg sync.WaitGroup
	wg.Go(func() { _ = l.Run(ctx) })
	eventually(t, "connected", l.Connected)
	inbox.SetErr(errors.New("the database is down"))
	eventually(t, "not connected while the inbox fails", func() bool { return !l.Connected() })
	inbox.SetErr(nil)
	eventually(t, "connected again", l.Connected)
	cancel()
	wg.Wait()
	if l.Connected() {
		t.Fatal("connected after Run ended")
	}
}

// A revocation older than the organization's record is a leftover of the
// install before it: it does not stop the new one (the review's C1). The
// time is the event's event_time, or, with none, when the row arrived.
func TestInboxListenerIgnoresARevocationOlderThanTheRecord(t *testing.T) {
	since := time.Unix(1_800_000_100, 500_000_000)
	revocation := func(eventTime int64) string {
		et := ""
		if eventTime != 0 {
			et = `,"event_time":` + strconv.FormatInt(eventTime, 10)
		}
		return `{"team_id":"T1","event_id":"u","type":"event_callback"` + et + `,"event":{"type":"app_uninstalled"}}`
	}
	for name, c := range map[string]struct {
		payload  string
		received time.Time
		stops    bool
	}{
		"an event of before the record":  {revocation(1_800_000_000), since.Add(time.Hour), false},
		"no event_time, a row of before": {revocation(0), since.Add(-time.Minute), false},
		"an event of after the record":   {revocation(1_800_000_200), since.Add(time.Hour), true},
		"an event in the same second":    {revocation(1_800_000_100), since, true},
		"no event_time, a row of after":  {revocation(0), since.Add(time.Minute), true},
	} {
		t.Run(name, func(t *testing.T) {
			_, cl := newWorld(t)
			inbox, s := core.NewFakeInbox(), &sink{}
			_, _ = inbox.Add(bg, core.InboxEvent{EventID: "u", Tenant: "t1", Team: "T1", Payload: []byte(c.payload), ReceivedAt: c.received})
			err := runInbox(t, cl, inbox, s, func(cfg *InboxConfig) { cfg.Since, cfg.MaxAge = since, 1000*time.Hour }, func() bool { return !c.stops && inbox.Len() == 0 })
			if got := errors.Is(err, core.ErrAuthRevoked); got != c.stops {
				t.Fatalf("Run = %v; stopped %v, want %v", err, got, c.stops)
			}
		})
	}
}
