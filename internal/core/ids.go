package core

import (
	"crypto/sha256"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// crockford is the ULID alphabet.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// EventID is the event id of the post that a Slack message becomes: a
// ULID whose time part is the Slack ts in milliseconds and whose random
// part is the first 80 bits of SHA-256 of "team/channel/ts" (SPEC §4.3).
// The same message always gets the same id. Readers do not remove a
// repeated id (parley de-duplicates only at its writer), so the bridge
// appends each message once (SPEC §7 S2).
func EventID(team, channel, ts string) string {
	return eventID(TSMs(ts), team+"/"+channel+"/"+ts)
}

// WithdrawID is the event id of the post that withdraws a deleted Slack
// message: the time of the delete event, and a hash of the deleted
// message's place. A repeat delivery of the delete gets the same id.
func WithdrawID(team, channel, deletedTS, deleteTS string) string {
	return eventID(TSMs(deleteTS), team+"/"+channel+"/deleted/"+deletedTS)
}

func eventID(msTime int64, key string) string {
	sum := sha256.Sum256([]byte(key))
	ms := uint64(msTime)

	var b [16]byte
	for i := 0; i < 6; i++ {
		b[i] = byte(ms >> (8 * (5 - i)))
	}
	copy(b[6:], sum[:10])
	return encodeULID(b)
}

// encodeULID writes 128 bits as 26 Crockford characters: two zero bits
// first, then 5 bits per character.
func encodeULID(b [16]byte) string {
	bit := func(n int) byte {
		if n < 0 {
			return 0
		}
		return (b[n/8] >> (7 - n%8)) & 1
	}
	var out [26]byte
	for i := range out {
		var v byte
		for j := 0; j < 5; j++ {
			v = v<<1 | bit(i*5-2+j)
		}
		out[i] = crockford[v]
	}
	return string(out[:])
}

// IsULID tells if s has the shape of a ULID.
func IsULID(s string) bool {
	if len(s) != 26 || s[0] > '7' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !strings.ContainsRune(crockford, rune(s[i])) {
			return false
		}
	}
	return true
}

// splitTS splits a Slack ts, "<seconds>.<micro>", into its numbers.
func splitTS(ts string) (sec, micro int64, ok bool) {
	whole, frac, _ := strings.Cut(ts, ".")
	sec, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || sec < 0 {
		return 0, 0, false
	}
	if frac == "" {
		return sec, 0, true
	}
	for len(frac) < 6 {
		frac += "0"
	}
	micro, err = strconv.ParseInt(frac[:6], 10, 64)
	if err != nil || micro < 0 {
		return 0, 0, false
	}
	return sec, micro, true
}

// TSMs is a Slack ts in epoch milliseconds, and 0 when ts is not a ts.
func TSMs(ts string) int64 {
	sec, micro, ok := splitTS(ts)
	if !ok {
		return 0
	}
	return sec*1000 + micro/1000
}

// TSTime is a Slack ts as a time, and the zero time when ts is not a ts.
func TSTime(ts string) time.Time {
	sec, micro, ok := splitTS(ts)
	if !ok {
		return time.Time{}
	}
	return time.Unix(sec, micro*1000)
}

// TSOf formats a time as a Slack ts.
func TSOf(t time.Time) string {
	return strconv.FormatInt(t.Unix(), 10) + "." + pad6(int64(t.Nanosecond()/1000))
}

func pad6(n int64) string {
	s := strconv.FormatInt(n, 10)
	return strings.Repeat("0", 6-len(s)) + s
}

// TSAfter tells if ts a is later than ts b. A value that is not a ts is
// earlier than any ts.
func TSAfter(a, b string) bool {
	as, am, aok := splitTS(a)
	bs, bm, bok := splitTS(b)
	switch {
	case !aok:
		return false
	case !bok:
		return true
	case as != bs:
		return as > bs
	}
	return am > bm
}

// CleanID keeps the letters and digits of a Slack id, which are upper
// case there, and answers "" when none are left.
func CleanID(id string) string {
	var b strings.Builder
	for _, r := range id {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// CleanHandle makes a name fit [a-z0-9._-] in at most 40 characters:
// lower case, anything else becomes "-", runs of "-" become one, and the
// ends lose "-". It answers "" when nothing is left.
func CleanHandle(name string) string {
	var b strings.Builder
	dash := true // no leading dash
	for _, r := range strings.ToLower(name) {
		ok := r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '_'
		if ok {
			b.WriteRune(r)
			dash = false
			continue
		}
		if dash {
			continue
		}
		b.WriteByte('-')
		dash = true
	}
	out := strings.TrimRight(b.String(), "-")
	if len(out) > 40 {
		out = strings.TrimRight(out[:40], "-")
	}
	return out
}

// cutBytes cuts s to at most max bytes on a rune boundary, and appends
// note when it cut.
func cutBytes(s string, max int, note string) string {
	if len(s) <= max {
		return s
	}
	i := max
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + note
}
