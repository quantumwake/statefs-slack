package statefs

import (
	"context"
	"testing"

	"github.com/quantumwake/statefs/pkg/types"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

// The adapters pass the same port contracts as the core fakes, over the
// real statefs client and a fake directory and member (fakeStatefs).

func TestConversationsConformance(t *testing.T) {
	for _, tail := range []string{"poll", "tail"} {
		t.Run(tail, func(t *testing.T) {
			coretest.Conversations(t, func(t *testing.T) coretest.ConversationsEnv {
				f := newFakeStatefs(t)
				f.tickets = true
				cfg := ConversationsConfig{PollInterval: 20e6}
				if tail == "tail" {
					f.events = true
					cfg.Tail = f.tailClient()
				}
				return coretest.ConversationsEnv{
					C:   NewConversations(f.client(), cfg),
					Add: func(name string) { f.add(name) },
					Deny: func(name string) {
						id := f.idOf(name)
						f.mu.Lock()
						f.deny[id+"|read"], f.deny[id+"|write"] = true, true
						f.mu.Unlock()
					},
					Junk:  func(name string) { f.push(f.idOf(name), types.Record{"hello": "not a post"}) },
					Seed:  func(name string, p core.Post) { f.push(f.idOf(name), encodePost(p, 1)) },
					Stamp: f.stamp,
					ID:    f.idOf,
				}
			})
		})
	}
}

func TestJournalConformance(t *testing.T) {
	coretest.Journal(t, func(t *testing.T) coretest.JournalEnv {
		f := newFakeStatefs(t)
		return coretest.JournalEnv{J: NewJournal(f.client(), JournalConfig{Owner: "m-bridge", Name: "statefs-slack/T1/journal"})}
	})
}

func TestEnrollerConformance(t *testing.T) {
	coretest.Enroller(t, func(t *testing.T) coretest.EnrollerEnv {
		f := newFakeStatefs(t)
		return coretest.EnrollerEnv{
			E:       NewEnroller(f.server.Client(), EnrollerConfig{Username: f.user}),
			GoodURL: f.server.URL + "/enroll#en_good", Username: f.user,
		}
	})
}

// The gateway's Enroller: no configured username, the directory pinned.
func TestGatewayEnrollerConformance(t *testing.T) {
	coretest.Enroller(t, func(t *testing.T) coretest.EnrollerEnv {
		f := newFakeStatefs(t)
		return coretest.EnrollerEnv{
			E:       NewEnroller(f.server.Client(), EnrollerConfig{Directory: f.server.URL}),
			GoodURL: f.server.URL + "/enroll#en_good", Username: f.user,
		}
	})
}

func TestBridgeKeyConformance(t *testing.T) {
	coretest.BridgeKey(t, func(t *testing.T) coretest.BridgeKeyEnv { return coretest.BridgeKeyEnv{New: NewBridgeKey} })
}

var _ core.Conversations = (*Conversations)(nil)
var _ core.Journal = (*Journal)(nil)
var _ core.Enroller = (*Enroller)(nil)

var _ = context.Background
