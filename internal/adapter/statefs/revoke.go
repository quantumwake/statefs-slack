package statefs

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// authenticatorsRoute is the directory's route for a member's keys. An
// admin seat with the manage capability may list and delete the keys of
// a member of its own tenant, for a key that the tenant minted (the
// enrollment of the plugin's member is one).
const authenticatorsRoute = "/api/v1/tenant/authenticators"

// Revoker implements core.KeyRevoker with the directory's authenticators
// API: it lists the member's keys with the admin's token, finds the one
// whose fingerprint is that of the old key, and deletes it.
//
// The list shows the fingerprint (the first 8 hex characters of SHA-256
// over the raw public key) and never the key, so the old key is found by
// its fingerprint. A fingerprint that matches more than one key is not
// deleted: the Revoker cannot tell which one is the old key, and says so.
type Revoker struct {
	directory string
	http      *http.Client
}

// NewRevoker builds a Revoker for a directory URL. hc is the transport; nil
// uses a client with a 15 second timeout.
func NewRevoker(directory string, hc *http.Client) *Revoker {
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	return &Revoker{directory: strings.TrimRight(directory, "/"), http: hc}
}

// Revoke implements core.KeyRevoker. identity is the old identity file.
func (r *Revoker) Revoke(ctx context.Context, bearer string, identity []byte) error {
	file, err := identityfile.Parse(string(identity))
	if err != nil {
		return fmt.Errorf("read the old identity file: %w", err)
	}
	raw, err := base64.StdEncoding.DecodeString(file.PublicKey)
	if err != nil || len(raw) == 0 || file.Username == "" {
		return fmt.Errorf("the old identity file has no usable public key or username")
	}
	sum := sha256.Sum256(raw)
	fingerprint := hex.EncodeToString(sum[:4])
	query := "?username=" + url.QueryEscape(file.Username)

	var listed struct {
		Authenticators []struct {
			ID          string `json:"id"`
			Kind        string `json:"kind"`
			Fingerprint string `json:"fingerprint"`
		} `json:"authenticators"`
	}
	if err := r.call(ctx, http.MethodGet, authenticatorsRoute+query, bearer, &listed); err != nil {
		return fmt.Errorf("list the keys of %s: %w", file.Username, err)
	}
	var ids []string
	for _, a := range listed.Authenticators {
		if a.Kind == "public_key" && a.Fingerprint == fingerprint {
			ids = append(ids, a.ID)
		}
	}
	switch len(ids) {
	case 0:
		return nil // already gone
	case 1:
	default:
		return fmt.Errorf("%d keys of %s have the fingerprint %s; revoke the old one in the console", len(ids), file.Username, fingerprint)
	}
	if err := r.call(ctx, http.MethodDelete, authenticatorsRoute+"/"+url.PathEscape(ids[0])+query, bearer, nil); err != nil {
		return fmt.Errorf("revoke the old key of %s: %w", file.Username, err)
	}
	return nil
}

// call sends one request with the bearer and decodes a JSON answer into
// out (nil: the answer is dropped). The error holds the status and never
// the token.
func (r *Revoker) call(ctx context.Context, method, path, bearer string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, r.directory+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := r.http.Do(req)
	if err != nil {
		return scrubBearer(err, bearer)
	}
	defer resp.Body.Close()
	body := io.LimitReader(resp.Body, 4<<20)
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, body)
		return fmt.Errorf("the directory answered HTTP %d", resp.StatusCode)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, body)
		return nil
	}
	if err := json.NewDecoder(body).Decode(out); err != nil {
		return fmt.Errorf("read the directory's answer: %w", err)
	}
	return nil
}

var _ core.KeyRevoker = (*Revoker)(nil)
