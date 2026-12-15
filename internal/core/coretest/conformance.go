// Package coretest is the contract of each core port, written as a test
// suite (docs/SPEC.md §4.6, §9). One suite exists per port. Each runs
// against the in-memory fake of internal/core and against the real
// adapter, so a fake that is easier than the real thing, or an adapter
// that breaks a promise, fails here.
//
// A suite takes a factory. The factory answers the port and the small
// driver that a test needs to set the world up (a conversation to make,
// a Slack user to say something), because the port itself cannot do
// that. Each driver function is documented where its type is declared.
package coretest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return c
}

// contextWithCancel is ctx with a cancel that a test calls itself.
func contextWithCancel(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	c, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return c, cancel
}

// ConversationsEnv is a Conversations and the driver of its tenant.
type ConversationsEnv struct {
	C core.Conversations
	// Add makes a conversation with this display name and answers nothing;
	// the identity of C can read and write it.
	Add func(name string)
	// Deny takes the identity's access to the conversation away.
	Deny func(name string)
	// Junk appends a row to the conversation that does not decode as a
	// post.
	Junk func(name string)
	// Seed writes a post to the conversation as another member would: as it
	// is, with no check, and with another writer's stamp.
	Seed func(name string, p core.Post)
	// Stamp is the writer stamp that Append puts on rows.
	Stamp string
	// ID answers the id of a conversation that Add made.
	ID func(name string) string
}

