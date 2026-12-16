package statefs

import (
	"errors"
	"fmt"
	"strings"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// The codes of the directory's 403 for a sponsored seat (the statefs
// directory, cluster/pkg/api/sponsors.go). In a self-service organization
// the bridge's seat is sponsored by the admin whose enrollment made it
// (sponsor_signin).
const (
	// codeSponsorInactive: the sponsor has not signed in within the
	// issuer's sponsor_max_idle (7 days by default). Nothing is revoked:
	// the seat works again after the sponsor's next sign-in.
	codeSponsorInactive = "sponsor_inactive"
	// codeSeatRetired: the seat is retired. Removing the sponsor retires
	// the seats it sponsored, so this is how a removed sponsor shows.
	codeSeatRetired = "seat_retired"
)

// Refusal maps the directory's refusal of a sponsored seat to the core's
// errors, the way the Slack adapter maps a revoked token to
// core.ErrAuthRevoked: sponsor_inactive to core.ErrSponsorInactive, and
// seat_retired to core.ErrBridgeRemoved. The result wraps err too. Any
// other error, and nil, is answered as it is.
//
// The statefs client reports a refusal as text ("token exchange: HTTP 403:
// {"error":…,"code":…}"), so the status and the code are read from the
// text. Both must be there: a text that only names a code is not a refusal.
func Refusal(err error) error {
	if err == nil {
		return nil
	}
	sentinel := refusalOf(err.Error())
	if sentinel == nil {
		return err
	}
	return fmt.Errorf("%w: %w", sentinel, err)
}

// refusalOf reads the sentinel of a refusal text, or nil.
func refusalOf(text string) error {
	if !strings.Contains(text, "HTTP 403") {
		return nil
	}
	switch {
	case strings.Contains(text, `"code":"`+codeSponsorInactive+`"`):
		return core.ErrSponsorInactive
	case strings.Contains(text, `"code":"`+codeSeatRetired+`"`):
		return core.ErrBridgeRemoved
	}
	return nil
}

// ticketRefusal is the error of a 403 from /auth/ticket, from its body:
// the sponsor's refusals as in Refusal, any other 403 as no access.
func ticketRefusal(verb string, body []byte) error {
	if sentinel := refusalOf("HTTP 403 " + string(body)); sentinel != nil {
		return fmt.Errorf("%w: ticket for %s", sentinel, verb)
	}
	return fmt.Errorf("%w: %s: HTTP 403", core.ErrNoAccess, verb)
}

// isSponsor tells if err is one of the two sponsored-seat refusals.
func isSponsor(err error) bool {
	return errors.Is(err, core.ErrSponsorInactive) || errors.Is(err, core.ErrBridgeRemoved)
}

// kindRefusal maps the member's 403 for a kind that the rules of the
// namespace refuse (statefs RFC-0035) to core.ErrKindNotAllowed. Any other
// error is answered as it is. The client reports it as text, as in Refusal.
func kindRefusal(err error) error {
	text := err.Error()
	if !strings.Contains(text, "HTTP 403") || !strings.Contains(text, `"code":"kind_not_allowed"`) {
		return err
	}
	return fmt.Errorf("%w: %w", core.ErrKindNotAllowed, err)
}
