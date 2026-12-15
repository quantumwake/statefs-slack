package core_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

func TestFakeInstallsConformance(t *testing.T) {
	coretest.Installs(t, func(t *testing.T) coretest.InstallsEnv { return coretest.InstallsEnv{I: core.NewFakeInstalls()} })
}

func TestFakeInboxConformance(t *testing.T) {
	coretest.Inbox(t, func(t *testing.T) coretest.InboxEnv { return coretest.InboxEnv{I: core.NewFakeInbox()} })
}

func TestFakeSlackOAuthConformance(t *testing.T) {
	coretest.SlackOAuth(t, func(t *testing.T) coretest.SlackOAuthEnv {
		f := core.NewFakeSlackOAuth("signing-secret")
		want := core.OAuthGrant{TeamID: "T1", TeamName: "Acme", BotUserID: "U0BOT", BotToken: "xoxb-oauth-1"}
		f.Grants["good"] = want
		return coretest.SlackOAuthEnv{O: f, Sign: f.Sign, Code: "good", BadCode: "bad", Want: want}
	})
}

// install is the Installer on the fakes, for the organization of newGateway.
type install struct {
	*gateway
	installs *core.FakeInstalls
	inbox    *core.FakeInbox
	oauth    *core.FakeSlackOAuth
	revoker  *core.FakeRevoker
	in       *core.Installer
}

func newInstall(t *testing.T) *install {
	t.Helper()
	g := newGateway(t)
	i := &install{gateway: g, installs: core.NewFakeInstalls(), inbox: core.NewFakeInbox(), oauth: core.NewFakeSlackOAuth("signing-secret"), revoker: &core.FakeRevoker{}}
	i.oauth.Grants["code-1"] = core.OAuthGrant{TeamID: "T1", TeamName: "Acme", BotUserID: "U0BOT", BotToken: "xoxb-oauth-1"}
	i.in = core.NewInstaller(g.orgs, g.sealer, g.admins, g.enroll, i.installs, i.inbox, i.oauth, core.NewFakeBridgeKey, g.clock).
		WithDirectory("https://d.example").WithRevoker(i.revoker)
	return i
}

func (i *install) start(t *testing.T) (state string) {
	t.Helper()
	u, err := i.in.Start(context.Background(), i.who, core.InstallRequest{EnrollURL: "https://d.example/enroll#en_1", Bearer: "admin-token"})
	if err != nil {
		t.Fatal(err)
	}
	_, state, _ = strings.Cut(u, "state=")
	if state == "" {
		t.Fatalf("no state in %q", u)
	}
	return state
}

// accept is Slack's callback with code, for a new install: it answers the
// finish handle.
func (i *install) accept(t *testing.T, code string) (handle string) {
	t.Helper()
	handle, err := i.in.Accept(context.Background(), i.start(t), code)
	if err != nil {
		t.Fatal(err)
	}
	return handle
}

// finish is the admin's finish call, as the admin who started the install.
func (i *install) finish(handle string) (core.Installed, error) {
	return i.in.Finish(context.Background(), i.who, core.FinishRequest{Handle: handle, Bearer: "admin-token"})
}

func TestInstallStartStoresTheHashOfTheStateOnly(t *testing.T) {
	i := newInstall(t)
	state := i.start(t)
	hashes := i.installs.Hashes()
	if len(hashes) != 1 || hashes[0] != core.StateHash(state) || hashes[0] == state {
		t.Fatalf("stored %v for the state %q: want its SHA-256 only", hashes, state)
	}
	if len(state) != 43 { // 32 bytes, base64url without padding
		t.Fatalf("the state is %d characters, want 43 (32 random bytes)", len(state))
	}
	p, _ := i.installs.Take(context.Background(), core.StageAllow, hashes[0])
	if p.Tenant != "t1" || p.TenantSlug != "acme" || p.Admin != "dana" || p.Stage != core.StageAllow || len(p.SealedCode) != 0 || !p.ExpiresAt.Equal(t0.Add(10*time.Minute)) {
		t.Fatalf("the pending install = %+v", p)
	}
	if strings.Contains(string(p.SealedEnrollURL), "en_1") {
		t.Fatal("the enrollment URL is stored in the clear")
	}
	if u, err := i.gateway.sealer.Open("t1", core.FieldEnrollURL, p.SealedEnrollURL); err != nil || string(u) != "https://d.example/enroll#en_1" {
		t.Fatalf("the sealed enrollment URL opens to %q, %v", u, err)
	}
	if _, err := i.gateway.sealer.Open("t2", core.FieldEnrollURL, p.SealedEnrollURL); err == nil {
		t.Fatal("the sealed enrollment URL opens for another tenant")
	}
}

func TestInstallStartMakesANewStateEveryTime(t *testing.T) {
	i := newInstall(t)
	if a, b := i.start(t), i.start(t); a == b {
		t.Fatal("two installs have the same state")
	}
}

