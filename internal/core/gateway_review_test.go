package core_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// In a self-service tenant the directory names a new member
// <slug>.<name> (statefs identity.go, the self-service naming rule). The
// enrollment answers that name, and the identity file must sign with it:
// a file with another name never gets a token.
func TestConnectTakesTheNameTheEnrollmentAnswers(t *testing.T) {
	g := newGateway(t)
	g.admins.Seat("t1", core.Member{Username: "acme.slack-gateway-acme", Kind: "service"})
	g.enroll.Username = "acme.slack-gateway-acme"
	org, err := g.connect.Connect(context.Background(), g.who, g.req())
	if err != nil {
		t.Fatalf("Connect in a self-service tenant = %v", err)
	}
	id, _ := g.sealer.Open(org.Tenant, core.FieldIdentity, org.SealedIdentity)
	if !strings.Contains(string(id), `"username":"acme.slack-gateway-acme"`) {
		t.Fatalf("the identity file is %s, want the name the enrollment answered", id)
	}
}

// badURLEnroller refuses every URL as bad input, as the statefs adapter
// refuses a URL of another host: nothing is sent.
type badURLEnroller struct{ calls int }

func (b *badURLEnroller) Enroll(context.Context, string, []byte, []string) (string, error) {
	b.calls++
	return "", fmt.Errorf("%w: enroll_url is not a URL of this gateway's directory", core.ErrBadInput)
}

// Connect checks the plugin's member before the URL is spent, and the name
// the enrollment answers after.
func TestConnectChecksTheMember(t *testing.T) {
	ctx := context.Background()
	t.Run("no member: the URL is not spent", func(t *testing.T) {
		g := newGateway(t)
		g.admins = core.NewFakeAdmins()
		g.admins.Allow("admin-token", g.who)
		g.admins.Seat("t1", core.Member{Username: "slack-gateway-acme", Kind: "agent"})
		g.connect = core.NewConnect(g.orgs, g.sealer, g.check, g.admins, g.enroll, core.NewFakeBridgeKey, g.clock)
		_, err := g.connect.Connect(ctx, g.who, g.req())
		if !errors.Is(err, core.ErrBridgeMember) || !strings.Contains(err.Error(), "slack-gateway-acme or acme.slack-gateway-acme") {
			t.Fatalf("Connect = %v, want ErrBridgeMember naming both names", err)
		}
		if len(g.enroll.Keys) != 0 {
			t.Fatal("the URL was spent")
		}
	})
	t.Run("the enrollment answers another member", func(t *testing.T) {
		g := newGateway(t)
		g.admins.Seat("t1", core.Member{Username: "other-bot", Kind: "service"})
		g.enroll.Username = "other-bot"
		_, err := g.connect.Connect(ctx, g.who, g.req())
		if !errors.Is(err, core.ErrBridgeMember) || !strings.Contains(err.Error(), `"other-bot"`) {
			t.Fatalf("Connect = %v", err)
		}
		if _, err := g.orgs.Get(ctx, "t1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatal("a record was stored")
		}
	})
	t.Run("the enrollment answers a plugin name that is not a member here", func(t *testing.T) {
		g := newGateway(t)
		g.enroll.Username = "acme.slack-gateway-acme" // not seated in t1
		if _, err := g.connect.Connect(ctx, g.who, g.req()); !errors.Is(err, core.ErrBridgeMember) {
			t.Fatalf("Connect = %v", err)
		}
	})
	t.Run("a username is held to its name", func(t *testing.T) {
		g := newGateway(t)
		g.admins.Seat("t1", core.Member{Username: "acme.slack-gateway-acme", Kind: "service"})
		r := g.req()
		r.Username = "acme.slack-gateway-acme" // home said so, but the URL is for slack-gateway-acme
		if _, err := g.connect.Connect(ctx, g.who, r); !errors.Is(err, core.ErrBridgeMember) {
			t.Fatalf("Connect = %v", err)
		}
		r.Username = "slack-gateway-globex"
		if _, err := g.connect.Connect(ctx, g.who, r); !errors.Is(err, core.ErrBadInput) {
			t.Fatalf("Connect with another organization's name = %v, want ErrBadInput", err)
		}
	})
	t.Run("the members cannot be read", func(t *testing.T) {
		g := newGateway(t)
		g.admins.MembersErr = errors.New("directory down")
		if _, err := g.connect.Connect(ctx, g.who, g.req()); err == nil || errors.Is(err, core.ErrBridgeMember) {
			t.Fatalf("Connect = %v", err)
		}
		r := g.req()
		r.Bearer = "expired"
		if _, err := g.connect.Connect(ctx, g.who, r); !errors.Is(err, core.ErrUnauthorized) {
			t.Fatalf("Connect with a token the directory no longer takes = %v", err)
		}
	})
	t.Run("a URL the Enroller refuses as bad input stays bad input", func(t *testing.T) {
		g := newGateway(t)
		bad := &badURLEnroller{}
		c := core.NewConnect(g.orgs, g.sealer, g.check, g.admins, bad, core.NewFakeBridgeKey, g.clock)
		_, err := c.Connect(ctx, g.who, g.req())
		if !errors.Is(err, core.ErrBadInput) || errors.Is(err, core.ErrEnrollFailed) || bad.calls != 1 {
			t.Fatalf("Connect = %v", err)
		}
	})
}

func TestBridgeNames(t *testing.T) {
	got := core.BridgeNames("initech")
	if len(got) != 2 || got[0] != "slack-gateway-initech" || got[1] != "initech.slack-gateway-initech" {
		t.Fatalf("BridgeNames = %v", got)
	}
}
