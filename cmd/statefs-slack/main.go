// Command statefs-slack mirrors public parley conversations into public
// Slack channels, and Slack messages back (docs/SPEC.md). It has four
// subcommands:
//
//	statefs-slack run    --config /etc/statefs-slack/config.yaml
//	statefs-slack check  --config /etc/statefs-slack/config.yaml
//	statefs-slack enroll --username slack-gateway --url '<enrollment URL>' --out identity.json
//	statefs-slack enroll --username slack-gateway --url-file <path> --secret <name> [--namespace <ns>]
//	statefs-slack gateway api     (docs/SPEC-0002-hosted.md: the API home calls)
//	statefs-slack gateway worker  (one bridge for every connected organization)
//
// run reads the two Slack tokens from SLACK_BOT_TOKEN and SLACK_APP_TOKEN.
// check runs the link checks of run and prints a table. enroll makes the
// bridge's key, enrolls its public half with the capabilities read and
// write, and stores the identity file in a file (--out) or a Kubernetes
// Secret (--secret, which the chart's enroll Job uses).
//
// This is the only package that reads flags and the environment and
// builds the adapters (docs/SPEC.md §3). The behavior is in internal/.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

const (
	defaultConfig = "/etc/statefs-slack/config.yaml"
	envBotToken   = "SLACK_BOT_TOKEN"
	envAppToken   = "SLACK_APP_TOKEN"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "statefs-slack:", err)
		os.Exit(1)
	}
}

// run picks the subcommand.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("a subcommand is required: run, check, enroll or gateway")
	}
	switch args[0] {
	case "run":
		return runBridge(ctx, args[1:], stderr)
	case "check":
		return check(ctx, args[1:], stdout, stderr)
	case "enroll":
		return enroll(ctx, args[1:], stdout, stderr)
	case "gateway":
		return gateway(ctx, args[1:], stderr)
	}
	return fmt.Errorf("unknown subcommand %q (want run, check, enroll or gateway)", args[0])
}
