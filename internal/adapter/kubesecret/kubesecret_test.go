package kubesecret

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

// api is a fake Kubernetes API with one Secret.
type api struct {
	mu     sync.Mutex
	obj    map[string]any
	code   int // answer this status when not 0
	bad    bool
	method []string
	auth   string
}

func (a *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.method = append(a.method, r.Method+" "+r.URL.Path)
	a.auth = r.Header.Get("Authorization")
	if a.code != 0 {
		http.Error(w, "no", a.code)
		return
	}
	if a.bad {
		_, _ = w.Write([]byte("<html>"))
		return
	}
	if r.Method == http.MethodPut {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &a.obj)
	}
	_ = json.NewEncoder(w).Encode(a.obj)
}

func newStore(t *testing.T) (*Store, *api) {
	a := &api{obj: map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": "ident", "resourceVersion": "7"},
	}}
	srv := httptest.NewServer(a)
	t.Cleanup(srv.Close)
	return New(Config{APIServer: srv.URL + "/", Token: "tok", Namespace: "ns", Name: "ident"}), a
}

func TestConformance(t *testing.T) {
	coretest.KeyStore(t, func(t *testing.T) coretest.KeyStoreEnv {
		s, _ := newStore(t)
		return coretest.KeyStoreEnv{K: s}
	})
}

func TestKeepsTheRestOfTheObjectAndUsesTheToken(t *testing.T) {
	s, a := newStore(t)
	a.obj["data"] = map[string]any{"other": "b3RoZXI="}
	if err := s.Save(context.Background(), []byte("id")); err != nil {
		t.Fatal(err)
	}
	if a.auth != "Bearer tok" || a.method[1] != "PUT /api/v1/namespaces/ns/secrets/ident" {
		t.Fatalf("%v %s", a.method, a.auth)
	}
	data := a.obj["data"].(map[string]any)
	if data["identity"] != base64.StdEncoding.EncodeToString([]byte("id")) || data["other"] != "b3RoZXI=" {
		t.Fatalf("%v", data)
	}
	if a.obj["metadata"].(map[string]any)["resourceVersion"] != "7" {
		t.Fatal("the resourceVersion was not sent back")
	}
}

func TestErrors(t *testing.T) {
	ctx := context.Background()
	s, a := newStore(t)
	a.code = 403
	if _, _, err := s.Load(ctx); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("%v", err)
	}
	if err := s.Save(ctx, []byte("x")); err == nil {
		t.Fatal("Save with a refusing API")
	}
	a.code, a.bad = 0, true
	if _, _, err := s.Load(ctx); err == nil {
		t.Fatal("not JSON")
	}
	a.bad = false
	a.obj["data"] = map[string]any{"identity": "!!!not base64"}
	if _, _, err := s.Load(ctx); err == nil {
		t.Fatal("not base64")
	}
	dead := New(Config{APIServer: "http://127.0.0.1:1", Namespace: "n", Name: "s"})
	if _, _, err := dead.Load(ctx); err == nil {
		t.Fatal("unreachable")
	}
	bad := New(Config{APIServer: "http://x\x7f", Namespace: "n", Name: "s"})
	if _, _, err := bad.Load(ctx); err == nil {
		t.Fatal("bad URL")
	}
}

func TestInClusterNeedsACluster(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if _, err := InCluster("", "x"); err == nil {
		t.Fatal("InCluster outside a cluster")
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	if _, err := InCluster("", "x"); err == nil {
		t.Fatal("InCluster with no service account")
	}
}

func TestInClusterReadsTheServiceAccount(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	for _, f := range []struct{ name, body string }{{"token", "tok\n"}, {"namespace", "ns1\n"}, {"ca.crt", "not a cert"}} {
		if _, err := inCluster(dir, "", "s"); err == nil {
			t.Fatalf("worked without %s", f.name)
		}
		if err := os.WriteFile(filepath.Join(dir, f.name), []byte(f.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := inCluster(dir, "", "s")
	if err != nil || cfg.APIServer != "https://10.0.0.1:443" || cfg.Token != "tok" || cfg.Namespace != "ns1" || cfg.Name != "s" {
		t.Fatalf("%+v, %v", cfg, err)
	}
	if cfg, _ := inCluster(dir, "given", "s"); cfg.Namespace != "given" {
		t.Fatal("a namespace that is given wins")
	}
}