// Conversations runs the contract of core.Conversations.
func Conversations(t *testing.T, newEnv func(t *testing.T) ConversationsEnv) {
	t.Run("resolve", func(t *testing.T) {
		e := newEnv(t)
		e.Add("talk")
		id, err := e.C.Resolve(ctx(t), "talk")
		if err != nil || id == "" {
			t.Fatalf("Resolve(talk) = %q, %v", id, err)
		}
		if _, err := e.C.Resolve(ctx(t), "nothing"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Resolve(nothing) = %v, want ErrNotFound", err)
		}
		e.Add("closed")
		e.Deny("closed")
		if _, err := e.C.Resolve(ctx(t), "closed"); !errors.Is(err, core.ErrNoAccess) {
			t.Fatalf("Resolve(closed) = %v, want ErrNoAccess", err)
		}
	})

	t.Run("resolve by id checks the name and the access", func(t *testing.T) {
		e := newEnv(t)
		e.Add("talk")
		e.Add("other")
		e.Add("closed")
		e.Deny("closed")
		talk := e.ID("talk")
		if id, err := e.C.ResolveID(ctx(t), "talk", talk); err != nil || id != talk {
			t.Fatalf("ResolveID(talk, its id) = %q, %v", id, err)
		}
		if _, err := e.C.ResolveID(ctx(t), "talk", e.ID("other")); !errors.Is(err, core.ErrConversationMismatch) {
			t.Fatalf("ResolveID(talk, the id of other) = %v, want ErrConversationMismatch", err)
		}
		if _, err := e.C.ResolveID(ctx(t), "talk", "no-such-conversation"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("ResolveID(talk, an unknown id) = %v, want ErrNotFound", err)
		}
		if _, err := e.C.ResolveID(ctx(t), "closed", e.ID("closed")); !errors.Is(err, core.ErrNoAccess) {
			t.Fatalf("ResolveID(closed) = %v, want ErrNoAccess", err)
		}
	})

	t.Run("resolve finds the name only, not a part of it", func(t *testing.T) {
		e := newEnv(t)
		e.Add("talk-long")
		if _, err := e.C.Resolve(ctx(t), "talk"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Resolve(talk) = %v, want ErrNotFound", err)
		}
	})

	t.Run("append, head and scan keep order and fields", func(t *testing.T) {
		e := newEnv(t)
		e.Add("talk")
		id, _ := e.C.Resolve(ctx(t), "talk")
		if h, err := e.C.Head(ctx(t), id); err != nil || h != 0 {
			t.Fatalf("Head of an empty conversation = %d, %v", h, err)
		}
		full := bridgePost("01J6AAAAAAAAAAAAAAAAAAAA12", 1725000000012, "3 conversations")
		full.Content["outcome"] = "resolved"
		plain := core.Post{EventID: "01J6AAAAAAAAAAAAAAAAAAAA13", Kind: "post.comment", Participant: "slack:U1", Tags: []string{"bridge", "slack"}, TSMs: 1725000000013, Text: "ok", Position: -1}
		first, err := e.C.Append(ctx(t), id, []core.Post{full, plain})
		if err != nil || first != 0 {
			t.Fatalf("Append = %d, %v; want 0", first, err)
		}
		second, err := e.C.Append(ctx(t), id, []core.Post{plain})
		if err != nil || second != 2 {
			t.Fatalf("second Append = %d, %v; want 2", second, err)
		}
		if h, _ := e.C.Head(ctx(t), id); h != 3 {
			t.Fatalf("Head = %d, want 3", h)
		}

		got, err := e.C.Scan(ctx(t), id, 0, 10)
		if err != nil || len(got) != 3 {
			t.Fatalf("Scan = %d posts, %v", len(got), err)
		}
		for i, p := range got {
			if p.Position != int64(i) {
				t.Errorf("post %d has Position %d", i, p.Position)
			}
			if p.By != e.Stamp {
				t.Errorf("post %d has By %q, want the writer stamp %q", i, p.By, e.Stamp)
			}
		}
		want := full
		want.Position, want.By = 0, e.Stamp
		if !samePost(got[0], want) {
			t.Fatalf("round trip:\n got %+v\nwant %+v", got[0], want)
		}
		if got[1].EventID != plain.EventID || got[1].TSMs != plain.TSMs || got[1].Text != "ok" {
			t.Fatalf("second post %+v", got[1])
		}
	})

	t.Run("scan returns every field of a post another member wrote", func(t *testing.T) {
		e := newEnv(t)
		e.Add("talk")
		id, _ := e.C.Resolve(ctx(t), "talk")
		other := core.Post{
			EventID: "01J6AAAAAAAAAAAAAAAAAAAA14", Kind: "post.report", Role: "assistant", Source: "claude-code",
			Identity: "alice", Participant: "reporter", To: "dana", CC: []string{"eve"},
			Thread: "01J6AAAAAAAAAAAAAAAAAAAA10", ReplyTo: "01J6AAAAAAAAAAAAAAAAAAAA11",
			Tags: []string{"nightly", "x"}, TSMs: 1725000000014, Text: "3 conversations",
			Content: map[string]any{"outcome": "resolved"}, Position: -1,
		}
		e.Seed("talk", other)
		got, err := e.C.Scan(ctx(t), id, 0, 10)
		if err != nil || len(got) != 1 {
			t.Fatalf("Scan = %+v, %v", got, err)
		}
		want := other
		want.Position = 0
		got[0].By = ""
		if !samePost(got[0], want) {
			t.Fatalf("read:\n got %+v\nwant %+v", got[0], want)
		}
	})

	t.Run("append refuses a post the bridge must not write", func(t *testing.T) {
		e := newEnv(t)
		e.Add("talk")
		id, _ := e.C.Resolve(ctx(t), "talk")
		bad := map[string]func(*core.Post){
			"to":                func(p *core.Post) { p.To = "dana" },
			"cc":                func(p *core.Post) { p.CC = []string{"dana"} },
			"reply_to":          func(p *core.Post) { p.ReplyTo = "01J6AAAAAAAAAAAAAAAAAAAA11" },
			"thread":            func(p *core.Post) { p.Thread = "01J6AAAAAAAAAAAAAAAAAAAA11" },
			"no participant":    func(p *core.Post) { p.Participant = "" },
			"a member's handle": func(p *core.Post) { p.Participant = "morgan" },
			"no bridge tag":     func(p *core.Post) { p.Tags = []string{"slack"} },
			"no slack tag":      func(p *core.Post) { p.Tags = []string{"bridge"} },
			"no tags":           func(p *core.Post) { p.Tags = nil },
		}
		for name, mod := range bad {
			p := bridgePost(eid(1), 1, "x")
			mod(&p)
			if _, err := e.C.Append(ctx(t), id, []core.Post{p}); !errors.Is(err, core.ErrBadPost) {
				t.Errorf("%s: Append = %v, want ErrBadPost", name, err)
			}
		}
		// One bad post in a batch refuses the batch: nothing is stored.
		bp := bridgePost(eid(2), 1, "x")
		bp.To = "dana"
		if _, err := e.C.Append(ctx(t), id, []core.Post{bridgePost(eid(3), 1, "ok"), bp}); !errors.Is(err, core.ErrBadPost) {
			t.Errorf("a batch with a bad post: %v", err)
		}
		if h, _ := e.C.Head(ctx(t), id); h != 0 {
			t.Fatalf("a refused Append stored %d rows", h)
		}
	})

	t.Run("a writer's By is the stamp, not what the post says", func(t *testing.T) {
		e := newEnv(t)
		e.Add("talk")
		id, _ := e.C.Resolve(ctx(t), "talk")
		p := bridgePost("01J6AAAAAAAAAAAAAAAAAAAA14", 1, "x")
		p.By = "someone-else"
		_, _ = e.C.Append(ctx(t), id, []core.Post{p})
		got, _ := e.C.Scan(ctx(t), id, 0, 1)
		if len(got) != 1 || got[0].By != e.Stamp {
			t.Fatalf("By = %+v, want %q", got, e.Stamp)
		}
	})

	t.Run("scan honours from and max", func(t *testing.T) {
		e := newEnv(t)
		e.Add("talk")
		id, _ := e.C.Resolve(ctx(t), "talk")
		var posts []core.Post
		for i := 0; i < 5; i++ {
			posts = append(posts, bridgePost(eid(i), int64(i+1), "t"))
		}
		if _, err := e.C.Append(ctx(t), id, posts); err != nil {
			t.Fatal(err)
		}
		got, err := e.C.Scan(ctx(t), id, 1, 2)
		if err != nil || len(got) != 2 || got[0].Position != 1 || got[1].Position != 2 {
			t.Fatalf("Scan(1, 2) = %+v, %v", got, err)
		}
		got, _ = e.C.Scan(ctx(t), id, 4, 10)
		if len(got) != 1 || got[0].Position != 4 {
			t.Fatalf("Scan(4, 10) = %+v", got)
		}
		got, err = e.C.Scan(ctx(t), id, 5, 10)
		if err != nil || len(got) != 0 {
			t.Fatalf("Scan at the head = %+v, %v", got, err)
		}
	})

	t.Run("scan skips a row that does not decode and keeps positions", func(t *testing.T) {
		e := newEnv(t)
		e.Add("talk")
		id, _ := e.C.Resolve(ctx(t), "talk")
		_, _ = e.C.Append(ctx(t), id, []core.Post{bridgePost(eid(0), 1, "a")})
		e.Junk("talk")
		_, _ = e.C.Append(ctx(t), id, []core.Post{bridgePost(eid(2), 3, "b")})
		got, err := e.C.Scan(ctx(t), id, 0, 10)
		if err != nil || len(got) != 2 {
			t.Fatalf("Scan = %+v, %v", got, err)
		}
		if got[0].Position != 0 || got[1].Position != 2 || got[1].EventID != eid(2) {
			t.Fatalf("positions %d and %d, want 0 and 2", got[0].Position, got[1].Position)
		}
		if h, _ := e.C.Head(ctx(t), id); h != 3 {
			t.Fatalf("Head = %d, want 3 (the junk row counts)", h)
		}
	})

	t.Run("unknown conversation", func(t *testing.T) {
		e := newEnv(t)
		if _, err := e.C.Head(ctx(t), "no-such-id"); err == nil {
			t.Fatal("Head of an unknown conversation worked")
		}
		if _, err := e.C.Scan(ctx(t), "no-such-id", 0, 1); err == nil {
			t.Fatal("Scan of an unknown conversation worked")
		}
		if _, err := e.C.Append(ctx(t), "no-such-id", []core.Post{bridgePost(eid(0), 1, "x")}); err == nil {
			t.Fatal("Append to an unknown conversation worked")
		}
	})

	t.Run("wait returns after a new row, and after d", func(t *testing.T) {
		e := newEnv(t)
		e.Add("talk")
		id, _ := e.C.Resolve(ctx(t), "talk")

		start := time.Now()
		if err := e.C.Wait(ctx(t), id, 0, 150*time.Millisecond); err != nil {
			t.Fatalf("Wait with no rows = %v", err)
		}
		if time.Since(start) > 5*time.Second {
			t.Fatalf("Wait took %s", time.Since(start))
		}

		go func() {
			time.Sleep(100 * time.Millisecond)
			_, _ = e.C.Append(context.Background(), id, []core.Post{bridgePost(eid(0), 1, "x")})
		}()
		// An adapter with no doorbell may return after its poll interval,
		// before the row: the caller scans, and waits again.
		deadline := time.Now().Add(10 * time.Second)
		for {
			if err := e.C.Wait(ctx(t), id, 0, 10*time.Second); err != nil {
				t.Fatalf("Wait = %v", err)
			}
			if h, _ := e.C.Head(ctx(t), id); h == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the row never showed")
			}
		}
	})

	t.Run("wait ends with its context", func(t *testing.T) {
		e := newEnv(t)
		e.Add("talk")
		id, _ := e.C.Resolve(ctx(t), "talk")
		c, cancel := context.WithCancel(context.Background())
		cancel()
		if err := e.C.Wait(c, id, 0, 10*time.Second); !errors.Is(err, context.Canceled) {
			t.Fatalf("Wait = %v, want context.Canceled", err)
		}
	})
}

