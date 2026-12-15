package statefs

import (
	"context"
	"errors"
	"fmt"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// Person implements core.MemberCheck (SPEC-0005 §7). It is Verify with no
// admin check: it lists the members with the person's own token, so the
// directory checks the token, and takes the claims only from a bearer of
// the directory's own kind (claimsOf: a static "user:password" credential
// can get a 200 too, with claims that nobody signed). The token's sub must
// be a live member of kind person in that list. Nothing is kept, and the
// list, which holds email addresses, is read for usernames only.
func (a *Admins) Person(ctx context.Context, bearer string) (core.Principal, error) {
	claims, ok := claimsOf(bearer)
	if !ok {
		return core.Principal{}, core.ErrUnauthorized
	}
	members, err := a.Members(ctx, bearer)
	if errors.Is(err, core.ErrNotAdmin) {
		return core.Principal{}, core.ErrNotPerson // 403: the seat has no read
	}
	if err != nil {
		return core.Principal{}, err
	}
	p := core.Principal{Tenant: str(claims["tenant_id"]), TenantSlug: str(claims["tenant"]), Username: str(claims["sub"]), Caps: strs(claims["caps"])}
	p.IsAdmin, _ = claims["is_admin"].(bool)
	switch {
	case p.Tenant == "" || p.TenantSlug == "" || p.Username == "":
		return core.Principal{}, core.ErrUnauthorized
	case p.TenantSlug == clusterTenant || str(claims["kind"]) == "application":
		return core.Principal{}, core.ErrNotPerson
	}
	for _, m := range members {
		if m.Username == p.Username && m.Kind == core.KindPerson {
			return p, nil
		}
	}
	return core.Principal{}, core.ErrNotPerson
}

// SeatMembers implements core.MemberSource: it lists the members of an
// organization with the acting token of the gateway's own seat.
type SeatMembers struct {
	admins *Admins
	token  func(ctx context.Context) (string, error)
}

// NewSeatMembers builds SeatMembers. token answers the seat's acting token
// (client.Client.ActingToken).
func NewSeatMembers(admins *Admins, token func(ctx context.Context) (string, error)) *SeatMembers {
	return &SeatMembers{admins: admins, token: token}
}

// Members implements core.MemberSource.
func (s *SeatMembers) Members(ctx context.Context) ([]core.Member, error) {
	bearer, err := s.token(ctx)
	if err != nil {
		return nil, fmt.Errorf("the gateway's token: %w", err)
	}
	return s.admins.Members(ctx, bearer)
}

var (
	_ core.MemberCheck  = (*Admins)(nil)
	_ core.MemberSource = (*SeatMembers)(nil)
)
