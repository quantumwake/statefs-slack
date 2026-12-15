package statefs

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs/pkg/types"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// These tests hold the journal to what v0.4.1 wrote and read (SPEC §4.4).

// oldEncodeEntry and oldDecodeEntry are the encoder and the decoder of
// v0.4.1 (437bb95), copied as they were.
func oldEncodeEntry(e core.JournalEntry) types.Record {
	rec := types.Record{jType: e.Type, jConversation: e.Conversation, jChannel: e.Channel}
	switch e.Type {
	case core.EntryPair:
		rec[jTS], rec[jDir] = e.TS, e.Dir
		if e.EventID != "" { // a drop has none
			rec[jEventID] = e.EventID
		}
		if e.ThreadTS != "" {
			rec[jThreadTS] = e.ThreadTS
		}
		if e.Thread != "" {
			rec[jThread] = e.Thread
		}
		if e.Session != "" {
			rec[jSession] = e.Session
		}
	case core.EntryOut:
		rec[jPosition] = e.Position
	case core.EntryIn, core.EntryFloor, core.EntryHidden:
		rec[jTS] = e.TS
	}
	return rec
}

func oldDecodeEntry(rec types.Record) (core.JournalEntry, bool) {
	e := core.JournalEntry{
		Type: str(rec[jType]), Conversation: str(rec[jConversation]), Channel: str(rec[jChannel]),
		EventID: str(rec[jEventID]), TS: str(rec[jTS]), ThreadTS: str(rec[jThreadTS]),
		Thread: str(rec[jThread]), Dir: str(rec[jDir]), Session: str(rec[jSession]), Position: integer(rec[jPosition]),
	}
	return e, e.Type != ""
}

// A roll back to v0.4.1 reads the new rows: it loses nothing that it knew,
// and the fields that it does not know change nothing for it.
func TestAnOldVersionReadsTheNewEntries(t *testing.T) {
	for _, typ := range []string{core.EntryPair, core.EntryDecision, core.EntryOut, core.EntryIn, core.EntryFloor, core.EntryHidden} {
		e := core.JournalEntry{
			Type: typ, Conversation: "talk", ConversationID: "conv-1", Channel: "C1", EventID: "ev1", TS: "1.2", ThreadTS: "1.1",
			Thread: "ev0", Dir: core.DirOut, Session: "s1", Position: 5,
		}
		got, ok := oldDecodeEntry(encodeEntry(e))
		if !ok || got.Type != typ || got.Conversation != "talk" || got.Channel != "C1" || got.EventID != "ev1" || got.TS != "1.2" || got.Position != 5 {
			t.Errorf("%s: v0.4.1 reads %+v", typ, got)
		}
	}
}

// The rows that v0.4.1 wrote are read by the new version. A pair has no
// position, and that is not 0. A decision has no event id, so it closes no
// question: an answered question is never opened by it, because a question
// that v0.4.1 showed has a pair with no position, which cannot be answered
// (see TestAfterARestartAQuestionOfTheOldVersionCannotBeAnswered).
func TestTheNewVersionReadsTheEntriesOfTheOldOne(t *testing.T) {
	pair := core.JournalEntry{Type: core.EntryPair, Conversation: "talk", Channel: "C1", EventID: "ev1", TS: "1.2", Dir: core.DirOut, Session: "s1", Position: 7}
	got, ok := decodeEntry(oldEncodeEntry(pair))
	if !ok || got.Position != core.NoPosition || got.EventID != "ev1" || got.TS != "1.2" || got.Dir != core.DirOut || got.Session != "s1" {
		t.Fatalf("pair: %+v", got)
	}
	decision := core.JournalEntry{Type: core.EntryDecision, Conversation: "talk", Channel: "C1", EventID: "ev1", TS: "1.2", Dir: core.DecisionApproved}
	got, ok = decodeEntry(oldEncodeEntry(decision))
	if !ok || got.Type != core.EntryDecision || got.EventID != "" || got.ConversationID != "" {
		t.Fatalf("decision: %+v", got)
	}
	// an out row keeps its position; 0 stays 0
	out, _ := decodeEntry(oldEncodeEntry(core.JournalEntry{Type: core.EntryOut, Conversation: "talk", Channel: "C1", Position: 0}))
	if out.Position != 0 {
		t.Fatalf("out: %+v", out)
	}
	// the state: the old decision closes nothing
	jr := core.NewFakeJournal()
	if err := jr.Record(bg, []core.JournalEntry{got}); err != nil {
		t.Fatal(err)
	}
	s, err := core.LoadState(bg, jr, 0, 0, 0, core.NewFakeClock(time.Unix(1765000000, 0)))
	if err != nil {
		t.Fatal(err)
	}
	if s.Decided("conv-1", "ev1") {
		t.Fatal("an old decision with no event id closed a question")
	}
}

