package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"
)

func TestGatewayArguments(t *testing.T) {
	var out, errb bytes.Buffer
	for name, args := range map[string][]string{
		"no part":                  {"gateway"},
		"unknown part":             {"gateway", "nope"},
		"bad api flag":             {"gateway", "api", "--bogus"},
		"bad worker flag":          {"gateway", "worker", "--bogus"},
		"api with no directory":    {"gateway", "api"},
		"api with a bad directory": {"gateway", "api", "--directory", "ftp://x"},
	} {
		if err := run(context.Background(), args, &out, &errb); err == nil {
			t.Errorf("%s: run worked", name)
		}
	}
}

func TestGatewayNeedsItsSecretsInTheEnvironment(t *testing.T) {
	var out, errb bytes.Buffer
	t.Setenv(envDirectory, "http://directory.example")
	t.Setenv(envSealingKeys, "")
	t.Setenv(envSealingID, "")
	t.Setenv(envDatabaseURL, "")
	for _, part := range []string{"api", "worker"} {
		err := run(context.Background(), []string{"gateway", part}, &out, &errb)
		if err == nil || !strings.Contains(err.Error(), envSealingKeys) {
			t.Fatalf("%s with no sealing keys: %v", part, err)
		}
	}

	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv(envSealingKeys, "k1="+key)
	err := run(context.Background(), []string{"gateway", "api"}, &out, &errb)
	if err == nil || !strings.Contains(err.Error(), envSealingID) {
		t.Fatalf("no key id: %v", err)
	}
	t.Setenv(envSealingID, "k2")
	if err := run(context.Background(), []string{"gateway", "api"}, &out, &errb); err == nil {
		t.Fatal("a current key that is not in the ring worked")
	}
	t.Setenv(envSealingID, "k1")
	for _, part := range []string{"api", "worker"} {
		err := run(context.Background(), []string{"gateway", part}, &out, &errb)
		if err == nil || !strings.Contains(err.Error(), envDatabaseURL) {
			t.Fatalf("%s with no database: %v", part, err)
		}
	}
	if strings.Contains(errb.String(), key) || strings.Contains(out.String(), key) {
		t.Fatal("a key was printed")
	}
}

func TestSplitListAndEnvOr(t *testing.T) {
	if got := splitList(" a, b ,,c "); strings.Join(got, "|") != "a|b|c" {
		t.Fatalf("%q", got)
	}
	if len(splitList("")) != 0 {
		t.Fatal("an empty list")
	}
	t.Setenv("X_SET", " v ")
	if envOr("X_SET", "d") != "v" || envOr("X_UNSET_FOR_SURE", "d") != "d" {
		t.Fatal("envOr")
	}
}
