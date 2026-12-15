package statefs

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"
	"github.com/quantumwake/statefs/pkg/types"

	"github.com/quantumwake/statefs-slack/internal/core"
)

var bg = context.Background()

// goldenRecord reads a golden file the way the client hands rows over:
// JSON with whole numbers as int64.
func goldenRecord(t *testing.T, name string) types.Record {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var rec types.Record
	if err := dec.Decode(&rec); err != nil {
		t.Fatal(err)
	}
	for k, v := range rec {
		if n, ok := v.(json.Number); ok {
			i, _ := n.Int64()
			rec[k] = i
		}
	}
	return rec
}

// The golden files are parley's testdata/events. A row read and written
// again keeps every field the bridge handles.
func TestGoldenRowsRoundTrip(t *testing.T) {
	files, _ := filepath.Glob("testdata/post.*.json")
	if len(files) < 8 {
		t.Fatalf("only %d golden files", len(files))
	}
	handled := []string{"event_id", "ts_ms", "source", "kind", "role", "identity", "participant", "to", "thread", "reply_to", "tags", "content"}
	for _, f := range files {
		name := filepath.Base(f)
		t.Run(name, func(t *testing.T) {
			golden := goldenRecord(t, name)
			p, err := decodePost(golden)
			if err != nil {
				t.Fatal(err)
			}
			enc := encodePost(p, 7)
			if enc["seq"] != int64(7) {
				t.Fatalf("seq %v", enc["seq"])
			}
			for _, k := range handled {
				want, have := golden[k], enc[k]
				if m, ok := want.(map[string]any); ok && len(m) == 0 {
					want = nil // parley writes an empty content as {}
				}
				if want == nil && have == nil {
					continue
				}
				wb, _ := json.Marshal(want)
				hb, _ := json.Marshal(have)
				if string(wb) != string(hb) {
					t.Errorf("%s: wrote %s, parley has %s", k, hb, wb)
				}
			}
			if _, ok := enc["_by"]; ok {
				t.Error("the bridge wrote _by: the member stamps it")
			}
			if _, ok := enc["ts_ms"].(int64); !ok {
				t.Errorf("ts_ms is %T, want int64", enc["ts_ms"])
			}
		})
	}
}

func TestDecodeSpecifics(t *testing.T) {
	rec := goldenRecord(t, "post.report.json")
	p, _ := decodePost(rec)
	if p.EventID != "01J6AAAAAAAAAAAAAAAAAAAA12" || p.Kind != "post.report" || p.Identity != "alice" ||
		p.Text != "3 conversations, 0 failures" || p.TSMs != 1725000000012 || !reflect.DeepEqual(p.Tags, []string{"nightly"}) {
		t.Fatalf("%+v", p)
	}
	if p.Content != nil {
		t.Fatalf("content beyond text: %v", p.Content)
	}

	// Unknown content fields are kept, numbers stay whole.
	rec = goldenRecord(t, "post.request.json")
	p, _ = decodePost(rec)
	if p.To != "*" || p.Content["task"] != "summarize" {
		t.Fatalf("%+v", p)
	}
	if p.Content["due_ms"] != int64(1725003600000) {
		t.Fatalf("due_ms is %#v", p.Content["due_ms"])
	}
	if r, _ := p.Content["range"].([]any); len(r) != 2 || r[0] != int64(120) {
		t.Fatalf("range is %#v", p.Content["range"])
	}
}

