package seal_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/adapter/seal"
	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

func key(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, seal.KeySize)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return k
}

func ring(t *testing.T, current string, ids ...string) *seal.Sealer {
	t.Helper()
	keys := map[string][]byte{}
	for _, id := range ids {
		keys[id] = key(t)
	}
	s, err := seal.New(current, keys)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSealerConformance(t *testing.T) {
	coretest.Sealer(t, func(t *testing.T) coretest.SealerEnv {
		k1, k2 := key(t), key(t)
		s, _ := seal.New("k1", map[string][]byte{"k1": k1})
		other, _ := seal.New("k1", map[string][]byte{"k1": key(t)}) // the same id, another key
		return coretest.SealerEnv{S: s, Other: other, Rotated: func() core.Sealer {
			r, _ := seal.New("k2", map[string][]byte{"k1": k1, "k2": k2})
			return r
		}}
	})
}

func TestSealsAreFresh(t *testing.T) {
	s := ring(t, "k1", "k1")
	a, _ := s.Seal("t1", core.FieldBotToken, []byte("same"))
	b, _ := s.Seal("t1", core.FieldBotToken, []byte("same"))
	if bytes.Equal(a, b) {
		t.Fatal("two seals of one value are equal: the nonce is reused")
	}
}

func TestTheKeyIdIsBoundToTheValue(t *testing.T) {
	k := key(t)
	a, _ := seal.New("a", map[string][]byte{"a": k, "b": k}) // the same bytes under two ids
	sealed, _ := a.Seal("t1", core.FieldBotToken, []byte("secret"))
	forged := bytes.Clone(sealed)
	forged[2] = 'b' // the id says b now
	if _, err := a.Open("t1", core.FieldBotToken, forged); err == nil {
		t.Fatal("a value opened under a key id that did not seal it")
	}
}

// B4 of the security review of 2026-12-12: a sealed value is bound to its
// organization and its field. On ca264ad a value sealed for one
// organization's bot token opened as another's, or as an app token.
func TestASealedValueIsBoundToItsTenantAndField(t *testing.T) {
	s := ring(t, "k1", "k1")
	sealed, err := s.Seal("t_acme", core.FieldBotToken, []byte("xoxb-acme"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Open("t_acme", core.FieldBotToken, sealed); err != nil || string(got) != "xoxb-acme" {
		t.Fatalf("Open = %q, %v", got, err)
	}
	if _, err := s.Open("t_globex", core.FieldBotToken, sealed); err == nil {
		t.Fatal("another organization's row opened the value")
	}
	if _, err := s.Open("t_acme", core.FieldAppToken, sealed); err == nil {
		t.Fatal("another field opened the value")
	}
	// The lengths are bound too: "ab"+"c" is not "a"+"bc".
	ab, _ := s.Seal("ab", "c", []byte("x"))
	if _, err := s.Open("a", "bc", ab); err == nil {
		t.Fatal("the tenant and the field ran into each other")
	}
}

// A value of the old format (version 1: the key id alone as additional
// data) is refused with an error that says what to do.
func TestTheOldFormatIsRefused(t *testing.T) {
	s := ring(t, "k1", "k1")
	sealed, _ := s.Seal("t1", core.FieldBotToken, []byte("x"))
	old := append([]byte{1}, sealed[1:]...)
	_, err := s.Open("t1", core.FieldBotToken, old)
	if !errors.Is(err, seal.ErrUnbound) || !strings.Contains(err.Error(), "connect the organization again") {
		t.Fatalf("Open of a version 1 value = %v, want ErrUnbound", err)
	}
}

func TestNewRefusals(t *testing.T) {
	good := key(t)
	for name, c := range map[string]struct {
		current string
		keys    map[string][]byte
	}{
		"short key":      {"a", map[string][]byte{"a": good[:16]}},
		"no current key": {"b", map[string][]byte{"a": good}},
		"empty id":       {"", map[string][]byte{"": good}},
		"long id":        {"x", map[string][]byte{"x": good, strings.Repeat("i", 65): good}},
		"no key at all":  {"a", nil},
	} {
		if _, err := seal.New(c.current, c.keys); err == nil {
			t.Errorf("%s: New worked", name)
		}
	}
}

func TestOpenRefusals(t *testing.T) {
	s := ring(t, "k1", "k1")
	sealed, _ := s.Seal("t1", core.FieldBotToken, []byte("x"))
	for name, v := range map[string][]byte{
		"empty": nil, "one byte": {1}, "wrong version": append([]byte{9}, sealed[1:]...),
		"zero id length": {2, 0, 1, 2, 3}, "truncated": sealed[:5],
	} {
		if _, err := s.Open("t1", core.FieldBotToken, v); err == nil {
			t.Errorf("%s: Open worked", name)
		}
	}
	other := ring(t, "zz", "zz")
	_, err := other.Open("t1", core.FieldBotToken, sealed)
	if err == nil || !strings.Contains(err.Error(), `"k1"`) {
		t.Errorf("a value of an unknown key id: %v", err)
	}
}

func TestSealFailsWithoutEntropy(t *testing.T) {
	s := ring(t, "k1", "k1")
	seal.BreakRandom(s)
	if _, err := s.Seal("t1", core.FieldBotToken, []byte("x")); err == nil {
		t.Fatal("Seal worked without entropy")
	}
}

func TestParseKeys(t *testing.T) {
	a, b := key(t), key(t)
	text := "# the ring\n\nk1=" + base64.StdEncoding.EncodeToString(a) + "\n k2 = " + base64.StdEncoding.EncodeToString(b) + " \n"
	keys, err := seal.ParseKeys(text)
	if err != nil || len(keys) != 2 || !bytes.Equal(keys["k1"], a) || !bytes.Equal(keys["k2"], b) {
		t.Fatalf("ParseKeys = %v, %v", keys, err)
	}
	for name, bad := range map[string]string{
		"empty": "", "only comments": "# nothing\n", "no equals": "k1\n", "no id": "=AAAA\n",
		"not base64": "k1=!!!\n", "twice": "k1=AAAA\nk1=BBBB\n",
	} {
		if _, err := seal.ParseKeys(bad); err == nil {
			t.Errorf("%s: ParseKeys worked", name)
		}
	}
	// The error never holds the key.
	secret := base64.StdEncoding.EncodeToString(a)
	_, err = seal.ParseKeys("k1=" + secret + "!\nk1=" + secret + "\n")
	if err != nil && strings.Contains(err.Error(), secret) {
		t.Fatalf("the error holds a key: %v", err)
	}
}