func TestInstallStartRefusals(t *testing.T) {
	ctx := context.Background()
	i := newInstall(t)
	for name, c := range map[string]struct {
		req  core.InstallRequest
		want error
	}{
		"no enrollment URL":        {core.InstallRequest{Bearer: "admin-token"}, core.ErrBadInput},
		"a name that is not ours":  {core.InstallRequest{EnrollURL: "https://d.example/enroll#en_1", Username: "root", Bearer: "admin-token"}, core.ErrBadInput},
		"another host":             {core.InstallRequest{EnrollURL: "https://evil.example/enroll#en_1", Bearer: "admin-token"}, core.ErrBadInput},
		"another scheme":           {core.InstallRequest{EnrollURL: "http://d.example/enroll#en_1", Bearer: "admin-token"}, core.ErrBadInput},
		"a token that is no admin": {core.InstallRequest{EnrollURL: "https://d.example/enroll#en_1", Bearer: "nobody"}, core.ErrUnauthorized},
	} {
		if _, err := i.in.Start(ctx, i.who, c.req); !errors.Is(err, c.want) {
			t.Errorf("%s: Start = %v, want %v", name, err, c.want)
		}
	}
	if n := len(i.installs.Hashes()); n != 0 {
		t.Fatalf("%d installs were stored by refused requests", n)
	}
	// the organization has no plugin member
	j := newInstall(t)
	j.admins = core.NewFakeAdmins()
	j.admins.Allow("admin-token", j.who)
	j.admins.Seat("t1", core.Member{Username: "dana", Kind: "person", IsAdmin: true})
	in := core.NewInstaller(j.orgs, j.sealer, j.admins, j.enroll, j.installs, j.inbox, j.oauth, core.NewFakeBridgeKey, j.clock)
	if _, err := in.Start(ctx, j.who, core.InstallRequest{EnrollURL: "https://d.example/enroll#en_1", Bearer: "admin-token"}); !errors.Is(err, core.ErrBridgeMember) {
		t.Fatalf("Start with no member = %v, want ErrBridgeMember", err)
	}
	j.admins.MembersErr = core.ErrNotAdmin
	if _, err := in.Start(ctx, j.who, core.InstallRequest{EnrollURL: "https://d.example/enroll#en_1", Bearer: "admin-token"}); !errors.Is(err, core.ErrNotAdmin) {
		t.Fatalf("Start by a member that is no admin = %v, want ErrNotAdmin", err)
	}
	j.installs.Err = errors.New("down")
	j.admins.MembersErr = nil
	j.admins.Seat("t1", core.Member{Username: core.BridgeUsername("acme"), Kind: "service"})
	if _, err := in.Start(ctx, j.who, core.InstallRequest{EnrollURL: "https://d.example/enroll#en_1", Bearer: "admin-token"}); err == nil {
		t.Fatal("Start with a store that is down answered no error")
	}
}

// The callback keeps the code, sealed, under a new finish handle. It does
// not ask Slack for anything (the review's A1).
func TestInstallAcceptKeepsTheCodeSealedAndAsksSlackNothing(t *testing.T) {
	i := newInstall(t)
	state := i.start(t)
	handle, err := i.in.Accept(context.Background(), state, "code-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := i.oauth.Grants["code-1"]; !ok || len(i.oauth.Exchanged) != 0 {
		t.Fatal("the callback changed the code for the bot token")
	}
	if len(handle) != 43 || handle == state {
		t.Fatalf("the finish handle is %q: want 43 characters (32 random bytes), not the state", handle)
	}
	hashes := i.installs.Hashes()
	if len(hashes) != 1 || hashes[0] != core.StateHash(handle) {
		t.Fatalf("stored %v: want the hash of the finish handle only (the state is used)", hashes)
	}
	p, _ := i.installs.Take(context.Background(), core.StageFinish, hashes[0])
	if p.Stage != core.StageFinish || p.Tenant != "t1" || p.Admin != "dana" || !p.ExpiresAt.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("the finish = %+v", p)
	}
	if strings.Contains(string(p.SealedCode), "code-1") {
		t.Fatal("the code is stored in the clear")
	}
	if c, err := i.sealer.Open("t1", core.FieldOAuthCode, p.SealedCode); err != nil || string(c) != "code-1" {
		t.Fatalf("the sealed code opens to %q, %v", c, err)
	}
	for _, other := range [][2]string{{"t2", core.FieldOAuthCode}, {"t1", core.FieldEnrollURL}} {
		if _, err := i.sealer.Open(other[0], other[1], p.SealedCode); err == nil {
			t.Fatalf("the sealed code opens as %v", other)
		}
	}
}

func TestInstallAcceptRefusals(t *testing.T) {
	ctx := context.Background()
	i := newInstall(t)
	state := i.start(t)
	for _, c := range [][2]string{{"nope", "code-1"}, {"", "code-1"}, {state, ""}} {
		if _, err := i.in.Accept(ctx, c[0], c[1]); !errors.Is(err, core.ErrInvalidState) {
			t.Errorf("Accept(%q, %q) = %v, want ErrInvalidState", c[0], c[1], err)
		}
	}
	// a state works once
	if _, err := i.in.Accept(ctx, state, "code-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := i.in.Accept(ctx, state, "code-1"); !errors.Is(err, core.ErrInvalidState) {
		t.Fatalf("a second Accept of the state = %v", err)
	}
	// it expires after 10 minutes
	state = i.start(t)
	i.clock.Sleep(ctx, 10*time.Minute)
	if _, err := i.in.Accept(ctx, state, "code-1"); !errors.Is(err, core.ErrInvalidState) {
		t.Fatalf("Accept after 10 minutes = %v", err)
	}
	// a finish handle is not a state
	handle := i.accept(t, "code-1")
	if _, err := i.in.Accept(ctx, handle, "code-x"); !errors.Is(err, core.ErrInvalidState) {
		t.Fatalf("Accept of a finish handle = %v, want ErrInvalidState", err)
	}
	if _, err := i.finish(handle); err != nil {
		t.Fatalf("the finish after its handle was tried as a state: %v", err)
	}
	// a store that is down is not "invalid"
	state = i.start(t)
	i.installs.Err = errors.New("down")
	if _, err := i.in.Accept(ctx, state, "code-1"); err == nil || errors.Is(err, core.ErrInvalidState) {
		t.Fatalf("Accept with the store down = %v", err)
	}
	i.installs.Err = nil
	i.in.WithRandom(func([]byte) error { return errors.New("no entropy") })
	if _, err := i.in.Accept(ctx, state, "code-1"); err == nil || errors.Is(err, core.ErrInvalidState) {
		t.Fatalf("Accept with no entropy = %v", err)
	}
}

