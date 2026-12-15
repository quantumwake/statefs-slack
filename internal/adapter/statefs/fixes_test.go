package statefs

// Regression tests for the review of PR #2 (finding 9). Each one failed
// on d210de1.

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// Finding 9: a conversation whose name is past the first page of the name
// search (a substring search) is still found.
func TestResolveFindsANameBeyondTheFirstPage(t *testing.T) {
	f := newFakeStatefs(t)
	for i := 0; i < 150; i++ {
		f.add(fmt.Sprintf("talk-%03d", i))
	}
	want := f.add("talk")
	c := NewConversations(f.client(), ConversationsConfig{})
	id, err := c.Resolve(bg, "talk")
	if err != nil || id != want {
		t.Fatalf("Resolve = %q, %v; want %q", id, err, want)
	}
	// A second "talk" on a later page still makes the name ambiguous.
	for i := 0; i < 150; i++ {
		f.add(fmt.Sprintf("talk-b-%03d", i))
	}
	f.add("talk")
	if _, err := c.Resolve(bg, "talk"); !errors.Is(err, core.ErrNotFound) || !strings.Contains(err.Error(), "2 conversations") {
		t.Fatalf("two conversations named talk, pages apart: %v", err)
	}
}

// Finding 9: the journal is found past the first page too.
func TestJournalFindsItsNamespaceBeyondTheFirstPage(t *testing.T) {
	f := newFakeStatefs(t)
	name := "statefs-slack/T1/journal"
	for i := 0; i < 150; i++ {
		f.add(fmt.Sprintf("%s-old-%03d", name, i))
	}
	want := f.addOwned(name, f.membership)
	j := NewJournal(f.client(), JournalConfig{Owner: "m-bridge", Name: name})
	if _, err := loadAll(j); err != nil {
		t.Fatal(err)
	}
	if j.id != want {
		t.Fatalf("journal %q, want %q", j.id, want)
	}
}

// Finding 9: a namespace with the journal's name that the bridge does not
// own is never adopted: the bridge refuses to start.
func TestJournalRefusesANamespaceItDoesNotOwn(t *testing.T) {
	f := newFakeStatefs(t)
	name := "statefs-slack/T1/journal"
	foreign := f.addOwned(name, "m-someone-else")
	f.push(foreign, encodeEntry(core.JournalEntry{Type: core.EntryOut, Conversation: "c", Channel: "C", Position: 99}))
	j := NewJournal(f.client(), JournalConfig{Owner: "m-bridge", Name: name})
	st, err := loadAll(j)
	if err == nil || !strings.Contains(err.Error(), "does not own") {
		t.Fatalf("a foreign journal was adopted: %+v, %v", st, err)
	}
	if err := j.Record(bg, []core.JournalEntry{{Type: core.EntryIn, TS: "1.1"}}); err == nil {
		t.Fatal("wrote to a foreign journal")
	}
	if len(f.stored(foreign)) != 1 {
		t.Fatal("the foreign namespace was written")
	}
}