// bridgePost is a post the bridge may write: from outside, unaddressed,
// tagged bridge, slack and external.
func bridgePost(id string, ts int64, text string) core.Post {
	return core.Post{
		EventID: id, Kind: "post.comment", Role: "user", Source: "statefs-slack", Participant: "slack:U07DANA",
		Tags: []string{"bridge", "slack", "external"}, TSMs: ts, Text: text, Position: -1,
		Content: map[string]any{"slack": map[string]any{"ts": "1.2"}},
	}
}

func eid(i int) string {
	const letters = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	return "01J6AAAAAAAAAAAAAAAAAAAA" + string(letters[i/32]) + string(letters[i%32])
}

// samePost compares posts the way a reader would: nil and empty lists
// are the same, and content numbers compare by value.
func samePost(a, b core.Post) bool {
	norm := func(p core.Post) core.Post {
		if len(p.CC) == 0 {
			p.CC = nil
		}
		if len(p.Tags) == 0 {
			p.Tags = nil
		}
		if len(p.Content) == 0 {
			p.Content = nil
		}
		return p
	}
	return reflect.DeepEqual(norm(a), norm(b))
}

// SlackEnv is a Slack and the driver of its workspace.
type SlackEnv struct {
	S core.Slack
	// Public is a public channel that the bot is in; Private is a private
	// one.
	Public, Private string
	// AddUser makes a user with a display name.
	AddUser func(id, handle string)
	// Say writes a top-level message as a user. Reply writes one in the
	// thread of root.
	Say   func(channel, user, text string) core.Message
	Reply func(channel, root, user, text string) core.Message
	// FailPost makes the next Post answer a 429 that asks for 3 seconds
	// (kind "rate") or a refusal for good (kind "reject").
	FailPost func(kind string)
}