func TestInstallFinishConnectsWithTheBotTokenOnly(t *testing.T) {
	i := newInstall(t)
	got, err := i.finish(i.accept(t, "code-1"))
	if err != nil {
		t.Fatal(err)
	}
	org := got.Org
	if org.Tenant != "t1" || org.TeamID != "T1" || org.TeamName != "Acme" || org.BotUserID != "U0BOT" || org.State != core.OrgConnected || org.CreatedBy != "dana" {
		t.Fatalf("Finish = %+v", org)
	}
	if len(org.SealedAppToken) != 0 || !org.HTTPEvents() {
		t.Fatalf("an installed org holds an app token: %q", org.SealedAppToken)
	}
	bot, _ := i.sealer.Open("t1", core.FieldBotToken, org.SealedBotToken)
	id, _ := i.sealer.Open("t1", core.FieldIdentity, org.SealedIdentity)
	if string(bot) != "xoxb-oauth-1" || !strings.Contains(string(id), "slack-gateway-acme") || strings.Contains(string(org.SealedBotToken), "xoxb") {
		t.Fatalf("the sealed secrets: %q %q", bot, id)
	}
	if len(i.enroll.Keys) != 1 || len(i.enroll.Caps[0]) != 2 {
		t.Fatalf("the enrollment: %d keys, caps %v", len(i.enroll.Keys), i.enroll.Caps)
	}
	if len(i.installs.Hashes()) != 0 {
		t.Fatal("a pending install is still stored")
	}
	if len(i.oauth.Revoked) != 0 || got.OldKeyRevoked {
		t.Fatalf("a first install revoked something: %v %v", i.oauth.Revoked, got.OldKeyRevoked)
	}
}

// The attack of the review (A1): the finish of an install of another
// organization, or of another admin, is refused before Slack is asked.
func TestInstallFinishIsTheStartingAdminsOnly(t *testing.T) {
	for name, who := range map[string]core.Principal{
		"an admin of another organization":    {Tenant: "t2", TenantSlug: "globex", Username: "dana", IsAdmin: true, Caps: []string{"manage"}},
		"another admin of the organization":   {Tenant: "t1", TenantSlug: "acme", Username: "fay", IsAdmin: true, Caps: []string{"manage"}},
		"the same name in another tenant":     {Tenant: "t2", TenantSlug: "acme", Username: "dana", IsAdmin: true, Caps: []string{"manage"}},
		"an organization with no admin named": {Tenant: "t1", TenantSlug: "acme", IsAdmin: true, Caps: []string{"manage"}},
	} {
		t.Run(name, func(t *testing.T) {
			i := newInstall(t)
			i.admins.Allow("other-token", who)
			handle := i.accept(t, "code-1")
			if _, err := i.in.Finish(context.Background(), who, core.FinishRequest{Handle: handle, Bearer: "other-token"}); !errors.Is(err, core.ErrInstallNotYours) {
				t.Fatalf("Finish = %v, want ErrInstallNotYours", err)
			}
			if len(i.oauth.Exchanged) != 0 {
				t.Fatal("Slack was asked for the bot token")
			}
			if len(i.enroll.Keys) != 0 {
				t.Fatal("the enrollment URL was spent")
			}
			if all, _ := i.orgs.All(context.Background()); len(all) != 0 {
				t.Fatalf("an organization was stored: %+v", all)
			}
			// the refused finish spent the handle
			if _, err := i.finish(handle); !errors.Is(err, core.ErrFinishExpired) {
				t.Fatalf("the starting admin after a refused finish = %v, want ErrFinishExpired", err)
			}
		})
	}
}

func TestInstallFinishHandleWorksOnceAndExpires(t *testing.T) {
	ctx := context.Background()
	i := newInstall(t)
	handle := i.accept(t, "code-1")
	if _, err := i.finish(handle); err != nil {
		t.Fatal(err)
	}
	if _, err := i.finish(handle); !errors.Is(err, core.ErrFinishExpired) {
		t.Fatalf("a second Finish = %v, want ErrFinishExpired", err)
	}
	for _, bad := range []string{"", "nope"} {
		if _, err := i.finish(bad); !errors.Is(err, core.ErrFinishExpired) {
			t.Fatalf("Finish(%q) = %v, want ErrFinishExpired", bad, err)
		}
	}
	// a state is not a finish handle
	if _, err := i.finish(i.start(t)); !errors.Is(err, core.ErrFinishExpired) {
		t.Fatalf("Finish of a state = %v, want ErrFinishExpired", err)
	}
	// 5 minutes
	i.oauth.Grants["code-2"] = core.OAuthGrant{TeamID: "T1", TeamName: "Acme", BotUserID: "U0BOT", BotToken: "xoxb-oauth-1"}
	handle = i.accept(t, "code-2")
	i.clock.Sleep(ctx, 5*time.Minute)
	if _, err := i.finish(handle); !errors.Is(err, core.ErrFinishExpired) {
		t.Fatalf("Finish after 5 minutes = %v, want ErrFinishExpired", err)
	}
	if _, ok := i.oauth.Grants["code-2"]; !ok {
		t.Fatal("Slack was asked for the code of an expired finish")
	}
	handle = i.accept(t, "code-2")
	i.clock.Sleep(ctx, 5*time.Minute-time.Second)
	i.enroll.Rearm("https://d.example/enroll#en_1")
	if _, err := i.finish(handle); err != nil {
		t.Fatalf("Finish just before the expiry = %v", err)
	}
}

