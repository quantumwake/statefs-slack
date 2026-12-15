package statefs

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs/client"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

// enrollLabel is the label of the key in the statefs console.
const enrollLabel = "statefs-slack"

// EnrollerConfig configures Enroller.
type EnrollerConfig struct {
	// Username, when set, is the service identity the key is for: the
	// enrollment must answer it, because an identity file with another
	// name cannot get a token (v1's enroll, where the operator names the
	// identity). The gateway leaves it empty: the directory names the
	// identity (a self-service tenant prefixes it), and core.Connect checks
	// the name it answers.
	Username string
	// Directory, when set, is the statefs directory URL. The token is then
	// taken from the enrollment URL and always sent to this directory; an
	// enrollment URL of another scheme or host is refused before any
	// request, so the URL can neither aim the call at another host nor get
	// a key enrolled that no real directory saw. The gateway always sets
	// it. When empty (v1's enroll, run by the operator with the operator's
	// own URL), the URL's own host is the directory.
	Directory string
}

// Enroller implements core.Enroller with the statefs client.
type Enroller struct {
	http      *http.Client
	username  string
	directory string
}

// NewEnroller builds an Enroller. hc is the transport; nil uses the
// statefs client's default.
func NewEnroller(hc *http.Client, cfg EnrollerConfig) *Enroller {
	return &Enroller{http: hc, username: cfg.Username, directory: strings.TrimRight(strings.TrimSpace(cfg.Directory), "/")}
}

// Enroll registers publicKey (a raw 32-byte Ed25519 key) with the
// single-use enrollment URL https://<directory>/enroll#en_…, and answers
// the name of the identity that holds it. A URL that is not one of the
// configured directory's answers an error that wraps core.ErrBadInput,
// and nothing is sent. With a configured Username, it refuses when statefs
// enrolled the key on another identity.
func (e *Enroller) Enroll(ctx context.Context, enrollURL string, publicKey []byte, caps []string) (string, error) {
	if len(publicKey) != ed25519.PublicKeySize {
		return "", fmt.Errorf("enroll: the public key is %d bytes, want %d", len(publicKey), ed25519.PublicKeySize)
	}

	origin, token, err := parseEnrollURL(enrollURL)
	if err != nil {
		return "", err
	}
	directory := origin
	if e.directory != "" {
		if !sameOrigin(origin, e.directory) {
			return "", fmt.Errorf("%w: enroll_url is not a URL of this gateway's directory (%s); mint the enrollment URL there and send it as it is", core.ErrBadInput, e.directory)
		}
		directory = e.directory
	}

	c := client.New(directory, "", e.http)
	rec, err := c.Enroll(ctx, token, base64.StdEncoding.EncodeToString(publicKey), "ed25519", enrollLabel, caps)
	if err != nil {
		return "", fmt.Errorf("enroll at %s: %w", directory, err)
	}

	got, _ := rec["username"].(string)
	switch {
	case got == "":
		return "", fmt.Errorf("enroll at %s: the directory answered no username", directory)
	case e.username != "" && got != e.username:
		return "", fmt.Errorf("enroll: the URL is for identity %q, but the identity file is for %q; revoke the new key in the console", got, e.username)
	}
	return got, nil
}

// sameOrigin tells if two URLs have the same scheme and host (with port).
func sameOrigin(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	return errA == nil && errB == nil && strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}

// parseEnrollURL splits https://directory.example.com/enroll#en_… into
// the directory's origin and the token. As in the statefs CLI, the token
// is the fragment, or else the token query parameter. Its errors wrap
// core.ErrBadInput and never hold the token.
func parseEnrollURL(raw string) (origin, token string, err error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", fmt.Errorf("%w: enroll_url is not an http or https URL (want https://<directory>/enroll#en_…)", core.ErrBadInput)
	}

	token = u.Fragment
	if token == "" {
		token = u.Query().Get("token")
	}

	if token == "" {
		return "", "", fmt.Errorf("%w: enroll_url has no token (want https://<directory>/enroll#en_…)", core.ErrBadInput)
	}

	return u.Scheme + "://" + u.Host, token, nil
}

// bridgeKey is a core.BridgeKey: an identity file whose name is written
// when the directory has answered it.
type bridgeKey struct {
	file identityfile.File
	pub  []byte
}

// NewBridgeKey makes a new Ed25519 key in the statefs identity file format
// (pkg/identityfile), for core.Connect.
func NewBridgeKey() (core.BridgeKey, error) {
	f, err := identityfile.Generate("")
	if err != nil {
		return nil, err
	}
	// Generate wrote the string itself, so the decode cannot fail.
	pub, _ := base64.StdEncoding.DecodeString(f.PublicKey)
	return &bridgeKey{file: f, pub: pub}, nil
}

// PublicKey implements core.BridgeKey.
func (k *bridgeKey) PublicKey() []byte { return k.pub }

// Identity implements core.BridgeKey: the identity file (JSON, with the
// private key) that signs as username.
func (k *bridgeKey) Identity(username string) ([]byte, error) {
	if username == "" {
		return nil, fmt.Errorf("the identity file needs the service identity's username")
	}
	f := k.file
	f.Username = username
	identity, _ := json.MarshalIndent(f, "", "  ") // a struct of strings
	return append(identity, '\n'), nil
}

// KeygenConfig configures Keygen.
type KeygenConfig struct {
	Username string // the service identity the key is for; required
}

// Keygen makes identity files in the statefs format (pkg/identityfile).
type Keygen struct {
	cfg KeygenConfig
}

// NewKeygen builds a Keygen.
func NewKeygen(cfg KeygenConfig) *Keygen {
	return &Keygen{cfg: cfg}
}

// Generate makes a new Ed25519 key. It answers the identity file (JSON,
// with the private key) and the raw 32-byte public key. Its signature is
// the keygen function that core.Registrar takes.
func (k *Keygen) Generate() (identity, publicKey []byte, err error) {
	if k.cfg.Username == "" {
		return nil, nil, fmt.Errorf("keygen: the identity file needs the service identity's username")
	}

	f, err := identityfile.Generate(k.cfg.Username)
	if err != nil {
		return nil, nil, err
	}

	// Generate wrote both strings itself, so neither step can fail.
	publicKey, _ = base64.StdEncoding.DecodeString(f.PublicKey)
	identity, _ = json.MarshalIndent(f, "", "  ")
	return append(identity, '\n'), publicKey, nil
}
