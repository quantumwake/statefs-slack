package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/statefs/pkg/identityfile"
)

var bg = context.Background()

func TestSubcommands(t *testing.T) {
	var out, errb bytes.Buffer
	if err := run(bg, nil, &out, &errb); err == nil {
		t.Fatal("no subcommand")
	}
	if err := run(bg, []string{"nope"}, &out, &errb); err == nil || !strings.Contains(err.Error(), "unknown subcommand") {
		t.Fatalf("%v", err)
	}
	for _, sub := range []string{"run", "check"} {
		if err := run(bg, []string{sub, "--config", filepath.Join(t.TempDir(), "missing.yaml")}, &out, &errb); err == nil {
			t.Fatalf("%s with no config", sub)
		}
		if err := run(bg, []string{sub, "--bogus"}, &out, &errb); err == nil {
			t.Fatalf("%s with a bad flag", sub)
		}
	}
}

func TestConfigAndTokens(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "c.yaml")
	_ = os.WriteFile(good, []byte("statefs: {directory: http://d}\nlinks: [{conversation: a, channel: C1}]\n"), 0o600)
	bad := filepath.Join(dir, "bad.yaml")
	_ = os.WriteFile(bad, []byte("statefs: {directory: nope}\n"), 0o600)
	if _, err := loadConfig(good); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(bad); err == nil || !strings.Contains(err.Error(), "bad.yaml") {
		t.Fatalf("%v", err)
	}

	var out, errb bytes.Buffer
	for _, sub := range []string{"run", "check"} {
		t.Setenv(envBotToken, "")
		t.Setenv(envAppToken, "")
		err := run(bg, []string{sub, "--config", good}, &out, &errb)
		if err == nil || !strings.Contains(err.Error(), envBotToken) {
			t.Fatalf("%s: %v", sub, err)
		}
	}
	t.Setenv(envBotToken, "xoxb-test")
	if _, _, err := tokens(); err == nil || !strings.Contains(err.Error(), envAppToken) {
		t.Fatalf("%v", err)
	}
	t.Setenv(envAppToken, " xapp-test ")
	if b, a, err := tokens(); err != nil || b != "xoxb-test" || a != "xapp-test" {
		t.Fatalf("%q %q %v", b, a, err)
	}
	if journalName("T1") != "statefs-slack/T1/journal" {
		t.Fatal("journal name")
	}
}

func TestEnrollToAFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["token"] != "en_good" {
			http.Error(w, "used", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"authenticator": map[string]any{"username": "slack-gateway", "caps": req["caps"]}})
	}))
	defer srv.Close()
	dir := t.TempDir()
	idPath := filepath.Join(dir, "identity.json")
	var out, errb bytes.Buffer
	args := []string{"enroll", "--username", "slack-gateway", "--url", srv.URL + "/enroll#en_good", "--out", idPath}
	if err := run(bg, args, &out, &errb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "enrolled a new key for slack-gateway") {
		t.Fatalf("%q", out.String())
	}
	b, _ := os.ReadFile(idPath)
	f, err := identityfile.Parse(string(b))
	if err != nil || f.Username != "slack-gateway" {
		t.Fatalf("%+v %v", f, err)
	}
	// A second run does nothing, and needs no URL.
	out.Reset()
	if err := run(bg, []string{"enroll", "--username", "slack-gateway", "--out", idPath}, &out, &errb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errb.String(), "nothing to do") {
		t.Fatalf("%q", errb.String())
	}
	// The URL from a file.
	urlFile := filepath.Join(dir, "url")
	_ = os.WriteFile(urlFile, []byte(srv.URL+"/enroll#en_good\n"), 0o600)
	if err := run(bg, []string{"enroll", "--username", "slack-gateway", "--url-file", urlFile, "--out", filepath.Join(dir, "second.json")}, &out, &errb); err != nil {
		t.Fatal(err)
	}
	// A spent URL fails and stores nothing.
	spent := filepath.Join(dir, "spent.json")
	err = run(bg, []string{"enroll", "--username", "slack-gateway", "--url", srv.URL + "/enroll#en_used", "--out", spent}, &out, &errb)
	if err == nil {
		t.Fatal("a spent URL")
	}
	if _, statErr := os.Stat(spent); statErr == nil {
		t.Fatal("an identity was stored after a failed enrollment")
	}
}

func TestEnrollArguments(t *testing.T) {
	var out, errb bytes.Buffer
	for name, args := range map[string][]string{
		"no username":   {"enroll", "--out", "x"},
		"no target":     {"enroll", "--username", "u"},
		"both targets":  {"enroll", "--username", "u", "--out", "x", "--secret", "s"},
		"bad flag":      {"enroll", "--nope"},
		"unreadable":    {"enroll", "--username", "u", "--out", "x", "--url-file", t.TempDir()},
		"not a cluster": {"enroll", "--username", "u", "--secret", "s", "--url", "http://x/enroll#en"},
	} {
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		if err := run(bg, args, &out, &errb); err == nil {
			t.Errorf("%s worked", name)
		}
	}
	if u, err := enrollURLOf("", filepath.Join(t.TempDir(), "missing")); u != "" || err != nil {
		t.Fatalf("a missing file is no URL: %q %v", u, err)
	}
	if u, _ := enrollURLOf("given", "ignored"); u != "given" {
		t.Fatal("--url wins")
	}
}