// Finish reads the members with the admin's token, as Connect does: the
// member must still be a service member of the organization (the
// review's C3).
func TestInstallFinishChecksTheMembersAgain(t *testing.T) {
	t.Run("the member was removed", func(t *testing.T) {
		i := newInstall(t)
		handle := i.accept(t, "code-1")
		i.admins.Unseat("t1", core.BridgeUsername("acme"))
		if _, err := i.finish(handle); !errors.Is(err, core.ErrBridgeMember) {
			t.Fatalf("Finish = %v, want ErrBridgeMember", err)
		}
		if len(i.oauth.Exchanged) != 0 || len(i.enroll.Keys) != 0 {
			t.Fatal("Slack or the directory was asked although the member is gone")
		}
	})
	t.Run("the member is a person now", func(t *testing.T) {
		i := newInstall(t)
		handle := i.accept(t, "code-1")
		i.admins.Unseat("t1", core.BridgeUsername("acme"))
		i.admins.Seat("t1", core.Member{Username: core.BridgeUsername("acme"), Kind: "person"})
		if _, err := i.finish(handle); !errors.Is(err, core.ErrBridgeMember) {
			t.Fatalf("Finish = %v, want ErrBridgeMember", err)
		}
	})
	t.Run("the admin lost the manage capability", func(t *testing.T) {
		i := newInstall(t)
		handle := i.accept(t, "code-1")
		i.admins.MembersErr = core.ErrNotAdmin
		if _, err := i.finish(handle); !errors.Is(err, core.ErrNotAdmin) {
			t.Fatalf("Finish = %v, want ErrNotAdmin", err)
		}
	})
	t.Run("the enrollment names a member of another kind", func(t *testing.T) {
		i := newInstall(t)
		i.enroll.Username = core.BridgeUsername("acme")
		i.admins.Seat("t1", core.Member{Username: "acme." + core.BridgeUsername("acme"), Kind: "person"})
		i.enroll.Username = "acme." + core.BridgeUsername("acme")
		handle := i.accept(t, "code-1")
		if _, err := i.finish(handle); !errors.Is(err, core.ErrBridgeMember) {
			t.Fatalf("Finish with an enrollment of a person = %v, want ErrBridgeMember", err)
		}
	})
}

func TestInstallFinishRefusals(t *testing.T) {
	ctx := context.Background()
	t.Run("a code that Slack refuses", func(t *testing.T) {
		i := newInstall(t)
		if _, err := i.finish(i.accept(t, "wrong")); !errors.Is(err, core.ErrOAuthRefused) {
			t.Fatalf("Finish = %v, want ErrOAuthRefused", err)
		}
		if len(i.enroll.Keys) != 0 || len(i.oauth.Revoked) != 0 {
			t.Fatal("a key was enrolled, or a token revoked")
		}
	})
	t.Run("a workspace of another organization", func(t *testing.T) {
		i := newInstall(t)
		other := core.Org{Tenant: "t2", TenantSlug: "globex", TeamID: "T1", TeamName: "Acme", BotUserID: "U", SealedBotToken: []byte("b"), SealedIdentity: []byte("i"), State: core.OrgConnected, CreatedBy: "eve"}
		if err := i.orgs.Put(ctx, other); err != nil {
			t.Fatal(err)
		}
		if _, err := i.finish(i.accept(t, "code-1")); !errors.Is(err, core.ErrTeamTaken) {
			t.Fatalf("Finish = %v, want ErrTeamTaken", err)
		}
		if len(i.enroll.Keys) != 0 {
			t.Fatal("the enrollment URL was spent although the workspace is taken")
		}
		if got, _ := i.orgs.ByTeam(ctx, "T1"); got.Tenant != "t2" {
			t.Fatalf("the workspace now belongs to %s", got.Tenant)
		}
	})
	t.Run("an enrollment that the directory refuses", func(t *testing.T) {
		i := newInstall(t)
		handle := i.accept(t, "code-1")
		i.enroll.Rearm("https://d.example/enroll#en_other")
		if _, err := i.finish(handle); !errors.Is(err, core.ErrEnrollFailed) {
			t.Fatalf("Finish = %v, want ErrEnrollFailed", err)
		}
		if _, err := i.orgs.Get(ctx, "t1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("an organization was stored: %v", err)
		}
	})
	t.Run("an enrollment URL for another member", func(t *testing.T) {
		i := newInstall(t)
		i.enroll.Username = "someone-else"
		if _, err := i.finish(i.accept(t, "code-1")); !errors.Is(err, core.ErrBridgeMember) {
			t.Fatalf("Finish = %v, want ErrBridgeMember", err)
		}
	})
	t.Run("an Enterprise Grid install for all workspaces", func(t *testing.T) {
		i := newInstall(t)
		i.oauth.Grants["code-1"] = core.OAuthGrant{BotToken: "xoxb-grid", Enterprise: true}
		if _, err := i.finish(i.accept(t, "code-1")); !errors.Is(err, core.ErrEnterpriseInstall) {
			t.Fatalf("Finish = %v, want ErrEnterpriseInstall", err)
		}
		if len(i.enroll.Keys) != 0 {
			t.Fatal("the enrollment URL was spent on an enterprise install")
		}
	})
	t.Run("a store that is down", func(t *testing.T) {
		i := newInstall(t)
		handle := i.accept(t, "code-1")
		i.orgs.SetErr(errors.New("down"))
		if _, err := i.finish(handle); err == nil {
			t.Fatal("Finish with a store that is down answered no error")
		}
		i.orgs.SetErr(nil)
		i.installs.Err = errors.New("down")
		if _, err := i.finish(handle); err == nil || errors.Is(err, core.ErrFinishExpired) {
			t.Fatalf("Finish with installs down = %v, want an error that is not ErrFinishExpired", err)
		}
	})
}

