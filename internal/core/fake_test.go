package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

var t0 = time.Unix(1765000000, 0)

// The fakes keep the contract of their ports.

func TestFakeConversationsConformance(t *testing.T) {
	coretest.Conversations(t, func(t *testing.T) coretest.ConversationsEnv {
		f := core.NewFakeConversations("slack-gateway")
		return coretest.ConversationsEnv{
			C:     f,
			Add:   func(name string) { f.Add(name) },
			Deny:  func(name string) { f.Deny(name, true) },
			Junk:  func(name string) { id, _ := f.Resolve(context.Background(), name); f.Junk(id) },
			Seed:  func(name string, p core.Post) { id, _ := f.Resolve(context.Background(), name); f.Seed(id, p) },
			Stamp: "slack-gateway",
			ID:    f.IDOf,
		}
	})
}

func TestFakeSlackConformance(t *testing.T) {
	coretest.Slack(t, func(t *testing.T) coretest.SlackEnv {
		f := core.NewFakeSlack(t0)
		f.AddChannel(core.Channel{ID: "C1", Name: "general", Member: true})
		f.AddChannel(core.Channel{ID: "G1", Name: "secret", Private: true, Member: true})
		return coretest.SlackEnv{
			S: f, Public: "C1", Private: "G1",
			AddUser: f.AddUser, Say: f.Say, Reply: f.Reply,
			FailPost: func(kind string) {
				if kind == "rate" {
					f.FailPost(&core.RateLimitError{After: 3 * time.Second})
					return
				}
				f.FailPost(core.ErrRejected)
			},
		}
	})
}

func TestFakeJournalConformance(t *testing.T) {
	coretest.Journal(t, func(t *testing.T) coretest.JournalEnv { return coretest.JournalEnv{J: core.NewFakeJournal()} })
}

func TestFakeEnrollerConformance(t *testing.T) {
	coretest.Enroller(t, func(t *testing.T) coretest.EnrollerEnv {
		return coretest.EnrollerEnv{
			E:       &core.FakeEnroller{Username: "slack-gateway", URL: "https://d.example/enroll#en_good"},
			GoodURL: "https://d.example/enroll#en_good", Username: "slack-gateway",
		}
	})
}

func TestFakeKeyStoreConformance(t *testing.T) {
	coretest.KeyStore(t, func(t *testing.T) coretest.KeyStoreEnv { return coretest.KeyStoreEnv{K: &core.FakeKeyStore{}} })
}

// The controls of the fakes.

func TestFakeConversationsControls(t *testing.T) {
	ctx := context.Background()
	f := core.NewFakeConversations("b")
	id := f.Add("talk")
	boom := errors.New("boom")

	for _, op := range []string{"Resolve", "Head", "Scan", "Append", "Wait"} {
		f.Fail(op, boom)
	}
	if _, err := f.Resolve(ctx, "talk"); !errors.Is(err, boom) {
		t.Fatal("Resolve did not fail")
	}
	if _, err := f.Head(ctx, id); !errors.Is(err, boom) {
		t.Fatal("Head did not fail")
	}
	if _, err := f.Scan(ctx, id, 0, 1); !errors.Is(err, boom) {
		t.Fatal("Scan did not fail")
	}
	if _, err := f.Append(ctx, id, nil); !errors.Is(err, boom) {
		t.Fatal("Append did not fail")
	}
	if err := f.Wait(ctx, id, 0, time.Millisecond); !errors.Is(err, boom) {
		t.Fatal("Wait did not fail")
	}
	// The injected errors are used up.
	if _, err := f.Resolve(ctx, "talk"); err != nil {
		t.Fatal(err)
	}

	f.Seed(id, core.Post{EventID: "e1", Kind: "post.comment"}, core.Post{EventID: "e2", Kind: "post.comment"})
	rows := f.Rows(id)
	if len(rows) != 2 || rows[1].Position != 1 || rows[0].By != "" {
		t.Fatalf("Seed: %+v", rows)
	}
	if _, err := f.Scan(ctx, id, -5, 10); err != nil {
		t.Fatal("a negative from is the start")
	}
	if err := f.Wait(ctx, id, 0, time.Hour); err != nil {
		t.Fatal("Wait with rows past from returns at once")
	}
	if err := f.Wait(ctx, "nope", 0, time.Hour); err == nil {
		t.Fatal("Wait on an unknown conversation")
	}
}

