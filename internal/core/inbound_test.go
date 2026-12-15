package core_test

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

func TestInboundCarriesAMessage(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	m := r.slack.Say("C1", "U1", "Does this cover <@U2> S3?")
	res, err := in.HandleMessage(bg, m)
	if err != nil || res != core.ResultCarried {
		t.Fatalf("HandleMessage = %v, %v", res, err)
	}
	rows := r.rows()
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	p := rows[0]
	if p.Kind != "post.comment" || p.Participant != "slack:dana-fox" || p.Identity != "slack:U1" || p.Text != "Does this cover @slack:U2 S3?" || slackInfo(p)["name"] != "dana-fox" {
		t.Fatalf("%+v", p)
	}
	if !reflect.DeepEqual(p.Tags, []string{"bridge", "slack", "external"}) || p.To != "" || len(p.CC) != 0 {
		t.Fatalf("%+v", p)
	}
	if p.EventID != core.EventID("T1", "C1", m.TS) || p.By != "slack-gateway" {
		t.Fatalf("%+v", p)
	}

	var pair int
	for _, e := range r.jr.Entries() {
		if e.Type == core.EntryPair && e.Dir == core.DirIn && e.TS == m.TS && e.EventID == p.EventID {
			pair++
		}
	}
	if pair != 1 {
		t.Fatalf("journal: %d pairs: %+v", pair, r.jr.Entries())
	}
	if ts, _ := r.state.InCursor(r.link); ts == m.TS {
		t.Fatal("a live event moved the in cursor: only CatchUp does")
	}
}

func TestInboundSkips(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	cases := map[string]core.Message{
		"a bot":            {Channel: "C1", User: "U1", BotID: "B9", Text: "x"},
		"the bridge's bot": {Channel: "C1", User: "UBOT", Text: "x"},
		"no user":          {Channel: "C1", Text: "x"},
		"a join":           {Channel: "C1", User: "U1", Subtype: "channel_join", Text: "x"},
		"an edit":          {Channel: "C1", User: "U1", Subtype: "message_changed", Text: "x"},
		"a delete":         {Channel: "C1", User: "U1", Subtype: "message_deleted", Text: "x"},
	}
	for name, m := range cases {
		m.Team, m.TS = "T1", "1765003600.00000"+fmt.Sprint(len(name)%9)
		res, err := in.HandleMessage(bg, m)
		if err != nil || res != core.ResultIgnored {
			t.Errorf("%s: %v, %v", name, res, err)
		}
	}
	if len(r.rows()) != 0 {
		t.Fatalf("rows %+v", r.rows())
	}

	for _, sub := range []string{"thread_broadcast", "file_share"} {
		m := core.Message{Team: "T1", Channel: "C1", User: "U1", Subtype: sub, Text: "x", TS: "1765003601.000000"}
		if sub == "file_share" {
			m.TS = "1765003602.000000"
			m.Files = []string{"a.txt"}
		}
		if res, err := in.HandleMessage(bg, m); err != nil || res != core.ResultCarried {
			t.Errorf("%s: %v, %v", sub, res, err)
		}
	}
	rows := r.rows()
	if len(rows) != 2 || rows[1].Text != "x\n(file not mirrored: `a.txt`)" {
		t.Fatalf("%+v", rows)
	}
}

func TestInboundIgnoresAChannelWithNoLink(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	res, err := in.HandleMessage(bg, core.Message{Channel: "C9", User: "U1", TS: "1.1"})
	if err != nil || res != core.ResultIgnored || r.obs.count(core.ObsOutOfLink) != 1 {
		t.Fatalf("%v, %v", res, err)
	}
	if in.Enqueue(core.Message{Channel: "C9"}) {
		t.Fatal("Enqueue took a message for no link")
	}
	if in.Wake(core.Link{Channel: "C9"}) != nil || in.Queued(core.Link{Channel: "C9"}) != 0 {
		t.Fatal("a queue for no link")
	}
	in.Detach("C1")
	if res, _ := in.HandleMessage(bg, core.Message{Channel: "C1", User: "U1", TS: "1.1"}); res != core.ResultIgnored {
		t.Fatal("a detached link takes messages")
	}
}