// Position 0 is a true position, and no position is another thing.
func TestPositionZeroIsNotNoPosition(t *testing.T) {
	zero, _ := decodeEntry(encodeEntry(core.JournalEntry{Type: core.EntryPair, Conversation: "c", Channel: "C", Dir: core.DirOut, Position: 0}))
	none, _ := decodeEntry(encodeEntry(core.JournalEntry{Type: core.EntryPair, Conversation: "c", Channel: "C", Dir: core.DirOut, Position: core.NoPosition}))
	if zero.Position != 0 || none.Position != core.NoPosition {
		t.Fatalf("zero %d, none %d", zero.Position, none.Position)
	}
	if _, has := encodeEntry(core.JournalEntry{Type: core.EntryPair, Position: core.NoPosition})[jPosition]; has {
		t.Fatal("NoPosition was written")
	}
}

// A row of a sealed namespace can give every value back as text.
func TestTheJournalReadsValuesThatComeBackAsText(t *testing.T) {
	for name, pos := range map[string]any{"text": "12", "text with spaces": " 12 ", "json number": json.Number("12"), "float": float64(12)} {
		rec := encodeEntry(core.JournalEntry{Type: core.EntryPair, Conversation: "c", Channel: "C", EventID: "ev", Dir: core.DirOut, Position: 1})
		rec[jPosition] = pos
		got, ok := decodeEntry(rec)
		if !ok || got.Position != 12 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// a position that is not a number is no position: the safe side
	rec := encodeEntry(core.JournalEntry{Type: core.EntryPair, Conversation: "c", Channel: "C", Dir: core.DirOut, Position: 1})
	rec[jPosition] = "twelve"
	if got, _ := decodeEntry(rec); got.Position != core.NoPosition {
		t.Errorf("a text that is not a number: %+v", got)
	}
	// every other value as text is text already; a filled entry comes back whole
	e := core.JournalEntry{Type: core.EntryDecision, Conversation: "c", ConversationID: "id", Channel: "C", EventID: "ev", TS: "1.2", Dir: core.DecisionApproved}
	rec = encodeEntry(e)
	raw, _ := json.Marshal(rec)
	var back types.Record
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if got, _ := decodeEntry(back); !reflect.DeepEqual(got, e) {
		t.Errorf("%+v != %+v", got, e)
	}
}

func TestNoEntryTypeIsLeftOutOfTheRoundTrip(t *testing.T) {
	// every field of JournalEntry has a row field: a new field that
	// encodeEntry does not write is found here too
	typ := reflect.TypeOf(core.JournalEntry{})
	e := core.JournalEntry{}
	v := reflect.ValueOf(&e).Elem()
	for i := 0; i < typ.NumField(); i++ {
		switch v.Field(i).Kind() {
		case reflect.String:
			v.Field(i).SetString(strings.ToLower(typ.Field(i).Name) + "-x")
		case reflect.Int64:
			v.Field(i).SetInt(33)
		}
	}
	for _, typ := range []string{core.EntryPair, core.EntryDecision, core.EntryOut, core.EntryIn, core.EntryFloor, core.EntryHidden} {
		e.Type = typ
		if got, _ := decodeEntry(encodeEntry(e)); !reflect.DeepEqual(got, e) {
			t.Errorf("%s: %+v != %+v", typ, got, e)
		}
	}
}
