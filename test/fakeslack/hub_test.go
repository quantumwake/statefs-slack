package fakeslack

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHubServesWorkspacesByToken(t *testing.T) {
	hub := NewHub("http://hub.example")
	hub.SetTeamSalt("r1")
	acme := hub.Workspace("acme")
	if hub.Workspace("acme") != acme {
		t.Fatal("a workspace is made once")
	}
	acme.AddChannel(Channel{ID: "C1", Name: "support", Member: true})
	hub.Workspace("globexco").AddChannel(Channel{ID: "C9", Name: "ops", Member: true})
	srv := httptest.NewServer(hub.Handler())
	defer srv.Close()

	call := func(method, path, token string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(""))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		return resp.StatusCode, b.String()
	}
	if code, body := call("POST", "/api/auth.test", "xoxb-acme-1"); code != 200 || !strings.Contains(body, `"team_id":"T0ACMER1"`) || !strings.Contains(body, "acme workspace") {
		t.Fatalf("auth.test of acme: %d %s", code, body)
	}
	if _, body := call("POST", "/api/auth.test", "xoxb-globexco-1"); !strings.Contains(body, "T0GLOBEXCOR1") {
		t.Fatalf("auth.test of globexco: %s", body)
	}
	if _, body := call("POST", "/api/users.conversations", "xoxb-globexco-1"); !strings.Contains(body, "C9") || strings.Contains(body, "C1") {
		t.Fatalf("a workspace lists another's channels: %s", body)
	}
	for _, token := range []string{"", "junk", "xoxb-nobody-1", "xoxb-acme"} {
		if _, body := call("POST", "/api/auth.test", token); !strings.Contains(body, "invalid_auth") {
			t.Fatalf("token %q: %s", token, body)
		}
	}
	if code, body := call("GET", "/t/acme/control/stats", ""); code != 200 || !strings.Contains(body, "connections") {
		t.Fatalf("control of acme: %d %s", code, body)
	}
	if code, _ := call("GET", "/t/nobody/control/stats", ""); code != 404 {
		t.Fatalf("control of an unknown workspace: %d", code)
	}
	if code, _ := call("GET", "/healthz", ""); code != 200 {
		t.Fatalf("healthz %d", code)
	}
}