// Slack runs the contract of core.Slack.
func Slack(t *testing.T, newEnv func(t *testing.T) SlackEnv) {
	t.Run("who", func(t *testing.T) {
		e := newEnv(t)
		team, err := e.S.Team(ctx(t))
		if err != nil || team == "" {
			t.Fatalf("Team = %q, %v", team, err)
		}
		bot, err := e.S.BotUser(ctx(t))
		if err != nil || bot == "" {
			t.Fatalf("BotUser = %q, %v", bot, err)
		}
	})

	t.Run("channel", func(t *testing.T) {
		e := newEnv(t)
		ch, err := e.S.Channel(ctx(t), e.Public)
		if err != nil || ch.ID != e.Public || ch.Private || !ch.Member || ch.Name == "" {
			t.Fatalf("Channel(public) = %+v, %v", ch, err)
		}
		ch, err = e.S.Channel(ctx(t), e.Private)
		if err != nil || !ch.Private {
			t.Fatalf("Channel(private) = %+v, %v", ch, err)
		}
		if _, err := e.S.Channel(ctx(t), "CNOSUCH"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Channel(unknown) = %v, want ErrNotFound", err)
		}
	})

	t.Run("user handle", func(t *testing.T) {
		e := newEnv(t)
		e.AddUser("U1", "Dana Fox")
		h, err := e.S.UserHandle(ctx(t), "U1")
		if err != nil || h != "Dana Fox" {
			t.Fatalf("UserHandle = %q, %v", h, err)
		}
		if _, err := e.S.UserHandle(ctx(t), "UNOBODY"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("UserHandle(unknown) = %v, want ErrNotFound", err)
		}
	})

	t.Run("post, history and replies", func(t *testing.T) {
		e := newEnv(t)
		e.AddUser("U1", "dana")
		root := e.Say(e.Public, "U1", "first")
		second := e.Say(e.Public, "U1", "second")
		reply := e.Reply(e.Public, root.TS, "U1", "a reply")

		hist, err := e.S.History(ctx(t), e.Public, "", 10)
		if err != nil || len(hist) != 2 {
			t.Fatalf("History = %+v, %v; want the 2 top-level messages", hist, err)
		}
		if hist[0].TS != root.TS || hist[1].TS != second.TS {
			t.Fatalf("History is not oldest first: %s, %s", hist[0].TS, hist[1].TS)
		}
		m := hist[0]
		team, _ := e.S.Team(ctx(t))
		if m.Text != "first" || m.User != "U1" || m.Channel != e.Public || m.Team != team || m.Permalink == "" {
			t.Fatalf("history message %+v", m)
		}
		// A root says its replies, so catch-up reads only threads with new ones.
		if m.ReplyCount != 1 || m.LatestReply != reply.TS || hist[1].ReplyCount != 0 || hist[1].LatestReply != "" {
			t.Fatalf("history replies: %d %q and %d %q", m.ReplyCount, m.LatestReply, hist[1].ReplyCount, hist[1].LatestReply)
		}

		hist, _ = e.S.History(ctx(t), e.Public, root.TS, 10)
		if len(hist) != 1 || hist[0].TS != second.TS {
			t.Fatalf("History after the first = %+v", hist)
		}
		hist, _ = e.S.History(ctx(t), e.Public, "", 1)
		if len(hist) != 1 || hist[0].TS != root.TS {
			t.Fatalf("History max 1 = %+v, want the oldest", hist)
		}

		reps, err := e.S.Replies(ctx(t), e.Public, root.TS, "", 10)
		if err != nil || len(reps) != 1 || reps[0].TS != reply.TS || reps[0].Text != "a reply" || reps[0].ThreadTS != root.TS {
			t.Fatalf("Replies = %+v, %v", reps, err)
		}
		reps, _ = e.S.Replies(ctx(t), e.Public, root.TS, reply.TS, 10)
		if len(reps) != 0 {
			t.Fatalf("Replies after the last = %+v", reps)
		}

		ts, err := e.S.Post(ctx(t), core.OutMessage{
			Channel: e.Public, Username: "reporter", IconEmoji: ":robot_face:",
			Context: "report", Markdown: "**done**", Fallback: "report\ndone",
		})
		if err != nil || ts == "" {
			t.Fatalf("Post = %q, %v", ts, err)
		}
		bot, _ := e.S.BotUser(ctx(t))
		hist, _ = e.S.History(ctx(t), e.Public, second.TS, 10)
		if len(hist) != 1 || hist[0].TS != ts || (hist[0].User != bot && hist[0].BotID == "") {
			t.Fatalf("the bot's own message is not in History as the bot's: %+v", hist)
		}

		tts, err := e.S.Post(ctx(t), core.OutMessage{Channel: e.Public, ThreadTS: root.TS, Username: "x", Fallback: "in thread"})
		if err != nil {
			t.Fatal(err)
		}
		reps, _ = e.S.Replies(ctx(t), e.Public, root.TS, "", 10)
		if len(reps) != 2 || reps[1].TS != tts {
			t.Fatalf("a threaded Post is not in Replies: %+v", reps)
		}
		hist, _ = e.S.History(ctx(t), e.Public, ts, 10)
		if len(hist) != 0 {
			t.Fatalf("a threaded Post is in History: %+v", hist)
		}
	})

	t.Run("replies of a thread that is not there", func(t *testing.T) {
		e := newEnv(t)
		if _, err := e.S.Replies(ctx(t), e.Public, "1.000001", "", 10); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Replies = %v, want ErrNotFound", err)
		}
	})

	t.Run("post to an unknown channel", func(t *testing.T) {
		e := newEnv(t)
		if _, err := e.S.Post(ctx(t), core.OutMessage{Channel: "CNOSUCH", Fallback: "x"}); err == nil {
			t.Fatal("Post to an unknown channel worked")
		}
	})

	t.Run("post errors", func(t *testing.T) {
		e := newEnv(t)
		e.FailPost("rate")
		_, err := e.S.Post(ctx(t), core.OutMessage{Channel: e.Public, Fallback: "x"})
		if !errors.Is(err, core.ErrRateLimited) || core.RetryAfter(err, 0) != 3*time.Second {
			t.Fatalf("a 429 gave %v (retry after %s), want ErrRateLimited with 3s", err, core.RetryAfter(err, 0))
		}
		e.FailPost("reject")
		_, err = e.S.Post(ctx(t), core.OutMessage{Channel: e.Public, Fallback: "x"})
		if !errors.Is(err, core.ErrRejected) {
			t.Fatalf("a refusal gave %v, want ErrRejected", err)
		}
		if _, err := e.S.Post(ctx(t), core.OutMessage{Channel: e.Public, Fallback: "x"}); err != nil {
			t.Fatalf("Post after the errors = %v", err)
		}
	})
}