func TestInboundRepeatDeliveryIsOneRow(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	m := r.slack.Say("C1", "U1", "once")
	for i := 0; i < 3; i++ {
		res, err := in.HandleMessage(bg, m)
		want := core.ResultDuplicate
		if i == 0 {
			want = core.ResultCarried
		}
		if err != nil || res != want {
			t.Fatalf("delivery %d: %v, %v", i, res, err)
		}
	}
	if len(r.rows()) != 1 {
		t.Fatalf("rows %d", len(r.rows()))
	}
}

func TestInboundRateLimitsEachUser(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	var dropped int
	for i := 0; i < 25; i++ {
		m := r.slack.Say("C1", "U1", fmt.Sprint(i))
		res, err := in.HandleMessage(bg, m)
		if err != nil {
			t.Fatal(err)
		}
		if res == core.ResultDropped {
			dropped++
		}
	}
	if dropped != 5 || len(r.rows()) != 20 || r.obs.count(core.ObsDropped) != 5 {
		t.Fatalf("dropped %d, rows %d", dropped, len(r.rows()))
	}
	// Another user is not held back, and the window moves on.
	if res, _ := in.HandleMessage(bg, r.slack.Say("C1", "U2", "hi")); res != core.ResultCarried {
		t.Fatal("U2 was limited")
	}
	// The window is the messages' own Slack time: a message a minute
	// after the last carried one goes in.
	msgs := r.slack.Messages("C1")
	later := core.TSOf(core.TSTime(msgs[len(msgs)-1].TS).Add(61 * time.Second))
	if res, _ := in.HandleMessage(bg, r.slack.Add(core.Message{Channel: "C1", User: "U1", Text: "later", TS: later})); res != core.ResultCarried {
		t.Fatal("U1 is still limited a minute later")
	}
	// A drop is final: the dropped message is a duplicate when it comes
	// again.
	if res, _ := in.HandleMessage(bg, msgs[len(msgs)-2]); res != core.ResultDuplicate {
		t.Fatalf("a dropped message came again as %v", res)
	}
}

func TestInboundBoundsItsRateWindows(t *testing.T) {
	r := newRig(t)
	in := r.inbound(core.InboundConfig{MaxRateKeys: 3})
	for i := 0; i < 8; i++ {
		u := fmt.Sprintf("U%d", i+10)
		r.slack.AddUser(u, u)
		if res, err := in.HandleMessage(bg, r.slack.Say("C1", u, "x")); err != nil || res != core.ResultCarried {
			t.Fatalf("%v, %v", res, err)
		}
		if i == 3 {
			r.clock.Advance(2 * time.Minute) // the windows so far are empty of the last minute
		}
	}
}

func TestInboundHandleCache(t *testing.T) {
	r := newRig(t)
	in := r.inbound(core.InboundConfig{HandleTTL: time.Minute, MaxHandles: 1})
	say := func(user string) { _, _ = in.HandleMessage(bg, r.slack.Say("C1", user, "x")) }

	say("U1")
	r.slack.AddUser("U1", "Renamed") // the cache still has the old name
	say("U1")
	rows := r.rows()
	if n := slackInfo(rows[1])["name"]; n != "dana-fox" {
		t.Fatalf("a cached handle was asked again: %q", n)
	}
	r.clock.Advance(2 * time.Minute)
	say("U1")
	if rows = r.rows(); slackInfo(rows[2])["name"] != "renamed" {
		t.Fatalf("an old handle was kept: %q", slackInfo(rows[2])["name"])
	}
	say("U2") // the cache holds one: U1 goes
	r.slack.AddUser("U1", "Again")
	say("U1")
	if rows = r.rows(); slackInfo(rows[4])["name"] != "again" {
		t.Fatalf("the cache is not bounded: %q", slackInfo(rows[4])["name"])
	}
}

