// Package kubesecret is the driven adapter that keeps the bridge's
// identity file in a Kubernetes Secret (docs/SPEC.md §5, §6). It
// implements core.KeyStore for the chart's enroll Job, on the Kubernetes
// REST API with net/http, so the binary needs no Kubernetes client
// library.
//
// The Job's Role allows get and update on that one Secret by name, and
// nothing else. The chart makes the Secret empty (a hook) before the Job
// runs; Save fills its "identity" key.
package kubesecret

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Key is the key of the Secret that holds the identity file.
const Key = "identity"

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// Config says where the Secret is and how to reach the API server.
type Config struct {
	APIServer string // https://host:port
	Token     string // the pod's service account token
	Namespace string
	Name      string // the Secret
	HTTP      *http.Client
}

// InCluster builds a Config from the pod's service account and the
// KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT variables. namespace
// "" takes the pod's own.
func InCluster(namespace, name string) (Config, error) {
	return inCluster(saDir, namespace, name)
}

// inCluster is InCluster with the service account directory given.
func inCluster(dir, namespace, name string) (Config, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return Config{}, errors.New("not in a cluster: KUBERNETES_SERVICE_HOST is not set")
	}
	token, err := os.ReadFile(dir + "/token")
	if err != nil {
		return Config{}, fmt.Errorf("service account token: %w", err)
	}
	if namespace == "" {
		ns, err := os.ReadFile(dir + "/namespace")
		if err != nil {
			return Config{}, fmt.Errorf("service account namespace: %w", err)
		}
		namespace = strings.TrimSpace(string(ns))
	}
	ca, err := os.ReadFile(dir + "/ca.crt")
	if err != nil {
		return Config{}, fmt.Errorf("service account CA: %w", err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	hc := &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
	}
	return Config{
		APIServer: "https://" + host + ":" + port, Token: strings.TrimSpace(string(token)),
		Namespace: namespace, Name: name, HTTP: hc,
	}, nil
}

// Store implements core.KeyStore on one Secret.
type Store struct{ cfg Config }

// New builds a Store.
func New(cfg Config) *Store {
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	return &Store{cfg: cfg}
}

func (s *Store) endpoint() string {
	return strings.TrimRight(s.cfg.APIServer, "/") + "/api/v1/namespaces/" + url.PathEscape(s.cfg.Namespace) +
		"/secrets/" + url.PathEscape(s.cfg.Name)
}

// secret is the part of a Secret object that the store reads and keeps.
// Whatever else the object holds is kept as raw JSON and sent back.
type secret map[string]json.RawMessage

func (s *Store) do(ctx context.Context, method string, body io.Reader) (secret, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.endpoint(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("secret %s/%s: %w", s.cfg.Namespace, s.cfg.Name, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("secret %s/%s: %s: HTTP %d", s.cfg.Namespace, s.cfg.Name, method, resp.StatusCode)
	}
	var obj secret
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("secret %s/%s: unreadable answer", s.cfg.Namespace, s.cfg.Name)
	}
	return obj, nil
}

func dataOf(obj secret) map[string]string {
	var data map[string]string
	_ = json.Unmarshal(obj["data"], &data)
	if data == nil {
		data = map[string]string{}
	}
	return data
}

// Load implements core.KeyStore: the Secret's identity key, when it
// holds one.
func (s *Store) Load(ctx context.Context) ([]byte, bool, error) {
	obj, err := s.do(ctx, http.MethodGet, nil)
	if err != nil {
		return nil, false, err
	}
	enc := dataOf(obj)[Key]
	if enc == "" {
		return nil, false, nil
	}
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return nil, false, fmt.Errorf("secret %s/%s: the identity is not base64", s.cfg.Namespace, s.cfg.Name)
	}
	return b, len(b) > 0, nil
}

// Save implements core.KeyStore: it reads the Secret and writes it back
// with the identity key set. The object's resourceVersion makes a
// concurrent change fail instead of being overwritten.
func (s *Store) Save(ctx context.Context, identity []byte) error {
	obj, err := s.do(ctx, http.MethodGet, nil)
	if err != nil {
		return err
	}
	data := dataOf(obj)
	data[Key] = base64.StdEncoding.EncodeToString(identity)
	enc, _ := json.Marshal(data)
	obj["data"] = enc
	body, _ := json.Marshal(obj)
	_, err = s.do(ctx, http.MethodPut, strings.NewReader(string(body)))
	return err
}