// A refused install gives the new bot token back to Slack, so that no
// live token is left in a workspace that statefs did not connect (the
// review's C2).
func TestInstallRefusedAfterTheExchangeRevokesTheNewToken(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		set  func(i *install)
		want error
	}{
		"the workspace is taken": {func(i *install) {
			_ = i.orgs.Put(ctx, core.Org{Tenant: "t2", TenantSlug: "globex", TeamID: "T1", SealedBotToken: sealFor(t, i.sealer, "t2", "xoxb-globex-own"), SealedIdentity: []byte("i"), State: core.OrgConnected})
		}, core.ErrTeamTaken},
		"an enterprise install": {func(i *install) {
			i.oauth.Grants["code-1"] = core.OAuthGrant{BotToken: "xoxb-oauth-1", Enterprise: true}
		}, core.ErrEnterpriseInstall},
		"the enrollment fails":               {func(i *install) { i.enroll.Rearm("https://d.example/enroll#en_other") }, core.ErrEnrollFailed},
		"the enrollment is not the member's": {func(i *install) { i.enroll.Username = "someone-else" }, core.ErrBridgeMember},
	} {
		t.Run(name, func(t *testing.T) {
			i := newInstall(t)
			c.set(i)
			_, err := i.finish(i.accept(t, "code-1"))
			if !errors.Is(err, c.want) {
				t.Fatalf("Finish = %v, want %v", err, c.want)
			}
			if len(i.oauth.Revoked) != 1 || i.oauth.Revoked[0] != "xoxb-oauth-1" {
				t.Fatalf("revoked %v, want the new token", i.oauth.Revoked)
			}
			if strings.Contains(err.Error(), "xoxb") {
				t.Fatalf("the error holds the token: %v", err)
			}
		})
	}
	t.Run("a revoke that fails is reported, without the token", func(t *testing.T) {
		i := newInstall(t)
		i.enroll.Username = "someone-else"
		i.oauth.RevokeErr = errors.New("slack auth.revoke: HTTP 502")
		_, err := i.finish(i.accept(t, "code-1"))
		if !errors.Is(err, core.ErrBridgeMember) || !strings.Contains(err.Error(), "could not be revoked") || strings.Contains(err.Error(), "xoxb") {
			t.Fatalf("Finish = %v", err)
		}
	})
	// Slack answers the same bot token to a second install of the app in
	// a workspace: the token of the workspace's own record is live, and
	// it is never revoked.
	t.Run("the live token of the workspace's record is kept", func(t *testing.T) {
		i := newInstall(t)
		_ = i.orgs.Put(ctx, core.Org{Tenant: "t2", TenantSlug: "globex", TeamID: "T1", SealedBotToken: sealFor(t, i.sealer, "t2", "xoxb-oauth-1"), SealedIdentity: []byte("i"), State: core.OrgConnected})
		if _, err := i.finish(i.accept(t, "code-1")); !errors.Is(err, core.ErrTeamTaken) {
			t.Fatalf("Finish = %v", err)
		}
		if len(i.oauth.Revoked) != 0 {
			t.Fatalf("the live token of org t2 was revoked: %v", i.oauth.Revoked)
		}
	})
	// A record whose bot token cannot be opened (a key missing from the ring
	// during a rotation) may hold the workspace's live token: nothing is
	// revoked (security review N2).
	t.Run("a stored token that does not open revokes nothing", func(t *testing.T) {
		i := newInstall(t)
		other := core.NewFakeSealer("k-retired")
		_ = i.orgs.Put(ctx, core.Org{Tenant: "t2", TenantSlug: "globex", TeamID: "T1", SealedBotToken: sealFor(t, other, "t2", "xoxb-oauth-1"), SealedIdentity: []byte("i"), State: core.OrgConnected})
		if _, err := i.finish(i.accept(t, "code-1")); !errors.Is(err, core.ErrTeamTaken) {
			t.Fatalf("Finish = %v", err)
		}
		if len(i.oauth.Revoked) != 0 {
			t.Fatalf("a token was revoked although the stored one could not be opened: %v", i.oauth.Revoked)
		}
	})
	t.Run("a workspace lookup that fails revokes nothing", func(t *testing.T) {
		i := newInstall(t)
		handle := i.accept(t, "code-1")
		i.orgs.SetErr(errors.New("down"))
		if _, err := i.finish(handle); err == nil {
			t.Fatal("no error")
		}
		if len(i.oauth.Revoked) != 0 {
			t.Fatalf("a token was revoked although its workspace could not be looked up: %v", i.oauth.Revoked)
		}
	})
}

