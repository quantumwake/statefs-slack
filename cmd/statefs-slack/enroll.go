package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/quantumwake/statefs-slack/internal/adapter/keyfile"
	"github.com/quantumwake/statefs-slack/internal/adapter/kubesecret"
	statefsadapter "github.com/quantumwake/statefs-slack/internal/adapter/statefs"
	"github.com/quantumwake/statefs-slack/internal/core"
)

// enroll makes the bridge's key and enrolls it (SPEC §5): read and write,
// never own or manage.
func enroll(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("enroll", flag.ContinueOnError)
	fs.SetOutput(stderr)
	username := fs.String("username", "", "the service identity the enrollment URL was minted for (required)")
	url := fs.String("url", "", "the single-use enrollment URL")
	urlFile := fs.String("url-file", "", "a file that holds the enrollment URL (used when --url is empty)")
	out := fs.String("out", "", "write the identity file here (a path)")
	secret := fs.String("secret", "", "or keep it in this Kubernetes Secret, under the key identity")
	namespace := fs.String("namespace", "", "the Secret's namespace (default: the pod's)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *username == "" {
		return errors.New("enroll: --username is required")
	}
	if (*out == "") == (*secret == "") {
		return errors.New("enroll: give --out or --secret, one of them")
	}

	enrollURL, err := enrollURLOf(*url, *urlFile)
	if err != nil {
		return fmt.Errorf("enroll: %w", err)
	}

	var store core.KeyStore
	where := *out
	if *secret != "" {
		kcfg, err := kubesecret.InCluster(*namespace, *secret)
		if err != nil {
			return fmt.Errorf("enroll: %w", err)
		}
		store, where = kubesecret.New(kcfg), "secret "+kcfg.Namespace+"/"+kcfg.Name
	} else {
		store = keyfile.New(*out)
	}

	registrar := core.NewRegistrar(
		statefsadapter.NewEnroller(nil, statefsadapter.EnrollerConfig{Username: *username}),
		store,
		statefsadapter.NewKeygen(statefsadapter.KeygenConfig{Username: *username}).Generate,
	)
	name, created, err := registrar.Register(ctx, enrollURL)
	if err != nil {
		return err
	}
	if !created {
		fmt.Fprintf(stderr, "%s already holds an identity; nothing to do\n", where)
		return nil
	}
	fmt.Fprintf(stdout, "enrolled a new key for %s into %s\n", name, where)
	return nil
}

// enrollURLOf answers the enrollment URL: url when set, else the content
// of the file. A missing file answers "": the Registrar needs no URL when
// the identity already exists, and the chart mounts the URL Secret as
// optional.
func enrollURLOf(url, path string) (string, error) {
	if url != "" || path == "" {
		return url, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}