func TestDecodeReadPathShapes(t *testing.T) {
	// The member's read path: content as JSON text, tags as a string, whole
	// numbers as json.Number, a float.
	rec := types.Record{
		"event_id": "E", "kind": "post.comment", "ts_ms": json.Number("1725000000012"),
		"tags": "a, b ,", "cc": []any{"x", 3, "y"}, "_by": "slack-gateway",
		"content": `{"text":"hi","n":12,"f":1.5,"big":1234567890123456789,"deep":{"k":[1,2]}}`,
	}
	p, err := decodePost(rec)
	if err != nil {
		t.Fatal(err)
	}
	if p.Text != "hi" || p.TSMs != 1725000000012 || p.By != "slack-gateway" ||
		!reflect.DeepEqual(p.Tags, []string{"a", "b"}) || !reflect.DeepEqual(p.CC, []string{"x", "y"}) {
		t.Fatalf("%+v", p)
	}
	if p.Content["n"] != int64(12) || p.Content["f"] != 1.5 || p.Content["big"] != int64(1234567890123456789) {
		t.Fatalf("numbers: %#v", p.Content)
	}
	if k := p.Content["deep"].(map[string]any)["k"].([]any); k[1] != int64(2) {
		t.Fatalf("nested %#v", k)
	}

	for name, rec := range map[string]types.Record{
		"no id": {"kind": "post.comment"}, "no kind": {"event_id": "E"}, "empty": {},
	} {
		if _, err := decodePost(rec); !errors.Is(err, errBadRow) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Bad content is no content; other number types read as numbers.
	p, _ = decodePost(types.Record{"event_id": "E", "kind": "post.comment", "content": "not json", "ts_ms": 5, "tags": 3})
	if p.Text != "" || p.TSMs != 5 || p.Tags != nil {
		t.Fatalf("%+v", p)
	}
	p, _ = decodePost(types.Record{"event_id": "E", "kind": "post.comment", "content": 7, "ts_ms": 5.0})
	if p.TSMs != 5 || p.Content != nil {
		t.Fatalf("%+v", p)
	}
	if integer(json.Number("x")) != 0 || integer("s") != 0 {
		t.Fatal("integer")
	}
}

func TestEncodeLeavesEmptyFieldsOut(t *testing.T) {
	rec := encodePost(core.Post{EventID: "E", Kind: "post.comment", Source: "s", TSMs: 1}, 1)
	for _, k := range []string{"role", "identity", "participant", "to", "cc", "thread", "reply_to", "tags", "content", "_by"} {
		if _, ok := rec[k]; ok {
			t.Errorf("%s is written when empty", k)
		}
	}
}

func TestReadsStringifiedContent(t *testing.T) {
	f := newFakeStatefs(t)
	f.stringify = true
	c := NewConversations(f.client(), ConversationsConfig{})
	f.add("talk")
	id, err := c.Resolve(bg, "talk")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Append(bg, id, []core.Post{bridge("E", "hello", map[string]any{"slack": map[string]any{"ts": "1.2"}})}); err != nil {
		t.Fatal(err)
	}
	got, err := c.Scan(bg, id, 0, 5)
	if err != nil || len(got) != 1 || got[0].Text != "hello" || got[0].Content["slack"].(map[string]any)["ts"] != "1.2" {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestResolveErrors(t *testing.T) {
	f := newFakeStatefs(t)
	f.tickets = true
	c := NewConversations(f.client(), ConversationsConfig{})
	f.add("talk")

	f.mu.Lock()
	f.findCode = 500
	f.mu.Unlock()
	if _, err := c.Resolve(bg, "talk"); err == nil || errors.Is(err, core.ErrNotFound) {
		t.Fatalf("find error: %v", err)
	}
	f.mu.Lock()
	f.findCode = 0
	f.tickCode = 500
	f.mu.Unlock()
	if _, err := c.Resolve(bg, "talk"); err == nil || errors.Is(err, core.ErrNoAccess) {
		t.Fatalf("ticket error: %v", err)
	}
	talk := f.idOf("talk")
	f.mu.Lock()
	f.tickCode = 0
	f.deny[talk+"|write"] = true
	f.mu.Unlock()
	if _, err := c.Resolve(bg, "talk"); !errors.Is(err, core.ErrNoAccess) {
		t.Fatalf("read only: %v: a read grant is not enough", err)
	}
	// A directory that mints no tickets cannot say: the link passes.
	f.mu.Lock()
	f.tickets = false
	f.mu.Unlock()
	if _, err := c.Resolve(bg, "talk"); err != nil {
		t.Fatal(err)
	}
	dead := NewConversations(f.client(), ConversationsConfig{})
	f.server.Close()
	if _, err := dead.Resolve(bg, "talk"); err == nil {
		t.Fatal("a dead directory")
	}
}

func TestDataPlaneErrors(t *testing.T) {
	f := newFakeStatefs(t)
	c := NewConversations(f.client(), ConversationsConfig{})
	id := f.add("talk")

	f.mu.Lock()
	f.routeErr[id] = 403
	f.mu.Unlock()
	if _, err := c.Head(bg, id); !errors.Is(err, core.ErrNoAccess) {
		t.Fatalf("Head: %v", err)
	}
	if _, err := c.Scan(bg, id, 0, 1); !errors.Is(err, core.ErrNoAccess) {
		t.Fatalf("Scan: %v", err)
	}
	f.mu.Lock()
	f.routeErr[id] = 500
	f.mu.Unlock()
	if _, err := c.Head(bg, id); err == nil || errors.Is(err, core.ErrNoAccess) || errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Head: %v", err)
	}
	f.mu.Lock()
	delete(f.routeErr, id)
	f.appendEr = 500
	f.mu.Unlock()
	post := []core.Post{bridge("E", "x", nil)}
	if _, err := c.Append(bg, id, post); err == nil {
		t.Fatal("Append of a refused write")
	}
	f.mu.Lock()
	f.appendEr = 0
	f.mu.Unlock()
	if first, err := c.Append(bg, id, post); err != nil || first != 0 {
		t.Fatalf("Append after the error (the write session is opened again): %d, %v", first, err)
	}
	if n, err := c.Append(bg, id, nil); n != 0 || err != nil {
		t.Fatal("empty Append")
	}
	if got, err := c.Scan(bg, id, 0, 0); got != nil || err != nil {
		t.Fatal("Scan of nothing")
	}
	if _, err := c.Append(bg, "ns-9999", post); err == nil {
		t.Fatal("Append to a missing namespace")
	}
	if _, err := c.Scan(bg, id, 0, 1); err != nil {
		t.Fatal(err)
	}
	f.server.Close()
	if _, err := c.Scan(bg, id, 5, 1); err == nil {
		t.Fatal("Scan of a dead member")
	}
}

func TestBadRowsAreCounted(t *testing.T) {
	f := newFakeStatefs(t)
	bad := 0
	c := NewConversations(f.client(), ConversationsConfig{OnBadRow: func() { bad++ }, PageRows: 2})
	id := f.add("talk")
	f.push(id, types.Record{"x": 1}, types.Record{"y": 2}, types.Record{"z": 3})
	got, err := c.Scan(bg, id, 0, 5)
	if err != nil || len(got) != 0 || bad != 3 {
		t.Fatalf("%v, %v, bad %d", got, err, bad)
	}
}

func TestWaitFallsBackWhenTheMemberHasNoTail(t *testing.T) {
	f := newFakeStatefs(t)
	c := NewConversations(f.client(), ConversationsConfig{Tail: f.tailClient(), PollInterval: 30 * time.Millisecond})
	id := f.add("talk")
	start := time.Now()
	if err := c.Wait(bg, id, 0, time.Hour); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second || !c.noEvents {
		t.Fatalf("waited %s, noEvents %v", time.Since(start), c.noEvents)
	}
	// Remembered: the next Wait does not ask the member again.
	if err := c.Wait(bg, id, 0, time.Hour); err != nil {
		t.Fatal(err)
	}
	// An unknown conversation: the route fails, Wait polls.
	c2 := NewConversations(f.client(), ConversationsConfig{Tail: f.tailClient(), PollInterval: 5 * time.Millisecond})
	if err := c2.Wait(bg, "ns-9999", 0, time.Hour); err != nil {
		t.Fatal(err)
	}
}

func TestWaitTailTimesOut(t *testing.T) {
	f := newFakeStatefs(t)
	f.events = true
	c := NewConversations(f.client(), ConversationsConfig{Tail: f.tailClient()})
	id := f.add("talk")
	start := time.Now()
	if err := c.Wait(bg, id, 0, 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 90*time.Millisecond {
		t.Fatal("returned early")
	}
}

func TestJournalCreateAndConflict(t *testing.T) {
	f := newFakeStatefs(t)
	j := NewJournal(f.client(), JournalConfig{Owner: "m-bridge", Name: "statefs-slack/T1/journal", Sync: true})
	if err := j.Record(bg, []core.JournalEntry{{Type: core.EntryOut, Conversation: "c", Channel: "C", Position: 3}}); err != nil {
		t.Fatal(err)
	}
	id := f.idOf("statefs-slack/T1/journal")
	rows := f.stored(id)
	if id == "" || len(rows) != 1 || rows[0]["type"] != "out" || integer(rows[0]["position"]) != 3 {
		t.Fatalf("%v %v", id, rows)
	}
	// A second journal object finds the namespace again and does not
	// make another.
	j2 := NewJournal(f.client(), JournalConfig{Owner: "m-bridge", Name: "statefs-slack/T1/journal"})
	st, err := loadAll(j2)
	if err != nil || len(st.Entries) != 1 || st.Entries[0].Position != 3 {
		t.Fatalf("%+v, %v", st, err)
	}
	if len(f.names) != 1 {
		t.Fatalf("namespaces %v", f.names)
	}
	// Similar names do not count.
	f.add("statefs-slack/T1/journal-old")
	j3 := NewJournal(f.client(), JournalConfig{Owner: "m-bridge", Name: "statefs-slack/T1/journal"})
	if _, err := loadAll(j3); err != nil {
		t.Fatal(err)
	}
	if err := j3.Record(bg, nil); err != nil {
		t.Fatal(err)
	}
}

func TestJournalErrors(t *testing.T) {
	f := newFakeStatefs(t)
	j := NewJournal(f.client(), JournalConfig{Owner: "m-bridge", Name: "statefs-slack/T1/journal"})
	f.mu.Lock()
	f.findCode = 500
	f.mu.Unlock()
	if _, err := loadAll(j); err == nil {
		t.Fatal("find error")
	}
	if err := j.Record(bg, []core.JournalEntry{{Type: core.EntryIn}}); err == nil {
		t.Fatal("find error")
	}
	f.mu.Lock()
	f.findCode = 0
	f.mu.Unlock()
	if err := j.Record(bg, []core.JournalEntry{{Type: core.EntryIn, TS: "1.1"}}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.appendEr = 500
	f.mu.Unlock()
	if err := j.Record(bg, []core.JournalEntry{{Type: core.EntryIn, TS: "1.2"}}); err == nil {
		t.Fatal("append error")
	}
	id := f.idOf("statefs-slack/T1/journal")
	f.mu.Lock()
	f.appendEr = 0
	f.routeErr[id] = 500
	f.mu.Unlock()
	if _, err := loadAll(j); err == nil {
		t.Fatal("route error")
	}
	f.mu.Lock()
	delete(f.routeErr, id)
	f.mu.Unlock()
	// A row that is not the journal's is skipped.
	f.push(id, types.Record{"hello": 1})
	st, err := loadAll(j)
	if err != nil || len(st.Entries) != 1 {
		t.Fatalf("%+v, %v", st, err)
	}
	f.server.Close()
	if _, err := loadAll(j); err == nil {
		t.Fatal("dead")
	}
}

func TestJournalCreateRace(t *testing.T) {
	// The create answers 409 because another writer made the name between
	// the find and the create: take theirs.
	f := newFakeStatefs(t)
	j := NewJournal(f.client(), JournalConfig{Owner: "m-bridge", Name: "n"})
	racing := &racingFake{fakeStatefs: f}
	_ = racing
	id := f.addOwned("n", f.membership)
	// Hide the namespace from the first find only.
	f.mu.Lock()
	f.hideFinds = 1
	f.mu.Unlock()
	st, err := loadAll(j)
	if err != nil || len(st.Entries) != 0 || j.id != id {
		t.Fatalf("%+v, %v, id %q want %q", st, err, j.id, id)
	}

	// The name is taken but never found: an error, not a loop.
	f2 := newFakeStatefs(t)
	f2.add("n")
	f2.mu.Lock()
	f2.hideFinds = 2
	f2.mu.Unlock()
	if _, err := loadAll(NewJournal(f2.client(), JournalConfig{Owner: "m-bridge", Name: "n"})); err == nil || !strings.Contains(err.Error(), "taken") {
		t.Fatalf("%v", err)
	}
	// A create that fails some other way.
	f3 := newFakeStatefs(t)
	f3.mu.Lock()
	f3.createCode = 500
	f3.mu.Unlock()
	if _, err := loadAll(NewJournal(f3.client(), JournalConfig{Owner: "m-bridge", Name: "n"})); err == nil {
		t.Fatal("create error")
	}
	// The conflict find fails.
	f4 := newFakeStatefs(t)
	f4.add("n")
	f4.mu.Lock()
	f4.hideFinds = 1
	f4.findFailAfterHide = true
	f4.mu.Unlock()
	if _, err := loadAll(NewJournal(f4.client(), JournalConfig{Owner: "m-bridge", Name: "n"})); err == nil {
		t.Fatal("second find error")
	}
}

type racingFake struct{ *fakeStatefs }

func TestEnrollRefusals(t *testing.T) {
	f := newFakeStatefs(t)
	key := make([]byte, 32)
	cases := map[string]struct {
		username string
		url      string
		key      []byte
		want     string
	}{
		"short key":      {username: "slack-gateway", url: f.server.URL + "/enroll#en_good", key: key[:5], want: "5 bytes"},
		"not a URL":      {username: "slack-gateway", url: "en_good", key: key, want: "not an http or https URL"},
		"bad URL":        {username: "slack-gateway", url: "http://%zz", key: key, want: "not an http or https URL"},
		"other scheme":   {username: "slack-gateway", url: "file:///enroll#en_good", key: key, want: "not an http or https URL"},
		"no token":       {username: "slack-gateway", url: f.server.URL + "/enroll", key: key, want: "has no token"},
		"used token":     {username: "slack-gateway", url: f.server.URL + "/enroll#en_used", key: key, want: "HTTP 401"},
		"other identity": {username: "other", url: f.server.URL + "/enroll#en_good", key: key, want: `for identity "slack-gateway"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := NewEnroller(f.server.Client(), EnrollerConfig{Username: tc.username}).Enroll(bg, tc.url, tc.key, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestEnrollTakesTheTokenFromTheQueryAndSendsTheCaps(t *testing.T) {
	f := newFakeStatefs(t)
	e := NewEnroller(f.server.Client(), EnrollerConfig{Username: "slack-gateway"})
	if _, err := e.Enroll(bg, f.server.URL+"/enroll?token=en_good", make([]byte, 32), []string{"read", "write"}); err != nil {
		t.Fatal(err)
	}
	got := f.enrolls[0]
	if got["label"] != "statefs-slack" || got["alg"] != "ed25519" || !reflect.DeepEqual(got["caps"], []any{"read", "write"}) {
		t.Fatalf("%v", got)
	}
}

func TestKeygenThenEnroll(t *testing.T) {
	f := newFakeStatefs(t)
	identity, pub, err := NewKeygen(KeygenConfig{Username: "slack-gateway"}).Generate()
	if err != nil {
		t.Fatal(err)
	}
	file, err := identityfile.Parse(string(identity))
	if err != nil || file.Username != "slack-gateway" || file.Alg != "ed25519" {
		t.Fatalf("%+v, %v", file, err)
	}
	priv, _ := file.Private()
	if !priv.Public().(ed25519.PublicKey).Equal(ed25519.PublicKey(pub)) {
		t.Fatal("the public key is not the identity file's")
	}
	e := NewEnroller(f.server.Client(), EnrollerConfig{Username: "slack-gateway"})
	if _, err := e.Enroll(bg, f.server.URL+"/enroll#en_good", pub, []string{"read", "write"}); err != nil {
		t.Fatal(err)
	}
	if f.enrolls[0]["public_key"] != base64.StdEncoding.EncodeToString(pub) {
		t.Fatal("enrolled another key")
	}
	if _, _, err := NewKeygen(KeygenConfig{}).Generate(); err == nil {
		t.Fatal("Generate made an identity file with no username")
	}
}

// bridge is a post the bridge may write (core.CheckBridgePost).
func bridge(id, text string, content map[string]any) core.Post {
	return core.Post{
		EventID: id, Kind: "post.comment", Role: "user", Source: "statefs-slack", Participant: "slack:U1",
		Tags: []string{"bridge", "slack", "external"}, TSMs: 1, Text: text, Content: content, Position: -1,
	}
}

// S4 at the edge: the refused post never reaches statefs.
func TestAppendRefusesWhatCoreForbids(t *testing.T) {
	f := newFakeStatefs(t)
	c := NewConversations(f.client(), ConversationsConfig{})
	id := f.add("talk")
	p := bridge("E", "x", nil)
	p.ReplyTo = "01J6AAAAAAAAAAAAAAAAAAAA11"
	if _, err := c.Append(bg, id, []core.Post{p}); !errors.Is(err, core.ErrBadPost) {
		t.Fatalf("%v", err)
	}
	if len(f.stored(id)) != 0 {
		t.Fatal("a refused post reached statefs")
	}
}

// The directory answers 404 to /auth/ticket for two different things
// (statefs cluster/pkg/api/identity.go). Only "ticket minting not
// enabled" may pass; "namespace not pinned" is a missing conversation,
// and any other 404 is an error, never an allow.
func TestResolveTicket404(t *testing.T) {
	f := newFakeStatefs(t)
	f.tickets = true
	c := NewConversations(f.client(), ConversationsConfig{})
	f.add("talk")
	talk := f.idOf("talk")

	f.mu.Lock()
	f.unpinned[talk] = true
	f.mu.Unlock()
	if _, err := c.Resolve(bg, "talk"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("namespace not pinned must refuse the link as not found, got %v", err)
	}

	for _, tc := range []struct {
		body string
		want func(error) bool
	}{
		{`{"error":"ticket minting not enabled"}`, func(err error) bool { return err == nil }},
		{`{"error":"namespace not pinned"}`, func(err error) bool { return errors.Is(err, core.ErrNotFound) }},
		{`{"error":"something else"}`, func(err error) bool { return err != nil && !errors.Is(err, core.ErrNotFound) }},
		{`404 page not found`, func(err error) bool { return err != nil && !errors.Is(err, core.ErrNotFound) }},
		{``, func(err error) bool { return err != nil }},
	} {
		if err := notFoundTicket("read", []byte(tc.body)); !tc.want(err) {
			t.Errorf("body %q: got %v", tc.body, err)
		}
	}
}

// Two conversations with the same display name: the bridge refuses
// rather than guess which one the owner made public.
func TestResolveAmbiguousName(t *testing.T) {
	f := newFakeStatefs(t)
	c := NewConversations(f.client(), ConversationsConfig{})
	f.add("talk")
	f.add("talk")
	_, err := c.Resolve(bg, "talk")
	if !errors.Is(err, core.ErrNotFound) || !strings.Contains(err.Error(), "2 conversations") {
		t.Fatalf("two conversations named talk: %v", err)
	}
}

// Two conversations with one name: Resolve refuses to guess, and
// ResolveID takes the one whose id home sent (the home review's B4).
func TestResolveIDTellsTwoConversationsOfOneNameApart(t *testing.T) {
	f := newFakeStatefs(t)
	f.tickets = true
	c := NewConversations(f.client(), ConversationsConfig{})
	first, second := f.add("talk"), f.add("talk")
	if _, err := c.Resolve(bg, "talk"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Resolve of a name that two conversations have = %v", err)
	}
	for _, id := range []string{first, second} {
		if got, err := c.ResolveID(bg, "talk", id); err != nil || got != id {
			t.Fatalf("ResolveID(talk, %s) = %q, %v", id, got, err)
		}
	}
	// a search that fails is an error, not a mismatch
	f.mu.Lock()
	f.findCode = 500
	f.mu.Unlock()
	if _, err := c.ResolveID(bg, "talk", first); err == nil || errors.Is(err, core.ErrConversationMismatch) || errors.Is(err, core.ErrNotFound) {
		t.Fatalf("ResolveID with the search down = %v", err)
	}
}