// JournalEnv is a Journal.
type JournalEnv struct{ J core.Journal }

// Journal runs the contract of core.Journal.
func Journal(t *testing.T, newEnv func(t *testing.T) JournalEnv) {
	t.Run("a new journal is empty", func(t *testing.T) {
		e := newEnv(t)
		got, err := loadAll(e.J)
		if err != nil || len(got) != 0 {
			t.Fatalf("Load = %+v, %v", got, err)
		}
	})

	t.Run("entries come back in order with every field", func(t *testing.T) {
		e := newEnv(t)
		a := []core.JournalEntry{
			{Type: core.EntryPair, Conversation: "talk", Channel: "C1", EventID: "01J6AAAAAAAAAAAAAAAAAAAA12", TS: "1765000000.000100", ThreadTS: "1765000000.000050", Thread: "01J6AAAAAAAAAAAAAAAAAAAA10", Dir: core.DirOut},
			{Type: core.EntryOut, Conversation: "talk", Channel: "C1", Position: 813},
		}
		b := []core.JournalEntry{
			{Type: core.EntryPair, Conversation: "talk", Channel: "C1", EventID: "01J6AAAAAAAAAAAAAAAAAAAA13", TS: "1765000001.000100", Dir: core.DirIn},
			{Type: core.EntryIn, Conversation: "talk", Channel: "C1", TS: "1765000001.000100"},
			{Type: core.EntryPair, Conversation: "talk", Channel: "C1", TS: "1765000002.000100", ThreadTS: "1765000000.000050", Dir: core.DirDrop},
			{Type: core.EntryHidden, Conversation: "talk", Channel: "C1", TS: "1765000002.500000"},
			{Type: core.EntryFloor, Conversation: "talk", Channel: "C1", TS: "1765000003.000100"},
		}
		if err := e.J.Record(ctx(t), a); err != nil {
			t.Fatal(err)
		}
		if err := e.J.Record(ctx(t), nil); err != nil {
			t.Fatalf("Record of nothing = %v", err)
		}
		if err := e.J.Record(ctx(t), b); err != nil {
			t.Fatal(err)
		}
		got, err := loadAll(e.J)
		if err != nil {
			t.Fatal(err)
		}
		want := slices.Concat(a, b)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Load =\n%+v\nwant\n%+v", got, want)
		}
	})

	// A journal that forgets a field makes a restart forget it too: a pair
	// that comes back with no position cannot be answered any more, and a
	// decision with no event id closes nothing. The entries are filled by
	// reflection, so a field that somebody adds and forgets turns this red.
	t.Run("every field of every type comes back", func(t *testing.T) {
		e := newEnv(t)
		var want []core.JournalEntry
		for n, typ := range []string{core.EntryPair, core.EntryDecision, core.EntryOut, core.EntryIn, core.EntryFloor, core.EntryHidden} {
			want = append(want, filledEntry(typ, n+1))
		}
		// position 0 is a true position, and a pair of an old version
		// has none: they are two things
		zero := filledEntry(core.EntryPair, 9)
		zero.Position = 0
		none := filledEntry(core.EntryPair, 10)
		none.Position = core.NoPosition
		want = append(want, zero, none)
		if err := e.J.Record(ctx(t), want); err != nil {
			t.Fatal(err)
		}
		got, err := loadAll(e.J)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Load =\n%+v\nwant\n%+v", got, want)
		}
	})

	t.Run("a load stops when the caller says stop", func(t *testing.T) {
		e := newEnv(t)
		rows := []core.JournalEntry{
			{Type: core.EntryOut, Conversation: "talk", Channel: "C1", Position: 1},
			{Type: core.EntryOut, Conversation: "talk", Channel: "C1", Position: 2},
			{Type: core.EntryOut, Conversation: "talk", Channel: "C1", Position: 3},
		}
		if err := e.J.Record(ctx(t), rows); err != nil {
			t.Fatal(err)
		}
		stop := errors.New("enough")
		seen := 0
		err := e.J.Load(ctx(t), func(core.JournalEntry) error {
			if seen++; seen == 2 {
				return stop
			}
			return nil
		})
		if !errors.Is(err, stop) || seen != 2 {
			t.Fatalf("Load = %v after %d rows; want the caller's error after 2", err, seen)
		}
	})

	t.Run("a large cursor stays exact", func(t *testing.T) {
		e := newEnv(t)
		big := int64(1) << 60
		if err := e.J.Record(ctx(t), []core.JournalEntry{{Type: core.EntryOut, Conversation: "talk", Channel: "C1", Position: big}}); err != nil {
			t.Fatal(err)
		}
		got, _ := loadAll(e.J)
		if len(got) != 1 || got[0].Position != big {
			t.Fatalf("Load = %+v, want position %d", got, big)
		}
	})
}