func TestFakeSlackControls(t *testing.T) {
	ctx := context.Background()
	f := core.NewFakeSlack(t0)
	f.AddChannel(core.Channel{ID: "C1", Member: true})
	boom := errors.New("boom")
	for _, op := range []string{"Channel", "History", "Replies", "UserHandle", "BotUser", "Team"} {
		f.Fail(op, boom)
	}
	if _, err := f.Channel(ctx, "C1"); !errors.Is(err, boom) {
		t.Fatal("Channel did not fail")
	}
	if _, err := f.History(ctx, "C1", "", 1); !errors.Is(err, boom) {
		t.Fatal("History did not fail")
	}
	if _, err := f.Replies(ctx, "C1", "1.1", "", 1); !errors.Is(err, boom) {
		t.Fatal("Replies did not fail")
	}
	if _, err := f.UserHandle(ctx, "U"); !errors.Is(err, boom) {
		t.Fatal("UserHandle did not fail")
	}
	if _, err := f.BotUser(ctx); !errors.Is(err, boom) {
		t.Fatal("BotUser did not fail")
	}
	if _, err := f.Team(ctx); !errors.Is(err, boom) {
		t.Fatal("Team did not fail")
	}
	if _, err := f.History(ctx, "CNO", "", 1); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("History of an unknown channel")
	}
	if _, err := f.Replies(ctx, "CNO", "1.1", "", 1); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("Replies of an unknown channel")
	}
	m := f.Add(core.Message{Channel: "C1", User: "U9", Text: "hi", TS: "5.000001"})
	if m.TS != "5.000001" || len(f.Messages("C1")) != 1 {
		t.Fatalf("Add: %+v", m)
	}
	if _, err := f.Post(ctx, core.OutMessage{Channel: "C1", Fallback: "x"}); err != nil || len(f.Sent()) != 1 {
		t.Fatal("Post")
	}
}

func TestFakeJournalAndKeyStoreFailures(t *testing.T) {
	ctx := context.Background()
	j := core.NewFakeJournal()
	j.FailRecord(errors.New("disk"))
	if err := j.Record(ctx, []core.JournalEntry{{Type: core.EntryOut}}); err == nil {
		t.Fatal("Record did not fail")
	}
	if len(j.Entries()) != 0 {
		t.Fatal("a failed Record stored an entry")
	}
	k := &core.FakeKeyStore{LoadErr: errors.New("a"), SaveErr: errors.New("b")}
	if _, _, err := k.Load(ctx); err == nil {
		t.Fatal("Load")
	}
	if err := k.Save(ctx, nil); err == nil {
		t.Fatal("Save")
	}
}

func TestFakeClock(t *testing.T) {
	c := core.NewFakeClock(t0)
	if err := c.Sleep(context.Background(), 2*time.Second); err != nil {
		t.Fatal(err)
	}
	c.Advance(time.Second)
	if got := c.Now().Sub(t0); got != 3*time.Second {
		t.Fatalf("now moved %s", got)
	}
	if s := c.Sleeps(); len(s) != 1 || s[0] != 2*time.Second {
		t.Fatalf("sleeps %v", s)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Sleep(ctx, time.Second); err == nil {
		t.Fatal("a Sleep with an ended context")
	}
}

func TestSystemClock(t *testing.T) {
	var c core.SystemClock
	if time.Since(c.Now()) > time.Minute {
		t.Fatal("Now")
	}
	if err := c.Sleep(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if err := c.Sleep(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Sleep(ctx, time.Hour); err == nil {
		t.Fatal("a Sleep with an ended context")
	}
}

func TestBackoff(t *testing.T) {
	var b core.Backoff
	var got []time.Duration
	for i := 0; i < 12; i++ {
		got = append(got, b.Next())
	}
	if got[0] != time.Second || got[1] != 2*time.Second || got[2] != 4*time.Second {
		t.Fatalf("doubling: %v", got[:3])
	}
	if got[11] != 5*time.Minute {
		t.Fatalf("the cap: %v", got[11])
	}
	b.Reset()
	if b.Next() != time.Second {
		t.Fatal("Reset")
	}
}

func TestErrors(t *testing.T) {
	err := error(&core.RateLimitError{After: 7 * time.Second})
	if !errors.Is(err, core.ErrRateLimited) || !strings.Contains(err.Error(), "7s") {
		t.Fatal("RateLimitError")
	}
	if core.RetryAfter(err, time.Second) != 7*time.Second || core.RetryAfter(errors.New("x"), time.Second) != time.Second {
		t.Fatal("RetryAfter")
	}
	if core.RetryAfter(&core.RateLimitError{}, 3*time.Second) != 3*time.Second {
		t.Fatal("RetryAfter with no wait")
	}
}