func sealFor(t *testing.T, s core.Sealer, tenant, token string) []byte {
	t.Helper()
	b, err := s.Seal(tenant, core.FieldBotToken, []byte(token))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A new install deletes the organization's old inbox rows (the review's
// C1): a stale app_uninstalled cannot disconnect it.
func TestInstallFinishClearsTheInbox(t *testing.T) {
	ctx := context.Background()
	i := newInstall(t)
	for _, e := range []core.InboxEvent{
		{EventID: "Old", Tenant: "t1", Team: "T1", Payload: []byte(`{}`), ReceivedAt: t0},
		{EventID: "Other", Tenant: "t2", Team: "T2", Payload: []byte(`{}`), ReceivedAt: t0},
	} {
		_, _ = i.inbox.Add(ctx, e)
	}
	if _, err := i.finish(i.accept(t, "code-1")); err != nil {
		t.Fatal(err)
	}
	if rows, _ := i.inbox.Next(ctx, "t1", 10); len(rows) != 0 {
		t.Fatalf("the old rows stayed: %+v", rows)
	}
	if rows, _ := i.inbox.Next(ctx, "t2", 10); len(rows) != 1 {
		t.Fatal("the rows of another organization went too")
	}
	// a failure to clear does not undo the install: the worker ignores an old revocation
	j := newInstall(t)
	handle := j.accept(t, "code-1")
	j.inbox.SetErr(errors.New("down"))
	if _, err := j.finish(handle); err != nil {
		t.Fatalf("Finish with the inbox down = %v", err)
	}
}

func TestInstallCancelTakesTheInstallAway(t *testing.T) {
	ctx := context.Background()
	i := newInstall(t)
	state := i.start(t)
	i.in.Cancel(ctx, state)
	i.in.Cancel(ctx, "")
	if _, err := i.in.Accept(ctx, state, "code-1"); !errors.Is(err, core.ErrInvalidState) {
		t.Fatalf("Accept after Cancel = %v, want ErrInvalidState", err)
	}
}

// A re-install keeps the links, and revokes the old statefs key with the
// admin's token, as Reconnect does (the review's C4).
func TestInstallAgainKeepsTheLinksAndRevokesTheOldKey(t *testing.T) {
	ctx := context.Background()
	i := newInstall(t)
	n := 0
	numbered := func() (core.BridgeKey, error) { n++; return numberedKey{n}, nil }
	i.connect = core.NewConnect(i.orgs, i.sealer, i.check, i.admins, i.enroll, numbered, i.clock)
	i.in = core.NewInstaller(i.orgs, i.sealer, i.admins, i.enroll, i.installs, i.inbox, i.oauth, numbered, i.clock).WithRevoker(i.revoker)
	if _, err := i.connect.Connect(ctx, i.who, i.req()); err != nil {
		t.Fatal(err)
	}
	if _, err := i.links.Add(ctx, i.who, "talk", "C1", nil); err != nil {
		t.Fatal(err)
	}
	before, _ := i.orgs.Get(ctx, "t1")
	oldIdentity, _ := i.sealer.Open("t1", core.FieldIdentity, before.SealedIdentity)
	i.enroll.Rearm("https://d.example/enroll#en_1")
	got, err := i.finish(i.accept(t, "code-1"))
	if err != nil {
		t.Fatal(err)
	}
	if links, _ := i.orgs.Links(ctx, "t1"); len(links) != 1 {
		t.Fatalf("the install dropped the links: %v", links)
	}
	if !got.Org.HTTPEvents() {
		t.Fatal("the organization still holds an app token after the install")
	}
	if !got.OldKeyRevoked || i.revoker.Held(oldIdentity) {
		t.Fatalf("the old key was not revoked: %v, %v", got.OldKeyRevoked, i.revoker.Revoked)
	}
	newIdentity, _ := i.sealer.Open("t1", core.FieldIdentity, got.Org.SealedIdentity)
	if !i.revoker.Held(newIdentity) {
		t.Fatal("the new key was revoked")
	}
	// a revoke that fails does not undo the install
	i.revoker.Err = errors.New("the directory says no")
	i.enroll.Rearm("https://d.example/enroll#en_1")
	i.oauth.Grants["code-2"] = core.OAuthGrant{TeamID: "T1", TeamName: "Acme", BotUserID: "U0BOT", BotToken: "xoxb-oauth-1"}
	got, err = i.finish(i.accept(t, "code-2"))
	if err != nil || got.OldKeyRevoked {
		t.Fatalf("Finish with a revoke that fails = %+v, %v", got, err)
	}
	// with no revoker, the old key stays
	i.in = core.NewInstaller(i.orgs, i.sealer, i.admins, i.enroll, i.installs, i.inbox, i.oauth, numbered, i.clock)
	i.enroll.Rearm("https://d.example/enroll#en_1")
	i.oauth.Grants["code-3"] = core.OAuthGrant{TeamID: "T1", TeamName: "Acme", BotUserID: "U0BOT", BotToken: "xoxb-oauth-1"}
	if got, err = i.finish(i.accept(t, "code-3")); err != nil || got.OldKeyRevoked {
		t.Fatalf("Finish with no revoker = %+v, %v", got, err)
	}
}

// events is Events on the fakes.
func newEvents(t *testing.T) (*core.Events, *core.FakeOrgs, *core.FakeInbox, *core.FakeSlackOAuth, *core.FakeClock) {
	t.Helper()
	orgs, inbox, oauth, clock := core.NewFakeOrgs(), core.NewFakeInbox(), core.NewFakeSlackOAuth("signing-secret"), core.NewFakeClock(t0)
	return core.NewEvents(orgs, inbox, oauth, clock), orgs, inbox, oauth, clock
}

func httpOrg(tenant, team string) core.Org {
	return core.Org{Tenant: tenant, TenantSlug: tenant, TeamID: team, TeamName: team, BotUserID: "U0BOT", SealedBotToken: []byte("b"), SealedIdentity: []byte("i"), State: core.OrgConnected, CreatedBy: "dana"}
}

func eventBody(team, id string) []byte {
	return []byte(`{"type":"event_callback","team_id":"` + team + `","event_id":"` + id + `","event":{"type":"message","channel":"C1","user":"U1","text":"hi","ts":"1.1"}}`)
}

func TestEventsRefuseWhatIsNotSignedBeforeTheyReadIt(t *testing.T) {
	ctx := context.Background()
	ev, orgs, inbox, oauth, clock := newEvents(t)
	_ = orgs.Put(ctx, httpOrg("t1", "T1"))
	body := eventBody("T1", "Ev1")
	ts := time.Unix(t0.Unix(), 0)
	stamp := func(d time.Duration) string { return itoaTime(ts.Add(d)) }
	good := oauth.Sign(body, stamp(0))
	for name, c := range map[string]struct {
		body    []byte
		ts, sig string
	}{
		"no headers":           {body, "", ""},
		"a bad signature":      {body, stamp(0), "v0=beef"},
		"a tampered body":      {eventBody("T1", "Ev9"), stamp(0), good},
		"an old request":       {body, stamp(-6 * time.Minute), oauth.Sign(body, stamp(-6*time.Minute))},
		"a wrong secret":       {body, stamp(0), core.SlackSignature("another-secret", stamp(0), body)},
		"junk, signed wrongly": {[]byte("not json"), stamp(0), "v0=00"},
	} {
		if _, err := ev.Receive(ctx, c.body, c.ts, c.sig); !errors.Is(err, core.ErrBadSignature) {
			t.Errorf("%s: Receive = %v, want ErrBadSignature", name, err)
		}
	}
	if inbox.Len() != 0 {
		t.Fatal("a request without a valid signature reached the inbox")
	}
	_ = clock
	if res, err := ev.Receive(ctx, body, stamp(0), good); err != nil || res.Outcome != core.EventStored {
		t.Fatalf("Receive of a good request = %+v, %v", res, err)
	}
}

func itoaTime(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

func TestEventsAnswerTheChallenge(t *testing.T) {
	ev, _, inbox, oauth, _ := newEvents(t)
	body := []byte(`{"type":"url_verification","challenge":"abc123"}`)
	ts := itoaTime(t0)
	res, err := ev.Receive(context.Background(), body, ts, oauth.Sign(body, ts))
	if err != nil || res.Outcome != core.EventChallenge || res.Challenge != "abc123" || inbox.Len() != 0 {
		t.Fatalf("Receive = %+v, %v", res, err)
	}
}

func TestEventsStoreOnceAndDropWhatIsNotOurs(t *testing.T) {
	ctx := context.Background()
	ev, orgs, inbox, oauth, _ := newEvents(t)
	_ = orgs.Put(ctx, httpOrg("t1", "T1"))
	own := httpOrg("t2", "T2")
	own.SealedAppToken = []byte("sealed-app") // a BYO org: Socket Mode, no HTTPS events
	_ = orgs.Put(ctx, own)
	gone := httpOrg("t3", "T3")
	gone.State = core.OrgDisconnected
	_ = orgs.Put(ctx, gone)
	ts := itoaTime(t0)
	send := func(body []byte) core.EventResult {
		t.Helper()
		res, err := ev.Receive(ctx, body, ts, oauth.Sign(body, ts))
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := send(eventBody("T1", "Ev1")); res.Outcome != core.EventStored {
		t.Fatalf("a first event = %v", res.Outcome)
	}
	if res := send(eventBody("T1", "Ev1")); res.Outcome != core.EventRepeat {
		t.Fatalf("a repeated event id = %v, want EventRepeat", res.Outcome)
	}
	for name, body := range map[string][]byte{
		"an unknown team":              eventBody("TX", "Ev2"),
		"an organization with its app": eventBody("T2", "Ev3"),
		"a disconnected organization":  eventBody("T3", "Ev4"),
		"another callback type":        []byte(`{"type":"app_rate_limited","team_id":"T1"}`),
	} {
		if res := send(body); res.Outcome != core.EventDropped {
			t.Errorf("%s: outcome %v, want EventDropped", name, res.Outcome)
		}
	}
	if inbox.Len() != 1 {
		t.Fatalf("the inbox holds %d rows, want 1", inbox.Len())
	}
	rows, _ := inbox.Next(ctx, "t1", 10)
	if rows[0].Tenant != "t1" || rows[0].Team != "T1" || rows[0].EventID != "Ev1" || !rows[0].ReceivedAt.Equal(t0) || !strings.Contains(string(rows[0].Payload), `"text":"hi"`) {
		t.Fatalf("the row = %+v", rows[0])
	}
}

func TestEventsRefuseASignedBodyThatIsNoEvent(t *testing.T) {
	ev, _, _, oauth, _ := newEvents(t)
	ts := itoaTime(t0)
	for _, body := range []string{"not json", `{"type":"event_callback"}`, `{"type":"event_callback","team_id":"T1","event_id":"E"}`} {
		if _, err := ev.Receive(context.Background(), []byte(body), ts, oauth.Sign([]byte(body), ts)); !errors.Is(err, core.ErrBadInput) {
			t.Errorf("Receive(%q) = %v, want ErrBadInput", body, err)
		}
	}
}

func TestEventsReportAStoreThatIsDown(t *testing.T) {
	ctx := context.Background()
	ev, orgs, inbox, oauth, _ := newEvents(t)
	_ = orgs.Put(ctx, httpOrg("t1", "T1"))
	ts, body := itoaTime(t0), eventBody("T1", "Ev1")
	inbox.Err = errors.New("down")
	if _, err := ev.Receive(ctx, body, ts, oauth.Sign(body, ts)); err == nil {
		t.Fatal("Receive with the inbox down answered no error")
	}
	inbox.Err = nil
	orgs.SetErr(errors.New("down"))
	if _, err := ev.Receive(ctx, body, ts, oauth.Sign(body, ts)); err == nil {
		t.Fatal("Receive with the orgs down answered no error")
	}
}

func TestEventsDropOldRowsOnce(t *testing.T) {
	ctx := context.Background()
	ev, orgs, inbox, oauth, clock := newEvents(t)
	_ = orgs.Put(ctx, httpOrg("t1", "T1"))
	_, _ = inbox.Add(ctx, core.InboxEvent{EventID: "old", Tenant: "t1", Team: "T1", Payload: []byte("{}"), ReceivedAt: t0.Add(-25 * time.Hour)})
	ts, body := itoaTime(clock.Now()), eventBody("T1", "Ev1")
	if _, err := ev.Receive(ctx, body, ts, oauth.Sign(body, ts)); err != nil {
		t.Fatal(err)
	}
	rows, _ := inbox.Next(ctx, "t1", 10)
	if len(rows) != 1 || rows[0].EventID != "Ev1" {
		t.Fatalf("the rows after the first event: %+v; the row of 25 hours ago should be dropped", rows)
	}
}

// Reconnect works for an organization that Add to Slack installed: it has
// no app-level token, and its stored bot token is checked alone.
func TestReconnectOfAnInstalledOrg(t *testing.T) {
	ctx := context.Background()
	i := newInstall(t)
	n := 0
	i.connect = core.NewConnect(i.orgs, i.sealer, i.check, i.admins, i.enroll, func() (core.BridgeKey, error) { n++; return numberedKey{n}, nil }, i.clock)
	i.in = core.NewInstaller(i.orgs, i.sealer, i.admins, i.enroll, i.installs, i.inbox, i.oauth, func() (core.BridgeKey, error) { n++; return numberedKey{n}, nil }, i.clock)
	i.oauth.Grants["code-1"] = core.OAuthGrant{TeamID: "T1", TeamName: "Acme", BotUserID: "U0BOT", BotToken: "xoxb-1"}
	if _, err := i.finish(i.accept(t, "code-1")); err != nil {
		t.Fatal(err)
	}
	old, _ := i.orgs.Get(ctx, "t1")
	if err := i.orgs.SetStateIf(ctx, "t1", old.SealedBotToken, old.SealedAppToken, old.SealedIdentity, core.OrgPaused, core.ReasonSponsorInactive); err != nil {
		t.Fatal(err)
	}
	eve := core.Principal{Tenant: "t1", TenantSlug: "acme", Username: "eve", IsAdmin: true, Caps: []string{"manage"}}
	i.admins.Allow("eve-token", eve)
	i.admins.Seat("t1", core.Member{Username: "eve", Kind: "person", IsAdmin: true})
	i.enroll.Rearm("https://d.example/enroll#en_eve")
	got, err := i.connect.Reconnect(ctx, eve, core.ReconnectRequest{EnrollURL: "https://d.example/enroll#en_eve", Bearer: "eve-token"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Org.State != core.OrgConnected || got.Org.CreatedBy != "eve" || !got.Org.HTTPEvents() {
		t.Fatalf("Reconnect = %+v", got.Org)
	}
	if string(got.Org.SealedIdentity) == string(old.SealedIdentity) {
		t.Fatal("the identity was not replaced")
	}
	// the stored bot token is checked: when Slack no longer takes it, Reconnect says connect again
	i.check.Bot = "xoxb-other"
	i.enroll.Rearm("https://d.example/enroll#en_eve")
	if _, err := i.connect.Reconnect(ctx, eve, core.ReconnectRequest{EnrollURL: "https://d.example/enroll#en_eve", Bearer: "eve-token"}); err == nil || !strings.Contains(err.Error(), "connect again") {
		t.Fatalf("Reconnect with a token that Slack refuses = %v", err)
	}
	// and a bot token of another workspace is refused
	i.check.Bot = "xoxb-1"
	i.check.Team.TeamID = "TOTHER"
	i.enroll.Rearm("https://d.example/enroll#en_eve")
	if _, err := i.connect.Reconnect(ctx, eve, core.ReconnectRequest{EnrollURL: "https://d.example/enroll#en_eve", Bearer: "eve-token"}); !errors.Is(err, core.ErrTokenInvalid) {
		t.Fatalf("Reconnect with a token of another workspace = %v", err)
	}
}

func TestInstallStartAndFinishFailures(t *testing.T) {
	ctx := context.Background()
	i := newInstall(t)
	i.in.WithRandom(func([]byte) error { return errors.New("no entropy") })
	if _, err := i.in.Start(ctx, i.who, core.InstallRequest{EnrollURL: "https://d.example/enroll#en_1", Bearer: "admin-token"}); err == nil {
		t.Fatal("Start with no entropy answered no error")
	}
	n := 0
	i.in.WithRandom(func(b []byte) error { n++; copy(b, strings.Repeat(strconv.Itoa(n%10), 32)); return nil })
	// the sealed URL was tampered with: it does not open
	handle := i.accept(t, "code-1")
	p, _ := i.installs.Take(ctx, core.StageFinish, core.StateHash(handle))
	p.SealedEnrollURL = []byte("tampered")
	if err := i.installs.Save(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := i.finish(handle); err == nil || errors.Is(err, core.ErrFinishExpired) {
		t.Fatalf("Finish with a sealed URL that does not open = %v", err)
	}
	// the sealed code was tampered with: it does not open, and Slack is not asked
	i.oauth.Grants["code-2"] = core.OAuthGrant{TeamID: "T1", TeamName: "Acme", BotUserID: "U0BOT", BotToken: "xoxb-oauth-1"}
	handle = i.accept(t, "code-2")
	p, _ = i.installs.Take(ctx, core.StageFinish, core.StateHash(handle))
	p.SealedCode = []byte("tampered")
	_ = i.installs.Save(ctx, p)
	if _, err := i.finish(handle); err == nil || errors.Is(err, core.ErrFinishExpired) {
		t.Fatalf("Finish with a sealed code that does not open = %v", err)
	}
	if _, ok := i.oauth.Grants["code-2"]; !ok {
		t.Fatal("Slack was asked although the code did not open")
	}
	// a workspace lookup that fails is not "taken"
	handle = i.accept(t, "code-2")
	i.orgs.SetErr(errors.New("down"))
	if _, err := i.finish(handle); err == nil || errors.Is(err, core.ErrTeamTaken) {
		t.Fatalf("Finish with the store down = %v", err)
	}
}

func TestWellFormedToken(t *testing.T) {
	good := strings.Repeat("aZ09-_", 7) + "x"
	if !core.WellFormedToken(good) {
		t.Fatalf("%q is refused", good)
	}
	for _, bad := range []string{"", good[:42], good + "a", "=" + good[1:], "/" + good[1:], "+" + good[1:], " " + good[1:], "é" + good[2:]} {
		if core.WellFormedToken(bad) {
			t.Errorf("%q is taken as a token", bad)
		}
	}
}