// filledEntry answers an entry of the type with every field set to a value
// that no other field has (n makes it differ from other entries).
func filledEntry(typ string, n int) core.JournalEntry {
	e := core.JournalEntry{}
	v := reflect.ValueOf(&e).Elem()
	for i := 0; i < v.NumField(); i++ {
		switch f := v.Field(i); f.Kind() {
		case reflect.String:
			f.SetString(fmt.Sprintf("%s-%d-%d", v.Type().Field(i).Name, n, i))
		case reflect.Int64:
			f.SetInt(int64(100*n + i))
		default:
			panic("filledEntry: a field of a kind that it does not fill: " + v.Type().Field(i).Name)
		}
	}
	e.Type = typ
	return e
}

// loadAll answers every row of a journal.
func loadAll(j core.Journal) ([]core.JournalEntry, error) {
	var out []core.JournalEntry
	err := j.Load(context.Background(), func(e core.JournalEntry) error {
		out = append(out, e)
		return nil
	})
	return out, err
}

// EnrollerEnv is an Enroller, an enrollment URL that works once, and the
// name of the identity it is for.
type EnrollerEnv struct {
	E        core.Enroller
	GoodURL  string
	Username string
}

// Enroller runs the contract of core.Enroller.
func Enroller(t *testing.T, newEnv func(t *testing.T) EnrollerEnv) {
	key := make([]byte, 32)
	t.Run("enroll", func(t *testing.T) {
		e := newEnv(t)
		name, err := e.E.Enroll(ctx(t), e.GoodURL, key, []string{"read", "write"})
		if err != nil || name != e.Username {
			t.Fatalf("Enroll = %q, %v; want %q", name, err, e.Username)
		}
	})
	t.Run("a spent URL is refused", func(t *testing.T) {
		e := newEnv(t)
		if _, err := e.E.Enroll(ctx(t), e.GoodURL, key, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := e.E.Enroll(ctx(t), e.GoodURL, key, nil); err == nil {
			t.Fatal("a spent enrollment URL worked again")
		}
	})
	t.Run("a URL that is not valid is refused", func(t *testing.T) {
		e := newEnv(t)
		if _, err := e.E.Enroll(ctx(t), "not a url", key, nil); err == nil {
			t.Fatal("Enroll accepted junk")
		}
	})
}

// KeyStoreEnv is a KeyStore.
type KeyStoreEnv struct{ K core.KeyStore }

// KeyStore runs the contract of core.KeyStore.
func KeyStore(t *testing.T, newEnv func(t *testing.T) KeyStoreEnv) {
	t.Run("empty, then saved", func(t *testing.T) {
		e := newEnv(t)
		if _, ok, err := e.K.Load(ctx(t)); ok || err != nil {
			t.Fatalf("Load of an empty store = ok %v, %v", ok, err)
		}
		id := []byte("{\"username\":\"slack-gateway\"}\n")
		if err := e.K.Save(ctx(t), id); err != nil {
			t.Fatal(err)
		}
		got, ok, err := e.K.Load(ctx(t))
		if err != nil || !ok || string(got) != string(id) {
			t.Fatalf("Load = %q, %v, %v", got, ok, err)
		}
	})
}