func TestInboundUnknownUserShowsAsItsID(t *testing.T) {
	r := newRig(t)
	in := r.inbound(core.InboundConfig{})
	if res, err := in.HandleMessage(bg, r.slack.Say("C1", "UXYZ", "<@UGONE> hi")); err != nil || res != core.ResultCarried {
		t.Fatal(res, err)
	}
	if p := r.rows()[0]; p.Participant != "slack:UXYZ" || p.Identity != "slack:UXYZ" || p.Text != "@slack:UGONE hi" || slackInfo(p)["name"] != "uxyz" {
		t.Fatalf("%+v", p)
	}
}

func TestInboundErrorsAreRetried(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	boom := errors.New("down")
	m := r.slack.Say("C1", "U1", "hello")

	r.slack.Fail("BotUser", boom)
	if _, err := in.HandleMessage(bg, m); !errors.Is(err, boom) {
		t.Fatalf("bot user: %v", err)
	}
	r.slack.Fail("UserHandle", boom)
	if _, err := in.HandleMessage(bg, m); !errors.Is(err, boom) {
		t.Fatalf("handle: %v", err)
	}
	r.conv.Fail("Append", boom)
	if _, err := in.HandleMessage(bg, m); !errors.Is(err, boom) {
		t.Fatalf("append: %v", err)
	}
	r.jr.FailRecord(boom)
	if _, err := in.HandleMessage(bg, m); !errors.Is(err, boom) {
		t.Fatalf("journal: %v", err)
	}
	// The post is in the conversation (appended before the journal write)
	// and paired in memory at once: the retry writes only the journal.
	if _, ok := r.state.Post("C1", m.TS); !ok {
		t.Fatal("an appended message is not paired in memory")
	}
	if res, err := in.HandleMessage(bg, m); err != nil || res != core.ResultDuplicate {
		t.Fatalf("%v, %v", res, err)
	}
	if len(r.rows()) != 1 {
		t.Fatalf("one message, %d rows", len(r.rows()))
	}
	pairs := 0
	for _, e := range r.jr.Entries() {
		if e.Type == core.EntryPair && e.TS == m.TS {
			pairs++
		}
	}
	if pairs != 1 {
		t.Fatalf("the journal holds %d pairs of the message", pairs)
	}
}

func TestInboundQueueRetriesInOrderWithTheFailedMessageFirst(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	a := r.slack.Say("C1", "U1", "a")
	b := r.slack.Say("C1", "U1", "b")
	if !in.Enqueue(a) || !in.Enqueue(b) {
		t.Fatal("Enqueue")
	}
	select {
	case <-in.Wake(r.link):
	default:
		t.Fatal("no wake after Enqueue")
	}

	r.conv.Fail("Append", errors.New("down"))
	n, err := in.Drain(bg, r.link)
	if err == nil || n != 0 || in.Queued(r.link) != 2 {
		t.Fatalf("Drain = %d, %v, queued %d", n, err, in.Queued(r.link))
	}
	n, err = in.Drain(bg, r.link)
	if err != nil || n != 2 || in.Queued(r.link) != 0 {
		t.Fatalf("Drain = %d, %v, queued %d", n, err, in.Queued(r.link))
	}
	rows := r.rows()
	if len(rows) != 2 || rows[0].Text != "a" || rows[1].Text != "b" {
		t.Fatalf("rows %+v", rows)
	}
}

