// Package seal is the driven adapter that keeps secrets at rest
// (docs/SPEC-0002-hosted.md §2, §7). It implements core.Sealer with
// AES-256-GCM.
//
// A sealed value is: one version byte (2), the length of the key id (one
// byte), the key id, the 12-byte nonce, and the ciphertext with its tag.
// The additional data of the seal is the key id, the tenant and the field
// the value was sealed for, each with its length in front. So a value
// cannot be made to look as if another key sealed it, and a value copied
// to another organization's record, or to another field of the same
// record, does not open. The tenant and the field are not stored in the
// value: Open is told them by its caller, from the row it read.
//
// Version 1 (the key id alone as additional data) bound a value to its key
// only. It is refused with an error that says to connect again: no
// production row was ever sealed so. A Sealer holds a key ring: it
// seals with the current key and opens with any key of the ring, which is
// how a key is rotated (add the new key, make it current, and later drop
// the old key once nothing is sealed with it).
//
// The package imports core and the standard library only. Keys come from
// the caller (cmd reads them from a Kubernetes Secret); this package
// reads no environment and logs nothing.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

// KeySize is the size of a key in bytes: AES-256.
const KeySize = 32

const (
	version   = 2
	unbound   = 1 // the version that bound a value to its key only
	nonceSize = 12
	maxIDLen  = 64
)

// ErrUnbound: a value of version 1, which bound a value to its key only.
var ErrUnbound = errors.New("seal: the value is of the old format (version 1), which is not bound to its organization; connect the organization again")

// aad is the additional data of a seal: the key id, the tenant and the
// field, each after its length, so that no two triples give the same bytes.
func aad(id, tenant, field string) []byte {
	out := make([]byte, 0, 12+len(id)+len(tenant)+len(field))
	for _, part := range []string{id, tenant, field} {
		out = binary.BigEndian.AppendUint32(out, uint32(len(part)))
		out = append(out, part...)
	}
	return out
}

// Sealer implements core.Sealer.
type Sealer struct {
	current string
	aead    map[string]cipher.AEAD
	rand    func([]byte) (int, error)
}

// New builds a Sealer. keys maps a key id to its 32 bytes; current is the
// id that seals.
func New(current string, keys map[string][]byte) (*Sealer, error) {
	s := &Sealer{current: current, aead: map[string]cipher.AEAD{}, rand: rand.Read}
	for id, key := range keys {
		if id == "" || len(id) > maxIDLen {
			return nil, fmt.Errorf("seal: a key id is 1 to %d bytes", maxIDLen)
		}
		if len(key) != KeySize {
			return nil, fmt.Errorf("seal: key %q is %d bytes, want %d", id, len(key), KeySize)
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, fmt.Errorf("seal: key %q: %w", id, err)
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return nil, fmt.Errorf("seal: key %q: %w", id, err)
		}
		s.aead[id] = gcm
	}
	if _, ok := s.aead[current]; !ok {
		return nil, fmt.Errorf("seal: the current key %q is not in the key ring", current)
	}
	return s, nil
}

// ParseKeys reads a key ring from text: one key a line, "<id>=<base64>"
// (standard base64 of 32 bytes). Blank lines and lines that start with #
// are skipped. It never puts a key in an error.
func ParseKeys(text string) (map[string][]byte, error) {
	keys := map[string][]byte{}
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		id, enc, ok := strings.Cut(line, "=")
		id = strings.TrimSpace(id)
		if !ok || id == "" {
			return nil, fmt.Errorf("seal: line %d is not <id>=<base64 key>", n+1)
		}
		key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(enc))
		if err != nil {
			return nil, fmt.Errorf("seal: key %q is not base64", id)
		}
		if _, dup := keys[id]; dup {
			return nil, fmt.Errorf("seal: key id %q is in the ring twice", id)
		}
		keys[id] = key
	}
	if len(keys) == 0 {
		return nil, errors.New("seal: the key ring is empty")
	}
	return keys, nil
}

// Seal implements core.Sealer.
func (s *Sealer) Seal(tenant, field string, plain []byte) ([]byte, error) {
	gcm := s.aead[s.current]
	nonce := make([]byte, nonceSize)
	if _, err := s.rand(nonce); err != nil {
		return nil, fmt.Errorf("seal: nonce: %w", err)
	}
	out := make([]byte, 0, 2+len(s.current)+nonceSize+len(plain)+gcm.Overhead())
	out = append(out, version, byte(len(s.current)))
	out = append(out, s.current...)
	out = append(out, nonce...)
	return gcm.Seal(out, nonce, plain, aad(s.current, tenant, field)), nil
}

// Open implements core.Sealer.
func (s *Sealer) Open(tenant, field string, sealed []byte) ([]byte, error) {
	if len(sealed) >= 2 && sealed[0] == unbound {
		return nil, ErrUnbound
	}
	if len(sealed) < 2 || sealed[0] != version {
		return nil, errors.New("seal: not a sealed value")
	}
	n := int(sealed[1])
	if n == 0 || len(sealed) < 2+n+nonceSize {
		return nil, errors.New("seal: not a sealed value")
	}
	id := string(sealed[2 : 2+n])
	gcm, ok := s.aead[id]
	if !ok {
		return nil, fmt.Errorf("seal: the value was sealed with key %q, which is not in the key ring", id)
	}
	rest := sealed[2+n:]
	plain, err := gcm.Open(nil, rest[:nonceSize], rest[nonceSize:], aad(id, tenant, field))
	if err != nil {
		return nil, errors.New("seal: the value did not open (a wrong key, it was changed, or it is another organization's or another field's)")
	}
	return plain, nil
}