func TestInboundFullQueueFallsBackToHistory(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	small := r.inbound(core.InboundConfig{QueueSize: 2})
	_ = in
	var msgs []core.Message
	for i := 0; i < 5; i++ {
		msgs = append(msgs, r.slack.Say("C1", "U1", fmt.Sprint(i)))
	}
	taken := 0
	for _, m := range msgs {
		if small.Enqueue(m) {
			taken++
		}
	}
	if taken != 2 || r.obs.count(core.ObsQueueFull) != 3 {
		t.Fatalf("taken %d, full %d", taken, r.obs.count(core.ObsQueueFull))
	}
	if _, err := small.Drain(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if len(r.rows()) != 2 {
		t.Fatalf("Drain carried %d rows, want the 2 queued", len(r.rows()))
	}
	// Drain never reads history: the full queue woke catch-up.
	select {
	case <-small.CatchUpWake(r.link):
	default:
		t.Fatal("a full queue did not wake catch-up")
	}
	if _, err := small.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	rows := r.rows()
	if len(rows) != 5 {
		t.Fatalf("the messages the full queue refused were not read from history: %d rows", len(rows))
	}
	for i, p := range rows {
		if p.Text != fmt.Sprint(i) {
			t.Fatalf("order: row %d is %q", i, p.Text)
		}
	}
}

func TestInboundCatchUpAfterAFullQueueIsTriedAgain(t *testing.T) {
	r := newRig(t)
	in := r.inbound(core.InboundConfig{QueueSize: 1})
	_, _ = in.CatchUp(bg, r.link)
	r.slack.Say("C1", "U1", "a")
	m := r.slack.Say("C1", "U1", "b")
	in.Enqueue(m)
	in.Enqueue(m) // overflow
	if _, err := in.Drain(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if in.CatchUpWake(r.link) == nil || in.CatchUpWake(core.Link{Channel: "CX"}) != nil || in.Wake(core.Link{Channel: "CX"}) != nil {
		t.Fatal("wake channels")
	}
	<-in.CatchUpWake(r.link)
	r.slack.Fail("History", errors.New("down"))
	if _, err := in.CatchUp(bg, r.link); err == nil {
		t.Fatal("CatchUp hid the history error")
	}
	if _, err := in.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if len(r.rows()) != 2 {
		t.Fatalf("rows %d", len(r.rows()))
	}
}

func TestInboundCatchUpReadsWhatWasMissed(t *testing.T) {
	r := newRig(t)
	out, in := r.started(t)
	// A thread the bridge knows: a post it sent.
	r.post("ROOT", "post.report", "report", nil)
	if _, err := out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	_, rootTS, _ := r.state.Root("ROOT")

	// While the bridge is down: two top-level messages, a bot's, and a
	// reply in the known thread, written in this order.
	a := r.slack.Say("C1", "U1", "first")
	rep := r.slack.Reply("C1", rootTS, "U2", "in the thread")
	r.slack.Add(core.Message{Channel: "C1", User: "U1", BotID: "B2", Text: "a bot"})
	b := r.slack.Say("C1", "U2", "second")

	n, err := in.CatchUp(bg, r.link)
	if err != nil || n != 3 {
		t.Fatalf("CatchUp = %d, %v", n, err)
	}
	rows := r.rows()[1:] // the report is row 0
	if len(rows) != 3 || rows[0].Text != "first" || rows[1].Text != "in the thread" || rows[2].Text != "second" {
		t.Fatalf("order: %+v", rows)
	}
	if rows[1].ReplyTo != "" || slackInfo(rows[1])["in_reply_to"] != "ROOT" {
		t.Fatalf("the reply is not a reply: %+v", rows[1])
	}
	_ = a
	_ = rep
	if ts, _ := r.state.InCursor(r.link); ts != b.TS {
		t.Fatalf("cursor %q, want %q", ts, b.TS)
	}
	// The cursor is past the bot's message too, so the next pass reads
	// nothing, and carries nothing twice.
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 0 || len(r.rows()) != 4 {
		t.Fatalf("second CatchUp = %d, %v, rows %d", n, err, len(r.rows()))
	}
}

func TestInboundCatchUpDoesNotReadOldThreads(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	root := r.slack.Say("C1", "U1", "root")
	if _, err := in.HandleMessage(bg, root); err != nil {
		t.Fatal(err)
	}
	r.slack.Reply("C1", root.TS, "U2", "late reply")
	r.clock.Advance(8 * 24 * time.Hour) // the thread is older than 7 days
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 0 {
		t.Fatalf("CatchUp = %d, %v: a reply in an old thread is not recovered", n, err)
	}
	r.clock.Advance(0)
}

func TestInboundCatchUpPagesAndErrors(t *testing.T) {
	r := newRig(t)
	in := r.inbound(core.InboundConfig{PageSize: 2, HistoryMax: 2})
	_, _ = in.CatchUp(bg, r.link)
	for i := 0; i < 5; i++ {
		r.slack.Say("C1", "U1", fmt.Sprint(i))
	}
	root := r.slack.Say("C1", "U1", "root")
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 6 {
		t.Fatalf("CatchUp = %d, %v", n, err)
	}
	for i := 0; i < 5; i++ {
		r.slack.Reply("C1", root.TS, "U2", "r"+fmt.Sprint(i))
	}
	r.clock.Advance(time.Hour) // a thread sweep reads them
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 5 {
		t.Fatalf("CatchUp of the replies = %d, %v", n, err)
	}

	boom := errors.New("down")
	r.slack.Fail("History", boom)
	if _, err := in.CatchUp(bg, r.link); !errors.Is(err, boom) {
		t.Fatalf("history error: %v", err)
	}
	r.slack.Reply("C1", root.TS, "U2", "r5")
	r.clock.Advance(time.Hour)
	r.slack.Fail("Replies", boom)
	if _, err := in.CatchUp(bg, r.link); !errors.Is(err, boom) {
		t.Fatalf("replies error: %v", err)
	}
	r.slack.Say("C1", "U1", "new")
	r.conv.Fail("Append", boom)
	if _, err := in.CatchUp(bg, r.link); !errors.Is(err, boom) {
		t.Fatalf("append error: %v", err)
	}
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 2 {
		t.Fatalf("CatchUp = %d, %v", n, err)
	}
}

func TestInboundCatchUpFirstPassOnlyMarksThePresent(t *testing.T) {
	r := newRig(t)
	r.slack.Say("C1", "U1", "from before the first start")
	in := r.inbound(core.InboundConfig{})
	if n, err := in.CatchUp(bg, r.link); n != 0 || err != nil || len(r.rows()) != 0 {
		t.Fatalf("CatchUp = %d, %v, rows %d", n, err, len(r.rows()))
	}
	ts, ok := r.state.InCursor(r.link)
	if !ok || core.TSTime(ts).Unix() != r.clock.Now().Unix() {
		t.Fatalf("cursor %q", ts)
	}
	r.jr.FailRecord(errors.New("disk"))
	fresh := newRig(t)
	in2 := fresh.inbound(core.InboundConfig{})
	fresh.jr.FailRecord(errors.New("disk"))
	if _, err := in2.CatchUp(bg, fresh.link); err == nil {
		t.Fatal("a failing journal on the first pass")
	}
}

func TestInboundCatchUpJournalErrorOnTheCursor(t *testing.T) {
	r := newRig(t)
	in := r.inbound(core.InboundConfig{})
	_, _ = in.CatchUp(bg, r.link)
	r.slack.Add(core.Message{Channel: "C1", User: "U1", BotID: "B2", Text: "only a bot"})
	r.jr.FailRecord(errors.New("disk"))
	if _, err := in.CatchUp(bg, r.link); err == nil {
		t.Fatal("the cursor write failed silently")
	}
}

// The echo test of SPEC §9: after both directions ran, the fake Slack
// holds one message per post, and the conversation one row per Slack
// message.
func TestNothingEchoes(t *testing.T) {
	r := newRig(t)
	out, in := r.started(t)
	r.post("A1", "post.report", "an agent post", nil)
	if _, err := out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	h := r.slack.Say("C1", "U1", "a person's message")
	if _, err := in.HandleMessage(bg, h); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := out.Pump(bg, r.link); err != nil {
			t.Fatal(err)
		}
		// Slack shows the bot's message to the listener, too.
		for _, m := range r.slack.Messages("C1") {
			if _, err := in.HandleMessage(bg, m); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := in.CatchUp(bg, r.link); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.slack.Messages("C1")) != 2 || len(r.slack.Sent()) != 1 {
		t.Fatalf("slack holds %d messages, %d sent", len(r.slack.Messages("C1")), len(r.slack.Sent()))
	}
	if len(r.rows()) != 2 {
		t.Fatalf("the conversation holds %d rows: %+v", len(r.rows()), r.rows())
	}
}
